package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/memory"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/repo"
	"niuma/internal/scheduler"
	"niuma/internal/store"
)

func runGitReleaseFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestScheduledReflection_RechecksIssuesOnlyWhenGitBranchChanges(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	st := store.NewMemoryStore()
	mem := memory.NewManager(dataDir)
	kb := builtin.NewService(dataDir)

	now := time.Now().UTC()
	prj := &domain.Project{
		ID:          "p1",
		Key:         "ERP",
		Name:        "ERP",
		AgentConfig: domain.DefaultProjectAgentConfig(),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	prj.AgentConfig.Curator.Enabled = true
	prj.AgentConfig.Memory.AutoReflectEnabled = true
	prj.AgentConfig.Memory.ReflectCron = "TZ=UTC 1 12 * * *"
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	// Setup local git source repo + mirror.
	src := filepath.Join(t.TempDir(), "src-backend")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "init", "-q", "-b", "main")
	runGitReleaseFixture(t, src, "config", "user.name", "Test")
	runGitReleaseFixture(t, src, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\nfunc export() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "add", ".")
	runGitReleaseFixture(t, src, "commit", "-qm", "init")
	runGitReleaseFixture(t, src, "tag", "v2.4.1")

	repoSvc := repo.NewService(dataDir)
	if _, err := repoSvc.SyncMirror(ctx, prj.Key, repo.Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProjectRepo(ctx, &domain.ProjectRepo{
		ID: "r1", ProjectID: prj.ID, Name: "backend", URL: src, ProdBranch: "main",
		AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed unresolved KB doc, confirmed_issue ticket, and role memories.
	openDoc := "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（未修复）\ntags: [导出]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: open\nsources: [ERP-1]\nauthor: curator\nupdated_at: 2026-12-01\n---\n\n**摘要**：导出报表超时尚未修复。\n\n## 导出报表超时\n- 状态：未修复\n- 处置：请分批导出。"
	if _, err := kb.Write(prj.Key, "known-issues/open-export.md", openDoc, "curator", "seed"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, &domain.Ticket{
		ID: "t1", ProjectID: prj.ID, Number: "ERP-1", Title: "导出报表超时",
		Status: domain.TicketStatusConfirmedIssue, HandlingMode: domain.HandlingModeAI,
		IssueKind: domain.IssueKindBug, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), LastActivityAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	roles := []domain.AgentRole{domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator}
	initialMem := memory.PinnedHeader + "\n\n- Keep rule.\n\n" + memory.LearnedHeader + "\n- Initial.\n"
	for _, role := range roles {
		if _, err := mem.SaveHuman(ctx, prj.Key, role, initialMem, "admin", "setup"); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var curatorCalls, reflectCalls, day3Step int
	var fixCommit string
	var day3FixEnabled bool

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &req)

		mu.Lock()
		defer mu.Unlock()

		if req.Model == "reflection-model" {
			reflectCalls++
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"- Reflected `+"`"+`ERP`+"`"+` #`+string(rune('0'+reflectCalls))+`."}}]}`)
			return
		}

		curatorCalls++
		if !day3FixEnabled {
			// Day 1: baseline check -> no fix found, finish immediately.
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"f1","type":"function","function":{"name":"finish_release_review","arguments":"{\"summary\":\"尚无修复提交\"}"}}]}}]}`)
			return
		}

		// Day 3: inspect fix commit, update KB, close confirmed_issue ticket, finish.
		day3Step++
		switch day3Step {
		case 1:
			args, _ := json.Marshal(map[string]any{"repo": "backend", "action": "tags_containing", "commit": fixCommit})
			resp, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id": "g1", "type": "function",
					"function": map[string]any{"name": "git_inspect", "arguments": string(args)},
				}},
			}}}})
			_, _ = w.Write(resp)
		case 2:
			fixedDoc := "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（v2.4.2 起修复）\ntags: [导出]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: fixed\nfirst_fixed_in: v2.4.2\nsources: [ERP-1]\nauthor: curator\nupdated_at: 2026-12-07\n---\n\n**摘要**：导出报表超时已在 v2.4.2 修复。\n\n## 导出报表超时\n- 状态：已修复，首个版本 v2.4.2\n- 处置：升级到 v2.4.2。"
			wArgs, _ := json.Marshal(map[string]any{"path": "known-issues/open-export.md", "content": fixedDoc, "reason": "v2.4.2 fixed"})
			fArgs, _ := json.Marshal(map[string]any{"ticket_id": "t1", "fixed_version": "v2.4.2", "fix_ref": fixCommit, "evidence": "commit " + fixCommit + " in v2.4.2"})
			resp, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{"id": "w1", "type": "function", "function": map[string]any{"name": "kb_write", "arguments": string(wArgs)}},
					map[string]any{"id": "m1", "type": "function", "function": map[string]any{"name": "mark_ticket_fixed", "arguments": string(fArgs)}},
				},
			}}}})
			_, _ = w.Write(resp)
		default:
			finArgs, _ := json.Marshal(map[string]any{"summary": "v2.4.2 已修复导出超时，已更新知识库并关闭 ERP-1"})
			resp, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id": "fin", "type": "function",
					"function": map[string]any{"name": "finish_release_review", "arguments": string(finArgs)},
				}},
			}}}})
			_, _ = w.Write(resp)
		}
	}))
	defer model.Close()

	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.LLM = config.LLMConfig{
		RoleDefaultProfiles: map[string]string{
			"curator":        "curator",
			"memory_reflect": "reflection",
		},
		Providers: map[string]config.ProviderConfig{"test": {BaseURL: model.URL, APIKey: "test"}},
		ModelProfiles: map[string]config.ModelProfile{
			"curator":    {Provider: "test", Model: "curator-model"},
			"reflection": {Provider: "test", Model: "reflection-model"},
		},
	}
	srv := NewServer(cfg, st, auth.NewService(st), mem, kb, nil, slog.Default())
	srv.SetScheduler(scheduler.New(nil))

	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if err := srv.runDueMemoryReflections(ctx, start); err != nil {
		t.Fatal(err)
	}

	// Day 1: initial baseline release review (1 call) + 3 memory reflections.
	slot1 := start.Add(time.Minute)
	if err := srv.runDueMemoryReflections(ctx, slot1); err != nil {
		t.Fatal(err)
	}
	if curatorCalls != 1 || reflectCalls != 3 {
		t.Fatalf("day 1 calls: curator=%d reflect=%d, want 1 and 3", curatorCalls, reflectCalls)
	}
	if revState, err := st.GetReleaseReviewState(ctx, prj.ID); err != nil || len(revState.RepoStates) != 1 {
		t.Fatalf("expected baseline ReleaseReviewState saved, got %+v err=%v", revState, err)
	}

	// Day 2: no repo change and no ticket change -> 0 LLM calls.
	slot2 := slot1.Add(24 * time.Hour)
	if err := srv.runDueMemoryReflections(ctx, slot2); err != nil {
		t.Fatal(err)
	}
	if curatorCalls != 1 || reflectCalls != 3 {
		t.Fatalf("day 2 should skip both release review and memory reflection: curator=%d reflect=%d", curatorCalls, reflectCalls)
	}

	// Day 3: push fix commit + release tag v2.4.2 and sync mirror.
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\nfunc export() { /* fixed in v2.4.2 */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "add", ".")
	runGitReleaseFixture(t, src, "commit", "-qm", "fix: export timeout")
	fixCommit = runGitReleaseFixture(t, src, "rev-parse", "HEAD")
	runGitReleaseFixture(t, src, "tag", "v2.4.2")
	if _, err := repoSvc.SyncMirror(ctx, prj.Key, repo.Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	day3FixEnabled = true

	slot3 := slot1.Add(48 * time.Hour)
	if err := srv.runDueMemoryReflections(ctx, slot3); err != nil {
		t.Fatal(err)
	}
	if curatorCalls != 4 || reflectCalls != 6 {
		t.Fatalf("day 3 calls: curator=%d reflect=%d, want 4 and 6", curatorCalls, reflectCalls)
	}

	// KB updated and confirmed_issue ticket closed.
	updatedDoc, _, err := kb.Read(prj.Key, "known-issues/open-export.md")
	if err != nil || !strings.Contains(updatedDoc, "fix_state: fixed") {
		t.Fatalf("expected KB doc updated to fixed, got %q err=%v", updatedDoc, err)
	}
	tk1, err := st.GetTicket(ctx, "t1")
	if err != nil || tk1.Status != domain.TicketStatusClosed || tk1.FixedVersion != "v2.4.2" {
		t.Fatalf("expected ticket t1 closed with v2.4.2, got %+v err=%v", tk1, err)
	}

	// Memory reflection ran right after release review and picked up the newly updated t1.
	for _, role := range roles {
		changes, err := st.ListMemoryChanges(ctx, prj.ID, role, 10, 0)
		if err != nil || len(changes) != 2 {
			t.Fatalf("day 3 role %s changes = %+v err=%v", role, changes, err)
		}
		if !slices.Contains(changes[0].SourceTicketIDs, "t1") {
			t.Fatalf("day 3 role %s newest reflection should include updated t1, got %v", role, changes[0].SourceTicketIDs)
		}
	}

	// Day 4: no further git or ticket changes -> 0 LLM calls.
	slot4 := slot1.Add(72 * time.Hour)
	if err := srv.runDueMemoryReflections(ctx, slot4); err != nil {
		t.Fatal(err)
	}
	if curatorCalls != 4 || reflectCalls != 6 {
		t.Fatalf("day 4 should make 0 calls, got curator=%d reflect=%d", curatorCalls, reflectCalls)
	}
}

func TestScheduledReflection_GitChangeWithoutUnresolvedTargetsAdvancesBaseline(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	st := store.NewMemoryStore()
	mem := memory.NewManager(dataDir)
	kb := builtin.NewService(dataDir)

	now := time.Now().UTC()
	prj := &domain.Project{
		ID:          "p1",
		Key:         "ERP",
		Name:        "ERP",
		AgentConfig: domain.DefaultProjectAgentConfig(),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	prj.AgentConfig.Curator.Enabled = true
	prj.AgentConfig.Memory.AutoReflectEnabled = true
	prj.AgentConfig.Memory.ReflectCron = "TZ=UTC 1 12 * * *"
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(t.TempDir(), "src-backend")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "init", "-q", "-b", "main")
	runGitReleaseFixture(t, src, "config", "user.name", "Test")
	runGitReleaseFixture(t, src, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "add", ".")
	runGitReleaseFixture(t, src, "commit", "-qm", "init")
	sha1 := runGitReleaseFixture(t, src, "rev-parse", "HEAD")

	repoSvc := repo.NewService(dataDir)
	if _, err := repoSvc.SyncMirror(ctx, prj.Key, repo.Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProjectRepo(ctx, &domain.ProjectRepo{
		ID: "r1", ProjectID: prj.ID, Name: "backend", URL: src, ProdBranch: "main",
		AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Only a resolved FAQ doc, no unresolved KB docs and no confirmed_issue tickets.
	if _, err := kb.Write(prj.Key, "faq/usage.md", "---\nid: faq1\ntype: faq\ntitle: 如何使用\nstatus: active\nconfidence: high\n---\n直接点击使用。", "admin", "seed"); err != nil {
		t.Fatal(err)
	}

	var calls int
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer model.Close()

	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.LLM = config.LLMConfig{
		RoleDefaultProfiles: map[string]string{"curator": "curator", "memory_reflect": "reflection"},
		Providers:           map[string]config.ProviderConfig{"test": {BaseURL: model.URL, APIKey: "test"}},
		ModelProfiles: map[string]config.ModelProfile{
			"curator":    {Provider: "test", Model: "curator-model"},
			"reflection": {Provider: "test", Model: "reflection-model"},
		},
	}
	srv := NewServer(cfg, st, auth.NewService(st), mem, kb, nil, slog.Default())
	srv.SetScheduler(scheduler.New(nil))

	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if err := srv.runDueMemoryReflections(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := srv.runDueMemoryReflections(ctx, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("expected 0 LLM calls with no unresolved targets and no tickets, got %d", calls)
	}
	revState, err := st.GetReleaseReviewState(ctx, prj.ID)
	if err != nil || len(revState.RepoStates) != 1 || revState.RepoStates[0].Commit != sha1 {
		t.Fatalf("expected baseline saved even when skipped for empty targets, got %+v err=%v", revState, err)
	}
}
