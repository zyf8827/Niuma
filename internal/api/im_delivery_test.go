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
	"strings"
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
	var directAnswer string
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
		case "/v1.0/robot/oToMessages/batchSend":
			var in struct {
				UserIDs  []string `json:"userIds"`
				MsgParam string   `json:"msgParam"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.UserIDs) != 1 || in.UserIDs[0] != "customer" {
				t.Errorf("unexpected direct destination: %v, %v", in.UserIDs, err)
			}
			mu.Lock()
			directAnswer = in.MsgParam
			mu.Unlock()
			_, _ = w.Write([]byte(`{"processQueryKey":"direct-receipt"}`))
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
		raw, _ := json.Marshal(map[string]any{"conversationType": "2", "conversationId": group, "conversationTitle": "现场支持群", "msgId": msg, "senderStaffId": "customer", "isInAtList": true, "msgtype": "text", "text": map[string]string{"content": "无法登录"}})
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
			events, err := st.ListTicketEvents(ctx, item.ID)
			if err != nil || s.ticketSource(ctx, item, events).ConversationName != "现场支持群" ||
				s.ticketListItems(ctx, []*domain.Ticket{item})[0].Source != s.ticketSource(ctx, item, events) {
				t.Fatalf("group title not preserved: %v", err)
			}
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
	now := time.Now().UTC()
	direct := &domain.Ticket{
		ID: "direct-ticket", ProjectID: p.ID, Number: "IM-3", Title: "打开任务时显示旧版",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		SourceChannel: domain.IMDingTalk, SourceAccountID: a.ID, ReporterID: "customer", ReporterName: "测试提问人",
		ConversationType: "direct", ConversationID: "direct-conversation", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTicket(ctx, direct); err != nil {
		t.Fatal(err)
	}
	direct.AIConclusion = &domain.Conclusion{
		ProblemPhenomenon: "打开任务时显示旧版详情", UserAdvice: "旧任务会显示旧版详情。",
		Summary: "INTERNAL_SUMMARY", RootCause: "INTERNAL_CAUSE",
		Evidence:       []domain.Evidence{{Type: "log", Excerpt: "INTERNAL_EVIDENCE"}},
		UnverifiedGaps: []string{"INTERNAL_GAP"},
	}
	if err := ticket.Transition(direct, domain.TicketStatusAnswered, now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTicket(ctx, direct, newTicketEvent(direct.ID, "conclusion_set", "agent:ticket", direct.AIConclusion)); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessIMDelivery(ctx); err != nil {
		t.Fatal(err)
	}
	directEvents, err := st.ListTicketEvents(ctx, direct.ID)
	if err != nil || domain.IMStatusSentAt(direct, directEvents).IsZero() {
		t.Fatalf("direct answer delivery not confirmed: %v", err)
	}
	key, err := loadTicketLinkKey(cfg.Storage.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/public/tickets/"+direct.ID+"/"+ticketLinkSignature(key, direct.ID), nil)
	public := httptest.NewRecorder()
	s.Router().ServeHTTP(public, req)
	var view publicTicket
	listSource := s.ticketListItems(ctx, []*domain.Ticket{direct})[0].Source
	if public.Code != http.StatusOK || json.Unmarshal(public.Body.Bytes(), &view) != nil ||
		view.Source != listSource || view.Source.ConversationName != "测试提问人" || view.ProblemPhenomenon != direct.AIConclusion.ProblemPhenomenon || view.UserAdvice != direct.AIConclusion.UserAdvice ||
		strings.Contains(public.Body.String(), "INTERNAL_") {
		t.Fatalf("unexpected public conclusion: %d %s", public.Code, public.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(directAnswer, view.UserAdvice) || strings.Contains(directAnswer, "INTERNAL_") {
		t.Fatalf("unexpected DingTalk answer: %s", directAnswer)
	}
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
	action, id, err := s.runChannelDispatcher(t.Context(), p, msg, "direct", nil, []channel.InboundMessage{msg}, conversation.Decision{}, false, sender, nil)
	if action != "created" || err != nil || sender.text == "" {
		t.Fatalf("dispatch result=%q outbound=%q err=%v", action, sender.text, err)
	}
	tk, err := st.GetTicket(t.Context(), id)
	if err != nil || !msg.ConversationRef().MatchesTicket(tk) {
		t.Fatalf("ticket=%+v err=%v", tk, err)
	}
}

func TestIMInbound_MissingDispatchActionIsRetriedWithoutReply(t *testing.T) {
	ctx := t.Context()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"请在设置里扫描激活码。"}}]}`))
	}))
	defer model.Close()

	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	st := store.NewMemoryStore()
	p := &domain.Project{ID: "im-test", Key: "IM", Name: "IM"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	account := domain.IMAccount{Platform: domain.IMDingTalk, ID: "ima", ProjectID: p.ID, Name: "Bot", AppKey: "test", Enabled: true, Mode: "http"}
	if err := st.SaveIMAccount(ctx, &account); err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, auth.NewService(st), memory.NewManager(cfg.Storage.DataDir), nil, nil, slog.Default())
	inbound := channel.InboundMessage{ConvType: channel.ConvDirect, ConvPlatformID: "dm", SenderID: "reporter",
		PlatformMsgID: "message", Text: "激活码在哪里扫？", SentAt: time.Now().UTC()}
	if err := s.acceptIMMessage(ctx, account, inbound); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessIMInbound(ctx); err != nil {
		t.Fatal(err)
	}
	next := time.Now().UTC().Add(time.Minute)
	row, err := st.ClaimIMInbound(ctx, next, next.Add(time.Minute), "test")
	if err != nil || row.Attempts != 2 || row.Result != "dispatch_failed" || row.ReplyID != "" || row.TicketID != "" {
		t.Fatalf("retry attempts=%d result=%q ticket=%q reply=%q err=%v", row.Attempts, row.Result, row.TicketID, row.ReplyID, err)
	}
	if _, err := st.ClaimIMDelivery(ctx, next, next.Add(time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unexpected queued reply: %v", err)
	}
}
