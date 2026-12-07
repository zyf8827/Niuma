package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestRegularAccountsAccessEveryProjectButCannotChangeSettings(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	// Previously persisted roles all have ordinary access.
	user := &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		cfg := domain.DefaultProjectAgentConfig()
		cfg.NotifyPolicy.EscalationWebhookURL = "https://example.test/secret-destination"
		if err := st.CreateProject(ctx, &domain.Project{ID: id, Key: id, AgentConfig: cfg}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()
	request := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: status %d, want %d, body %s", method, path, resp.Code, want, resp.Body)
		}
		return resp
	}
	resp := request(http.MethodGet, "/projects", "", http.StatusOK)
	var payload struct{ Items []domain.Project }
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil || len(payload.Items) != 2 {
		t.Fatalf("projects: %s", resp.Body)
	}
	detail := request(http.MethodGet, "/projects/first", "", http.StatusOK)
	if strings.Contains(detail.Body.String(), "secret-destination") || strings.Contains(resp.Body.String(), "secret-destination") {
		t.Fatal("project response contains a configured webhook URL")
	}
	request(http.MethodPost, "/projects/second/tickets", `{"title":"故障"}`, http.StatusCreated)
	request(http.MethodPut, "/projects/second/profile", `{"profile_md":"新档案"}`, http.StatusForbidden)
	request(http.MethodPut, "/system/ldap", `{"enabled":false}`, http.StatusForbidden)
	// Both ask the remote with stored credentials or change what tickets are investigated against.
	request(http.MethodPost, "/projects/second/repos/branches", `{"repo_id":"repo_x"}`, http.StatusForbidden)
	request(http.MethodPatch, "/projects/second/repos/repo_x", `{"prod_branch":"main"}`, http.StatusForbidden)
}
