package dingtalk

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	wsGUID         = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsWriteTimeout = 10 * time.Second
)

// wsConn is a minimal stdlib RFC6455 WebSocket client for DingTalk Stream mode.
type wsConn struct {
	conn         net.Conn
	br           *bufio.Reader
	writeMu      sync.Mutex
	closeMu      sync.Mutex
	closed       bool
	readTimeout  time.Duration
	lastActivity atomic.Int64
	onHeartbeat  func()
}

func dialWebSocket(ctx context.Context, rawURL string) (*wsConn, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("parse websocket url: %w", err)
	}
	host := u.Host
	hostname := u.Hostname()
	if host == "" || hostname == "" {
		return nil, errors.New("websocket url missing host")
	}
	port := u.Port()
	useTLS := false
	switch strings.ToLower(u.Scheme) {
	case "wss":
		useTLS = true
		if port == "" {
			host = net.JoinHostPort(hostname, "443")
		}
	case "ws":
		if port == "" {
			host = net.JoinHostPort(hostname, "80")
		}
	default:
		return nil, fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}

	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 15 * time.Second,
	}
	rawConn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	var conn net.Conn = rawConn
	if useTLS {
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: hostname,
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, fmt.Errorf("tls handshake: %w", err)
		}
		conn = tlsConn
	}

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	handshake := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		reqURI, u.Host, secKey,
	)
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	if _, err := io.WriteString(conn, handshake); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write websocket handshake: %w", err)
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	dummyReq, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	resp, err := http.ReadResponse(br, dummyReq)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read websocket handshake: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake returned HTTP %d", resp.StatusCode)
	}
	expectedAccept := computeAcceptKey(secKey)
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != expectedAccept {
		_ = conn.Close()
		return nil, errors.New("invalid Sec-WebSocket-Accept header")
	}
	_ = conn.SetDeadline(time.Time{})
	w := &wsConn{conn: conn, br: br}
	w.lastActivity.Store(time.Now().UTC().UnixNano())
	return w, nil
}

func (c *wsConn) SetReadTimeout(d time.Duration) {
	c.readTimeout = d
}

func (c *wsConn) SetOnHeartbeat(fn func()) {
	c.onHeartbeat = fn
}

func (c *wsConn) WritePing(payload []byte) error {
	return c.writeFrame(0x9, payload)
}

func computeAcceptKey(secKey string) string {
	h := sha1.Sum([]byte(secKey + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func (c *wsConn) ReadText(ctx context.Context) ([]byte, error) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-done:
		}
	}()

	var frag []byte
	for {
		if c.readTimeout > 0 {
			_ = c.conn.SetReadDeadline(time.Now().Add(c.readTimeout))
		}
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		c.lastActivity.Store(time.Now().UTC().UnixNano())
		switch opcode {
		case 0x8: // Close
			_ = c.writeFrame(0x8, nil)
			return nil, io.EOF
		case 0x9: // Ping
			if c.onHeartbeat != nil {
				c.onHeartbeat()
			}
			if err := c.writeFrame(0xA, payload); err != nil {
				return nil, err
			}
		case 0xA: // Pong
			if c.onHeartbeat != nil {
				c.onHeartbeat()
			}
			continue
		case 0x1, 0x2: // Text / Binary
			if fin && len(frag) == 0 {
				return payload, nil
			}
			frag = append(frag[:0], payload...)
			if fin {
				out := make([]byte, len(frag))
				copy(out, frag)
				return out, nil
			}
		case 0x0: // Continuation
			frag = append(frag, payload...)
			if fin {
				out := make([]byte, len(frag))
				copy(out, frag)
				return out, nil
			}
		}
	}
}

func (c *wsConn) WriteText(payload []byte) error {
	return c.writeFrame(0x1, payload)
}

func (c *wsConn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	return c.conn.Close()
}

func (c *wsConn) readFrame() (bool, byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin := (hdr[0] & 0x80) != 0
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 8<<20 {
		return false, 0, nil, fmt.Errorf("websocket frame too large: %d", length)
	}
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return fin, opcode, payload, nil
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var header [14]byte
	header[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	idx := 2
	switch {
	case n < 126:
		header[1] = 0x80 | byte(n)
	case n <= 0xFFFF:
		header[1] = 0x80 | 126
		binary.BigEndian.PutUint16(header[2:4], uint16(n))
		idx = 4
	default:
		header[1] = 0x80 | 127
		binary.BigEndian.PutUint64(header[2:10], uint64(n))
		idx = 10
	}
	var maskKey [4]byte
	if _, err := rand.Read(maskKey[:]); err != nil {
		return err
	}
	copy(header[idx:idx+4], maskKey[:])
	idx += 4

	frame := make([]byte, idx+n)
	copy(frame[:idx], header[:idx])
	for i := 0; i < n; i++ {
		frame[idx+i] = payload[i] ^ maskKey[i%4]
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	_, err := c.conn.Write(frame)
	return err
}
