package api

import (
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

func TestProjectLifecycle_RequiresAdminAndExactConfirmation(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	for _, user := range []*domain.User{
		{ID: "admin", Username: "admin", Active: true, Role: domain.RoleSuperAdmin},
		{ID: "viewer", Username: "viewer", Active: true, Role: domain.RoleEngineer},
	} {
		if err := st.CreateUser(ctx, user); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateSession(ctx, user.ID, user.ID, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateProject(ctx, &domain.Project{ID: "project", Key: "OPS", Name: "旧名称"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	router := NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default()).Router()
	call := func(method, session, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/projects/project", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: session})
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s as %s with %s = %d %s, want %d", method, session, body, res.Code, res.Body, want)
		}
	}
	call(http.MethodPatch, "viewer", `{"name":"新名称"}`, http.StatusForbidden)
	call(http.MethodPatch, "admin", `{"name":" "}`, http.StatusBadRequest)
	call(http.MethodPatch, "admin", `{"name":" 新名称 "}`, http.StatusOK)
	call(http.MethodDelete, "viewer", `{"confirmation":"OPS/新名称"}`, http.StatusForbidden)
	call(http.MethodDelete, "admin", `{}`, http.StatusBadRequest)
	call(http.MethodDelete, "admin", `{"confirmation":"OPS/旧名称"}`, http.StatusConflict)
	call(http.MethodDelete, "admin", `{"confirmation":"OPS/新名称"}`, http.StatusOK)
	call(http.MethodGet, "viewer", "", http.StatusNotFound)
}
