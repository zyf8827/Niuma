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

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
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

func TestUsers_AdminCanPromoteAndDemoteLDAPAccount(t *testing.T) {
	st := store.NewMemoryStore()
	authSvc := auth.NewService(st)
	ctx := context.Background()
	now := time.Now().UTC()

	adminHash, err := auth.HashPassword("admin123")
	if err != nil {
		t.Fatal(err)
	}
	admin := &domain.User{
		ID: domain.NewID("usr"), Username: "admin", DisplayName: "管理员",
		PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, admin); err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Login(ctx, "admin", "admin123")
	if err != nil {
		t.Fatal(err)
	}
	// An LDAP identity is provisioned by a directory login, so it has no local password to sign in with.
	alice, err := st.GetOrCreateLDAPUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: "alice", DisplayName: "LDAP 用户",
		AuthSource: domain.AuthLDAP, Role: domain.RoleEngineer, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceTok := "ldap-session"
	if err := st.CreateSession(ctx, aliceTok, alice.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()

	doReq := func(tok, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: tok})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// An LDAP account starts out ordinary
	if rec := doReq(aliceTok, http.MethodGet, "/api/v1/users", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 before promotion, got %d: %s", rec.Code, rec.Body.String())
	}

	// Admin promotes it
	rec := doReq(adminTok, http.MethodPut, "/api/v1/users/"+alice.ID, `{"role":"super_admin"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("promote failed: %d %s", rec.Code, rec.Body.String())
	}
	promoted, err := st.GetUserByID(ctx, alice.ID)
	if err != nil || promoted.Role != domain.RoleSuperAdmin || promoted.AuthSource != domain.AuthLDAP {
		t.Fatalf("promoted user = %+v, %v", promoted, err)
	}
	// The existing session picks up the role without signing in again
	if rec := doReq(aliceTok, http.MethodGet, "/api/v1/users", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after promotion, got %d: %s", rec.Code, rec.Body.String())
	}

	// Promotion leaves the account under the directory's control: no local password
	rec = doReq(adminTok, http.MethodPut, "/api/v1/users/"+alice.ID, `{"password":"newpass"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when resetting an LDAP password, got %d: %s", rec.Code, rec.Body.String())
	}

	// Admin demotes it
	rec = doReq(adminTok, http.MethodPut, "/api/v1/users/"+alice.ID, `{"role":"engineer"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("demote failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(aliceTok, http.MethodGet, "/api/v1/users", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 after demotion, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestUsers_LDAPAdminCannotRemoveLastLocalAdmin(t *testing.T) {
	st := store.NewMemoryStore()
	authSvc := auth.NewService(st)
	ctx := context.Background()
	now := time.Now().UTC()

	adminHash, err := auth.HashPassword("admin123")
	if err != nil {
		t.Fatal(err)
	}
	admin := &domain.User{
		ID: domain.NewID("usr"), Username: "admin", DisplayName: "管理员",
		PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, admin); err != nil {
		t.Fatal(err)
	}
	alice, err := st.GetOrCreateLDAPUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: "alice", DisplayName: "LDAP 管理员",
		AuthSource: domain.AuthLDAP, Role: domain.RoleEngineer, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	alice.Role = domain.RoleSuperAdmin
	if err := st.UpdateUser(ctx, alice); err != nil {
		t.Fatal(err)
	}
	aliceTok := "ldap-session"
	if err := st.CreateSession(ctx, aliceTok, alice.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: aliceTok})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// The only admin that can log in without LDAP may not be demoted, deactivated or deleted
	adminPath := "/api/v1/users/" + admin.ID
	if rec := doReq(http.MethodPut, adminPath, `{"role":"engineer"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when demoting the last local admin, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, adminPath, `{"active":false}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deactivating the last local admin, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodDelete, adminPath, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deleting the last local admin, got %d: %s", rec.Code, rec.Body.String())
	}
	kept, err := st.GetUserByID(ctx, admin.ID)
	if err != nil || kept.Role != domain.RoleSuperAdmin || !kept.Active {
		t.Fatalf("last local admin = %+v, %v", kept, err)
	}

	// With another local admin left, the LDAP admin may demote it
	if err := st.CreateUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: "ops", DisplayName: "运维",
		PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if rec := doReq(http.MethodPut, adminPath, `{"role":"engineer"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with another local admin left, got %d: %s", rec.Code, rec.Body.String())
	}
}
