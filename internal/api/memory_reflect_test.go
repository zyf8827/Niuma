package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/scheduler"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

func TestMemoryReflection_UpdatesOnlyProjectRoleMemory(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	mem := memory.NewManager(t.TempDir())
	project := &domain.Project{ID: "p1", Key: "ERP"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	for _, tk := range []*domain.Ticket{
		{ID: "t1", ProjectID: project.ID, Number: "ERP-1", Title: "target sample", Status: domain.TicketStatusInvestigating, HumanConclusionMD: "A retry completed after checking the lock."},
		{ID: "t2", ProjectID: "p2", Number: "OTHER-1", Title: "foreign sample"},
	} {
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
		if tk.ProjectID == project.ID {
			transitionReflectionTicket(t, st, tk, domain.TicketStatusAnswered)
		}
	}
	const role = domain.AgentRoleTicket
	initial := memory.PinnedHeader + "\n\n- Keep this rule.  \n\n" + memory.LearnedHeader + "\n- Old experience.\n"
	if _, err := mem.SaveHuman(ctx, project.Key, role, initial, "admin", "setup"); err != nil {
		t.Fatal(err)
	}

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), "target sample") || strings.Contains(string(body), "foreign sample") ||
			strings.Contains(string(body), "Keep this rule") || !strings.Contains(string(body), `"model":"reflection-model"`) {
			t.Errorf("unexpected model request: %s, %v", body, err)
		}
		writeReflectionReply(w, `[{"ticket":"ERP-1","evidence":"A retry completed after checking the lock.","rule":"New experience.","replace":"Old experience."}]`)
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.LLM = config.LLMConfig{
		RoleDefaultProfiles: map[string]string{"memory_reflect": "reflection"},
		Providers:           map[string]config.ProviderConfig{"test": {BaseURL: model.URL, APIKey: "test"}},
		ModelProfiles:       map[string]config.ModelProfile{"reflection": {Provider: "test", Model: "reflection-model"}},
	}
	authSvc := auth.NewService(st)
	handler := NewServer(cfg, st, authSvc, mem, nil, nil, slog.Default()).Router()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []domain.UserRole{domain.RoleViewer, domain.RoleSuperAdmin} {
		name := string(role)
		if err := st.CreateUser(ctx, &domain.User{ID: name, Username: name, PasswordHash: hash, Role: role, Active: true}); err != nil {
			t.Fatal(err)
		}
		_, token, err := authSvc.Login(ctx, name, "test")
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/agent-memory/ticket/reflect", nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		want := http.StatusOK
		if role == domain.RoleViewer {
			want = http.StatusForbidden
		}
		if resp.Code != want {
			t.Fatalf("role %s: status %d, want %d, body %s", role, resp.Code, want, resp.Body)
		}
		if role == domain.RoleSuperAdmin {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/agent-memory/ticket/reflect", nil)
			req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"git_commit":""`) {
				t.Fatalf("manual reflection without another status change: %d, %s", resp.Code, resp.Body)
			}
		}
	}

	content, err := mem.Read(project.Key, role)
	want := strings.Replace(initial, "Old experience.", "New experience.", 1)
	if err != nil || content != want {
		t.Fatalf("memory content: %q, error: %v", content, err)
	}
	changes, err := st.ListMemoryChanges(ctx, project.ID, role, 10, 0)
	if err != nil || len(changes) != 1 || changes[0].GitCommit == "" ||
		len(changes[0].SourceTicketIDs) != 1 || changes[0].SourceTicketIDs[0] != "t1" {
		t.Fatalf("unexpected memory changes: %+v, %v", changes, err)
	}
}

func TestMemoryReflection_FollowsProjectCron(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	mem := memory.NewManager(t.TempDir())
	const role = domain.AgentRoleTicket
	initial := memory.PinnedHeader + "\n\n- Keep this rule.  \n\n" + memory.LearnedHeader + "\n- Old experience.\n"
	addProject := func(id, key, spec string, enabled bool) {
		t.Helper()
		prj := &domain.Project{ID: id, Key: key}
		prj.AgentConfig.Memory.AutoReflectEnabled = enabled
		prj.AgentConfig.Memory.ReflectCron = spec
		if err := st.CreateProject(ctx, prj); err != nil {
			t.Fatal(err)
		}
		tk := &domain.Ticket{ID: "t_" + id, ProjectID: id, Number: key + "-1", Title: "sample",
			Status: domain.TicketStatusInvestigating, HumanConclusionMD: "A retry completed after checking the lock."}
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
		transitionReflectionTicket(t, st, tk, domain.TicketStatusAnswered)
		if _, err := mem.SaveHuman(ctx, key, role, initial, "admin", "setup"); err != nil {
			t.Fatal(err)
		}
	}
	// The specs pin UTC. "due" and "off" have their daily slot one minute after start.
	addProject("p_due", "DUE", "TZ=UTC 1 12 * * *", true)
	addProject("p_later", "LATER", "TZ=UTC 2 12 * * *", true)
	addProject("p_off", "OFF", "TZ=UTC 1 12 * * *", false)

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		number := "DUE-1"
		if strings.Contains(string(body), "LATER-1") {
			number = "LATER-1"
		}
		writeReflectionReply(w, fmt.Sprintf(`[{"ticket":"%s","evidence":"checking the lock","rule":"New experience."}]`, number))
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.LLM = config.LLMConfig{
		RoleDefaultProfiles: map[string]string{"memory_reflect": "reflection"},
		Providers:           map[string]config.ProviderConfig{"test": {BaseURL: model.URL, APIKey: "test"}},
		ModelProfiles:       map[string]config.ModelProfile{"reflection": {Provider: "test", Model: "reflection-model"}},
	}
	srv := NewServer(cfg, st, auth.NewService(st), mem, nil, nil, slog.Default())
	srv.SetScheduler(scheduler.New(nil))

	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	slot := start.Add(time.Minute)
	changes := func(projectID string) int {
		t.Helper()
		items, err := st.ListMemoryChanges(ctx, projectID, role, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}

	if err := srv.runDueMemoryReflections(ctx, start); err != nil {
		t.Fatal(err)
	}
	if changes("p_due") != 0 {
		t.Fatalf("reflected %d times before the cron slot", changes("p_due"))
	}

	if err := srv.runDueMemoryReflections(ctx, slot); err != nil {
		t.Fatal(err)
	}
	if changes("p_due") != 1 {
		t.Fatalf("due project was reflected %d times, want 1", changes("p_due"))
	}
	if later, off := changes("p_later"), changes("p_off"); later != 0 || off != 0 {
		t.Fatalf("reflected projects that were not due: later=%d off=%d", later, off)
	}

	if err := srv.runDueMemoryReflections(ctx, slot.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if changes("p_due") != 1 {
		t.Fatalf("the same slot fired twice: %d changes", changes("p_due"))
	}
}

func TestAgentConfig_RejectsUnparsableReflectCron(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	if err := st.CreateProject(ctx, &domain.Project{ID: "p1", Key: "ERP", AgentConfig: domain.DefaultProjectAgentConfig()}); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "admin", "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default())
	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/agent-config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, req)
		return resp
	}
	storedCron := func() string {
		t.Helper()
		prj, err := st.GetProject(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		return prj.AgentConfig.Memory.ReflectCron
	}

	if resp := put(`{"memory":{"auto_reflect_enabled":true,"reflect_cron":"every day at three"}}`); resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an unparsable cron, got %d body %s", resp.Code, resp.Body)
	}
	if got := storedCron(); got != domain.DefaultMemoryReflectCron {
		t.Fatalf("rejected save changed the stored cron: %q", got)
	}

	const spec = "TZ=Asia/Shanghai 30 2 * * *"
	if resp := put(`{"memory":{"auto_reflect_enabled":true,"reflect_cron":"` + spec + `"}}`); resp.Code != http.StatusOK {
		t.Fatalf("expected a TZ-prefixed cron to be accepted, got %d body %s", resp.Code, resp.Body)
	}
	if got := storedCron(); got != spec {
		t.Fatalf("stored cron %q, want %q", got, spec)
	}
}

func TestAgentConfig_KnowledgeMigratorModelSlot(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	if err := st.CreateProject(ctx, &domain.Project{ID: "p1", Key: "ERP", AgentConfig: domain.DefaultProjectAgentConfig()}); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "admin", "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default())
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, req)
		return resp
	}
	resolvedMigrator := func() llm.ResolvedModel {
		t.Helper()
		resp := request(http.MethodGet, "/api/v1/projects/p1", "")
		var out struct {
			Resolved map[string]llm.ResolvedModel `json:"resolved_models"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || resp.Code != http.StatusOK {
			t.Fatalf("status %d body %s err=%v", resp.Code, resp.Body, err)
		}
		return out.Resolved["kb_migrator"]
	}

	// Unset, the slot follows the curator: here the system default.
	if got := resolvedMigrator(); got.ProfileName != "strong" || got.Source != "system_default" {
		t.Fatalf("expected the curator's default, got %+v", got)
	}
	if resp := request(http.MethodPut, "/api/v1/projects/p1/agent-config", `{"models":{"curator":"fast"}}`); resp.Code != http.StatusOK {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	if got := resolvedMigrator(); got.ProfileName != "fast" || got.Source != "project_role" {
		t.Fatalf("expected the curator's override, got %+v", got)
	}
	if resp := request(http.MethodPut, "/api/v1/projects/p1/agent-config", `{"models":{"curator":"fast","kb_migrator":"strong"}}`); resp.Code != http.StatusOK {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	if got := resolvedMigrator(); got.ProfileName != "strong" || got.Source != "project_role" {
		t.Fatalf("expected the migrator's own slot to win, got %+v", got)
	}
	if resp := request(http.MethodPut, "/api/v1/projects/p1/agent-config", `{"models":{"kb_migrator":"no-such-profile"}}`); resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an undefined profile, got %d body %s", resp.Code, resp.Body)
	}
}

func TestMemoryReflection_ScheduledAcknowledgesNoopAndSkipsNonStatusUpdates(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	mem := memory.NewManager(t.TempDir())
	prj := &domain.Project{ID: "p1", Key: "ERP"}
	prj.AgentConfig.Memory.AutoReflectEnabled = true
	prj.AgentConfig.Memory.ReflectCron = "TZ=UTC 1 12 * * *"
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	changed := &domain.Ticket{ID: "t1", ProjectID: prj.ID, Number: "ERP-1", Status: domain.TicketStatusInvestigating,
		HumanConclusionMD: "Checking the lock before retrying revealed the cause."}
	unchanged := &domain.Ticket{ID: "t2", ProjectID: prj.ID, Number: "ERP-2", Status: domain.TicketStatusInvestigating}
	for _, tk := range []*domain.Ticket{changed, unchanged} {
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var requests []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, string(body))
		n := len(requests)
		mu.Unlock()
		if n <= 3 {
			writeReflectionReply(w, "[]")
		} else {
			writeReflectionReply(w, `[{"ticket":"ERP-1","evidence":"Checking the lock before retrying revealed the cause.","rule":"For export timeouts, check the lock before retrying."}]`)
		}
	}))
	defer model.Close()

	cfg := config.Default()
	cfg.LLM = config.LLMConfig{
		RoleDefaultProfiles: map[string]string{"memory_reflect": "reflection"},
		Providers:           map[string]config.ProviderConfig{"test": {BaseURL: model.URL, APIKey: "test"}},
		ModelProfiles:       map[string]config.ModelProfile{"reflection": {Provider: "test", Model: "reflection-model"}},
	}
	newServer := func() *Server {
		s := NewServer(cfg, st, auth.NewService(st), mem, nil, nil, slog.Default())
		s.SetScheduler(scheduler.New(nil))
		return s
	}
	srv := newServer()
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	slot := start.Add(time.Minute)
	run := func(at time.Time, calls, changes int) {
		t.Helper()
		if err := srv.runDueMemoryReflections(ctx, at); err != nil {
			t.Fatal(err)
		}
		if len(requests) != calls {
			t.Fatalf("at %s got %d calls, want %d", at, len(requests), calls)
		}
		for _, role := range []domain.AgentRole{domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator} {
			items, err := st.ListMemoryChanges(ctx, prj.ID, role, 10, 0)
			if err != nil || len(items) != changes {
				t.Fatalf("at %s role %s got changes %v (%v), want %d", at, role, items, err, changes)
			}
			history, err := mem.History(prj.Key, role, 10)
			if err != nil || len(history) != changes {
				t.Fatalf("at %s role %s got history %v (%v), want %d", at, role, history, err, changes)
			}
		}
	}
	run(start, 0, 0)
	transitionReflectionTicket(t, st, changed, domain.TicketStatusAnswered)
	run(slot, 3, 0)

	// A restart and edits to either title must not invalidate the completed no-op.
	srv = newServer()
	for _, tk := range []*domain.Ticket{changed, unchanged} {
		tk.Title = "edited title"
		tk.UpdatedAt = time.Now().UTC()
		if err := st.UpdateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	run(slot.Add(time.Minute), 3, 0)
	transitionReflectionTicket(t, st, unchanged, domain.TicketStatusWaitingInfo)
	run(slot.Add(24*time.Hour), 3, 0)

	transitionReflectionTicket(t, st, changed, domain.TicketStatusClosed)
	run(slot.Add(48*time.Hour), 6, 1)

	// The model proposes the exact same rule after another status change.
	transitionReflectionTicket(t, st, changed, domain.TicketStatusInvestigating)
	run(slot.Add(72*time.Hour), 9, 1)
	run(slot.Add(96*time.Hour), 9, 1)
	for _, req := range requests {
		if !strings.Contains(req, "ERP-1") || strings.Contains(req, "ERP-2") {
			t.Fatalf("expected only the changed ticket in request: %s", req)
		}
	}
}

func transitionReflectionTicket(t *testing.T, st store.Store, tk *domain.Ticket, status domain.TicketStatus) {
	t.Helper()
	if err := ticket.Transition(tk, status, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTicket(t.Context(), tk); err != nil {
		t.Fatal(err)
	}
}

func writeReflectionReply(w http.ResponseWriter, content string) {
	_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, content)
}
