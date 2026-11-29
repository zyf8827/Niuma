package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"niuma/internal/agents/dwscorrelation"
	"niuma/internal/auth"
	"niuma/internal/channel"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestDwsCorrelation_AttachesBufferedFileOnce(t *testing.T) {
	forEachDwsStore(t, verifyDwsTicketCorrelation)
}

func TestDwsCorrelation_ContinuesRecentQAInOneTurn(t *testing.T) {
	forEachDwsStore(t, verifyDwsQACorrelation)
}

func forEachDwsStore(t *testing.T, verify func(*testing.T, store.Store)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) {
		verify(t, store.NewMemoryStore())
	})
	t.Run("postgres", func(t *testing.T) {
		verify(t, isolatedDwsPostgres(t))
	})
}

func isolatedDwsPostgres(t *testing.T) store.Store {
	t.Helper()
	dsn := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	base, err := store.NewPostgresStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	base.Close()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.ToLower(domain.NewID("dws_test"))
	schema := pgx.Identifier{name}.Sanitize()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop PostgreSQL test schema: %v", err)
		}
	})
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", name+",public")
	u.RawQuery = query.Encode()
	st, err := store.NewPostgresStore(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func verifyDwsTicketCorrelation(t *testing.T, st store.Store) {
	t.Helper()
	ctx := t.Context()
	var calls atomic.Int32
	ticketID := domain.NewID("tkt")
	s, group, account, msg := newDwsCorrelationTest(t, st, func(model, input string) string {
		calls.Add(1)
		if model != "classifier" || strings.Contains(input, "resource-private") || !strings.Contains(input, "error.log") {
			t.Errorf("unexpected classifier model=%s input=%s", model, input)
		}
		return dwsTestMatches(ticketID, "file", "details")
	})
	now := time.Now().UTC()
	file := msg
	file.PlatformMsgID, file.SentAt, file.Kind = "file", now.Add(-2*time.Minute), "file"
	file.Attachments = []channel.InboundAttachment{{Kind: "file", FileName: "error.log", ResourceID: "resource-private"}}
	details := msg
	details.PlatformMsgID, details.Text, details.SentAt = "details", "上面是刚才导出异常的服务日志", now.Add(-time.Minute)
	chat := msg
	chat.PlatformMsgID, chat.Text, chat.SentAt = "chat", "今晚大家一起吃饭吗？", now.Add(-time.Minute)
	chat.Source = channel.SourcePush
	if err := s.acceptIMMessage(ctx, account, chat); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessIMInbound(ctx); err != nil {
		t.Fatal(err)
	}
	chat.Source = channel.SourcePull
	saveDwsTestMessages(t, st, file, details, chat)

	if err := s.correlateDwsGroup(ctx, group, now); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("called the model without a candidate")
	}
	created := now.Add(-2 * time.Hour)
	tk := &domain.Ticket{ID: ticketID, ProjectID: msg.ProjectID, Number: "DWS-1", Title: "导出失败", Summary: "导出时报错",
		Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI, CreatedAt: created, UpdatedAt: created, LastActivityAt: created,
		ReporterID: msg.SenderID, SourceChannel: msg.Channel, SourceAccountID: msg.AccountID, ConversationType: string(msg.ConvType),
		ConversationID: msg.ConvPlatformID}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	trigger := msg
	trigger.PlatformMsgID, trigger.Source, trigger.MentionsBot = "at", channel.SourcePush, true
	if err := s.acceptIMMessage(ctx, account, trigger); err != nil {
		t.Fatal(err)
	}
	if err := s.correlateDwsGroup(ctx, group, now); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("classified supplements while the sender's @ was still queued")
	}
	pending, err := st.ClaimIMInbound(ctx, time.Now().UTC(), time.Now().UTC().Add(time.Minute), "trigger")
	if err != nil {
		t.Fatal(err)
	}
	pending.State = "done"
	if err := st.FinishIMInbound(ctx, pending); err != nil {
		t.Fatal(err)
	}

	fake := filepath.Join(s.cfg.Storage.DataDir, "fake-dws")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'fixture' > error.log\necho '{\"localPath\":\"error.log\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.dingtalk.dwsBinary = fake

	for range 2 {
		if err := s.correlateDwsGroup(ctx, group, now); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if err := s.ProcessIMInbound(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	file.Source = channel.SourcePush
	if err := s.acceptIMMessage(ctx, account, file); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessIMInbound(ctx); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil || len(events) != 2 || calls.Load() != 1 {
		t.Fatalf("events=%v calls=%d err=%v", events, calls.Load(), err)
	}
	got, err := st.GetTicket(ctx, tk.ID)
	if err != nil || got.Status != domain.TicketStatusInvestigating {
		t.Fatalf("ticket=%+v err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(s.cfg.Storage.DataDir, "attachments", tk.ID, "tech_assist", "error.log")); err != nil {
		t.Fatal(err)
	}
	deliveries, err := st.ListTicketIMDeliveries(ctx, tk.ID)
	if err != nil || len(deliveries) != 0 {
		t.Fatalf("silent supplementation queued a reply: %v, %v", deliveries, err)
	}
}

func verifyDwsQACorrelation(t *testing.T, st store.Store) {
	t.Helper()
	var calls atomic.Int32
	priorID := domain.NewID("qa")
	s, group, _, msg := newDwsCorrelationTest(t, st, func(model, input string) string {
		switch model {
		case "classifier":
			return dwsTestMatches(priorID, "image", "clarification")
		case "normal":
			calls.Add(1)
			for _, expected := range []string{"怎样导出名单", "请问在哪个页面", "图片", "是在订单页"} {
				if !strings.Contains(input, expected) {
					t.Errorf("QA input missing %q: %q", expected, input)
				}
			}
			return `{"status":"clarify","message":"是订单列表还是详情页？"}`
		default:
			t.Errorf("unexpected model %s", model)
			return ""
		}
	})
	now := time.Now().UTC()
	prior := domain.QARecord{ID: priorID, ProjectID: msg.ProjectID, SenderID: msg.SenderID, SourceAccountID: msg.AccountID,
		ConversationID: msg.ConvPlatformID, SourceChannel: msg.Channel, ConversationType: string(msg.ConvType),
		Question: "怎样导出名单", Conclusion: "请问在哪个页面？", Status: domain.QAClarify, Delivered: true,
		CreatedAt: now.Add(-55 * time.Minute), QuestionMessageID: "question", AnswerMessageID: "answer"}
	if err := st.SaveQARecord(t.Context(), prior); err != nil {
		t.Fatal(err)
	}
	picture := msg
	picture.PlatformMsgID, picture.SentAt, picture.Kind = "image", now.Add(-time.Minute), "picture"
	msg.PlatformMsgID, msg.SentAt, msg.Text = "clarification", now, "是在订单页"
	saveDwsTestMessages(t, st, picture, msg)
	if err := s.correlateDwsGroup(t.Context(), group, now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.ProcessIMInbound(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	records, err := st.ListQARecords(t.Context(), msg.ProjectID, 10, 0)
	if err != nil || len(records) != 2 || records[0].Status != domain.QAClarify || calls.Load() != 1 {
		t.Fatalf("QA records=%+v, calls=%d, err=%v", records, calls.Load(), err)
	}
	delivery, err := st.ClaimIMDelivery(t.Context(), time.Now().UTC(), time.Now().UTC().Add(time.Minute))
	if err != nil || delivery.QARecordID != records[0].ID || !strings.Contains(delivery.Text, "订单列表还是详情页") {
		t.Fatalf("QA follow-up delivery=%+v, err=%v", delivery, err)
	}
	if _, err := st.ClaimIMInbound(t.Context(), time.Now().UTC(), time.Now().UTC().Add(time.Minute), "test"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no second dispatch, got %v", err)
	}
}

func TestDwsCorrelation_RejectsAmbiguousOrUnlistedMatches(t *testing.T) {
	reviews := []dwsReview{
		{input: dwscorrelation.Message{ID: "ambiguous", Sender: "u", Files: []string{"日志.zip"}, CandidateIDs: []string{"a", "b"}}},
		{input: dwscorrelation.Message{ID: "unknown", Text: "导出失败", CandidateIDs: []string{"a"}}},
		{input: dwscorrelation.Message{ID: "duplicate", Text: "导出失败", CandidateIDs: []string{"a", "b"}}},
	}
	targets := map[string]dwscorrelation.Target{"a": {ID: "a", Participants: []string{"u"}}, "b": {ID: "b"}}
	applyDwsMatches(reviews, []dwscorrelation.Match{
		{MessageID: "ambiguous", TargetID: "a", Confidence: "high", Evidence: "同一个提问人"},
		{MessageID: "unknown", TargetID: "b", Confidence: "high", Evidence: "导出失败"},
		{MessageID: "duplicate", TargetID: "a", Confidence: "high", Evidence: "导出失败"},
		{MessageID: "duplicate", TargetID: "b", Confidence: "high", Evidence: "导出失败"},
	}, targets)
	for _, review := range reviews {
		if review.target != "" {
			t.Fatalf("%s was incorrectly assigned to %s", review.input.ID, review.target)
		}
	}
}

func newDwsCorrelationTest(t *testing.T, st store.Store, respond func(model, input string) string) (*Server, pollTarget, domain.IMAccount, channel.InboundMessage) {
	t.Helper()
	ctx := t.Context()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string `json:"model"`
			Messages []struct {
				Role, Content string
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode model request: %v", err)
		}
		var input string
		for _, msg := range request.Messages {
			if msg.Role == "user" {
				input += msg.Content
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": respond(request.Model, input)},
		}}})
	}))
	t.Cleanup(model.Close)
	cfg.LLM.Providers["fake"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test-key"}
	cfg.LLM.ModelProfiles["normal"] = config.ModelProfile{Provider: "fake", Model: "normal"}
	cfg.LLM.ModelProfiles["classifier"] = config.ModelProfile{Provider: "fake", Model: "classifier"}
	cfg.LLM.DefaultModelProfile = "normal"
	cfg.LLM.RoleDefaultProfiles["dispatcher"] = ""
	project := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("DWS"), Name: "DWS", AgentConfig: domain.DefaultProjectAgentConfig()}
	project.AgentConfig.Models.DwsCorrelation = "classifier"
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	group := pollTarget{projectID: project.ID, projectKey: project.Key, accountID: domain.NewID("im"), convID: domain.NewID("group")}
	account := domain.IMAccount{ID: group.accountID, ProjectID: project.ID, Platform: domain.IMDingTalk, Mode: "http",
		Name: "Bot", AppKey: group.accountID, Enabled: true, PullContext: true, DwsGroupIDs: []string{group.convID}}
	if err := st.SaveIMAccount(ctx, &account); err != nil {
		t.Fatal(err)
	}
	msg := channel.InboundMessage{ProjectID: project.ID, AccountID: account.ID, Channel: domain.IMDingTalk, ConvType: channel.ConvGroup,
		ConvPlatformID: group.convID, SenderID: "reporter", Source: channel.SourcePull, Kind: "text"}
	return NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default()), group, account, msg
}

func saveDwsTestMessages(t *testing.T, st store.Store, messages ...channel.InboundMessage) {
	t.Helper()
	for _, msg := range messages {
		payload, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AcceptIMInbound(t.Context(), domain.IMInbound{ID: domain.NewID("imi"), DedupeKey: msg.DedupeKey(),
			SessionKey: msg.ConversationRef().Key(), Payload: payload, State: "context", NextAt: msg.SentAt}); err != nil {
			t.Fatal(err)
		}
	}
}

func dwsTestMatches(targetID string, messageIDs ...string) string {
	matches := make([]dwscorrelation.Match, 0, len(messageIDs))
	for _, id := range messageIDs {
		matches = append(matches, dwscorrelation.Match{MessageID: id, TargetID: targetID, Confidence: "high", Evidence: "连贯的同一问题补充"})
	}
	raw, _ := json.Marshal(map[string]any{"matches": matches})
	return string(raw)
}
