package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/scheduler"
	"niuma/internal/store"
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
		{ID: "t1", ProjectID: project.ID, Number: "ERP-1", Title: "target sample"},
		{ID: "t2", ProjectID: "p2", Number: "OTHER-1", Title: "foreign sample"},
	} {
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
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
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"- New experience."}}]}`)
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
		if err := st.CreateTicket(ctx, &domain.Ticket{ID: "t_" + id, ProjectID: id, Number: key + "-1", Title: "sample"}); err != nil {
			t.Fatal(err)
		}
		if _, err := mem.SaveHuman(ctx, key, role, initial, "admin", "setup"); err != nil {
			t.Fatal(err)
		}
	}
	// The specs pin UTC. "due" and "off" have their daily slot one minute after start.
	addProject("p_due", "DUE", "TZ=UTC 1 12 * * *", true)
	addProject("p_later", "LATER", "TZ=UTC 2 12 * * *", true)
	addProject("p_off", "OFF", "TZ=UTC 1 12 * * *", false)

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"- New experience."}}]}`)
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
