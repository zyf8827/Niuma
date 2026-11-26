package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestProjectAccess_RestrictsListsAndResources(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"allowed", "other"} {
		if err := st.CreateProject(ctx, &domain.Project{ID: id, Key: id}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateTicket(ctx, &domain.Ticket{ID: id, ProjectID: id}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateAgentRun(ctx, &domain.AgentRun{ID: id, ProjectID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetProjectMember(ctx, "allowed", user.ID, true); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()
	request := func(method, path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: status %d, want %d", method, path, resp.Code, want)
		}
		return resp
	}
	for _, path := range []string{"/projects", "/tickets"} {
		resp := request(http.MethodGet, path, http.StatusOK)
		var body struct{ Items []struct{ ID string } }
		if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || len(body.Items) != 1 || body.Items[0].ID != "allowed" {
			t.Fatalf("%s returned invalid scope: %s", path, resp.Body)
		}
	}
	request(http.MethodGet, "/tickets/allowed", http.StatusOK)
	request(http.MethodGet, "/agent-runs/allowed/events", http.StatusOK)
	request(http.MethodPost, "/tickets/allowed/actions", http.StatusForbidden)
	request(http.MethodGet, "/projects/other/kb/tree", http.StatusNotFound)
	request(http.MethodGet, "/tickets/other/export", http.StatusNotFound)
	request(http.MethodGet, "/agent-runs/other/stream", http.StatusNotFound)
	if err := st.SetProjectMember(ctx, "allowed", user.ID, false); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, "/tickets/allowed/timeline", http.StatusNotFound)
}
