package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestTicketCollaboration_DescriptionEditKeepsFindingReadOnly(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	user := &domain.User{ID: "u", Username: "tech", Role: domain.RoleEngineer, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	const token = "test-session"
	if err := st.CreateSession(ctx, token, user.ID, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{ID: "ticket", ProjectID: "p", Number: "P-1", InitialSymptom: "整月导出失败",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: time.Now().UTC()}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	s := NewServer(config.Default(), st, auth.NewService(st), nil, nil, nil, slog.Default())
	router := s.Router()
	call := func(method, suffix, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/tickets/ticket"+suffix, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, suffix, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	call(http.MethodPut, "/symptom", `{"text":"月度报表导出失败","expected_symptom_version":1,"client_request_id":"s1"}`, http.StatusOK)
	call(http.MethodPut, "/symptom", `{"text":"过期的描述","expected_symptom_version":1,"client_request_id":"s2"}`, http.StatusConflict)
	const oldFinding = "此前已核对导出范围"
	event := newTicketEvent(tk.ID, "finding_published", "human:tech", map[string]string{"public_text": oldFinding})
	if err := st.AppendTicketEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/findings", "{}", http.StatusNotFound)
	view := call(http.MethodGet, "", "", http.StatusOK)
	if !strings.Contains(view, "月度报表导出失败") || !strings.Contains(view, "latest_finding") || !strings.Contains(view, oldFinding) {
		t.Fatalf("unexpected ticket detail: %s", view)
	}
	if timeline := call(http.MethodGet, "/timeline", "", http.StatusOK); !strings.Contains(timeline, oldFinding) {
		t.Fatalf("history missing from the internal timeline: %s", timeline)
	}
}

func TestTicketCollaboration_SupplementThenExplicitAssist(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	identity := &domain.User{ID: "u", Username: "tech", Role: domain.RoleEngineer, Active: true}
	password, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	identity.PasswordHash = password
	if err := st.CreateUser(ctx, identity); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, identity.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	p := &domain.Project{ID: "p", Key: "P"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tk := &domain.Ticket{ID: "ticket", ProjectID: p.ID, Number: "P-1", Title: "报表导出失败", InitialSymptom: "整月导出失败", Status: domain.TicketStatusWaitingTechAssist,
		HandlingMode: domain.HandlingModeAI, ActiveAssistID: "assist", CreatedAt: now, LastActivityAt: now}
	req := &domain.TicketEvent{ID: "assist", TicketID: tk.ID, Type: "tech_assist_requested", Payload: []byte(`{"prompt":"内部验证问题"}`), CreatedAt: now}
	if err := st.CreateTicket(ctx, tk, req); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default())
	router := s.Router()
	call := func(method, url, body string, logged bool, status int) string {
		t.Helper()
		request := httptest.NewRequest(method, url, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if logged {
			request.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %d: %s", url, response.Code, response.Body)
		}
		return response.Body.String()
	}
	const path = "/api/v1/tickets/ticket"
	reply := call(http.MethodPost, path+"/supplements", `{"content_md":"单日报表可以导出","client_request_id":"s1"}`, true, 200)
	if replay := call(http.MethodPost, path+"/supplements", `{"content_md":"单日报表可以导出","client_request_id":"s1"}`, true, 200); replay != reply {
		t.Fatal("idempotent replay changed response")
	}
	waiting, err := st.GetTicket(ctx, tk.ID)
	if err != nil || waiting.Status != domain.TicketStatusWaitingTechAssist || waiting.ActiveAssistID != "assist" || !waiting.LastActivityAt.Equal(now) {
		t.Fatalf("ordinary supplement changed the current request: %+v %v", waiting, err)
	}
	call(http.MethodPost, path+"/tech-assist", `{"content_md":"不相关的旧请求","assist_request_id":"old","expected_revision":1,"client_request_id":"r0"}`, true, 409)
	body, _ := json.Marshal(map[string]any{"content_md": "已用同一账号验证单日报表可以导出", "assist_request_id": "assist",
		"expected_revision": waiting.Revision, "client_request_id": "r1"})
	result := call(http.MethodPost, path+"/tech-assist", string(body), true, 200)
	if retry := call(http.MethodPost, path+"/tech-assist", string(body), true, 200); retry != result {
		t.Fatal("technical reply was not replayed exactly")
	}
	resumed, err := st.GetTicket(ctx, tk.ID)
	if err != nil || resumed.Status != domain.TicketStatusInvestigating || resumed.ActiveAssistID != "" {
		t.Fatalf("no resume: %+v %v", resumed, err)
	}
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil || len(events) != 3 || events[2].AgentTrigger != "ticket.tech_assist_replied" {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	key, err := s.ticketLinkKey()
	if err != nil {
		t.Fatal(err)
	}
	page := call(http.MethodGet, "/api/v1/public/tickets/ticket/"+ticketLinkSignature(key, tk.ID), "", false, 200)
	if !strings.Contains(page, "智能体继续排查") || strings.Contains(page, "同一账号") || strings.Contains(page, "内部验证问题") {
		t.Fatalf("unexpected public projection: %s", page)
	}
}

func TestTicketCollaboration_DispatcherUpdatesOnlyPublicText(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	p := &domain.Project{ID: "p", Key: "P"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tk := &domain.Ticket{ID: "ticket", ProjectID: p.ID, Number: "P-1", Title: "报表导出失败", InitialSymptom: "整月导出失败",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: now}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	source := newTicketEvent(tk.ID, "tech_assist_replied", "human:tech", map[string]string{"content_md": "单日报表可以导出，内部验证标记 A17"})
	if err := st.AppendTicketEvent(ctx, source); err != nil {
		t.Fatal(err)
	}
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Messages []struct{ Content string } }
		if json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload.Messages) == 0 {
			w.WriteHeader(400)
			return
		}
		var reply any = map[string]string{"public_text": "已核对单日报表可以导出"}
		if strings.Contains(payload.Messages[0].Content, "修订用户可见的问题现象") {
			reply = map[string]any{"decision": "revise", "text": "整月导出失败，单日报表可以导出", "source_event_ids": []string{source.ID}}
		}
		raw, _ := json.Marshal(reply)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": string(raw)},
		}}})
	}))
	defer engine.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: engine.URL, APIKey: "test"}
	s := NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default())
	if err := s.ReviseSymptoms(ctx); err != nil {
		t.Fatal(err)
	}
	symptom, err := st.GetSymptom(ctx, tk.ID)
	if err != nil || symptom.Version != 2 || !strings.Contains(symptom.Text, "单日报表可以导出") {
		t.Fatalf("symptom=%+v err=%v", symptom, err)
	}
	if err := st.ProposeFinding(ctx, domain.FindingProposal{TicketID: tk.ID, Finding: "内部验证标记 A17", Actor: "agent:ticket",
		Evidence: []domain.Evidence{{Type: "tech_assist", Source: source.ID, Excerpt: "单日报表可以导出"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishFindings(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := s.ticketLinkKey()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	s.Router().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/api/v1/public/tickets/ticket/"+ticketLinkSignature(key, tk.ID), nil))
	if r.Code != 200 || !strings.Contains(r.Body.String(), "已核对单日报表可以导出") || strings.Contains(r.Body.String(), "内部验证标记") ||
		strings.Contains(r.Body.String(), source.ID+`","evidence`) {
		t.Fatalf("public ticket: %d %s", r.Code, r.Body)
	}
}
