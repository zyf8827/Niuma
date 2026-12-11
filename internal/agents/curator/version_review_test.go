package curator

import (
	"context"
	"encoding/json"
	"os"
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

// versionToolStep is one scripted assistant turn that calls a single tool.
func versionToolStep(id, name string, args any) llm.Message {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: id, Type: "function", Function: llm.ToolCallFunction{Name: name, Arguments: string(raw)},
	}}}
}

const versionStaleExportDoc = "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（未修复）\ntags: [导出, 超时]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: open\nsources: [ERP-10]\nauthor: curator\nupdated_at: 2026-11-20\n---\n\n**摘要**：导出报表超时尚未修复。\n\n## 导出报表超时\n- 状态：未修复\n- 处置：请分批导出。"

const versionFixedExportDoc = "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（2.5.2 起修复）\ntags: [导出, 超时]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: fixed\nfirst_fixed_in: 2.5.2\nsources: [ERP-10]\nauthor: curator\nupdated_at: 2026-12-11\n---\n\n**摘要**：导出报表超时已在 2.5.2 修复。\n\n## 导出报表超时\n- 状态：已修复，首个版本 2.5.2\n- 处置：升级到 2.5.2 或更新即可。"

// versionReviewFixture is everything a review of one version runs against.
type versionReviewFixture struct {
	store   *store.MemoryStore
	kb      *builtin.Service
	mem     *memory.Manager
	repos   *repo.Service
	project *domain.Project
	changes []VersionRepoChange
	fixSHA  string
}

// setupVersionReview seeds a project whose backend gained one fix commit between two versions, a
// knowledge entry that still calls the fix open, and role memories.
func setupVersionReview(t *testing.T) versionReviewFixture {
	t.Helper()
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
		ProfileMD:   "# 项目档案\n## 版本与发布\n修复版本以产品版本号为准。",
		AgentConfig: domain.DefaultProjectAgentConfig(),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	for _, role := range versionReviewMemoryRoles {
		pinned, learned := "- 导出类问题先查知识库 known-issues/open-export.md。", "- 导出超时尚未修复，请建议分批导出。"
		if role != domain.AgentRoleTicket {
			pinned, learned = "- 人工置顶规则。", "- 沉淀经验。"
		}
		if _, err := mem.SaveHuman(ctx, prj.Key, role, memory.Render(role, 4000, pinned, learned, now), "admin", "init"); err != nil {
			t.Fatal(err)
		}
	}

	src, c1 := initTestRepoWithCommit(t, "main")
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\nfunc export() { /* fixed timeout */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, src, "add", ".")
	runGitCmd(t, src, "commit", "-qm", "fix: export timeout")
	c2 := runGitCmd(t, src, "rev-parse", "HEAD")
	runGitCmd(t, src, "tag", "v2.5.2")
	if _, err := repoSvc.SyncMirror(ctx, prj.Key, repo.Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}

	for _, entry := range []struct{ path, content string }{
		{"known-issues/open-export.md", versionStaleExportDoc},
		{"faq/usage.md", "---\nid: kb_erp_faq_usage\ntype: faq\ntitle: 如何使用导出\nstatus: active\nconfidence: high\n---\n点击导出即可。"},
	} {
		if _, err := kb.Write(prj.Key, entry.path, entry.content, "curator", "seed"); err != nil {
			t.Fatal(err)
		}
	}

	commits, truncated, err := repoSvc.RangeCommits(ctx, prj.Key, "backend", c1, c2, 0, 150)
	if err != nil || truncated || len(commits) != 1 {
		t.Fatalf("RangeCommits = %+v, %v, %v; want the one fix commit", commits, truncated, err)
	}
	stat, err := repoSvc.DiffStat(ctx, prj.Key, "backend", c1, c2, 8192)
	if err != nil {
		t.Fatal(err)
	}
	count, err := repoSvc.CountCommits(ctx, prj.Key, "backend", c1, c2)
	if err != nil {
		t.Fatal(err)
	}
	return versionReviewFixture{store: st, kb: kb, mem: mem, repos: repoSvc, project: prj, fixSHA: c2, changes: []VersionRepoChange{{
		RepoName: "backend", Ref: "v2.5.2", FromCommit: c1, ToCommit: c2, CommitCount: count, Commits: commits, DiffStat: stat,
	}}}
}

// lastToolOutputs returns what the tools answered before the model's last turn, in call order.
func lastToolOutputs(provider *scriptedReleaseLLM) []string {
	var out []string
	for _, msg := range provider.requests[len(provider.requests)-1].Messages {
		if msg.Role == "tool" {
			out = append(out, msg.Content)
		}
	}
	return out
}

func TestReviewVersion_RewritesWhatTheVersionMadeInaccurate(t *testing.T) {
	ctx := context.Background()
	fx := setupVersionReview(t)
	st, kb, mem, prj, c2 := fx.store, fx.kb, fx.mem, fx.project, fx.fixSHA

	// The pinned rule of the curator memory is out of date too; the model must not be able to rewrite it.
	provider := &scriptedReleaseLLM{steps: []llm.Message{
		versionToolStep("d1", "git_inspect", map[string]any{"repo": "backend", "action": "diff", "paths": []string{"export.go"}}),
		versionToolStep("r1", "kb_read", map[string]any{"path": "known-issues/open-export.md"}),
		versionToolStep("w1", "kb_write", map[string]any{"path": "known-issues/open-export.md", "content": versionFixedExportDoc, "reason": "导出超时已在本版本修复"}),
		versionToolStep("m1", "memory_update", map[string]any{
			"role": "ticket", "reason": "提交 " + c2[:8] + " 修复了导出超时",
			"learned": "- 导出超时在 2.5.2 之前的版本才成立，先确认现场版本。",
		}),
		versionToolStep("m2", "memory_update", map[string]any{
			"role": "curator", "reason": "试图夹带置顶区", "learned": memory.PinnedHeader + "\n- 被改写的置顶规则。\n- 沉淀经验。",
		}),
		versionToolStep("f1", "finish_version_review", map[string]any{
			"summary": "本版本 backend 修复了导出超时；知识库 1 篇已更新，ticket 记忆 1 条已更新。",
			"items": []map[string]any{
				{"kind": "kb", "target": "known-issues/open-export.md", "verdict": "updated", "reason": "状态与首个修复版本已更新", "evidence": []string{c2[:8]}},
				{"kind": "kb", "target": "faq/usage.md", "verdict": "unchanged", "reason": "导出入口没有变化"},
				{"kind": "memory", "target": "curator", "verdict": "needs_human", "reason": "过时的规则在 Pinned 区，需要人工修改"},
				{"kind": "memory", "target": "ticket", "verdict": "updated", "reason": "过时的处置经验已改写"},
				// Claimed, but nothing was written to it: the verdict must not stand.
				{"kind": "kb", "target": "faq/not-written.md", "verdict": "updated", "reason": "并不存在的写入"},
				// No such entry: a verdict about it must not stand either.
				{"kind": "kb", "target": "faq/missing.md", "verdict": "unchanged", "reason": "不存在的条目"},
			},
		}),
	}}

	res, err := New(st, kb, mem, provider).ReviewVersion(ctx, VersionReviewRequest{
		Project: prj, Version: "v2.5.2", PreviousVersion: "v2.5.1",
		ProfileName: "strong", ModelName: "scripted", Repos: fx.repos, RepoChanges: fx.changes,
	})
	if err != nil {
		t.Fatalf("ReviewVersion failed: %v", err)
	}

	// The knowledge entry is rewritten under a commit that names the version.
	updated, _, err := kb.Read(prj.Key, "known-issues/open-export.md")
	if err != nil || !strings.Contains(updated, "first_fixed_in: 2.5.2") {
		t.Fatalf("knowledge entry after the review = %q, err=%v", updated, err)
	}
	history, err := kb.History(prj.Key, 5)
	if err != nil || len(history) == 0 || !strings.Contains(history[0].Message, "version-review(v2.5.2)") {
		t.Fatalf("knowledge base history = %+v, err=%v; want a version-review commit on top", history, err)
	}

	// The ticket memory's Learned section follows the fix; its Pinned section and the others stay as they were.
	ticketMemory, err := mem.Read(prj.Key, domain.AgentRoleTicket)
	if err != nil {
		t.Fatal(err)
	}
	if sec := memory.Parse(ticketMemory); sec.Pinned != "- 导出类问题先查知识库 known-issues/open-export.md。" || sec.Learned != "- 导出超时在 2.5.2 之前的版本才成立，先确认现场版本。" {
		t.Fatalf("ticket memory after the review: pinned=%q learned=%q", sec.Pinned, sec.Learned)
	}
	curatorMemory, _ := mem.Read(prj.Key, domain.AgentRoleCurator)
	if sec := memory.Parse(curatorMemory); sec.Pinned != "- 人工置顶规则。" || sec.Learned != "- 沉淀经验。" {
		t.Fatalf("curator memory changed although its update was refused: pinned=%q learned=%q", sec.Pinned, sec.Learned)
	}
	changes, err := st.ListMemoryChanges(ctx, prj.ID, domain.AgentRoleTicket, 10, 0)
	if err != nil || len(changes) != 1 || changes[0].Actor != "version_review" || changes[0].GitCommit == "" || !strings.Contains(changes[0].Summary, "v2.5.2") {
		t.Fatalf("memory changes = %+v, err=%v; want one version review change", changes, err)
	}

	// The verdicts that hold up are kept, in the order reported, and the two that do not are gone.
	wantTargets := []string{"known-issues/open-export.md", "faq/usage.md", "curator", "ticket"}
	if len(res.Items) != len(wantTargets) {
		t.Fatalf("items = %+v, want %d", res.Items, len(wantTargets))
	}
	for i, want := range wantTargets {
		if res.Items[i].Target != want {
			t.Fatalf("items[%d] = %+v, want target %s", i, res.Items[i], want)
		}
	}
	if res.Items[0].Verdict != domain.ProjectVersionVerdictUpdated || res.Items[0].Ref == "" {
		t.Fatalf("the rewritten entry must be reported as updated with its commit: %+v", res.Items[0])
	}
	if res.Items[1].Verdict != domain.ProjectVersionVerdictUnchanged || res.Items[2].Kind != domain.ProjectVersionTargetMemory || res.Items[2].Verdict != domain.ProjectVersionVerdictNeedsHuman {
		t.Fatalf("unexpected verdicts: %+v", res.Items)
	}
	if res.Items[3].Verdict != domain.ProjectVersionVerdictUpdated || res.Items[3].Ref == "" {
		t.Fatalf("the rewritten memory must be reported as updated with its commit: %+v", res.Items[3])
	}
	if len(res.UpdatedDocs) != 1 || res.UpdatedDocs[0] != "known-issues/open-export.md" || len(res.UpdatedMemory) != 1 || res.UpdatedMemory[0] != domain.AgentRoleTicket {
		t.Fatalf("written = docs %v memory %v", res.UpdatedDocs, res.UpdatedMemory)
	}
	if res.Summary == "" || res.RunID == "" {
		t.Fatalf("result = %+v, want a summary and a run", res)
	}

	// The refused memory update is told back to the model.
	joined := strings.Join(lastToolOutputs(provider), "\n")
	if !strings.Contains(joined, "learned 只能是 Learned 区块的内容") {
		t.Fatalf("the refused memory update was not reported to the model: %q", joined)
	}

	// The prompts carry what the review needs: both versions, the commits, the entry index and the memories.
	sysPrompt := provider.requests[0].Messages[0].Content
	for _, want := range []string{"版本迭代复核 Agent", "「v2.5.2」", "上一版本「v2.5.1」", "needs_human", "修复版本以产品版本号为准。"} {
		if !strings.Contains(sysPrompt, want) {
			t.Fatalf("system prompt lacks %q", want)
		}
	}
	userPrompt := provider.requests[0].Messages[1].Content
	for _, want := range []string{"fix: export timeout", "export.go", "known-issues/open-export.md [known_issue] 导出报表超时（未修复）", "faq/usage.md [faq]", "### ticket", "- 导出超时尚未修复，请建议分批导出。", "### curator"} {
		if !strings.Contains(userPrompt, want) {
			t.Fatalf("user prompt lacks %q", want)
		}
	}

	runs, err := st.ListAgentRuns(ctx, "")
	if err != nil || len(runs) != 1 || runs[0].Trigger != "version.review" || runs[0].Role != domain.AgentRoleCurator || runs[0].Status != "completed" {
		t.Fatalf("agent runs = %+v, err=%v; want one completed version review", runs, err)
	}
}

func TestReconcileVersionItems_DropsVerdictsThatDoNotHoldUp(t *testing.T) {
	fx := setupVersionReview(t)
	written := versionWritten{
		docs:        []string{"known-issues/open-export.md"},
		docCommits:  map[string]string{"known-issues/open-export.md": "a1b2c3d"},
		roles:       []domain.AgentRole{domain.AgentRoleTicket},
		roleCommits: map[domain.AgentRole]string{domain.AgentRoleTicket: "e4f5a6b"},
	}
	reported := []domain.ProjectVersionReviewItem{
		// Kind, verdict and path are taken in whatever case and shape the model wrote them.
		{Kind: "KB", Target: "/known-issues/open-export.md", Verdict: "UPDATED", Reason: "已更新", Evidence: []string{" abc1234 ", "", strings.Repeat("证", 300)}},
		{Kind: "kb", Target: "faq/usage.md", Verdict: "unchanged", Reason: "导出入口没有变化"},
		{Kind: "kb", Target: "faq/usage.md", Verdict: "unchanged", Reason: "同一条的重复报告"},
		{Kind: "kb", Target: "faq/not-written.md", Verdict: "updated", Reason: "声称改了，实际没有写入"},
		{Kind: "kb", Target: "faq/missing.md", Verdict: "unchanged", Reason: "条目并不存在"},
		{Kind: "kb", Target: "faq/usage.md", Verdict: "maybe", Reason: "不认识的结论"},
		{Kind: "kb", Target: "faq/usage.md", Verdict: "unchanged", Reason: "   "},
		{Kind: "memory", Target: "ticket", Verdict: "updated", Reason: "已更新"},
		{Kind: "memory", Target: "dispatcher", Verdict: "updated", Reason: "声称改了，实际没有写入"},
		{Kind: "memory", Target: "nobody", Verdict: "unchanged", Reason: "角色并不存在"},
		{Kind: "ticket", Target: "ERP-1", Verdict: "updated", Reason: "不认识的对象类型"},
	}

	items, dropped := reconcileVersionItems(fx.kb, fx.project.Key, reported, written, versionReviewMemoryRoles)
	if dropped != 8 || len(items) != 3 {
		t.Fatalf("reconcile kept %d items (%+v) and dropped %d; want 3 kept and 8 dropped", len(items), items, dropped)
	}
	if items[0].Kind != domain.ProjectVersionTargetKB || items[0].Target != "known-issues/open-export.md" || items[0].Verdict != domain.ProjectVersionVerdictUpdated || items[0].Ref != "a1b2c3d" {
		t.Fatalf("items[0] = %+v, want the normalized entry with its commit", items[0])
	}
	if got := items[0].Evidence; len(got) != 2 || got[0] != "abc1234" || len([]rune(got[1])) != 120 {
		t.Fatalf("evidence = %+v, want it trimmed and clipped", got)
	}
	if items[1].Target != "faq/usage.md" || items[1].Verdict != domain.ProjectVersionVerdictUnchanged {
		t.Fatalf("items[1] = %+v, want the entry that is still accurate", items[1])
	}
	if items[2].Kind != domain.ProjectVersionTargetMemory || items[2].Target != "ticket" || items[2].Ref != "e4f5a6b" {
		t.Fatalf("items[2] = %+v, want the rewritten memory with its commit", items[2])
	}
}

func TestReconcileVersionItems_ReportsWritesTheModelLeftOut(t *testing.T) {
	fx := setupVersionReview(t)
	written := versionWritten{
		docs:        []string{"known-issues/open-export.md", "faq/usage.md"},
		docCommits:  map[string]string{"known-issues/open-export.md": "a1b2c3d", "faq/usage.md": "b2c3d4e"},
		roles:       []domain.AgentRole{domain.AgentRoleCurator},
		roleCommits: map[domain.AgentRole]string{domain.AgentRoleCurator: "e4f5a6b"},
	}
	reported := []domain.ProjectVersionReviewItem{
		// The first entry is reported; the second write and the memory write are not.
		{Kind: "kb", Target: "known-issues/open-export.md", Verdict: "updated", Reason: "已更新"},
	}

	items, dropped := reconcileVersionItems(fx.kb, fx.project.Key, reported, written, versionReviewMemoryRoles)
	if dropped != 0 || len(items) != 3 {
		t.Fatalf("reconcile kept %d items (%+v), dropped %d; want the report and the two unreported writes", len(items), items, dropped)
	}
	if items[1].Target != "faq/usage.md" || items[1].Verdict != domain.ProjectVersionVerdictUpdated || items[1].Ref != "b2c3d4e" || items[1].Reason == "" {
		t.Fatalf("items[1] = %+v, want the unreported entry write", items[1])
	}
	if items[2].Kind != domain.ProjectVersionTargetMemory || items[2].Target != "curator" || items[2].Verdict != domain.ProjectVersionVerdictUpdated || items[2].Ref != "e4f5a6b" {
		t.Fatalf("items[2] = %+v, want the unreported memory write", items[2])
	}
}

func TestReviewVersion_ReportsWhatItWroteWhenTheModelNeverFinishes(t *testing.T) {
	ctx := context.Background()
	fx := setupVersionReview(t)
	st, kb, mem, prj := fx.store, fx.kb, fx.mem, fx.project

	provider := &scriptedReleaseLLM{steps: []llm.Message{
		versionToolStep("w1", "kb_write", map[string]any{"path": "known-issues/open-export.md", "content": versionFixedExportDoc, "reason": "导出超时已在本版本修复"}),
	}}

	res, err := New(st, kb, mem, provider).ReviewVersion(ctx, VersionReviewRequest{
		Project: prj, Version: "v2.5.2", PreviousVersion: "v2.5.1",
		ProfileName: "strong", ModelName: "scripted", Repos: fx.repos, RepoChanges: fx.changes,
	})
	if err != nil {
		t.Fatalf("ReviewVersion failed: %v", err)
	}

	// The scripted model ends with plain text once its steps run out; that text stands in for a summary.
	if res.Summary != "done" {
		t.Fatalf("summary = %q, want the model's last text", res.Summary)
	}
	if len(res.Items) != 1 || res.Items[0].Target != "known-issues/open-export.md" || res.Items[0].Verdict != domain.ProjectVersionVerdictUpdated || res.Items[0].Ref == "" {
		t.Fatalf("items = %+v, want the written entry reported as updated", res.Items)
	}
	if len(res.UpdatedDocs) != 1 || len(res.UpdatedMemory) != 0 {
		t.Fatalf("written = docs %v memory %v", res.UpdatedDocs, res.UpdatedMemory)
	}
	if updated, _, err := kb.Read(prj.Key, "known-issues/open-export.md"); err != nil || !strings.Contains(updated, "first_fixed_in: 2.5.2") {
		t.Fatalf("knowledge entry after the review = %q, err=%v", updated, err)
	}
}

func TestReviewVersion_RejectsAMemoryUpdateThatIsNotAList(t *testing.T) {
	ctx := context.Background()
	fx := setupVersionReview(t)
	st, kb, mem, prj := fx.store, fx.kb, fx.mem, fx.project

	provider := &scriptedReleaseLLM{steps: []llm.Message{
		versionToolStep("m1", "memory_update", map[string]any{
			"role": "ticket", "reason": "把经验写成了段落", "learned": "导出超时已经修复了，不用再建议分批导出。",
		}),
		versionToolStep("m2", "memory_update", map[string]any{
			"role": "ticket", "reason": "内容没有变化", "learned": "- 导出超时尚未修复，请建议分批导出。",
		}),
		versionToolStep("f1", "finish_version_review", map[string]any{"summary": "无需更新", "items": []any{}}),
	}}

	res, err := New(st, kb, mem, provider).ReviewVersion(ctx, VersionReviewRequest{
		Project: prj, Version: "v2.5.2", PreviousVersion: "v2.5.1",
		ProfileName: "strong", ModelName: "scripted", Repos: fx.repos, RepoChanges: fx.changes,
	})
	if err != nil {
		t.Fatalf("ReviewVersion failed: %v", err)
	}

	joined := strings.Join(lastToolOutputs(provider), "\n")
	if !strings.Contains(joined, "Learned 区块是纯列表") || !strings.Contains(joined, "与现有内容相同") {
		t.Fatalf("tool outputs = %q; want the prose refused and the unchanged content skipped", joined)
	}
	if len(res.UpdatedMemory) != 0 || len(res.Items) != 0 {
		t.Fatalf("nothing should be written or reported: memory %v items %+v", res.UpdatedMemory, res.Items)
	}
	if changes, err := st.ListMemoryChanges(ctx, prj.ID, domain.AgentRoleTicket, 10, 0); err != nil || len(changes) != 0 {
		t.Fatalf("memory changes = %+v, err=%v; want none", changes, err)
	}
}

func TestReviewVersion_GitToolReadsBothSidesOfTheRange(t *testing.T) {
	ctx := context.Background()
	fx := setupVersionReview(t)

	provider := &scriptedReleaseLLM{steps: []llm.Message{
		versionToolStep("l1", "git_inspect", map[string]any{"repo": "backend", "action": "log"}),
		versionToolStep("g1", "git_inspect", map[string]any{"repo": "backend", "action": "grep", "side": "old", "pattern": "fixed timeout"}),
		versionToolStep("g2", "git_inspect", map[string]any{"repo": "backend", "action": "grep", "side": "new", "pattern": "fixed timeout"}),
		versionToolStep("r1", "git_inspect", map[string]any{"repo": "backend", "action": "read_file", "side": "old", "path": "export.go"}),
		versionToolStep("x1", "git_inspect", map[string]any{"repo": "frontend", "action": "log"}),
		versionToolStep("f1", "finish_version_review", map[string]any{"summary": "无需更新", "items": []any{}}),
	}}
	if _, err := New(fx.store, fx.kb, fx.mem, provider).ReviewVersion(ctx, VersionReviewRequest{
		Project: fx.project, Version: "v2.5.2", PreviousVersion: "v2.5.1",
		ProfileName: "strong", ModelName: "scripted", Repos: fx.repos, RepoChanges: fx.changes,
	}); err != nil {
		t.Fatalf("ReviewVersion failed: %v", err)
	}

	outputs := lastToolOutputs(provider)
	if len(outputs) != 5 {
		t.Fatalf("tool outputs = %d (%q), want 5", len(outputs), outputs)
	}
	if !strings.Contains(outputs[0], "fix: export timeout") || !strings.Contains(outputs[0], fx.fixSHA[:8]) {
		t.Fatalf("log = %q, want the range commit citing the new commit", outputs[0])
	}
	if !strings.Contains(outputs[1], "没有匹配") {
		t.Fatalf("grep on the old side = %q, want no match: the fix is not there yet", outputs[1])
	}
	if !strings.Contains(outputs[2], "export.go:2:func export() { /* fixed timeout */ }") {
		t.Fatalf("grep on the new side = %q, want the fixed line without the commit prefix", outputs[2])
	}
	if !strings.Contains(outputs[3], "func export() {}") {
		t.Fatalf("read_file on the old side = %q, want the file before the fix", outputs[3])
	}
	if !strings.Contains(outputs[4], "未知或未配置的仓库") {
		t.Fatalf("a repository outside the version = %q, want it refused", outputs[4])
	}
}
