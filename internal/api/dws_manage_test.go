package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestDwsManageEndpoints_DeviceLoginPollCancelAndLogout(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()

	adminHash, _ := auth.HashPassword("adminpass")
	engHash, _ := auth.HashPassword("engpass")
	if err := st.CreateUser(ctx, &domain.User{
		ID: "u_admin", Username: "admin", DisplayName: "Admin", PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		ID: "u_eng", Username: "dev", DisplayName: "Dev", PasswordHash: engHash, Role: domain.RoleEngineer, Active: true,
	}); err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	fakeDws := filepath.Join(tmp, "dws")
	script := `#!/bin/sh
set -e
if [ "$1" = "auth" ] && [ "$2" = "status" ]; then
  if [ -f "$DWS_CONFIG_DIR/.authed" ]; then
    echo '{"authenticated":true,"corp_name":"MendoraCorp","user_name":"Assistant","version_check":{"current":"v1.0.69"}}'
  else
    echo '{"authenticated":false,"message":"未登录"}'
  fi
  exit 0
fi
if [ "$1" = "auth" ] && [ "$2" = "login" ]; then
  echo "URL: https://login.dingtalk.com/device"
  echo "user_code: CODE-2026"
  if [ -f "$DWS_CONFIG_DIR/.slow" ]; then
    sleep 10
    exit 0
  fi
  sleep 0.1
  touch "$DWS_CONFIG_DIR/.authed"
  exit 0
fi
if [ "$1" = "auth" ] && [ "$2" = "logout" ]; then
  rm -f "$DWS_CONFIG_DIR/.authed"
  echo '{"success":true}'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(fakeDws, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Storage.DataDir = filepath.Join(tmp, "data")
	cfg.Channel.DwsConfigDir = filepath.Join(tmp, "dws-cfg")

	authSvc := auth.NewService(st)
	_, adminTok, err := authSvc.Login(ctx, "admin", "adminpass")
	if err != nil {
		t.Fatal(err)
	}
	_, engTok, err := authSvc.Login(ctx, "dev", "engpass")
	if err != nil {
		t.Fatal(err)
	}

	s := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default())
	s.dingtalk.mu.Lock()
	s.dingtalk.dwsBinary = fakeDws
	if s.dingtalk.dwsClient != nil {
		s.dingtalk.dwsClient.Binary = fakeDws
	}
	s.dingtalk.mu.Unlock()
	router := s.Router()

	doReq := func(method, path, tok, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: tok})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// Non-admin must receive 403.
	if resp := doReq(http.MethodGet, "/api/v1/system/dws/status", engTok, ""); resp.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for engineer, got %d", resp.Code)
	}

	// Initial status: installed=true, authenticated=false.
	stResp := doReq(http.MethodGet, "/api/v1/system/dws/status", adminTok, "")
	if stResp.Code != http.StatusOK || !strings.Contains(stResp.Body.String(), `"installed":true`) || !strings.Contains(stResp.Body.String(), `"authenticated":false`) {
		t.Fatalf("unexpected initial dws status: %d %s", stResp.Code, stResp.Body.String())
	}

	// Start device login -> returns parsed URL and user_code.
	startResp := doReq(http.MethodPost, "/api/v1/system/dws/login/device", adminTok, `{"recommend":true}`)
	if startResp.Code != http.StatusOK {
		t.Fatalf("start login failed: %d %s", startResp.Code, startResp.Body.String())
	}
	var startBody struct {
		VerificationURL string `json:"verification_url"`
		UserCode        string `json:"user_code"`
	}
	_ = json.Unmarshal(startResp.Body.Bytes(), &startBody)
	if startBody.VerificationURL != "https://login.dingtalk.com/device" || startBody.UserCode != "CODE-2026" {
		t.Fatalf("unexpected start body: %+v", startBody)
	}

	// Poll until completed.
	deadline := time.Now().Add(3 * time.Second)
	completed := false
	for time.Now().Before(deadline) {
		pollResp := doReq(http.MethodGet, "/api/v1/system/dws/login/device", adminTok, "")
		if pollResp.Code == http.StatusOK && strings.Contains(pollResp.Body.String(), `"status":"completed"`) &&
			strings.Contains(pollResp.Body.String(), `"authenticated":true`) {
			completed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !completed {
		t.Fatal("device login did not complete in time")
	}

	// Logout clears auth.
	outResp := doReq(http.MethodPost, "/api/v1/system/dws/logout", adminTok, `{}`)
	if outResp.Code != http.StatusOK || !strings.Contains(outResp.Body.String(), `"authenticated":false`) {
		t.Fatalf("logout failed: %d %s", outResp.Code, outResp.Body.String())
	}

	// Start a slow login and cancel it.
	if err := os.WriteFile(filepath.Join(cfg.Channel.DwsConfigDir, ".slow"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if resp := doReq(http.MethodPost, "/api/v1/system/dws/login/device", adminTok, `{}`); resp.Code != http.StatusOK {
		t.Fatalf("start slow login failed: %d", resp.Code)
	}
	cancelResp := doReq(http.MethodPost, "/api/v1/system/dws/login/cancel", adminTok, `{}`)
	if cancelResp.Code != http.StatusOK || !strings.Contains(cancelResp.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancel login failed: %d %s", cancelResp.Code, cancelResp.Body.String())
	}
}
