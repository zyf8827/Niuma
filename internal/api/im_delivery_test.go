package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/channel"
	"niuma/internal/config"
	"niuma/internal/conversation"
	"niuma/internal/domain"
	"niuma/internal/harness/memory"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

func TestIMAccounts_DurableCallbacksAndGuard(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	p := &domain.Project{ID: "im-test", Key: "IM", Name: "IM", Status: "active"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	a := domain.IMAccount{Platform: domain.IMDingTalk, ID: "ima_a", ProjectID: p.ID, Name: "A", AppKey: "a", AppSecret: "secret-a", Enabled: true, Mode: "http"}
	b := domain.IMAccount{Platform: domain.IMDingTalk, ID: "ima_b", ProjectID: p.ID, Name: "B", AppKey: "b", AppSecret: "secret-b", Enabled: true, Mode: "http", PullContext: true, DwsGroupIDs: []string{"pull-only"}}
	for _, account := range []*domain.IMAccount{&a, &b} {
		if err := st.SaveIMAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var requests []string
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			var in struct {
				AppKey string `json:"appKey"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": in.AppKey, "expireIn": 3600})
		case "/v1.0/robot/groupMessages/send":
			mu.Lock()
			requests = append(requests, r.Header.Get("x-acs-dingtalk-access-token"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"processQueryKey":"receipt"}`))
		default:
			t.Errorf("unexpected platform path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer platform.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Channel.DingTalkOpenAPIBase = platform.URL
	configureMockDispatcherLLM(t, cfg)
	newServer := func() *Server {
		return NewServer(cfg, st, auth.NewService(st), memory.NewManager(cfg.Storage.DataDir), nil, nil, slog.Default())
	}

	callback := func(s *Server, account, secret, group, msg string) int {
		raw, _ := json.Marshal(map[string]any{"conversationType": "2", "conversationId": group, "msgId": msg, "senderStaffId": "customer", "isInAtList": true, "msgtype": "text", "text": map[string]string{"content": "无法登录"}})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/accounts/"+account, bytes.NewReader(raw))
		stamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(stamp + "\n" + secret))
		req.Header.Set("timestamp", stamp)
		req.Header.Set("sign", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		res := httptest.NewRecorder()
		s.Router().ServeHTTP(res, req)
		return res.Code
	}
	s := newServer()
	if code := callback(s, a.ID, b.AppSecret, "both", "one"); code != http.StatusUnauthorized {
		t.Fatalf("wrong signing identity got %d", code)
	}
	for _, account := range []domain.IMAccount{a, a, b} {
		if code := callback(s, account.ID, account.AppSecret, "both", "one"); code != http.StatusOK {
			t.Fatalf("callback got %d", code)
		}
	}
	if code := callback(s, b.ID, b.AppSecret, "b-only", "one"); code != http.StatusOK {
		t.Fatalf("callback to second group got %d", code)
	}
	// Recreate the server after acknowledging the messages.
	s = newServer()
	for range 4 {
		if err := s.ProcessIMInbound(ctx); err != nil {
			t.Fatal(err)
		}
	}
	items, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: p.ID})
	if err != nil || len(items) != 2 {
		t.Fatalf("created %d tickets: %v", len(items), err)
	}
	for _, item := range items {
		if item.ConversationID == "both" {
			if item.SourceAccountID != a.ID {
				t.Fatalf("same-group owner=%s", item.SourceAccountID)
			}
			if err := ticket.Transition(item, domain.TicketStatusEscalated, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if err := st.UpdateTicket(ctx, item); err != nil {
				t.Fatal(err)
			}
		} else if item.SourceAccountID != b.ID {
			t.Fatalf("second group owner=%s", item.SourceAccountID)
		}
	}
	for range 3 {
		if err := s.ProcessIMDelivery(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 || requests[0] != "b" {
		t.Fatalf("outbound identities = %v", requests)
	}
}

type textIMSender struct {
	text string
}

func (*textIMSender) Capabilities() channel.Capabilities { return channel.Capabilities{} }
func (m *textIMSender) SendText(_ context.Context, _ string, text string, _ []string) (string, error) {
	m.text = text
	return "text-receipt", nil
}

func (*textIMSender) SendMarkdown(context.Context, string, string, string, []string) (string, error) {
	return "", errors.New("markdown unsupported")
}

func TestIMDispatcher_TextTransport(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, cfg)
	st := store.NewMemoryStore()
	p := &domain.Project{ID: "text-project", Key: "TXT", Name: "Text"}
	if err := st.CreateProject(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, auth.NewService(st), memory.NewManager(cfg.Storage.DataDir), nil, nil, slog.Default())
	msg := channel.InboundMessage{AccountID: "text-account", ProjectID: p.ID, Channel: "text", ConvType: channel.ConvDirect,
		ConvPlatformID: "conversation", SenderID: "reporter", PlatformMsgID: "message", Text: "无法登录", SentAt: time.Now().UTC()}
	sender := &textIMSender{}
	action, id, err := s.runChannelDispatcher(t.Context(), p, msg, "direct", nil, []channel.InboundMessage{msg}, conversation.Decision{}, false, sender, nil, nil)
	if action != "created" || err != nil || sender.text == "" {
		t.Fatalf("dispatch result=%q outbound=%q err=%v", action, sender.text, err)
	}
	tk, err := st.GetTicket(t.Context(), id)
	if err != nil || !msg.ConversationRef().MatchesTicket(tk) {
		t.Fatalf("ticket=%+v err=%v", tk, err)
	}
}
