package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/memory"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

const versionStaleExportDoc = "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（未修复）\ntags: [导出]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: open\nsources: [ERP-1]\nauthor: curator\nupdated_at: 2026-11-20\n---\n\n**摘要**：导出报表超时尚未修复。\n\n## 导出报表超时\n- 状态：未修复\n- 处置：请分批导出。"

const versionFixedExportDoc = "---\nid: kb_erp_known_issue_open_export\ntype: known_issue\ntitle: 导出报表超时（2.5.2 起修复）\ntags: [导出]\nsymptoms: [导出报表超时]\nmodules: [order]\nstatus: active\nconfidence: high\nfix_state: fixed\nfirst_fixed_in: 2.5.2\nsources: [ERP-1]\nauthor: curator\nupdated_at: 2026-12-11\n---\n\n**摘要**：导出报表超时已在 2.5.2 修复。\n\n## 导出报表超时\n- 状态：已修复，首个版本 2.5.2\n- 处置：升级到 2.5.2 或更新即可。"

// versionFixture is a project with one repository that has two release tags, a stale knowledge entry
// about the fix between them, and a server whose curator model answers from a script.
type versionFixture struct {
	st     *store.MemoryStore
	kb     *builtin.Service
	mem    *memory.Manager
	prj    *domain.Project
	repo   *domain.ProjectRepo
	oldSHA string
	fixSHA string
	admin  string
	dev    string
	doReq  func(method, path, token, body string) *httptest.ResponseRecorder
}

type scriptedVersionModel struct {
	mu    sync.Mutex
	steps []string
	calls int
}

func (m *scriptedVersionModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	step := m.calls
	m.calls++
	if step >= len(m.steps) {
		// Past its script the model ends the turn with plain text and calls no tool.
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"再次复核，没有需要更新的内容。"}}]}`)
		return
	}
	// The request body is only read to prove the model was called with the version under review.
	if !strings.Contains(string(raw), "v2.5.2") {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"script error: version missing from prompt"}}]}`)
		return
	}
	_, _ = io.WriteString(w, m.steps[step])
}

func toolCallReply(calls ...map[string]any) string {
	calls = append([]map[string]any{}, calls...)
	for i, call := range calls {
		args, _ := json.Marshal(call["arguments"])
		calls[i] = map[string]any{
			"id": call["id"], "type": "function",
			"function": map[string]any{"name": call["name"], "arguments": string(args)},
		}
	}
	resp, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
		"role": "assistant", "tool_calls": calls,
	}}}})
	return string(resp)
}

// newVersionFixture builds the fixture. withModel decides whether the curator model is configured.
func newVersionFixture(t *testing.T, withModel bool) (*versionFixture, *Server, *scriptedVersionModel) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	fx := &versionFixture{st: store.NewMemoryStore(), kb: builtin.NewService(dataDir), mem: memory.NewManager(dataDir)}
	authSvc := auth.NewService(fx.st)
	now := time.Now().UTC()

	adminHash, _ := auth.HashPassword("admin-pass-1234")
	devHash, _ := auth.HashPassword("dev-pass-12345")
	for _, u := range []*domain.User{
		{ID: domain.NewID("usr"), Username: "admin", DisplayName: "Admin", PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now},
		{ID: domain.NewID("usr"), Username: "dev1", DisplayName: "Dev", PasswordHash: devHash, Role: domain.RoleEngineer, Active: true, CreatedAt: now, UpdatedAt: now},
	} {
		if err := fx.st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	_, fx.admin, _ = authSvc.Login(ctx, "admin", "admin-pass-1234")
	_, fx.dev, _ = authSvc.Login(ctx, "dev1", "dev-pass-12345")

	fx.prj = &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", Status: "active", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	if err := fx.st.CreateProject(ctx, fx.prj); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.mem.SaveHuman(ctx, fx.prj.Key, domain.AgentRoleTicket, memory.Render(domain.AgentRoleTicket, 4000,
		"- 导出类问题先查知识库。", "- 导出超时尚未修复，请建议分批导出。", now), "admin", "init"); err != nil {
		t.Fatal(err)
	}

	// The remote has two releases; the fix sits between them.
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
	runGitReleaseFixture(t, src, "commit", "-qm", "feat: initial")
	fx.oldSHA = runGitReleaseFixture(t, src, "rev-parse", "HEAD")
	runGitReleaseFixture(t, src, "tag", "v2.5.1")
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\nfunc export() { /* fixed timeout */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "add", ".")
	runGitReleaseFixture(t, src, "commit", "-qm", "fix: export timeout")
	fx.fixSHA = runGitReleaseFixture(t, src, "rev-parse", "HEAD")
	runGitReleaseFixture(t, src, "tag", "v2.5.2")

	fx.repo = &domain.ProjectRepo{
		ID: "r1", ProjectID: fx.prj.ID, Name: "backend", URL: src, ProdBranch: "main",
		AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now,
	}
	if err := fx.st.CreateProjectRepo(ctx, fx.repo); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.kb.Write(fx.prj.Key, "known-issues/open-export.md", versionStaleExportDoc, "curator", "seed"); err != nil {
		t.Fatal(err)
	}

	model := &scriptedVersionModel{steps: []string{
		toolCallReply(map[string]any{"id": "w1", "name": "kb_write", "arguments": map[string]any{
			"path": "known-issues/open-export.md", "content": versionFixedExportDoc, "reason": "导出超时已在本版本修复",
		}}),
		toolCallReply(map[string]any{"id": "m1", "name": "memory_update", "arguments": map[string]any{
			"role": "ticket", "reason": "导出超时已修复", "learned": "- 导出类问题先查知识库。",
		}}),
		toolCallReply(map[string]any{"id": "f1", "name": "finish_version_review", "arguments": map[string]any{
			"summary": "backend 修复了导出超时，知识条目与 ticket 记忆已更新。",
			"items": []map[string]any{
				{"kind": "kb", "target": "known-issues/open-export.md", "verdict": "updated", "reason": "状态与首个修复版本已更新"},
				{"kind": "memory", "target": "ticket", "verdict": "updated", "reason": "过时的处置经验已删除"},
			},
		}}),
	}}
	modelServer := httptest.NewServer(model)
	t.Cleanup(modelServer.Close)

	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	if withModel {
		cfg.LLM = config.LLMConfig{
			RoleDefaultProfiles: map[string]string{"curator": "curator"},
			Providers:           map[string]config.ProviderConfig{"test": {BaseURL: modelServer.URL, APIKey: "test"}},
			ModelProfiles:       map[string]config.ModelProfile{"curator": {Provider: "test", Model: "curator-model"}},
		}
	}
	s := NewServer(cfg, fx.st, authSvc, fx.mem, fx.kb, nil, slog.Default())
	handler := s.Router()
	fx.doReq = func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	return fx, s, model
}

// waitProjectVersionReview returns the version once its review is no longer in flight.
func waitProjectVersionReview(t *testing.T, fx *versionFixture, versionID string) *domain.ProjectVersion {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		v, err := fx.st.GetProjectVersion(t.Context(), fx.prj.ID, versionID)
		if err == nil && !v.ReviewStatus.InFlight() {
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("version %s did not finish its review", versionID)
	return nil
}

func decodeVersion(t *testing.T, rec *httptest.ResponseRecorder) *domain.ProjectVersion {
	t.Helper()
	var v domain.ProjectVersion
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode version: %v (%s)", err, rec.Body.String())
	}
	return &v
}

func TestProjectVersions_BaselineThenReviewTheNextVersion(t *testing.T) {
	fx, _, model := newVersionFixture(t, true)
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	pick := func(version, ref string) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "repos": []map[string]string{{"repo_id": fx.repo.ID, "ref": ref}}})
		return string(raw)
	}

	// Only a super administrator records versions, and a version number has to be one that orders.
	rec := fx.doReq(http.MethodPost, base, fx.dev, pick("v2.5.1", "v2.5.1"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("engineer creating a version: %d, want 403", rec.Code)
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, `{"version":"latest","repos":[]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "版本号格式有误") {
		t.Fatalf("an unorderable version number: %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, `{"version":"v2.5.1","repos":[{"repo_id":"missing","ref":"v2.5.1"}]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("a version naming an unknown repository: %d %s, want 404", rec.Code, rec.Body.String())
	}

	// The first version is the baseline: its refs resolve to commits, and there is nothing to review.
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.1", "v2.5.1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("creating the first version: %d %s", rec.Code, rec.Body.String())
	}
	first := decodeVersion(t, rec)
	if first.ReviewStatus != domain.ProjectVersionReviewSkipped || !strings.Contains(first.Summary, "首个版本") || first.CreatedBy != "admin" {
		t.Fatalf("first version = %+v, want a skipped baseline created by admin", first)
	}
	if len(first.RepoRefs) != 1 || first.RepoRefs[0].Commit != fx.oldSHA || first.RepoRefs[0].FromCommit != "" || first.RepoRefs[0].Ref != "v2.5.1" {
		t.Fatalf("first version repo refs = %+v, want %s resolved from tag v2.5.1 with no baseline", first.RepoRefs, fx.oldSHA)
	}

	// Versions only grow, and a ref has to exist in the repository.
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.0", "v2.5.1"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "必须大于当前版本 v2.5.1") {
		t.Fatalf("a version going back: %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.2", "no-such-tag"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "找不到版本引用") {
		t.Fatalf("a ref the repository does not have: %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.2", "   "))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请为每个纳入版本的仓库选择版本引用") {
		t.Fatalf("a blank ref: %d %s, want 400", rec.Code, rec.Body.String())
	}
	if model.calls != 0 {
		t.Fatalf("the model was called %d times before any version needed a review", model.calls)
	}

	// The second version spans the fix: the baseline is the first version's commit, and a review starts.
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.2", "v2.5.2"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("creating the second version: %d %s", rec.Code, rec.Body.String())
	}
	second := decodeVersion(t, rec)
	if second.ReviewStatus != domain.ProjectVersionReviewPending {
		t.Fatalf("second version started as %s, want pending", second.ReviewStatus)
	}
	if r := second.RepoRefs[0]; r.Commit != fx.fixSHA || r.FromCommit != fx.oldSHA || r.CommitCount != 1 {
		t.Fatalf("second version repo ref = %+v, want %s from %s with one commit", r, fx.fixSHA, fx.oldSHA)
	}

	reviewed := waitProjectVersionReview(t, fx, second.ID)
	if reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted || reviewed.ReviewError != "" {
		t.Fatalf("second version review = %s %q, want completed", reviewed.ReviewStatus, reviewed.ReviewError)
	}
	if !strings.Contains(reviewed.Summary, "backend 修复了导出超时") || reviewed.ReviewRunID == "" || reviewed.ReviewedAt == nil {
		t.Fatalf("second version review = %+v, want the model's summary, its run and a time", reviewed)
	}
	if len(reviewed.ReviewItems) != 2 || reviewed.ReviewItems[0].Target != "known-issues/open-export.md" || reviewed.ReviewItems[0].Ref == "" ||
		reviewed.ReviewItems[1].Target != "ticket" || reviewed.ReviewItems[1].Verdict != domain.ProjectVersionVerdictUpdated {
		t.Fatalf("review items = %+v", reviewed.ReviewItems)
	}

	// The review wrote the knowledge entry and the memory, both under commits that name the version.
	if doc, _, err := fx.kb.Read(fx.prj.Key, "known-issues/open-export.md"); err != nil || !strings.Contains(doc, "first_fixed_in: 2.5.2") {
		t.Fatalf("knowledge entry after the review = %q, err=%v", doc, err)
	}
	if changes, err := fx.st.ListMemoryChanges(t.Context(), fx.prj.ID, domain.AgentRoleTicket, 10, 0); err != nil || len(changes) != 1 || changes[0].Actor != "version_review" {
		t.Fatalf("memory changes = %+v, err=%v; want one version review change", changes, err)
	}
	runs, err := fx.st.ListAgentRuns(t.Context(), "")
	if err != nil || len(runs) != 1 || runs[0].ID != reviewed.ReviewRunID || runs[0].Trigger != "version.review" || runs[0].Status != "completed" {
		t.Fatalf("agent runs = %+v, err=%v; want the completed review run", runs, err)
	}

	// An engineer sees the versions and what the review concluded.
	rec = fx.doReq(http.MethodGet, base, fx.dev, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"review_status":"completed"`) || !strings.Contains(rec.Body.String(), `"review_status":"skipped"`) {
		t.Fatalf("listing versions as an engineer: %d %s", rec.Code, rec.Body.String())
	}

	// Only the newest version goes, so a mistyped number can be corrected; an older one stays.
	rec = fx.doReq(http.MethodDelete, base+"/"+first.ID, fx.admin, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("deleting a version that is not the newest: %d, want 409", rec.Code)
	}
	rec = fx.doReq(http.MethodDelete, base+"/"+second.ID, fx.admin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("deleting the newest version: %d %s", rec.Code, rec.Body.String())
	}
	// What the review wrote stays written after the record is gone.
	if doc, _, err := fx.kb.Read(fx.prj.Key, "known-issues/open-export.md"); err != nil || !strings.Contains(doc, "first_fixed_in: 2.5.2") {
		t.Fatalf("knowledge entry after the delete = %q, err=%v", doc, err)
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.2", "v2.5.2"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("recreating the corrected version: %d %s", rec.Code, rec.Body.String())
	}
}

func TestProjectVersions_ReviewRunsAgainOnRequest(t *testing.T) {
	fx, _, model := newVersionFixture(t, true)
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	pick := func(version, ref string) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "repos": []map[string]string{{"repo_id": fx.repo.ID, "ref": ref}}})
		return string(raw)
	}
	for _, version := range []struct{ number, ref string }{{"v2.5.1", "v2.5.1"}, {"v2.5.2", "v2.5.2"}} {
		rec := fx.doReq(http.MethodPost, base, fx.admin, pick(version.number, version.ref))
		if rec.Code != http.StatusCreated {
			t.Fatalf("creating %s: %d %s", version.number, rec.Code, rec.Body.String())
		}
	}
	versions, err := fx.st.ListProjectVersions(t.Context(), fx.prj.ID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions = %+v, err=%v", versions, err)
	}
	if reviewed := waitProjectVersionReview(t, fx, versions[0].ID); reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted || len(reviewed.ReviewItems) != 2 {
		t.Fatalf("first review = %+v", reviewed)
	}
	callsAfterFirst := model.calls

	// The review of a finished version runs again on request, from the same two commits.
	rec := fx.doReq(http.MethodPost, base+"/"+versions[0].ID+"/review", fx.dev, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an engineer starting a review: %d, want 403", rec.Code)
	}
	rec = fx.doReq(http.MethodPost, base+"/"+versions[0].ID+"/review", fx.admin, "")
	if rec.Code != http.StatusAccepted || decodeVersion(t, rec).ReviewStatus != domain.ProjectVersionReviewPending {
		t.Fatalf("starting the review again: %d %s, want 202 and pending", rec.Code, rec.Body.String())
	}
	reviewed := waitProjectVersionReview(t, fx, versions[0].ID)
	if reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted || !strings.Contains(reviewed.Summary, "再次复核") {
		t.Fatalf("second review = %s %q, want the completed second pass", reviewed.ReviewStatus, reviewed.Summary)
	}
	if model.calls <= callsAfterFirst {
		t.Fatalf("the model was not called for the second pass: %d calls, %d before", model.calls, callsAfterFirst)
	}
	// A review in flight is neither restarted nor deleted; one that is unknown is not found.
	rec = fx.doReq(http.MethodPost, base+"/missing/review", fx.admin, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("reviewing an unknown version: %d, want 404", rec.Code)
	}
	rec = fx.doReq(http.MethodDelete, base+"/missing", fx.admin, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("deleting an unknown version: %d, want 404", rec.Code)
	}
}

func TestProjectVersions_ReviewFailsClearlyWithoutACuratorModel(t *testing.T) {
	fx, _, model := newVersionFixture(t, false)
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	pick := func(version, ref string) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "repos": []map[string]string{{"repo_id": fx.repo.ID, "ref": ref}}})
		return string(raw)
	}
	for _, version := range []struct{ number, ref string }{{"v2.5.1", "v2.5.1"}, {"v2.5.2", "v2.5.2"}} {
		if rec := fx.doReq(http.MethodPost, base, fx.admin, pick(version.number, version.ref)); rec.Code != http.StatusCreated {
			t.Fatalf("creating %s: %d %s", version.number, rec.Code, rec.Body.String())
		}
	}
	versions, err := fx.st.ListProjectVersions(t.Context(), fx.prj.ID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions = %+v, err=%v", versions, err)
	}

	// The version is recorded all the same; only its review fails, and says why.
	reviewed := waitProjectVersionReview(t, fx, versions[0].ID)
	if reviewed.ReviewStatus != domain.ProjectVersionReviewFailed || !strings.Contains(reviewed.ReviewError, "未配置总结 Agent") {
		t.Fatalf("review without a model = %s %q, want failed with the reason", reviewed.ReviewStatus, reviewed.ReviewError)
	}
	if model.calls != 0 {
		t.Fatalf("the model endpoint was called %d times without being configured", model.calls)
	}
	if doc, _, err := fx.kb.Read(fx.prj.Key, "known-issues/open-export.md"); err != nil || doc != versionStaleExportDoc {
		t.Fatalf("the knowledge entry changed without a review: %q, err=%v", doc, err)
	}
}

func TestProjectVersions_RepositoriesLeftOutFollowThePreviousVersion(t *testing.T) {
	fx, _, _ := newVersionFixture(t, true)
	ctx := t.Context()
	now := time.Now().UTC()
	// A second repository exists, but only the first one is picked for the new version.
	other := &domain.ProjectRepo{ID: "r2", ProjectID: fx.prj.ID, Name: "frontend", URL: fx.repo.URL, ProdBranch: "main", AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now}
	if err := fx.st.CreateProjectRepo(ctx, other); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"

	// First version: only backend is named, so frontend is not part of it.
	rec := fx.doReq(http.MethodPost, base, fx.admin, `{"version":"2.5.1","repos":[{"repo_id":"r1","ref":"v2.5.1"}]}`)
	if rec.Code != http.StatusCreated || len(decodeVersion(t, rec).RepoRefs) != 1 {
		t.Fatalf("first version: %d %s", rec.Code, rec.Body.String())
	}
	// Second version names both: the hex form of a commit resolves too.
	rec = fx.doReq(http.MethodPost, base, fx.admin, `{"version":"V2.5.2","repos":[{"repo_id":"r2","ref":"main"},{"repo_id":"r1","ref":"`+fx.fixSHA+`"}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("second version: %d %s", rec.Code, rec.Body.String())
	}
	second := decodeVersion(t, rec)
	if len(second.RepoRefs) != 2 || second.RepoRefs[0].RepoName != "backend" || second.RepoRefs[1].RepoName != "frontend" {
		t.Fatalf("second version repo refs = %+v, want backend then frontend", second.RepoRefs)
	}
	if r := second.RepoRefs[0]; r.Commit != fx.fixSHA || r.FromCommit != fx.oldSHA || r.Ref != fx.fixSHA {
		t.Fatalf("backend = %+v, want the commit given by hash with the first version as baseline", r)
	}
	// Frontend is new to the versions, so it has a commit but nothing to compare with.
	if r := second.RepoRefs[1]; r.Commit != fx.fixSHA || r.FromCommit != "" || r.CommitCount != 0 {
		t.Fatalf("frontend = %+v, want no baseline", r)
	}
	waitProjectVersionReview(t, fx, second.ID)

	// The third version names frontend only: backend keeps the ref and commit of the second.
	rec = fx.doReq(http.MethodPost, base, fx.admin, `{"version":"v2.5.3","repos":[{"repo_id":"r2","ref":"v2.5.2"}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("third version: %d %s", rec.Code, rec.Body.String())
	}
	third := decodeVersion(t, rec)
	// Nothing moved anywhere, so there is nothing to review.
	if third.ReviewStatus != domain.ProjectVersionReviewSkipped || !strings.Contains(third.Summary, "没有代码变更") {
		t.Fatalf("third version = %s %q, want skipped because nothing changed", third.ReviewStatus, third.Summary)
	}
	if len(third.RepoRefs) != 2 {
		t.Fatalf("third version repo refs = %+v, want both repositories", third.RepoRefs)
	}
	if r := third.RepoRefs[0]; r.RepoID != "r1" || r.Commit != fx.fixSHA || r.FromCommit != fx.fixSHA || r.CommitCount != 0 {
		t.Fatalf("backend in the third version = %+v, want it carried over unchanged", r)
	}
}
