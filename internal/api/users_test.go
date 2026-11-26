package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestUsers_UpdateDeleteAndRelaxedPassword(t *testing.T) {
	st := store.NewMemoryStore()
	authSvc := auth.NewService(st)
	ctx := context.Background()
	now := time.Now().UTC()

	adminHash, _ := auth.HashPassword("admin123")
	admin := &domain.User{
		ID: domain.NewID("usr"), Username: "admin", DisplayName: "管理员",
		PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	_ = st.CreateUser(ctx, admin)
	_, adminTok, _ := authSvc.Login(ctx, "admin", "admin123")
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: adminTok})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Create user with 6-char password succeeds
	rec := doReq(http.MethodPost, "/api/v1/users", `{"username":"dev2","display_name":"李工","password":"abc123","role":"engineer"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for 6-char password, got %d: %s", rec.Code, rec.Body.String())
	}
	var created domain.User
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// Update user display_name, role, active, and reset password
	rec = doReq(http.MethodPut, "/api/v1/users/"+created.ID, `{"display_name":"李工（更新）","role":"super_admin","active":false,"password":"newpass"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", rec.Code, rec.Body.String())
	}
	updated, _ := st.GetUserByID(ctx, created.ID)
	if updated.DisplayName != "李工（更新）" || updated.Role != domain.RoleSuperAdmin || updated.Active {
		t.Fatalf("unexpected updated user: %+v", updated)
	}

	// Cannot delete self
	rec = doReq(http.MethodDelete, "/api/v1/users/"+admin.ID, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deleting self, got %d", rec.Code)
	}

	// Delete created user succeeds
	rec = doReq(http.MethodDelete, "/api/v1/users/"+created.ID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete failed: %d %s", rec.Code, rec.Body.String())
	}
}
