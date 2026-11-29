package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	streamCallbackBotTopic       = "/v1.0/im/bot/messages/get"
	streamDefaultUA              = "niuma-dingtalk-stream/1.0"
	streamDefaultPingInterval    = 20 * time.Second
	streamDefaultReadTimeout     = 45 * time.Second
	streamDefaultInitialBackoff  = 1 * time.Second
	streamDefaultMaxBackoff      = 15 * time.Second
	streamHealthyUptimeThreshold = 10 * time.Second
)

type StreamConfig struct {
	BaseURL        string
	AppKey         string
	AppSecret      string
	UA             string
	Logger         *slog.Logger
	PingInterval   time.Duration
	ReadTimeout    time.Duration
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	// DebugHook runs for each bot CALLBACK payload when received.
	// raw is the callback JSON. err is set when that JSON does not parse.
	// It must return quickly and must not keep raw without copying it.
	DebugHook func(raw []byte, parsed ParsedCallback, err error)
	Accept    func(context.Context, ParsedCallback) error
}

type StreamStatus struct {
	Mode             string     `json:"mode"`
	State            string     `json:"state"` // stopped | connecting | connected | error
	Endpoint         string     `json:"endpoint,omitempty"`
	ConnectedAt      *time.Time `json:"connected_at,omitempty"`
	LastHeartbeatAt  *time.Time `json:"last_heartbeat_at,omitempty"`
	LastMessageAt    *time.Time `json:"last_message_at,omitempty"`
	LastError        string     `json:"last_error,omitempty"`
	MessagesReceived int64      `json:"messages_received"`
	ReconnectCount   int64      `json:"reconnect_count"`
}

// StreamClient maintains a DingTalk Stream WebSocket connection for Enterprise Internal App bots
// without requiring a public IP or webhook ingress URL.
type StreamClient struct {
	cfg        StreamConfig
	httpClient *http.Client

	mu     sync.RWMutex
	status StreamStatus
}

func NewStreamClient(cfg StreamConfig) *StreamClient {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = defaultOpenAPIBase
	}
	ua := strings.TrimSpace(cfg.UA)
	if ua == "" {
		ua = streamDefaultUA
	}
	pingInterval := cfg.PingInterval
	if pingInterval <= 0 {
		pingInterval = streamDefaultPingInterval
	}
	readTimeout := cfg.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = streamDefaultReadTimeout
	}
	initialBackoff := cfg.InitialBackoff
	if initialBackoff <= 0 {
		initialBackoff = streamDefaultInitialBackoff
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = streamDefaultMaxBackoff
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	return &StreamClient{
		cfg: StreamConfig{
			BaseURL:        base,
			AppKey:         strings.TrimSpace(cfg.AppKey),
			AppSecret:      strings.TrimSpace(cfg.AppSecret),
			UA:             ua,
			Logger:         cfg.Logger,
			PingInterval:   pingInterval,
			ReadTimeout:    readTimeout,
			InitialBackoff: initialBackoff,
			MaxBackoff:     maxBackoff,
			DebugHook:      cfg.DebugHook,
			Accept:         cfg.Accept,
		},
		httpClient: &http.Client{Timeout: 15 * time.Second},
		status: StreamStatus{
			Mode:  "stream",
			State: "stopped",
		},
	}
}

func (s *StreamClient) Status() StreamStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

func (s *StreamClient) setStatus(fn func(*StreamStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.status)
}

// Run blocks until ctx is canceled, maintaining the Stream connection and reconnecting on disconnect or errors.
func (s *StreamClient) Run(ctx context.Context) {
	defer s.setStatus(func(st *StreamStatus) {
		st.State = "stopped"
	})

	backoff := s.cfg.InitialBackoff
	everConnected := false
	for {
		if ctx.Err() != nil {
			return
		}
		s.setStatus(func(st *StreamStatus) {
			st.State = "connecting"
		})
		connectedAt := time.Time{}
		connected, cleanDisconnect, err := s.connectAndServe(ctx, everConnected, &connectedAt)
		if ctx.Err() != nil {
			return
		}
		if connected {
			everConnected = true
		}
		if cleanDisconnect {
			backoff = s.cfg.InitialBackoff
			if s.cfg.Logger != nil {
				s.cfg.Logger.Info("dingtalk stream disconnected cleanly, reconnecting immediately")
			}
			continue
		}
		if err != nil {
			s.setStatus(func(st *StreamStatus) {
				st.State = "error"
				st.LastError = err.Error()
			})
		}

		// Reset backoff if a previously healthy connection dropped so recovery stays timely.
		wait := backoff
		if connected {
			backoff = s.cfg.InitialBackoff
			if !connectedAt.IsZero() && time.Since(connectedAt) >= streamHealthyUptimeThreshold {
				wait = min(s.cfg.InitialBackoff, 250*time.Millisecond)
			} else {
				wait = s.cfg.InitialBackoff
			}
		} else {
			wait = jitterDuration(backoff)
			if backoff < s.cfg.MaxBackoff {
				backoff *= 2
				if backoff > s.cfg.MaxBackoff {
					backoff = s.cfg.MaxBackoff
				}
			}
		}
		if s.cfg.Logger != nil {
			s.cfg.Logger.Warn("dingtalk stream disconnected, scheduling reconnect",
				"connected", connected, "wait", wait.String(), "error", err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func jitterDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	// Apply +/-20% jitter to avoid synchronized reconnect bursts across multiple project bots.
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(d) * factor)
}

func (s *StreamClient) openGateway(ctx context.Context) (string, error) {
	if s.cfg.AppKey == "" || s.cfg.AppSecret == "" {
		return "", errors.New("dingtalk app_key and app_secret are required for stream mode")
	}
	payload, _ := json.Marshal(map[string]any{
		"clientId":     s.cfg.AppKey,
		"clientSecret": s.cfg.AppSecret,
		"subscriptions": []map[string]string{
			{
				"type":  "CALLBACK",
				"topic": streamCallbackBotTopic,
			},
		},
		"ua": s.cfg.UA,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.BaseURL+"/v1.0/gateway/connections/open", strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", s.cfg.UA)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("gateway/connections/open returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res struct {
		Endpoint string `json:"endpoint"`
		Ticket   string `json:"ticket"`
		Code     string `json:"code"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("parse gateway/connections/open: %w", err)
	}
	if res.Code != "" {
		return "", fmt.Errorf("gateway/connections/open error %s: %s", res.Code, res.Message)
	}
	if strings.TrimSpace(res.Endpoint) == "" || strings.TrimSpace(res.Ticket) == "" {
		return "", errors.New("gateway/connections/open missing endpoint or ticket")
	}
	ep := strings.TrimSpace(res.Endpoint)
	sep := "?"
	if strings.Contains(ep, "?") {
		sep = "&"
	}
	return ep + sep + "ticket=" + url.QueryEscape(strings.TrimSpace(res.Ticket)), nil
}

type streamInboundFrame struct {
	SpecVersion string            `json:"specVersion"`
	Type        string            `json:"type"`
	Headers     map[string]string `json:"headers"`
	Data        json.RawMessage   `json:"data"`
}

func decodeStreamData(raw json.RawMessage) (string, []byte) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}
	var asStr string
	if json.Unmarshal(raw, &asStr) == nil {
		return asStr, []byte(asStr)
	}
	return trimmed, raw
}

func (s *StreamClient) connectAndServe(ctx context.Context, isReconnect bool, connectedAtOut *time.Time) (bool, bool, error) {
	wsURL, err := s.openGateway(ctx)
	if err != nil {
		return false, false, err
	}
	ws, err := dialWebSocket(ctx, wsURL)
	if err != nil {
		return false, false, err
	}
	defer ws.Close()

	ws.SetReadTimeout(s.cfg.ReadTimeout)
	ws.SetOnHeartbeat(func() {
		hbNow := time.Now().UTC()
		s.setStatus(func(st *StreamStatus) {
			st.LastHeartbeatAt = &hbNow
		})
	})

	now := time.Now().UTC()
	if connectedAtOut != nil {
		*connectedAtOut = now
	}
	endpointForDisplay := wsURL
	if idx := strings.Index(endpointForDisplay, "?"); idx >= 0 {
		endpointForDisplay = endpointForDisplay[:idx]
	}
	s.setStatus(func(st *StreamStatus) {
		st.State = "connected"
		st.Endpoint = endpointForDisplay
		st.ConnectedAt = &now
		st.LastHeartbeatAt = &now
		st.LastError = ""
		if isReconnect {
			st.ReconnectCount++
		}
	})
	if s.cfg.Logger != nil {
		s.cfg.Logger.Info("dingtalk stream connected", "endpoint", endpointForDisplay, "reconnect", isReconnect)
	}

	// Active WebSocket Ping loop detects half-open / silent network drops promptly.
	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()
	if s.cfg.PingInterval > 0 {
		go func() {
			ticker := time.NewTicker(s.cfg.PingInterval)
			defer ticker.Stop()
			for {
				select {
				case <-connCtx.Done():
					return
				case <-ticker.C:
					if err := ws.WritePing([]byte("niuma-ping")); err != nil {
						_ = ws.Close()
						return
					}
				}
			}
		}()
	}

	for {
		rawMsg, err := ws.ReadText(connCtx)
		if err != nil {
			if ctx.Err() != nil {
				return true, true, nil
			}
			return true, false, err
		}
		var frame streamInboundFrame
		if err := json.Unmarshal(rawMsg, &frame); err != nil {
			continue
		}
		msgID := frame.Headers["messageId"]
		topic := strings.TrimSpace(frame.Headers["topic"])
		dataStr, dataBytes := decodeStreamData(frame.Data)

		switch strings.ToUpper(strings.TrimSpace(frame.Type)) {
		case "SYSTEM":
			switch strings.ToLower(topic) {
			case "ping":
				hbNow := time.Now().UTC()
				s.setStatus(func(st *StreamStatus) {
					st.LastHeartbeatAt = &hbNow
				})
				ack, _ := json.Marshal(map[string]any{
					"code":    200,
					"message": "OK",
					"headers": map[string]string{
						"contentType": "application/json",
						"messageId":   msgID,
					},
					"data": dataStr,
				})
				if err := ws.WriteText(ack); err != nil {
					return true, false, err
				}
			case "disconnect":
				return true, true, nil
			}
		case "CALLBACK":
			botCallback := topic == "" || topic == streamCallbackBotTopic
			var parsed ParsedCallback
			var parseErr error
			if botCallback {
				parsed, parseErr = ParseBotCallbackFull(dataBytes)
				var acceptErr error
				if s.cfg.Accept != nil && parseErr == nil {
					acceptCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
					acceptErr = s.cfg.Accept(acceptCtx, parsed)
					cancel()
				}
				if acceptErr != nil {
					acceptErr = errors.New("callback persistence failed")
				}
				if s.cfg.DebugHook != nil {
					s.cfg.DebugHook(append([]byte(nil), dataBytes...), parsed, errors.Join(parseErr, acceptErr))
				}
				if acceptErr != nil {
					return true, false, acceptErr
				}
			}
			ack, _ := json.Marshal(map[string]any{
				"code":    200,
				"message": "OK",
				"headers": map[string]string{
					"contentType": "application/json",
					"messageId":   msgID,
				},
				"data": `{"response":null}`,
			})
			if err := ws.WriteText(ack); err != nil {
				return true, false, err
			}
			if botCallback && parseErr == nil {
				msgNow := time.Now().UTC()
				s.setStatus(func(st *StreamStatus) {
					st.LastMessageAt = &msgNow
					st.MessagesReceived++
				})
			}
		}
	}
}
