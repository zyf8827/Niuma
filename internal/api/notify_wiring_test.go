package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/notify"
	"mendora/internal/scheduler"
	"mendora/internal/store"
)

type capturedWebhook struct {
	Title   string         `json:"title"`
	Message notify.Message `json:"message"`
}

func TestNotifyWiring_TicketTransitionsTimeoutsAndMarkFixed(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()

	var mu sync.Mutex
	var received []capturedWebhook
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload capturedWebhook
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, payload)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	cfg := domain.DefaultProjectAgentConfig()
	cfg.NotifyPolicy.TechAssistTimeoutMinutes = 1
	cfg.NotifyPolicy.TechAssistOnTimeout = "remind_only"
	cfg.NotifyPolicy.EscalationWebhookURL = hookSrv.URL
	prj := &domain.Project{ID: "prj_notify", Key: "NTF", Name: "通知测试", Status: "active", AgentConfig: cfg}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	kb := builtin.NewService(t.TempDir())
	const kbPath = "known-issues/bug.md"
	const kbExcerpt = "导出任务在空数据时触发除零错误。"
	if _, err := kb.Write(prj.Key, kbPath, "# 空数据崩溃\n\n"+kbExcerpt, "test", "fixture"); err != nil {
		t.Fatal(err)
	}

	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name := "request_tech_assist"
		args := `{"questions":["请提供现场日志"]}`
		if strings.Contains(req.Messages[1].Content, "确认缺陷") {
			name = "submit_conclusion"
			args = `{"summary":"空数据导出异常","issue_kind":"bug","user_advice":"请先过滤空数据后再导出","confidence":"high","evidence":[{"type":"kb","path":"` + kbPath + `","excerpt":"` + kbExcerpt + `"}]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "call_1", "type": "function",
						"function": map[string]string{"name": name, "arguments": args},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Server.PublicBaseURL = "https://mendora.example.com"
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(sysCfg, st, authSvc, nil, kb, nil, slog.Default())
	router := s.Router()

	post := func(path, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}

	// 1. Worker requests tech assist -> sends tech_assist notification using fallback escalation URL.
	var tk1 domain.Ticket
	if err := json.Unmarshal(post("/api/v1/projects/"+prj.ID+"/tickets", `{"title":"需要协助"}`, http.StatusCreated), &tk1); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 2. Timeout in remind_only mode -> sends reminder without changing status; immediate second call is deduped.
	future := time.Now().UTC().Add(5 * time.Minute)
	if n, err := scheduler.ApplyWaitingTimeoutsWithNotify(ctx, st, future, s.NotifyTicket); err != nil || n != 0 {
		t.Fatalf("remind_only should not transition ticket: n=%d err=%v", n, err)
	}
	if n, err := scheduler.ApplyWaitingTimeoutsWithNotify(ctx, st, future, s.NotifyTicket); err != nil || n != 0 {
		t.Fatalf("deduped remind_only failed: n=%d err=%v", n, err)
	}

	// 3. Switch timeout policy to escalate -> transitions and sends escalation notification.
	prj.AgentConfig.NotifyPolicy.TechAssistOnTimeout = "escalate"
	if err := st.UpdateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	if n, err := scheduler.ApplyWaitingTimeoutsWithNotify(ctx, st, future, s.NotifyTicket); err != nil || n != 1 {
		t.Fatalf("escalate timeout expected 1 transition, got n=%d err=%v", n, err)
	}

	// 4. Worker confirms bug -> sends issue_confirmed; mark-fixed with notify_reporter=true sends fixed notification.
	var tk2 domain.Ticket
	if err := json.Unmarshal(post("/api/v1/projects/"+prj.ID+"/tickets", `{"title":"确认缺陷"}`, http.StatusCreated), &tk2); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}
	post("/api/v1/tickets/"+tk2.ID+"/mark-fixed", `{"fixed_version":"v2.4.1","notify_reporter":true}`, http.StatusOK)

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 5 {
		t.Fatalf("expected 5 webhook deliveries (tech_assist, remind, timeout escalate, bug confirmed, fixed), got %d: %+v", len(received), received)
	}
	if received[0].Message.Kind != notify.KindTechAssist || received[0].Message.WebURL != "https://mendora.example.com/tickets/"+tk1.ID {
		t.Fatalf("unexpected first notification: %+v", received[0])
	}
	if received[1].Message.Kind != notify.KindTechAssist || received[1].Message.Reason != "tech_assist_timeout_remind" {
		t.Fatalf("unexpected reminder notification: %+v", received[1])
	}
	if received[2].Message.Kind != notify.KindEscalation || received[2].Message.Reason != "tech_assist_timeout" {
		t.Fatalf("unexpected escalation notification: %+v", received[2])
	}
	if received[3].Message.Kind != notify.KindIssueConfirmed || received[4].Message.Kind != notify.KindIssueConfirmed {
		t.Fatalf("unexpected confirmed/fixed notifications: %+v", received[3:])
	}
}
