package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/channel/dingtalk"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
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
    echo '{"authenticated":true,"corp_name":"NiuMaCorp","user_name":"Assistant","version_check":{"current":"v1.0.69"}}'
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
  if [ -f "$DWS_CONFIG_DIR/.fail" ]; then
    exit 2
  fi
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

	// A failed authorization attempt leaves the active credentials usable.
	failMarker := filepath.Join(cfg.Channel.DwsConfigDir, ".fail")
	if err := os.WriteFile(failMarker, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := doReq(http.MethodPost, "/api/v1/system/dws/login/device", adminTok, `{}`); res.Code != http.StatusOK {
		t.Fatalf("start retry: %d", res.Code)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := doReq(http.MethodGet, "/api/v1/system/dws/login/device", adminTok, "")
		if strings.Contains(res.Body.String(), `"status":"failed"`) {
			if !strings.Contains(res.Body.String(), `"authenticated":true`) {
				t.Fatalf("retry result lost current credential status: %s", res.Body.String())
			}
			status := doReq(http.MethodGet, "/api/v1/system/dws/status", adminTok, "")
			if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"login_session":null`) ||
				!strings.Contains(status.Body.String(), `"authenticated":true`) {
				t.Fatalf("status should omit past failure while authorized: %d %s", status.Code, status.Body.String())
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if time.Now().After(deadline) {
		t.Fatal("failed login did not complete")
	}
	if err := os.Remove(failMarker); err != nil {
		t.Fatal(err)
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

	if err := st.CreateProject(ctx, &domain.Project{ID: "manual", Key: "MAN", Name: "Manual"}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/projects/manual/im/accounts"
	const bot = `{"platform":"dingtalk","name":"钉钉","app_key":"bot-key","app_secret":"test-secret","enabled":true,"pull_context":true`
	if res := doReq(http.MethodPost, path, adminTok, bot+`}`); res.Code != http.StatusBadRequest {
		t.Fatalf("enable polling without groups: %d", res.Code)
	}
	configured := doReq(http.MethodPost, path, adminTok, bot+`,"dws_group_ids":[" cid_manual ","cid_manual",""]}`)
	if configured.Code != http.StatusCreated || !strings.Contains(configured.Body.String(), `"dws_group_ids":["cid_manual"]`) {
		t.Fatalf("save manual group without dws login or a bot callback: %d %s", configured.Code, configured.Body.String())
	}
}

func TestDwsPollingSharesOneIntervalAndStopsOnRateLimit(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	for _, id := range []string{"project-a", "project-b"} {
		if err := st.CreateProject(ctx, &domain.Project{ID: id, Key: id, Name: id}); err != nil {
			t.Fatal(err)
		}
		account := &domain.IMAccount{ID: id + "-bot", ProjectID: id, Platform: domain.IMDingTalk, Mode: "http",
			AppKey: id, Enabled: true, DwsGroupIDs: []string{id + "-group"}, PullContext: true}
		if err := st.SaveIMAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default())
	targets, err := s.dwsPollTargets(ctx)
	if err != nil || len(targets) != 2 || targets[0].projectID == targets[1].projectID {
		t.Fatalf("one round should gather both projects: %+v %v", targets, err)
	}

	fake := filepath.Join(cfg.Storage.DataDir, "dws-test")
	calls := filepath.Join(cfg.Storage.DataDir, "calls")
	t.Setenv("DWS_TEST_CALLS", calls)
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
if [ "$1" = auth ]; then
  echo '{"authenticated":true}'
else
  echo poll >> "$DWS_TEST_CALLS"
  echo '{"error":{"reason":"rate_limited"}}' >&2
  exit 1
fi
`), 0o755); err != nil {
		t.Fatal(err)
	}
	s.dingtalk.dwsBinary = fake
	s.dingtalk.dwsLastPoll = time.Now().Add(-15 * time.Second)
	if err := s.PollDingTalkGroups(ctx); err != nil {
		t.Fatalf("round should wait for global interval: %v", err)
	}
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("poll ran before the interval elapsed: %v", err)
	}

	cfg.Channel.DingTalkPollIntervalSec = 10
	if err := s.PollDingTalkGroups(ctx); !errors.Is(err, dingtalk.ErrDwsRateLimited) {
		t.Fatalf("expected rate limit with updated global interval: %v", err)
	}
	if err := s.PollDingTalkGroups(ctx); err != nil {
		t.Fatalf("round should wait after rate limit: %v", err)
	}
	got, err := os.ReadFile(calls)
	if err != nil || string(got) != "poll\n" {
		t.Fatalf("other groups must wait after rate limit: %q %v", got, err)
	}
}
