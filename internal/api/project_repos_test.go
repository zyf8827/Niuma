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

func TestProjectRepos_CRUDAndSecretProtection(t *testing.T) {
	st := store.NewMemoryStore()
	authSvc := auth.NewService(st)
	ctx := context.Background()
	now := time.Now().UTC()

	adminHash, _ := auth.HashPassword("admin-pass-1234")
	devHash, _ := auth.HashPassword("dev-pass-12345")
	_ = st.CreateUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: "admin", DisplayName: "Admin",
		PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	_ = st.CreateUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: "dev1", DisplayName: "Dev",
		PasswordHash: devHash, Role: domain.RoleEngineer, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	prj := &domain.Project{ID: domain.NewID("prj"), Key: "ERP", Name: "ERP", Status: "active", CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)

	_, adminTok, _ := authSvc.Login(ctx, "admin", "admin-pass-1234")
	_, devTok, _ := authSvc.Login(ctx, "dev1", "dev-pass-12345")
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default())
	s.repos = nil // Repository synchronization is exercised through the wiring test with a local Git repo.
	handler := s.Router()

	doReq := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Non-admin cannot create
	rec := doReq(http.MethodPost, "/api/v1/projects/"+prj.ID+"/repos", devTok, `{"name":"api","url":"https://git.example.com/api.git"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for engineer create, got %d", rec.Code)
	}

	// Admin creates repo with secret
	rec = doReq(http.MethodPost, "/api/v1/projects/"+prj.ID+"/repos", adminTok, `{
		"name": "erp-backend",
		"description": "订单与库存后端服务",
		"url": "https://git.example.com/erp/backend.git",
		"prod_branch": "release/prod",
		"auth_type": "http_basic",
		"username": "ci-bot",
		"secret": "super-secret-token"
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "super-secret-token") {
		t.Fatalf("create response leaked secret")
	}
	var created domain.ProjectRepo
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created repo: %v", err)
	}
	if !created.HasSecret || created.ProdBranch != "release/prod" {
		t.Fatalf("unexpected created repo: %+v", created)
	}

	// Duplicate name returns 409
	rec = doReq(http.MethodPost, "/api/v1/projects/"+prj.ID+"/repos", adminTok, `{"name":"ERP-BACKEND","url":"https://git.example.com/other.git"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate name, got %d", rec.Code)
	}

	// Engineer can list repos without seeing secret
	rec = doReq(http.MethodGet, "/api/v1/projects/"+prj.ID+"/repos", devTok, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "super-secret-token") {
		t.Fatalf("unexpected list response: %d %s", rec.Code, rec.Body.String())
	}

	// Update with blank secret preserves existing secret
	rec = doReq(http.MethodPut, "/api/v1/projects/"+prj.ID+"/repos/"+created.ID, adminTok, `{
		"name": "erp-backend",
		"description": "更新后的备注",
		"url": "https://git.example.com/erp/backend.git",
		"prod_branch": "main",
		"auth_type": "http_basic",
		"username": "ci-bot"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", rec.Code, rec.Body.String())
	}
	stored, err := st.GetProjectRepo(ctx, prj.ID, created.ID)
	if err != nil || stored.Secret != "super-secret-token" {
		t.Fatalf("expected secret preserved, got %+v err=%v", stored, err)
	}

	// Update with clear_secret clears secret
	rec = doReq(http.MethodPut, "/api/v1/projects/"+prj.ID+"/repos/"+created.ID, adminTok, `{
		"name": "erp-backend",
		"description": "清除密钥",
		"url": "https://git.example.com/erp/backend.git",
		"auth_type": "token",
		"clear_secret": true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear secret update failed: %d %s", rec.Code, rec.Body.String())
	}
	stored, _ = st.GetProjectRepo(ctx, prj.ID, created.ID)
	if stored.Secret != "" || stored.HasSecret {
		t.Fatalf("expected secret cleared, got %+v", stored)
	}

	// Delete repo
	rec = doReq(http.MethodDelete, "/api/v1/projects/"+prj.ID+"/repos/"+created.ID, adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete failed: %d %s", rec.Code, rec.Body.String())
	}
}
