package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/channel"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

type steeringTestStore struct {
	store.Store
	firstInput chan struct{}
	once       sync.Once
}

func (s *steeringTestStore) ListTicketSteeringEvents(ctx context.Context, ticketID string) ([]*domain.TicketEvent, error) {
	events, err := s.Store.ListTicketSteeringEvents(ctx, ticketID)
	if len(events) == 1 {
		s.once.Do(func() { close(s.firstInput) })
	}
	return events, err
}

func TestTicketWorker_SteersWithOneBatchDuringRun(t *testing.T) {
	forEachDwsStore(t, func(t *testing.T, backing store.Store) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		st := &steeringTestStore{Store: backing, firstInput: make(chan struct{})}
		prj := &domain.Project{ID: domain.NewID("prj"), Key: "STEER", Name: "Steering"}
		if err := st.CreateProject(ctx, prj); err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		cfg.Storage.DataDir = t.TempDir()
		modelStarted, releaseModel := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Messages []struct{ Role, Content string }
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			name, arguments := "request_escalation", `{"reason":"旧上下文缺线索"}`
			switch calls.Add(1) {
			case 1:
				close(modelStarted)
				select {
				case <-releaseModel:
				case <-r.Context().Done():
					return
				}
			case 2:
				last := req.Messages[len(req.Messages)-1]
				if last.Role != "user" || !strings.Contains(last.Content, "导出按钮报错") ||
					!strings.Contains(last.Content, "Web 补充日志") || !strings.Contains(last.Content, "技术协助补充") {
					t.Errorf("expected all three materials together in the steering message: %+v", req.Messages)
				}
				name, arguments = "request_info", `{"questions":["发生在什么时间？"]}`
			default:
				t.Error("steering required an extra model call")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
					"id": "call", "type": "function", "function": map[string]string{"name": name, "arguments": arguments},
				}}},
			}}})
		}))
		defer model.Close()
		cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
		cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
		cfg.LLM.DefaultModelProfile = "test"
		s := NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default())
		tk := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: prj.ID, Number: "STEER-1", Title: "导出异常",
			Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, SourceChannel: domain.IMDingTalk,
			SourceAccountID: "bot", ConversationType: string(channel.ConvGroup), ConversationID: "group",
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		created := newTicketEvent(tk.ID, "status_changed", "system", nil)
		created.AgentTrigger = "ticket.created"
		if err := st.CreateTicket(ctx, tk, created); err != nil {
			t.Fatal(err)
		}

		finished := make(chan error, 1)
		go func() { finished <- s.ProcessTicketAgentEvent(ctx) }()
		defer cancel()
		select {
		case <-modelStarted:
		case err := <-finished:
			t.Fatalf("worker exited before the first model call: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		msg := channel.InboundMessage{ProjectID: prj.ID, AccountID: "bot", Channel: domain.IMDingTalk, ConvType: channel.ConvGroup,
			ConvPlatformID: "group", PlatformMsgID: "late", SenderID: "reporter", Text: "导出按钮报错", Source: channel.SourcePull}
		if _, err := s.attachIMMessageToTicket(ctx, tk.ID, msg, true); err != nil {
			t.Fatal(err)
		}
		close(releaseModel)
		select {
		case <-st.firstInput:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		for _, material := range []struct{ kind, trigger, text string }{
			{"supplement_received", "ticket.message_appended", "Web 补充日志"},
			{"tech_assist_replied", "ticket.tech_assist_replied", "技术协助补充"},
		} {
			current, err := st.GetTicket(ctx, tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			event := newTicketEvent(tk.ID, material.kind, "human:test", map[string]string{"content_md": material.text})
			event.AgentTrigger = material.trigger
			if err := st.UpdateTicket(ctx, current, event); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := s.ProcessTicketAgentEvent(ctx); err != nil {
			t.Fatal(err)
		}
		current, err := st.GetTicket(ctx, tk.ID)
		if err != nil || current.Status != domain.TicketStatusWaitingInfo || calls.Load() != 2 {
			t.Fatalf("current ticket=%+v, model calls=%d, err=%v", current, calls.Load(), err)
		}
		pending, err := st.ListTicketSteeringEvents(ctx, tk.ID)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending steering events=%v, err=%v", pending, err)
		}
		session, err := loadTicketAgentSession(filepath.Join(cfg.Storage.DataDir, "agent_sessions", tk.ID+".json"))
		if err != nil || len(session.Steering) != 3 {
			t.Fatalf("checkpoint steering=%v, err=%v", session.Steering, err)
		}
	})
}
