package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

const testRepoGuideText = "请重点检查 cmd/app.go 中的导出逻辑。"

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@niuma.local")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(testRepoGuideText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "cmd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmd", "app.go"), []byte("package cmd\n\nfunc Export() string {\n\treturn \"export failed: nil writer\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial commit")
	return dir
}

func TestRepoWiring_SnapshotWorktreeGuideAndCodeEvidence(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_repo", Key: "REP", Name: "仓库测试", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	repoDir := initTestGitRepo(t)
	step := 0
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message        `json:"messages"`
			Tools    []llm.ToolDefinition `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		step++
		toolNames := map[string]bool{}
		for _, td := range req.Tools {
			toolNames[td.Function.Name] = true
		}
		if !toolNames["read"] || !toolNames["grep"] {
			t.Errorf("expected read and grep tools mounted, got %+v", toolNames)
		}
		if toolNames["bash"] {
			t.Errorf("host-fallback bash must not be mounted when sandbox is nil")
		}
		const guidePath = "/readonly/repos/backend/AGENTS.md"
		if system := req.Messages[0].Content; !strings.Contains(system, guidePath) ||
			!strings.Contains(system, "先用 read 读取该路径，再用 grep、read 或 bash 查看源码") {
			t.Errorf("expected guide path and read-first rule in the system prompt, got %s", system)
		}
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, testRepoGuideText) && (step <= 2 || msg.Role != "tool") {
				t.Error("guide content must only appear in the requested read result")
			}
		}

		var name, args string
		switch step {
		case 1:
			name = "request_tech_assist"
			args = `{"questions":["请确认是哪端导出报错"]}`
		case 2:
			if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "已确认服务端导出报错") {
				t.Error("expected tech assist reply in resumed run")
			}
			name = "read"
			args = `{"path":"` + guidePath + `"}`
		case 3:
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" || !strings.Contains(last.Content, testRepoGuideText) {
				t.Errorf("expected AGENTS.md read result before inspecting source, got %+v", last)
			}
			name = "read"
			args = `{"path":"/readonly/repos/backend/cmd/app.go"}`
		case 4:
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" || !strings.Contains(last.Content, "export failed: nil writer") {
				t.Errorf("expected read tool output from worktree, got %+v", last)
			}
			// First try a fabricated excerpt; BeforeToolCall must block it.
			name = "submit_conclusion"
			args = `{"problem_phenomenon":"操作时出现异常","summary":"导出报错","user_advice":"请联系研发修复导出模块","confidence":"high","evidence":[{"type":"code","repo":"backend","path":"cmd/app.go","excerpt":"不存在的源码行"}]}`
		default:
			last := req.Messages[len(req.Messages)-1]
			if !strings.Contains(last.Content, "证据原文无法") {
				t.Errorf("expected fabricated code excerpt to be rejected, got %+v", last)
			}
			name = "submit_conclusion"
			args = `{"problem_phenomenon":"操作时出现异常","summary":"导出报错","user_advice":"请联系研发修复导出模块","confidence":"high","evidence":[{"type":"code","repo":"backend","path":"cmd/app.go","excerpt":"export failed: nil writer"}]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "call_1", "type": "function",
						"function": map[string]string{"name": name, "arguments": args},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	kb := builtin.NewService(sysCfg.Storage.DataDir)
	s := NewServer(sysCfg, st, authSvc, nil, kb, nil, slog.Default())
	router := s.Router()

	payload, err := json.Marshal(map[string]string{"name": "backend", "url": repoDir, "prod_branch": "main"})
	if err != nil {
		t.Fatal(err)
	}
	repoReq := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+prj.ID+"/repos", bytes.NewReader(payload))
	repoReq.Header.Set("Content-Type", "application/json")
	repoReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	repoResponse := httptest.NewRecorder()
	router.ServeHTTP(repoResponse, repoReq)
	if repoResponse.Code != http.StatusCreated {
		t.Fatalf("create repo failed: %d %s", repoResponse.Code, repoResponse.Body)
	}
	until := time.Now().Add(5 * time.Second)
	for len(s.snapshotProjectRepos(ctx, prj)) == 0 {
		if time.Now().After(until) {
			t.Fatal("configured repository was not automatically synchronized")
		}
		time.Sleep(25 * time.Millisecond)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+prj.ID+"/tickets", strings.NewReader(`{"title":"导出报错"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create ticket failed: %d %s", w.Code, w.Body)
	}
	var tk domain.Ticket
	if err := json.Unmarshal(w.Body.Bytes(), &tk); err != nil {
		t.Fatal(err)
	}
	if len(tk.RepoSnapshots) != 1 || tk.RepoSnapshots[0].RepoName != "backend" || tk.RepoSnapshots[0].CommitSHA == "" {
		t.Fatalf("expected repo snapshot recorded on ticket creation, got %+v", tk.RepoSnapshots)
	}

	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}
	assistReq := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+tk.ID+"/tech-assist", strings.NewReader(`{"content_md":"已确认服务端导出报错"}`))
	assistReq.Header.Set("Content-Type", "application/json")
	assistReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	assistResponse := httptest.NewRecorder()
	router.ServeHTTP(assistResponse, assistReq)
	if assistResponse.Code != http.StatusOK {
		t.Fatalf("submit tech assist reply failed: %d %s", assistResponse.Code, assistResponse.Body)
	}
	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}
	updated, err := st.GetTicket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != domain.TicketStatusAnswered || updated.AIConclusion == nil {
		t.Fatalf("expected ticket answered with code evidence, got %+v", updated)
	}
}

func TestRepoWiring_SyncRecordsTimeAndRedactedError(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_sync", Key: "SYN", Name: "同步测试", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	kb := builtin.NewService(sysCfg.Storage.DataDir)
	s := NewServer(sysCfg, st, authSvc, nil, kb, nil, slog.Default())
	router := s.Router()

	createRepo := func(name, url string) *domain.ProjectRepo {
		t.Helper()
		payload, err := json.Marshal(map[string]string{"name": name, "url": url, "prod_branch": "main"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+prj.ID+"/repos", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusCreated {
			t.Fatalf("create repo %s failed: %d %s", name, w.Code, w.Body)
		}
		var created domain.ProjectRepo
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if created.LastSyncedAt != nil || created.LastSyncError != "" {
			t.Fatalf("new repo already carries sync state: %+v", created)
		}
		return &created
	}
	waitSync := func(repoID string, done func(*domain.ProjectRepo) bool) *domain.ProjectRepo {
		t.Helper()
		until := time.Now().Add(10 * time.Second)
		for {
			r, err := st.GetProjectRepo(ctx, prj.ID, repoID)
			if err != nil {
				t.Fatal(err)
			}
			if done(r) {
				return r
			}
			if time.Now().After(until) {
				t.Fatalf("sync outcome of repo %s was not recorded: %+v", repoID, r)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	before := time.Now()
	syncedRepo := createRepo("backend", initTestGitRepo(t))
	synced := waitSync(syncedRepo.ID, func(r *domain.ProjectRepo) bool { return r.LastSyncedAt != nil })
	if synced.LastSyncError != "" || synced.LastSyncedAt.Before(before) {
		t.Fatalf("successful sync = %+v, want a time after %s and no error", synced, before)
	}

	missingURL := filepath.Join(t.TempDir(), "missing-backend.git")
	failedRepo := createRepo("unreachable", missingURL)
	failed := waitSync(failedRepo.ID, func(r *domain.ProjectRepo) bool { return r.LastSyncError != "" })
	if failed.LastSyncedAt != nil {
		t.Fatalf("failed sync recorded a time: %+v", failed)
	}
	if strings.Contains(failed.LastSyncError, missingURL) {
		t.Fatalf("stored sync error exposes the remote: %q", failed.LastSyncError)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+prj.ID+"/repos", nil)
	listReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, listReq)
	var list struct {
		Items []domain.ProjectRepo `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode repo list %s: %v", w.Body, err)
	}
	if len(list.Items) != 2 || list.Items[0].LastSyncedAt == nil || list.Items[0].LastSyncError != "" || list.Items[1].LastSyncedAt != nil || list.Items[1].LastSyncError == "" {
		t.Fatalf("repo list lost sync state: %+v", list.Items)
	}
}
