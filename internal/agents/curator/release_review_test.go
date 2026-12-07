package curator

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/repo"
	"niuma/internal/store"
)

type scriptedReleaseLLM struct {
	steps    []llm.Message
	idx      int
	requests []llm.ChatRequest
}

func (s *scriptedReleaseLLM) Chat(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	s.requests = append(s.requests, req)
	if s.idx >= len(s.steps) {
		return &llm.ChatResponse{
			Model:   "scripted",
			Message: llm.Message{Role: "assistant", Content: "done"},
		}, nil
	}
	msg := s.steps[s.idx]
	s.idx++
	return &llm.ChatResponse{
		Model:     "scripted",
		Message:   msg,
		TokensIn:  100,
		TokensOut: 50,
	}, nil
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initTestRepoWithCommit(t *testing.T, branch string) (srcDir, firstSHA string) {
	t.Helper()
	srcDir = filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, srcDir, "init", "-q", "-b", branch)
	runGitCmd(t, srcDir, "config", "user.name", "Test")
	runGitCmd(t, srcDir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(srcDir, "export.go"), []byte("package main\nfunc export() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, srcDir, "add", ".")
	runGitCmd(t, srcDir, "commit", "-qm", "init")
	firstSHA = runGitCmd(t, srcDir, "rev-parse", "HEAD")
	return srcDir, firstSHA
}

func TestDiffRepoStates(t *testing.T) {
	base := []domain.RepoBranchState{
		{RepoName: "backend", Branch: "main", Commit: "aaa", Tags: []string{"v1.0.0"}},
	}

	if changes, changed := DiffRepoStates(nil, base); !changed || len(changes) != 1 || !changes[0].Changed {
		t.Fatalf("expected initial baseline to report changed=true, got %+v changed=%v", changes, changed)
	}
	if _, changed := DiffRepoStates(base, base); changed {
		t.Fatal("expected identical states to report changed=false")
	}

	// Branch switch.
	switched := []domain.RepoBranchState{{RepoName: "backend", Branch: "release/2.0", Commit: "aaa", Tags: []string{"v1.0.0"}}}
	if changes, changed := DiffRepoStates(base, switched); !changed || changes[0].PrevBranch != "main" || changes[0].CurrBranch != "release/2.0" {
		t.Fatalf("expected branch switch detected, got %+v changed=%v", changes, changed)
	}

	// Commit change.
	committed := []domain.RepoBranchState{{RepoName: "backend", Branch: "main", Commit: "bbb", Tags: []string{"v1.0.0"}}}
	if changes, changed := DiffRepoStates(base, committed); !changed || changes[0].PrevCommit != "aaa" || changes[0].CurrCommit != "bbb" {
		t.Fatalf("expected commit change detected, got %+v changed=%v", changes, changed)
	}

	// Tag-only release change on same commit.
	tagged := []domain.RepoBranchState{{RepoName: "backend", Branch: "main", Commit: "aaa", Tags: []string{"v1.0.0", "v1.0.1"}}}
	if changes, changed := DiffRepoStates(base, tagged); !changed || len(changes[0].AddedTags) != 1 || changes[0].AddedTags[0] != "v1.0.1" {
		t.Fatalf("expected tag addition detected, got %+v changed=%v", changes, changed)
	}

	// New repo added.
	addedRepo := append(slicesClone(base), domain.RepoBranchState{RepoName: "web", Branch: "main", Commit: "ccc"})
	if changes, changed := DiffRepoStates(base, addedRepo); !changed || len(changes) != 2 || changes[0].Changed || !changes[1].Changed {
		t.Fatalf("expected added repo detected, got %+v changed=%v", changes, changed)
	}
}

func slicesClone(in []domain.RepoBranchState) []domain.RepoBranchState {
	out := make([]domain.RepoBranchState, len(in))
	copy(out, in)
	return out
}

func TestClassifyUnresolvedKBDoc(t *testing.T) {
	cases := []struct {
		name string
		path string
		raw  string
		want bool
	}{
		{
			name: "fix_state_open",
			path: "known-issues/export.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 导出失败\nstatus: active\nconfidence: high\nfix_state: open\n---\n**摘要**：待排查",
			want: true,
		},
		{
			name: "fix_state_fixing",
			path: "known-issues/export.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 导出失败\nstatus: active\nconfidence: high\nfix_state: fixing\n---\n**摘要**：修复中",
			want: true,
		},
		{
			name: "fix_state_fixed",
			path: "known-issues/export.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 导出失败\nstatus: active\nconfidence: high\nfix_state: fixed\n---\n- 状态：未修复",
			want: false,
		},
		{
			name: "fix_state_by_design",
			path: "known-issues/limits-export.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 导出上限\nstatus: active\nconfidence: high\nfix_state: by_design\n---\n**摘要**：设计如此",
			want: false,
		},
		{
			name: "deprecated_ignored",
			path: "known-issues/open-old.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 旧问题\nstatus: deprecated\nconfidence: high\nfix_state: open\n---\n**摘要**：旧问题",
			want: false,
		},
		{
			name: "filename_prefix_open",
			path: "known-issues/open-lock.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 锁超时\nstatus: active\nconfidence: high\n---\n**摘要**：库存锁超时",
			want: true,
		},
		{
			name: "mixed_status_body_line",
			path: "known-issues/export-cluster.md",
			raw:  "---\nid: kb1\ntype: known_issue\ntitle: 导出问题汇总\nstatus: active\nconfidence: high\n---\n**摘要**：1条已修复，1条未修复\n\n## 问题A\n- 状态：已修复，首个版本 2.4.0\n- 处置：升级。\n\n## 问题B\n- 状态：修复中（开发线已修，未发版）\n- 处置：登记反馈。",
			want: true,
		},
		{
			name: "faq_advice_mentioning_unresolved_not_matched",
			path: "faq/login-check.md",
			raw:  "---\nid: kb_faq\ntype: faq\ntitle: 登录提示异常\nstatus: active\nconfidence: high\n---\n先检查密码。\n\n## 何时转人工\n- 若以上排查仍未解决，请转人工处理。\n- 处置：如未解决请截图反馈。",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := classifyUnresolvedKBDoc(tc.path, tc.raw)
			if got != tc.want {
				t.Fatalf("classifyUnresolvedKBDoc(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestReviewReleaseIssues_UpdatesKBAndMarksConfirmedTicketFixed(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := store.NewMemoryStore()
	kb := builtin.NewService(dataDir)
	mem := memory.NewManager(dataDir)
	repoSvc := repo.NewService(dataDir)
	now := time.Now().UTC()

	prj := &domain.Project{
		ID:          "p1",
		Key:         "ERP",
		Name:        "ERP",
		ProfileMD:   "# 项目档案\n## 版本与发布\n只有进入 vX.Y.Z 标签的提交才算正式发版修复。",
		AgentConfig: domain.DefaultProjectAgentConfig(),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	_, _ = mem.SaveHuman(ctx, prj.Key, domain.AgentRoleCurator, memory.Render(domain.AgentRoleCurator, 4000, "- 必须先核实 tag 再标记已发版", "", now), "admin", "init")

	src, c1 := initTestRepoWithCommit(t, "main")
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\nfunc export() { /* fixed timeout */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, src, "add", ".")
	runGitCmd(t, src, "commit", "-qm", "fix: export timeout")
	c2 := runGitCmd(t, src, "rev-parse", "HEAD")
	runGitCmd(t, src, "tag", "v2.4.2")

	if _, err := repoSvc.SyncMirror(ctx, prj.Key, repo.Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}

	oldDoc := "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（未修复）\ntags: [导出, 超时]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: open\nsources: [ERP-10]\nauthor: curator\nupdated_at: 2026-12-01\n---\n\n**摘要**：导出报表超时尚未修复。\n\n## 导出报表超时\n- 状态：未修复\n- 处置：请分批导出。"
	if _, err := kb.Write(prj.Key, "known-issues/open-export.md", oldDoc, "curator", "seed"); err != nil {
		t.Fatal(err)
	}

	tk := &domain.Ticket{
		ID: "t1", ProjectID: prj.ID, Number: "ERP-10", Title: "导出报表超时",
		Status: domain.TicketStatusConfirmedIssue, HandlingMode: domain.HandlingModeAI,
		IssueKind: domain.IssueKindBug, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}

	newDoc := "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（2.4.2 起修复）\ntags: [导出, 超时]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: fixed\nfirst_fixed_in: v2.4.2\nsources: [ERP-10]\nauthor: curator\nupdated_at: 2026-12-07\n---\n\n**摘要**：导出报表超时已在 v2.4.2 修复。\n\n## 导出报表超时\n- 状态：已修复，首个版本 v2.4.2\n- 处置：升级到 v2.4.2 或更新即可。\n- 证据：backend 提交 " + c2[:7]

	showArgs, _ := json.Marshal(map[string]any{"repo": "backend", "action": "show", "commit": c2})
	tagsArgs, _ := json.Marshal(map[string]any{"repo": "backend", "action": "tags_containing", "commit": c2})
	writeArgs, _ := json.Marshal(map[string]any{"path": "known-issues/open-export.md", "content": newDoc, "reason": "v2.4.2 fixed export timeout"})
	fixArgs, _ := json.Marshal(map[string]any{"ticket_id": "t1", "fixed_version": "v2.4.2", "fix_ref": c2, "evidence": "commit " + c2 + " in tag v2.4.2"})
	finishArgs, _ := json.Marshal(map[string]any{"summary": "核实导出超时已在 v2.4.2 修复，已更新知识库并关闭 ERP-10"})

	provider := &scriptedReleaseLLM{
		steps: []llm.Message{
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.ToolCallFunction{Name: "git_inspect", Arguments: string(showArgs)}}}},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c2", Type: "function", Function: llm.ToolCallFunction{Name: "git_inspect", Arguments: string(tagsArgs)}}}},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c3", Type: "function", Function: llm.ToolCallFunction{Name: "kb_write", Arguments: string(writeArgs)}}}},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c4", Type: "function", Function: llm.ToolCallFunction{Name: "mark_ticket_fixed", Arguments: string(fixArgs)}}}},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c5", Type: "function", Function: llm.ToolCallFunction{Name: "finish_release_review", Arguments: string(finishArgs)}}}},
		},
	}

	unresolved, err := FindUnresolvedKBDocs(kb, prj.Key)
	if err != nil || len(unresolved) != 1 {
		t.Fatalf("FindUnresolvedKBDocs = %+v err=%v", unresolved, err)
	}

	res, err := New(st, kb, mem, provider).ReviewReleaseIssues(ctx, ReleaseReviewRequest{
		Project:     prj,
		ProfileName: "strong",
		ModelName:   "scripted",
		Repos:       repoSvc,
		RepoChanges: []RepoChange{
			{RepoName: "backend", PrevBranch: "main", CurrBranch: "main", PrevCommit: c1, CurrCommit: c2, AddedTags: []string{"v2.4.2"}, Changed: true},
		},
		UnresolvedDocs:   unresolved,
		ConfirmedTickets: []*domain.Ticket{tk},
	})
	if err != nil {
		t.Fatalf("ReviewReleaseIssues failed: %v", err)
	}
	if len(res.UpdatedDocs) != 1 || res.UpdatedDocs[0] != "known-issues/open-export.md" {
		t.Fatalf("unexpected UpdatedDocs: %+v", res.UpdatedDocs)
	}
	if len(res.FixedTicketIDs) != 1 || res.FixedTicketIDs[0] != "t1" {
		t.Fatalf("unexpected FixedTicketIDs: %+v", res.FixedTicketIDs)
	}

	// Verify system prompt includes profile and curator memory.
	sysPrompt := provider.requests[0].Messages[0].Content
	if !strings.Contains(sysPrompt, "只有进入 vX.Y.Z 标签的提交才算正式发版修复") || !strings.Contains(sysPrompt, "必须先核实 tag 再标记已发版") {
		t.Fatalf("system prompt missing project profile or curator memory")
	}

	// Verify KB updated & git committed.
	updatedRaw, _, err := kb.Read(prj.Key, "known-issues/open-export.md")
	if err != nil || !strings.Contains(updatedRaw, "fix_state: fixed") {
		t.Fatalf("KB doc was not updated: %q err=%v", updatedRaw, err)
	}
	history, err := kb.History(prj.Key, 5)
	if err != nil || len(history) == 0 || !strings.Contains(history[0].Message, "release-review:") {
		t.Fatalf("expected git commit for release review, got %+v err=%v", history, err)
	}

	// Verify confirmed_issue ticket transitioned to closed with fixed fields & issue_fixed event.
	gotTk, err := st.GetTicket(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if gotTk.Status != domain.TicketStatusClosed || gotTk.Resolution != "fixed" || gotTk.FixedVersion != "v2.4.2" || gotTk.FixRef != c2 || gotTk.FixedBy != "agent:curator" {
		t.Fatalf("unexpected closed ticket: %+v", gotTk)
	}
	events, err := st.ListTicketEvents(ctx, "t1")
	if err != nil || len(events) == 0 || events[len(events)-1].Type != "issue_fixed" {
		t.Fatalf("expected issue_fixed event, got %+v err=%v", events, err)
	}

	// Verify AgentRun & AgentEvents recorded.
	runs, err := st.ListAgentRuns(ctx, "")
	if err != nil || len(runs) != 1 || runs[0].Trigger != "release.recheck" || runs[0].Status != "completed" {
		t.Fatalf("unexpected AgentRuns: %+v err=%v", runs, err)
	}
	runEvents, err := st.ListAgentEvents(ctx, runs[0].ID)
	if err != nil || len(runEvents) == 0 {
		t.Fatalf("expected recorded AgentEvents, got %+v err=%v", runEvents, err)
	}
}

func TestReviewReleaseIssues_NotesFixingWithoutClosingTicket(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := store.NewMemoryStore()
	kb := builtin.NewService(dataDir)
	repoSvc := repo.NewService(dataDir)
	now := time.Now().UTC()

	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	src, c1 := initTestRepoWithCommit(t, "main")
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\n// dev fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, src, "add", ".")
	runGitCmd(t, src, "commit", "-qm", "fix on dev")
	c2 := runGitCmd(t, src, "rev-parse", "HEAD")
	if _, err := repoSvc.SyncMirror(ctx, prj.Key, repo.Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}

	tk := &domain.Ticket{
		ID: "t1", ProjectID: prj.ID, Number: "ERP-20", Title: "开发线已修待发版",
		Status: domain.TicketStatusConfirmedIssue, HandlingMode: domain.HandlingModeAI,
		IssueKind: domain.IssueKindBug, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}

	noteArgs, _ := json.Marshal(map[string]any{"ticket_id": "t1", "fix_ref": c2, "evidence": "commit on main without tag"})
	finishArgs, _ := json.Marshal(map[string]any{"summary": "开发线已修但未发版"})

	provider := &scriptedReleaseLLM{
		steps: []llm.Message{
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.ToolCallFunction{Name: "note_ticket_fixing", Arguments: string(noteArgs)}}}},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c2", Type: "function", Function: llm.ToolCallFunction{Name: "note_ticket_fixing", Arguments: string(noteArgs)}}}},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c3", Type: "function", Function: llm.ToolCallFunction{Name: "finish_release_review", Arguments: string(finishArgs)}}}},
		},
	}

	res, err := New(st, kb, nil, provider).ReviewReleaseIssues(ctx, ReleaseReviewRequest{
		Project:          prj,
		ProfileName:      "strong",
		ModelName:        "scripted",
		Repos:            repoSvc,
		RepoChanges:      []RepoChange{{RepoName: "backend", PrevBranch: "main", CurrBranch: "main", PrevCommit: c1, CurrCommit: c2, Changed: true}},
		ConfirmedTickets: []*domain.Ticket{tk},
	})
	if err != nil {
		t.Fatalf("ReviewReleaseIssues failed: %v", err)
	}
	if len(res.NotedTicketIDs) != 1 || res.NotedTicketIDs[0] != "t1" {
		t.Fatalf("unexpected NotedTicketIDs: %+v", res.NotedTicketIDs)
	}

	gotTk, err := st.GetTicket(ctx, "t1")
	if err != nil || gotTk.Status != domain.TicketStatusConfirmedIssue {
		t.Fatalf("ticket must stay confirmed_issue when not released, got %+v err=%v", gotTk, err)
	}
	events, err := st.ListTicketEvents(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	notedCount := 0
	for _, ev := range events {
		if ev.Type == "release_review_noted" {
			notedCount++
		}
	}
	if notedCount != 1 {
		t.Fatalf("expected deduplicated release_review_noted count = 1, got %d", notedCount)
	}
}
