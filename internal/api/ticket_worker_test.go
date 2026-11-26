package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

func TestTicketWorker_CreatesRunsAndResumesAfterTechAssist(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "ERP"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	kb := builtin.NewService(t.TempDir())
	const kbPath = "faq/export.md"
	const excerpt = "请从历史记录下载导出文件。"
	if _, err := kb.Write(project.Key, kbPath, "# 导出\n\n"+excerpt, "test", "fixture"); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name := "request_tech_assist"
		args := `{"questions":["核对导出文件状态"]}`
		if strings.Contains(req.Messages[1].Content, "已确认文件可下载") {
			name = "submit_conclusion"
			citedText := excerpt
			if len(req.Messages) == 2 {
				citedText = "凭空捏造的证据"
			}
			args = `{"summary":"文件可下载","user_advice":"从历史记录下载","confidence":"high","evidence":[{"type":"kb","path":"` + kbPath + `","excerpt":"` + citedText + `"}]}`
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
	defer model.Close()
	cfg := config.Default()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, authSvc, nil, kb, nil, slog.Default())
	router := s.Router()
	post := func(path, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	var tk domain.Ticket
	if err := json.Unmarshal(post("/api/v1/projects/project/tickets", `{"title":"导出文件"}`, http.StatusCreated), &tk); err != nil {
		t.Fatal(err)
	}
	process := func(want domain.TicketStatus) *domain.Ticket {
		t.Helper()
		if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
			t.Fatal(err)
		}
		current, err := st.GetTicket(ctx, tk.ID)
		if err != nil || current.Status != want || current.HandlingMode != domain.HandlingModeAI {
			t.Fatalf("ticket = %+v, %v, expected %s in AI mode", current, err, want)
		}
		return current
	}
	process(domain.TicketStatusWaitingTechAssist)
	post("/api/v1/tickets/"+tk.ID+"/tech-assist", `{"content_md":"已确认文件可下载"}`, http.StatusOK)
	if current := process(domain.TicketStatusAnswered); current.AIConclusion == nil {
		t.Fatal("no documented conclusion")
	}
	runs, err := st.ListAgentRuns(ctx, tk.ID)
	if err != nil || len(runs) != 2 || runs[0].Status != "completed" || runs[1].Status != "completed" {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	events, err := st.ListAgentEvents(ctx, runs[0].ID)
	if err != nil || len(events) == 0 {
		t.Fatalf("agent events = %+v, %v", events, err)
	}
	blocked := false
	for _, event := range events {
		blocked = blocked || (event.Type == "tool_result" && strings.Contains(string(event.Payload), "证据原文无法"))
	}
	if !blocked {
		t.Fatal("fabricated evidence was not rejected")
	}

	var humanTicket domain.Ticket
	if err := json.Unmarshal(post("/api/v1/projects/project/tickets", `{"title":"人工接管"}`, http.StatusCreated), &humanTicket); err != nil {
		t.Fatal(err)
	}
	post("/api/v1/tickets/"+humanTicket.ID+"/actions", `{"action":"takeover"}`, http.StatusOK)
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	humanRuns, err := st.ListAgentRuns(ctx, humanTicket.ID)
	if err != nil || len(humanRuns) != 0 {
		t.Fatalf("human ticket started an AI run: %v, %v", humanRuns, err)
	}

}

func TestTicketWorker_StopsAtTicketTokenCapAndProjectConcurrency(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "ERP"}
	project.AgentConfig.TicketAgent.MaxConcurrent = 1
	project.AgentConfig.TicketAgent.MaxTokensPerTicket = 50
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	stopModel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(stopModel)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "call_1", "type": "function",
						"function": map[string]string{"name": "request_tech_assist", "arguments": `{"questions":["等一下"]}`},
					}},
				},
			}},
		})
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	cfg.Sandbox.MaxGlobalConcurrentAgents = 4
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default())
	router := s.Router()
	post := func(path, body string) domain.Ticket {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body)
		}
		var tk domain.Ticket
		if err := json.Unmarshal(w.Body.Bytes(), &tk); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	capped := post("/api/v1/projects/project/tickets", `{"title":"已花完"}`)
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{
		ID: "arun_spent", ProjectID: project.ID, TicketID: capped.ID, Role: domain.AgentRoleTicket,
		Status: "completed", TokensIn: 40, TokensOut: 20,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("token cap still called the model %d times", calls.Load())
	}
	events, err := st.ListTicketEvents(ctx, capped.ID)
	if err != nil {
		t.Fatal(err)
	}
	seenBudget := false
	for _, ev := range events {
		if ev.Type == "agent_budget_exhausted" {
			seenBudget = true
		}
	}
	if !seenBudget {
		t.Fatal("missing agent_budget_exhausted event")
	}

	project.AgentConfig.TicketAgent.MaxTokensPerTicket = 3000000
	if err := st.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	first := post("/api/v1/projects/project/tickets", `{"title":"先跑"}`)
	second := post("/api/v1/projects/project/tickets", `{"title":"后跑"}`)
	errCh := make(chan error, 1)
	go func() { errCh <- s.ProcessTicketAgentEvent(context.Background()) }()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if calls.Load() == 0 {
		t.Fatal("first ticket never called the model")
	}
	done := make(chan error, 1)
	go func() { done <- s.ProcessTicketAgentEvent(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second ticket was not deferred by max_concurrent")
	}
	if calls.Load() != 1 {
		t.Fatalf("model calls = %d, want 1 while the first run holds the slot", calls.Load())
	}
	stopModel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not finish")
	}
	runs, err := st.ListAgentRuns(ctx, first.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("first ticket runs = %+v, %v", runs, err)
	}
	secondRuns, err := st.ListAgentRuns(ctx, second.ID)
	if err != nil || len(secondRuns) != 0 {
		t.Fatalf("second ticket started: %+v, %v", secondRuns, err)
	}
}
