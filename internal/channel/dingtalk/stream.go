package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	streamCallbackBotTopic = "/v1.0/im/bot/messages/get"
	streamDefaultUA        = "mendora-dingtalk-stream/1.0"
)

type StreamConfig struct {
	BaseURL   string
	AppKey    string
	AppSecret string
	UA        string
}

type StreamStatus struct {
	Mode             string     `json:"mode"`
	State            string     `json:"state"` // stopped | connecting | connected | error
	Endpoint         string     `json:"endpoint,omitempty"`
	ConnectedAt      *time.Time `json:"connected_at,omitempty"`
	LastMessageAt    *time.Time `json:"last_message_at,omitempty"`
	LastError        string     `json:"last_error,omitempty"`
	MessagesReceived int64      `json:"messages_received"`
}

// StreamClient maintains a DingTalk Stream WebSocket connection for Enterprise Internal App bots
// without requiring a public IP or webhook ingress URL.
type StreamClient struct {
	cfg        StreamConfig
	httpClient *http.Client
	onMessage  func(ctx context.Context, parsed ParsedCallback)

	mu     sync.RWMutex
	status StreamStatus
	wg     sync.WaitGroup
}

func NewStreamClient(cfg StreamConfig, onMessage func(ctx context.Context, parsed ParsedCallback)) *StreamClient {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = defaultOpenAPIBase
	}
	ua := strings.TrimSpace(cfg.UA)
	if ua == "" {
		ua = streamDefaultUA
	}
	return &StreamClient{
		cfg: StreamConfig{
			BaseURL:   base,
			AppKey:    strings.TrimSpace(cfg.AppKey),
			AppSecret: strings.TrimSpace(cfg.AppSecret),
			UA:        ua,
		},
		httpClient: &http.Client{Timeout: 15 * time.Second},
		onMessage:  onMessage,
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
	defer s.wg.Wait()
	defer s.setStatus(func(st *StreamStatus) {
		st.State = "stopped"
	})

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		s.setStatus(func(st *StreamStatus) {
			st.State = "connecting"
		})
		cleanDisconnect, err := s.connectAndServe(ctx)
		if ctx.Err() != nil {
			return
		}
		if cleanDisconnect {
			backoff = time.Second
			continue
		}
		if err != nil {
			s.setStatus(func(st *StreamStatus) {
				st.State = "error"
				st.LastError = err.Error()
			})
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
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

func (s *StreamClient) connectAndServe(ctx context.Context) (bool, error) {
	wsURL, err := s.openGateway(ctx)
	if err != nil {
		return false, err
	}
	ws, err := dialWebSocket(ctx, wsURL)
	if err != nil {
		return false, err
	}
	defer ws.Close()

	now := time.Now().UTC()
	endpointForDisplay := wsURL
	if idx := strings.Index(endpointForDisplay, "?"); idx >= 0 {
		endpointForDisplay = endpointForDisplay[:idx]
	}
	s.setStatus(func(st *StreamStatus) {
		st.State = "connected"
		st.Endpoint = endpointForDisplay
		st.ConnectedAt = &now
		st.LastError = ""
	})

	for {
		rawMsg, err := ws.ReadText(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return true, nil
			}
			return false, err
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
					return false, err
				}
			case "disconnect":
				return true, nil
			}
		case "CALLBACK":
			ack, _ := json.Marshal(map[string]any{
				"code":    200,
				"message": "OK",
				"headers": map[string]string{
					"contentType": "application/json",
					"messageId":   msgID,
				},
				"data": "{}",
			})
			if err := ws.WriteText(ack); err != nil {
				return false, err
			}
			if topic == "" || topic == streamCallbackBotTopic {
				parsed, parseErr := ParseBotCallbackFull(dataBytes)
				if parseErr != nil {
					continue
				}
				msgNow := time.Now().UTC()
				s.setStatus(func(st *StreamStatus) {
					st.LastMessageAt = &msgNow
					st.MessagesReceived++
				})
				if s.onMessage != nil {
					s.wg.Add(1)
					go func(p ParsedCallback) {
						defer s.wg.Done()
						msgCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
						defer cancel()
						s.onMessage(msgCtx, p)
					}(parsed)
				}
			}
		}
	}
}
