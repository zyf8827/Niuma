package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/store"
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
	changes, err := st.ListMemoryChanges(ctx, project.ID, role)
	if err != nil || len(changes) != 1 || changes[0].GitCommit == "" ||
		len(changes[0].SourceTicketIDs) != 1 || changes[0].SourceTicketIDs[0] != "t1" {
		t.Fatalf("unexpected memory changes: %+v, %v", changes, err)
	}
}
