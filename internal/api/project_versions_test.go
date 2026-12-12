package api

import (
	"context"
	"encoding/json"
	"fmt"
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
	// patchSHA is the fix commit and one more, on the branch patch.
	patchSHA string
	admin    string
	dev      string
	doReq    func(method, path, token, body string) *httptest.ResponseRecorder
}

type scriptedVersionModel struct {
	mu    sync.Mutex
	steps []string
	calls int
	// hold, when set before the first request, keeps that request waiting until it is closed, so that a
	// review stays in flight for as long as a test needs.
	hold chan struct{}
}

// count is how many requests the model has answered so far.
func (m *scriptedVersionModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *scriptedVersionModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if m.hold != nil {
		m.mu.Lock()
		first := m.calls == 0
		m.mu.Unlock()
		if first {
			<-m.hold
		}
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
	// A further fix on a branch of its own: somewhere a repository's default branch can move to.
	runGitReleaseFixture(t, src, "checkout", "-q", "-b", "patch")
	if err := os.WriteFile(filepath.Join(src, "export.go"), []byte("package main\nfunc export() { /* retry once */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReleaseFixture(t, src, "add", ".")
	runGitReleaseFixture(t, src, "commit", "-qm", "fix: export retry")
	fx.patchSHA = runGitReleaseFixture(t, src, "rev-parse", "HEAD")
	runGitReleaseFixture(t, src, "checkout", "-q", "main")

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

// versionBody is what records a version: its number, whether it is to be current, and a ref per repository.
func versionBody(version string, current bool, repos ...map[string]string) string {
	raw, _ := json.Marshal(map[string]any{"version": version, "current": current, "repos": repos})
	return string(raw)
}

// repoBranch is the default branch the repository is listed with.
func repoBranch(t *testing.T, fx *versionFixture, repoID string) string {
	t.Helper()
	rec := fx.doReq(http.MethodGet, "/api/v1/projects/"+fx.prj.ID+"/repos", fx.admin, "")
	var out struct {
		Items []domain.ProjectRepo `json:"items"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("listing repositories: %d %s", rec.Code, rec.Body.String())
	}
	for _, r := range out.Items {
		if r.ID == repoID {
			return r.ProdBranch
		}
	}
	t.Fatalf("repository %s is not listed: %s", repoID, rec.Body.String())
	return ""
}

// waitVersionRunning returns once the review of a version is under way.
func waitVersionRunning(t *testing.T, fx *versionFixture, versionID string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		v, err := fx.st.GetProjectVersion(t.Context(), fx.prj.ID, versionID)
		if err == nil && v.ReviewStatus == domain.ProjectVersionReviewRunning {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the review of version %s did not start", versionID)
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
	// A project that has versions has a current one, so the first is current: the repository's default
	// branch is its ref in that version.
	if !first.IsCurrent || repoBranch(t, fx, fx.repo.ID) != "v2.5.1" {
		t.Fatalf("first version current=%v, repository default branch %q; want current and v2.5.1", first.IsCurrent, repoBranch(t, fx, fx.repo.ID))
	}

	// Versions only grow, and a ref has to exist in the repository.
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.0", "v2.5.1"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "必须大于已记录的最高版本 v2.5.1") {
		t.Fatalf("a version going back: %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.2", "no-such-tag"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "找不到版本引用") {
		t.Fatalf("a ref the repository does not have: %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = fx.doReq(http.MethodPost, base, fx.admin, pick("v2.5.2", "   "))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请为每个代码仓库指定版本引用") {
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
	// A later version does not take over as current on its own, so the repository stays where it was.
	if second.IsCurrent || repoBranch(t, fx, fx.repo.ID) != "v2.5.1" {
		t.Fatalf("second version current=%v and the repository default branch moved to %q", second.IsCurrent, repoBranch(t, fx, fx.repo.ID))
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

	// Making a version current moves every repository to it. Only a super administrator does that, and
	// an older version can be current again.
	rec = fx.doReq(http.MethodPost, base+"/"+second.ID+"/current", fx.dev, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an engineer switching the current version: %d, want 403", rec.Code)
	}
	rec = fx.doReq(http.MethodPost, base+"/missing/current", fx.admin, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("making an unknown version current: %d, want 404", rec.Code)
	}
	rec = fx.doReq(http.MethodPost, base+"/"+second.ID+"/current", fx.admin, "")
	if rec.Code != http.StatusOK || !decodeVersion(t, rec).IsCurrent || repoBranch(t, fx, fx.repo.ID) != "v2.5.2" {
		t.Fatalf("making the second version current: %d %s, repository default branch %q", rec.Code, rec.Body.String(), repoBranch(t, fx, fx.repo.ID))
	}
	rec = fx.doReq(http.MethodPost, base+"/"+first.ID+"/current", fx.admin, "")
	if rec.Code != http.StatusOK || repoBranch(t, fx, fx.repo.ID) != "v2.5.1" {
		t.Fatalf("making the first version current again: %d %s, repository default branch %q", rec.Code, rec.Body.String(), repoBranch(t, fx, fx.repo.ID))
	}
	versions, err := fx.st.ListProjectVersions(t.Context(), fx.prj.ID)
	if err != nil || len(versions) != 2 || versions[0].IsCurrent || !versions[1].IsCurrent {
		t.Fatalf("versions = %+v, err=%v; want only the first current", versions, err)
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
	// The first version is the only one left, so it is current; the repository had stayed on it.
	if versions, err = fx.st.ListProjectVersions(t.Context(), fx.prj.ID); err != nil || len(versions) != 1 || !versions[0].IsCurrent || repoBranch(t, fx, fx.repo.ID) != "v2.5.1" {
		t.Fatalf("after the delete versions = %+v err=%v, repository default branch %q; want the first current", versions, err, repoBranch(t, fx, fx.repo.ID))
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

func TestProjectVersions_EveryRepositoryHasToBeNamed(t *testing.T) {
	fx, _, _ := newVersionFixture(t, true)
	ctx := t.Context()
	// A second repository exists, so every version has to say where both stand.
	now := time.Now().UTC()
	other := &domain.ProjectRepo{ID: "r2", ProjectID: fx.prj.ID, Name: "frontend", URL: fx.repo.URL, ProdBranch: "main", AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now}
	if err := fx.st.CreateProjectRepo(ctx, other); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	backend, frontend := map[string]string{"repo_id": fx.repo.ID}, map[string]string{"repo_id": other.ID}

	rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.1", false, map[string]string{"repo_id": fx.repo.ID, "ref": "v2.5.1"}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "每个代码仓库都必须指定版本引用") || !strings.Contains(rec.Body.String(), "frontend") {
		t.Fatalf("a version that leaves a repository out: %d %s, want 400 naming frontend", rec.Code, rec.Body.String())
	}
	if versions, err := fx.st.ListProjectVersions(ctx, fx.prj.ID); err != nil || len(versions) != 0 {
		t.Fatalf("versions = %+v, err=%v; want none recorded", versions, err)
	}

	// Both repositories named: the version is current, and each repository follows its ref in it.
	backend["ref"], frontend["ref"] = "v2.5.1", "main"
	rec = fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.1", false, backend, frontend))
	if rec.Code != http.StatusCreated || !decodeVersion(t, rec).IsCurrent {
		t.Fatalf("creating the first version: %d %s", rec.Code, rec.Body.String())
	}
	if repoBranch(t, fx, fx.repo.ID) != "v2.5.1" || repoBranch(t, fx, other.ID) != "main" {
		t.Fatalf("repository default branches %q and %q, want the first version's refs", repoBranch(t, fx, fx.repo.ID), repoBranch(t, fx, other.ID))
	}

	// A later version stays off the repositories until it is asked for: here one names a commit by its
	// full hash and a branch, and is current from the start.
	backend["ref"], frontend["ref"] = fx.fixSHA, "patch"
	rec = fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.2", true, backend, frontend))
	if rec.Code != http.StatusCreated || !decodeVersion(t, rec).IsCurrent {
		t.Fatalf("creating a version that is to be current: %d %s", rec.Code, rec.Body.String())
	}
	versions, err := fx.st.ListProjectVersions(ctx, fx.prj.ID)
	if err != nil || len(versions) != 2 || !versions[0].IsCurrent || versions[1].IsCurrent {
		t.Fatalf("versions = %+v, err=%v; want only the newest current", versions, err)
	}
	if repoBranch(t, fx, fx.repo.ID) != fx.fixSHA || repoBranch(t, fx, other.ID) != "patch" {
		t.Fatalf("repository default branches %q and %q, want the hash and the branch of the current version", repoBranch(t, fx, fx.repo.ID), repoBranch(t, fx, other.ID))
	}
	// Each repository's baseline is where the previous version had it: frontend has the retry to review.
	if r := versions[0].RepoRefs[1]; r.RepoName != "frontend" || r.Commit != fx.patchSHA || r.FromCommit != fx.fixSHA || r.CommitCount != 1 {
		t.Fatalf("frontend in the second version = %+v, want the retry commit from main", r)
	}
	waitProjectVersionReview(t, fx, versions[0].ID)
}

func TestProjectVersions_RepoBranchSwitchUpdatesTheCurrentVersion(t *testing.T) {
	fx, _, model := newVersionFixture(t, true)
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	repos := "/api/v1/projects/" + fx.prj.ID + "/repos"
	for _, ref := range []string{"v2.5.1", "v2.5.2"} {
		if rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody(ref, false, map[string]string{"repo_id": fx.repo.ID, "ref": ref})); rec.Code != http.StatusCreated {
			t.Fatalf("creating %s: %d %s", ref, rec.Code, rec.Body.String())
		}
	}
	versions, err := fx.st.ListProjectVersions(t.Context(), fx.prj.ID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions = %+v, err=%v", versions, err)
	}
	current, first := versions[0], versions[1]
	if reviewed := waitProjectVersionReview(t, fx, current.ID); reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted || len(reviewed.ReviewItems) != 2 {
		t.Fatalf("first review = %+v", reviewed)
	}
	callsAfterReview := model.count()
	if repoBranch(t, fx, fx.repo.ID) != "v2.5.1" {
		t.Fatalf("repository default branch = %q before the second version is current", repoBranch(t, fx, fx.repo.ID))
	}

	// The default branch of a repository is the ref the current version holds for it. A branch that
	// points at the same commit is only a new name for it: nothing moved, nothing to review.
	rec := fx.doReq(http.MethodPost, base+"/"+current.ID+"/current", fx.admin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("making the second version current: %d %s", rec.Code, rec.Body.String())
	}
	rec = fx.doReq(http.MethodPatch, repos+"/"+fx.repo.ID, fx.admin, `{"prod_branch":"main"}`)
	if rec.Code != http.StatusOK || repoBranch(t, fx, fx.repo.ID) != "main" {
		t.Fatalf("switching the default branch to main: %d %s", rec.Code, rec.Body.String())
	}
	stored, err := fx.st.GetProjectVersion(t.Context(), fx.prj.ID, current.ID)
	if err != nil || len(stored.RepoRefs) != 1 || stored.RepoRefs[0].Ref != "main" || stored.RepoRefs[0].Commit != fx.fixSHA || stored.RepoRefs[0].CommitCount != 1 {
		t.Fatalf("current version after the switch = %+v, err=%v; want main at the fix commit", stored.RepoRefs, err)
	}
	if stored.ReviewStatus != domain.ProjectVersionReviewCompleted || len(stored.ReviewItems) != 2 || model.count() != callsAfterReview {
		t.Fatalf("a branch on the same commit restarted the review: %s, %d items, %d model calls (were %d)",
			stored.ReviewStatus, len(stored.ReviewItems), model.count(), callsAfterReview)
	}
	// The earlier version is a record of the past and keeps what it had.
	if kept, err := fx.st.GetProjectVersion(t.Context(), fx.prj.ID, first.ID); err != nil || kept.RepoRefs[0].Ref != "v2.5.1" || kept.RepoRefs[0].Commit != fx.oldSHA {
		t.Fatalf("the earlier version followed the switch: %+v, err=%v", kept.RepoRefs, err)
	}

	// A branch with a further commit is a change the version never reviewed, so the version's review
	// runs again over what lies between the previous version and the new commit.
	rec = fx.doReq(http.MethodPatch, repos+"/"+fx.repo.ID, fx.admin, `{"prod_branch":"patch"}`)
	if rec.Code != http.StatusOK || repoBranch(t, fx, fx.repo.ID) != "patch" {
		t.Fatalf("switching the default branch to patch: %d %s", rec.Code, rec.Body.String())
	}
	stored, err = fx.st.GetProjectVersion(t.Context(), fx.prj.ID, current.ID)
	if err != nil || stored.RepoRefs[0].Ref != "patch" || stored.RepoRefs[0].Commit != fx.patchSHA || stored.RepoRefs[0].FromCommit != fx.oldSHA ||
		stored.RepoRefs[0].CommitCount != 2 || !stored.ReviewStatus.InFlight() || len(stored.ReviewItems) != 0 {
		t.Fatalf("current version after the switch to patch = %+v, err=%v; want the retry commit, two commits on, under review", stored, err)
	}
	reviewed := waitProjectVersionReview(t, fx, current.ID)
	if reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted || model.count() <= callsAfterReview {
		t.Fatalf("second review = %s with %d model calls (were %d), want completed after more calls", reviewed.ReviewStatus, model.count(), callsAfterReview)
	}

	// Saving the repository form with the branch it already has changes nothing in the version.
	callsAfterSwitch := model.count()
	form := fmt.Sprintf(`{"name":%q,"url":%q,"prod_branch":"patch","auth_type":"none"}`, fx.repo.Name, fx.repo.URL)
	rec = fx.doReq(http.MethodPut, repos+"/"+fx.repo.ID, fx.admin, form)
	if rec.Code != http.StatusOK || model.count() != callsAfterSwitch {
		t.Fatalf("saving the repository form: %d %s, %d model calls (were %d)", rec.Code, rec.Body.String(), model.count(), callsAfterSwitch)
	}
	if stored, err = fx.st.GetProjectVersion(t.Context(), fx.prj.ID, current.ID); err != nil || stored.ReviewStatus != domain.ProjectVersionReviewCompleted || stored.RepoRefs[0].Ref != "patch" {
		t.Fatalf("current version after the form was saved = %+v, err=%v", stored, err)
	}
}

func TestProjectVersions_RepoBranchHeldWhileTheVersionIsReviewed(t *testing.T) {
	fx, _, model := newVersionFixture(t, true)
	// The model's first answer is held back, so the review of the second version stays in flight.
	model.hold = make(chan struct{})
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	repos := "/api/v1/projects/" + fx.prj.ID + "/repos"
	pick := map[string]string{"repo_id": fx.repo.ID, "ref": "v2.5.2"}
	if rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.1", false, map[string]string{"repo_id": fx.repo.ID, "ref": "v2.5.1"})); rec.Code != http.StatusCreated {
		t.Fatalf("creating v2.5.1: %d %s", rec.Code, rec.Body.String())
	}
	rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.2", true, pick))
	if rec.Code != http.StatusCreated {
		t.Fatalf("creating v2.5.2 as current: %d %s", rec.Code, rec.Body.String())
	}
	current := decodeVersion(t, rec)
	waitVersionRunning(t, fx, current.ID)

	// The review reads the version's refs, so they may not move from under it, whichever form the
	// change comes through. The repository stays where it is.
	rec = fx.doReq(http.MethodPatch, repos+"/"+fx.repo.ID, fx.admin, `{"prod_branch":"patch"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "分析正在进行") || !strings.Contains(rec.Body.String(), "v2.5.2") {
		t.Fatalf("switching a branch during the review: %d %s, want 409 naming the version", rec.Code, rec.Body.String())
	}
	form := fmt.Sprintf(`{"name":"renamed","url":%q,"prod_branch":"patch","auth_type":"none"}`, fx.repo.URL)
	rec = fx.doReq(http.MethodPut, repos+"/"+fx.repo.ID, fx.admin, form)
	if rec.Code != http.StatusConflict || repoBranch(t, fx, fx.repo.ID) != "v2.5.2" {
		t.Fatalf("saving the repository form during the review: %d %s, branch %q; want 409 and no change", rec.Code, rec.Body.String(), repoBranch(t, fx, fx.repo.ID))
	}

	close(model.hold)
	if reviewed := waitProjectVersionReview(t, fx, current.ID); reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted {
		t.Fatalf("review after the hold = %s %q", reviewed.ReviewStatus, reviewed.ReviewError)
	}
	rec = fx.doReq(http.MethodPatch, repos+"/"+fx.repo.ID, fx.admin, `{"prod_branch":"patch"}`)
	if rec.Code != http.StatusOK || repoBranch(t, fx, fx.repo.ID) != "patch" {
		t.Fatalf("switching a branch after the review: %d %s", rec.Code, rec.Body.String())
	}
	if reviewed := waitProjectVersionReview(t, fx, current.ID); reviewed.ReviewStatus != domain.ProjectVersionReviewCompleted {
		t.Fatalf("review after the switch = %s %q", reviewed.ReviewStatus, reviewed.ReviewError)
	}
}

func TestProjectVersions_RepoAddedLaterJoinsTheCurrentVersion(t *testing.T) {
	fx, _, _ := newVersionFixture(t, true)
	ctx := t.Context()
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	repos := "/api/v1/projects/" + fx.prj.ID + "/repos"
	if rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.1", false, map[string]string{"repo_id": fx.repo.ID, "ref": "v2.5.1"})); rec.Code != http.StatusCreated {
		t.Fatalf("creating v2.5.1: %d %s", rec.Code, rec.Body.String())
	}
	addRepo := func(branch string) string {
		t.Helper()
		body := fmt.Sprintf(`{"name":"frontend","url":%q,"prod_branch":%q,"auth_type":"none"}`, fx.repo.URL, branch)
		rec := fx.doReq(http.MethodPost, repos, fx.admin, body)
		var r domain.ProjectRepo
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &r) != nil {
			t.Fatalf("adding the repository: %d %s", rec.Code, rec.Body.String())
		}
		return r.ID
	}
	refsOfCurrent := func() []domain.ProjectVersionRepo {
		t.Helper()
		versions, err := fx.st.ListProjectVersions(ctx, fx.prj.ID)
		if err != nil || len(versions) != 1 {
			t.Fatalf("versions = %+v, err=%v", versions, err)
		}
		return versions[0].RepoRefs
	}

	// A repository added while a version is current gets its place in that version, with the commit its
	// branch resolves to. The earlier versions, of which there are none here, are records and stay.
	frontendID := addRepo("main")
	refs := refsOfCurrent()
	if len(refs) != 2 || refs[0].RepoName != "backend" || refs[0].Ref != "v2.5.1" || refs[1].RepoID != frontendID || refs[1].Ref != "main" || refs[1].Commit != fx.fixSHA || refs[1].FromCommit != "" {
		t.Fatalf("current version after the repository was added = %+v, want backend then frontend at main", refs)
	}
	// The next version cannot leave it out.
	rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.2", false, map[string]string{"repo_id": fx.repo.ID, "ref": "v2.5.2"}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "frontend") {
		t.Fatalf("a version leaving out the added repository: %d %s, want 400 naming frontend", rec.Code, rec.Body.String())
	}

	// Deleting the repository leaves the version as it was recorded; adding one under the same name
	// again gives it the old one's place, with its own branch.
	if rec := fx.doReq(http.MethodDelete, repos+"/"+frontendID, fx.admin, ""); rec.Code != http.StatusOK {
		t.Fatalf("deleting the repository: %d %s", rec.Code, rec.Body.String())
	}
	if refs = refsOfCurrent(); len(refs) != 2 {
		t.Fatalf("current version after the repository was deleted = %+v, want its two records", refs)
	}
	frontendID = addRepo("patch")
	refs = refsOfCurrent()
	if len(refs) != 2 || refs[1].RepoID != frontendID || refs[1].Ref != "patch" || refs[1].Commit != fx.patchSHA || repoBranch(t, fx, frontendID) != "patch" {
		t.Fatalf("current version after the repository was re-added = %+v, want frontend on the patch branch", refs)
	}
}

func TestProjectVersions_ConcurrentBranchSwitchesBothLand(t *testing.T) {
	fx, _, _ := newVersionFixture(t, true)
	ctx := t.Context()
	now := time.Now().UTC()
	other := &domain.ProjectRepo{ID: "r2", ProjectID: fx.prj.ID, Name: "frontend", URL: fx.repo.URL, ProdBranch: "main", AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now}
	if err := fx.st.CreateProjectRepo(ctx, other); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + fx.prj.ID + "/versions"
	repos := "/api/v1/projects/" + fx.prj.ID + "/repos"
	rec := fx.doReq(http.MethodPost, base, fx.admin, versionBody("v2.5.1", false,
		map[string]string{"repo_id": fx.repo.ID, "ref": "v2.5.1"}, map[string]string{"repo_id": other.ID, "ref": "main"}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("creating the first version: %d %s", rec.Code, rec.Body.String())
	}

	// Two repositories switch branch at the same time. Each switch reads the current version, fetches a
	// mirror and writes the version back, so without care the second write would carry the first
	// repository's old ref and undo it.
	switches := []struct{ repoID, branch, want string }{
		{fx.repo.ID, "patch", fx.patchSHA},
		{other.ID, "v2.5.1", fx.oldSHA},
	}
	start := make(chan struct{})
	codes := make(chan int, len(switches))
	for _, sw := range switches {
		go func() {
			<-start
			codes <- fx.doReq(http.MethodPatch, repos+"/"+sw.repoID, fx.admin, fmt.Sprintf(`{"prod_branch":%q}`, sw.branch)).Code
		}()
	}
	close(start)
	for range switches {
		if code := <-codes; code != http.StatusOK {
			t.Fatalf("a branch switch answered %d, want 200", code)
		}
	}

	versions, err := fx.st.ListProjectVersions(ctx, fx.prj.ID)
	if err != nil || len(versions) != 1 || len(versions[0].RepoRefs) != 2 {
		t.Fatalf("versions = %+v, err=%v; want one version with two repositories", versions, err)
	}
	for i, sw := range switches {
		if ref := versions[0].RepoRefs[i]; ref.RepoID != sw.repoID || ref.Ref != sw.branch || ref.Commit != sw.want {
			t.Fatalf("repository %s in the current version = %+v, want %s at %s", sw.repoID, ref, sw.branch, sw.want)
		}
		if branch := repoBranch(t, fx, sw.repoID); branch != sw.branch {
			t.Fatalf("repository %s is listed on %q, want %q", sw.repoID, branch, sw.branch)
		}
	}
}
