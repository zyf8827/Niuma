package dingtalk

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func acceptWebSocket(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.ReadWriter, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	h := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])

	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, io.ErrUnexpectedEOF
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := brw.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if err := brw.Flush(); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, brw, nil
}

func serverWriteWSText(conn net.Conn, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x81
	n := len(payload)
	idx := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 0xFFFF:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	frame := append(hdr[:idx], payload...)
	_, err := conn.Write(frame)
	return err
}

func serverReadMaskedWSFrame(br *bufio.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

func TestStreamClient_PingCallbackAckAndReconnect(t *testing.T) {
	var openCount atomic.Int32
	var mu sync.Mutex
	var acks []map[string]any
	var received []ParsedCallback

	doneCh := make(chan struct{})
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/gateway/connections/open":
			n := openCount.Add(1)
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
			_ = json.NewEncoder(w).Encode(map[string]string{
				"endpoint": wsURL,
				"ticket":   "tkt_" + string(rune('0'+n)),
			})
		case "/ws":
			conn, brw, err := acceptWebSocket(w, r)
			if err != nil {
				return
			}
			defer conn.Close()

			ticket := r.URL.Query().Get("ticket")
			if ticket == "tkt_1" {
				// 1. Send SYSTEM ping and verify echoed opaque ACK.
				_ = serverWriteWSText(conn, []byte(`{"type":"SYSTEM","headers":{"messageId":"sys_1","topic":"ping"},"data":"{\"opaque\":\"ping-1\"}"}`))
				_, ackRaw, err := serverReadMaskedWSFrame(brw.Reader)
				if err != nil {
					return
				}
				var ackObj map[string]any
				_ = json.Unmarshal(ackRaw, &ackObj)
				mu.Lock()
				acks = append(acks, ackObj)
				mu.Unlock()

				// 2. Send SYSTEM disconnect to verify clean immediate reconnect with tkt_2.
				_ = serverWriteWSText(conn, []byte(`{"type":"SYSTEM","headers":{"messageId":"sys_2","topic":"disconnect"},"data":"{\"reason\":\"rebalance\"}"}`))
				return
			}

			// Second connection (tkt_2): push CALLBACK bot message and read ACK.
			cbPayload := `{"conversationId":"cid_stream_1","conversationType":"2","msgId":"msg_s_1","msgtype":"text","senderStaffId":"u_1","senderNick":"张三","createAt":1700000000000,"isInAtList":true,"sessionWebhook":"https://oapi.dingtalk.com/robot/sendBySession?session=abc","text":{"content":"Stream 测试工单"}}`
			frameBytes, _ := json.Marshal(map[string]any{
				"type":    "CALLBACK",
				"headers": map[string]string{"messageId": "cb_1", "topic": streamCallbackBotTopic},
				"data":    cbPayload,
			})
			_ = serverWriteWSText(conn, frameBytes)
			_, ackRaw, err := serverReadMaskedWSFrame(brw.Reader)
			if err == nil {
				var ackObj map[string]any
				_ = json.Unmarshal(ackRaw, &ackObj)
				mu.Lock()
				acks = append(acks, ackObj)
				mu.Unlock()
			}
			<-doneCh
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gotMsg := make(chan struct{}, 1)
	client := NewStreamClient(StreamConfig{
		BaseURL:   srv.URL,
		AppKey:    "ak_test",
		AppSecret: "sec_test",
	}, func(_ context.Context, p ParsedCallback) {
		mu.Lock()
		received = append(received, p)
		mu.Unlock()
		select {
		case gotMsg <- struct{}{}:
		default:
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		client.Run(ctx)
	}()

	select {
	case <-gotMsg:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stream callback message")
	}

	close(doneCh)
	cancel()
	<-runDone

	mu.Lock()
	defer mu.Unlock()
	if openCount.Load() < 2 {
		t.Fatalf("expected reconnect to open >=2 gateway connections, got %d", openCount.Load())
	}
	if len(received) != 1 || received[0].Message.ConvPlatformID != "cid_stream_1" || received[0].Message.Text != "Stream 测试工单" {
		t.Fatalf("unexpected received callbacks: %+v", received)
	}
	if len(acks) < 2 {
		t.Fatalf("expected ping + callback ACKs, got %+v", acks)
	}
	if !strings.Contains(acks[0]["data"].(string), "ping-1") {
		t.Fatalf("expected ping ACK echoing opaque data, got %+v", acks[0])
	}
	if hdr := acks[1]["headers"].(map[string]any); hdr["messageId"] != "cb_1" {
		t.Fatalf("expected callback ACK with messageId cb_1, got %+v", acks[1])
	}
}
