package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/channel"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/store"
)

func TestNextDispatchWait_QuietAndCap(t *testing.T) {
	if got := nextDispatchWait(8*time.Second, 45*time.Second, 0); got != 8*time.Second {
		t.Fatalf("fresh burst wait = %s", got)
	}
	if got := nextDispatchWait(8*time.Second, 45*time.Second, 40*time.Second); got != 5*time.Second {
		t.Fatalf("near cap wait = %s", got)
	}
	if got := nextDispatchWait(8*time.Second, 45*time.Second, 45*time.Second); got != 0 {
		t.Fatalf("cap reached wait = %s", got)
	}
	if got := nextDispatchWait(0, 45*time.Second, 0); got != 0 {
		t.Fatalf("disabled wait = %s", got)
	}
}

func TestDispatcherCoalesce_BurstCreatesOneTicket(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	cfg := domain.DefaultProjectAgentConfig()
	cfg.Dispatcher.DebounceSeconds = 1
	cfg.Dispatcher.DebounceMaxSeconds = 3
	prj := &domain.Project{ID: "prj_coalesce", Key: "DT", Name: "合并测试", Status: "active", AgentConfig: cfg}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	sys := config.Default()
	sys.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, sys)
	webhook := coalesceWebhook(t)
	s := NewServer(sys, st, auth.NewService(st), memory.NewManager(sys.Storage.DataDir), nil, nil, slog.Default())

	msg := func(id, text string, mention bool) channel.InboundMessage {
		return channel.InboundMessage{
			Channel: "dingtalk", ConvPlatformID: "cid_burst", ConvType: channel.ConvGroup,
			PlatformMsgID: id, SenderID: "staff_1", SenderName: "张三",
			SentAt: time.Now().UTC(), Kind: "text", Text: text, MentionsBot: mention,
		}
	}
	action1, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, msg("m1", "登录页面打不开", true), webhook)
	if err != nil || action1 != "coalesced" {
		t.Fatalf("first action=%q err=%v", action1, err)
	}
	action2, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, msg("m2", "刷新后仍是 500", true), webhook)
	if err != nil || action2 != "coalesced" {
		t.Fatalf("second action=%q err=%v", action2, err)
	}
	if items, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID}); err != nil || len(items) != 0 {
		t.Fatalf("ticket existed before quiet gap: %d err=%v", len(items), err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var items []*domain.Ticket
	for time.Now().Before(deadline) {
		items, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) > 0 && !coalesceDispatcherRunning(s, prj.ID, "cid_burst") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(items) != 1 {
		t.Fatalf("tickets after burst = %d", len(items))
	}
	if items[0].Title != "刷新后仍是 500" {
		t.Fatalf("title = %q, want the latest mention", items[0].Title)
	}
	time.Sleep(1500 * time.Millisecond)
	items, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("burst created %d tickets", len(items))
	}
}

func TestDispatcherCoalesce_ChatterExtendsQuietWait(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	cfg := domain.DefaultProjectAgentConfig()
	cfg.Dispatcher.DebounceSeconds = 1
	cfg.Dispatcher.DebounceMaxSeconds = 4
	prj := &domain.Project{ID: "prj_chatter", Key: "DT", Name: "插话测试", Status: "active", AgentConfig: cfg}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	sys := config.Default()
	sys.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, sys)
	webhook := coalesceWebhook(t)
	s := NewServer(sys, st, auth.NewService(st), memory.NewManager(sys.Storage.DataDir), nil, nil, slog.Default())

	mention := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_chat", ConvType: channel.ConvGroup,
		PlatformMsgID: "m1", SenderID: "staff_1", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "text", Text: "导出失败", MentionsBot: true,
	}
	if action, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, mention, webhook); err != nil || action != "coalesced" {
		t.Fatalf("mention action=%q err=%v", action, err)
	}
	time.Sleep(700 * time.Millisecond)
	chatter := mention
	chatter.PlatformMsgID = "m2"
	chatter.MentionsBot = false
	chatter.Text = "我补一句，点导出就转圈"
	chatter.SentAt = time.Now().UTC()
	if action, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, chatter, webhook); err != nil || action != "stored" {
		t.Fatalf("chatter action=%q err=%v", action, err)
	}
	items, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("chatter should still be inside the quiet gap, tickets=%d", len(items))
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		items, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && !coalesceDispatcherRunning(s, prj.ID, "cid_chat") {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("expected one ticket after the extended quiet gap, got %d", len(items))
}

func coalesceWebhook(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"errcode":0}`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func coalesceDispatcherRunning(s *Server, projectID, conversationID string) bool {
	s.dingtalk.mu.Lock()
	session := s.dingtalk.lookupSessionLocked(projectID, conversationID)
	s.dingtalk.mu.Unlock()
	session.burst.mu.Lock()
	defer session.burst.mu.Unlock()
	return session.burst.running
}
