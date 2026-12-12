package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func initSourceRepo(t *testing.T, name, branch string) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(context.Background(), src, "init", "-b", branch); err != nil {
		t.Fatal(err)
	}
	_, _ = runGit(context.Background(), src, "config", "user.name", "test")
	_, _ = runGit(context.Background(), src, "config", "user.email", "test@local")
	return src
}

// commitFile stages and commits one file, returning the new HEAD.
func commitFile(t *testing.T, repo, relPath, content, message string) string {
	t.Helper()
	return commitFileAt(t, repo, relPath, content, message, "")
}

// commitFileAt is commitFile with the commit time pinned, so that tests can tell branches apart by age.
func commitFileAt(t *testing.T, repo, relPath, content, message, when string) string {
	t.Helper()
	ctx := context.Background()
	full := filepath.Join(repo, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "add", "."); err != nil {
		t.Fatal(err)
	}
	var env []string
	if when != "" {
		env = []string{"GIT_COMMITTER_DATE=" + when}
	}
	if _, err := runGitWithEnv(ctx, repo, env, "commit", "-m", message); err != nil {
		t.Fatal(err)
	}
	out, err := runGit(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

// branchNames lists the branches of one listing in order.
func branchNames(list BranchList) []string {
	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.Name)
	}
	return names
}

func TestService_ListRemoteBranchesWorksWithoutAMirror(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	commitFileAt(t, src, "AGENTS.md", "# Backend Guide\n", "init", "2026-12-01T10:00:00 +0800")
	if _, err := runGit(ctx, src, "branch", "hotfix/old"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, src, "checkout", "-b", "fresh/unfetched"); err != nil {
		t.Fatal(err)
	}
	tip := commitFileAt(t, src, "stock/service.go", "package stock\n", "add stock service", "2026-12-08T09:00:00 +0800")
	if _, err := runGit(ctx, src, "checkout", "main"); err != nil {
		t.Fatal(err)
	}

	// A default branch the remote does not have must not keep the remaining branches from being listed.
	cfg := Config{Name: "backend", URL: src, ProdBranch: "missing"}
	list, err := NewService(t.TempDir()).ListRemoteBranches(ctx, "ERP", cfg)
	if err != nil {
		t.Fatalf("ListRemoteBranches failed: %v", err)
	}
	// Without a mirror there are no commit times, so the order falls back to the names.
	if got, want := branchNames(list), []string{"fresh/unfetched", "hotfix/old", "main"}; !slices.Equal(got, want) {
		t.Fatalf("branches = %v, want %v", got, want)
	}
	if list.Head != "main" {
		t.Fatalf("remote default branch = %q, want main", list.Head)
	}
	if list.Items[0].Commit != tip {
		t.Fatalf("fresh/unfetched = %s, want %s", list.Items[0].Commit, tip)
	}
	for _, item := range list.Items {
		if item.UpdatedAt != nil {
			t.Fatalf("%s carries a commit time without a mirror: %v", item.Name, item.UpdatedAt)
		}
	}
}

func TestService_ListRemoteBranchesPutsRecentlyUpdatedFirst(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	old := commitFileAt(t, src, "AGENTS.md", "# Backend Guide\n", "init", "2026-12-01T10:00:00 +0800")
	if _, err := runGit(ctx, src, "branch", "hotfix/old"); err != nil {
		t.Fatal(err)
	}
	latest := commitFileAt(t, src, "order/service.go", "package order\n", "add order service", "2026-12-07T10:53:00 +0800")
	if _, err := runGit(ctx, src, "branch", "hotfix/20261207_new"); err != nil {
		t.Fatal(err)
	}

	svc := NewService(t.TempDir())
	if _, err := svc.SyncMirror(ctx, "ERP", Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}
	// Pushed after the mirror's sync, so the mirror does not have the commit yet.
	if _, err := runGit(ctx, src, "checkout", "-b", "fresh/unfetched"); err != nil {
		t.Fatal(err)
	}
	commitFileAt(t, src, "stock/service.go", "package stock\n", "add stock service", "2026-12-08T09:00:00 +0800")
	if _, err := runGit(ctx, src, "checkout", "main"); err != nil {
		t.Fatal(err)
	}

	list, err := svc.ListRemoteBranches(ctx, "ERP", Config{Name: "backend", URL: src, ProdBranch: "main"})
	if err != nil {
		t.Fatalf("ListRemoteBranches failed: %v", err)
	}
	// The unknown commit ranks as newest; the two branches on the same commit fall back to their names.
	if got, want := branchNames(list), []string{"fresh/unfetched", "hotfix/20261207_new", "main", "hotfix/old"}; !slices.Equal(got, want) {
		t.Fatalf("branches = %v, want %v", got, want)
	}
	if list.Items[0].UpdatedAt != nil {
		t.Fatalf("a commit the mirror does not have must not carry a time: %v", list.Items[0].UpdatedAt)
	}
	committed := time.Date(2026, 12, 7, 2, 53, 0, 0, time.UTC)
	if got := list.Items[1]; got.Commit != latest || got.UpdatedAt == nil || !got.UpdatedAt.Equal(committed) {
		t.Fatalf("hotfix/20261207_new = %+v, want commit %s at %s", got, latest, committed)
	}
	committed = time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	if got := list.Items[3]; got.Commit != old || got.UpdatedAt == nil || !got.UpdatedAt.Equal(committed) {
		t.Fatalf("hotfix/old = %+v, want commit %s at %s", got, old, committed)
	}
}

func TestService_ListRemoteBranchesHidesRemoteAndSecretInError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "backend.git")
	cfg := Config{Name: "backend", URL: missing, AuthType: "http_basic", Secret: "glpat-secret-token"}
	_, err := NewService(t.TempDir()).ListRemoteBranches(context.Background(), "ERP", cfg)
	if err == nil {
		t.Fatal("an unreachable remote must fail the listing")
	}
	if msg := err.Error(); !strings.Contains(msg, "git ls-remote") || strings.Contains(msg, missing) || strings.Contains(msg, cfg.Secret) {
		t.Fatalf("listing error = %q, want the remote and the secret redacted", msg)
	}
}

func TestService_MirrorAndSnapshot(t *testing.T) {
	ctx := context.Background()
	srcRepo := initSourceRepo(t, "src-backend", "prod")
	sha := commitFile(t, srcRepo, "AGENTS.md", "# Backend Guide\nOrder module in order/", "init")

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativeData, err := filepath.Rel(cwd, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(relativeData)
	cfg := Config{Name: "backend", URL: srcRepo, ProdBranch: "prod"}
	if synced, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil || synced != sha {
		t.Fatalf("SyncMirror failed: sha=%q err=%v", synced, err)
	}

	if snap, err := svc.Snapshot(ctx, "ERP", cfg); err != nil || snap != sha {
		t.Fatalf("snapshot = %q, want %q: %v", snap, sha, err)
	}
	rewritten, err := runGit(ctx, srcRepo, "commit-tree", "HEAD^{tree}", "-m", "rewritten history")
	if err != nil {
		t.Fatal(err)
	}
	rewritten = strings.TrimSpace(rewritten)
	if _, err := runGit(ctx, srcRepo, "update-ref", "refs/heads/prod", rewritten); err != nil {
		t.Fatal(err)
	}
	if fetched, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil || fetched != rewritten {
		t.Fatalf("sync after force update = %q, want %q: %v", fetched, rewritten, err)
	}
	if _, err := runGit(ctx, svc.mirrorPath("ERP", "backend"), "gc", "--prune=now"); err != nil {
		t.Fatal(err)
	}
	if snap, err := svc.Snapshot(ctx, "ERP", cfg); err != nil || snap != rewritten {
		t.Fatalf("snapshot after force update = %q, want %q: %v", snap, rewritten, err)
	}
	if _, err := runGit(ctx, srcRepo, "update-ref", "-d", "refs/heads/prod"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err == nil {
		t.Fatal("deleted production branch must not fall back to HEAD")
	}
	if _, err := svc.Snapshot(ctx, "ERP", cfg); err == nil {
		t.Fatal("deleted production branch must not produce a snapshot")
	}
}

// The default branch of a repository is whatever the current version holds for it, which may be a tag or
// a commit: the mirror, the worktree and the release review all have to read it.
func TestService_DefaultBranchCanBeATagOrACommit(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	first := commitFile(t, src, "AGENTS.md", "# Backend Guide\n", "init")
	if _, err := runGit(ctx, src, "tag", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	second := commitFile(t, src, "order/service.go", "package order\n", "add order service")

	svc := NewService(t.TempDir())
	for _, tc := range []struct{ branch, want string }{{"v1.0.0", first}, {second, second}, {"main", second}} {
		cfg := Config{Name: "backend", URL: src, ProdBranch: tc.branch}
		if synced, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil || synced != tc.want {
			t.Fatalf("SyncMirror with default branch %q = %q, %v; want %s", tc.branch, synced, err, tc.want)
		}
		if snap, err := svc.Snapshot(ctx, "ERP", cfg); err != nil || snap != tc.want {
			t.Fatalf("Snapshot with default branch %q = %q, %v; want %s", tc.branch, snap, err, tc.want)
		}
		if _, commit, err := svc.EnsureWorktree(ctx, "ERP", "backend", tc.branch); err != nil || commit != tc.want {
			t.Fatalf("EnsureWorktree with default branch %q = %q, %v; want %s", tc.branch, commit, err, tc.want)
		}
		if state, err := svc.InspectBranch(ctx, "ERP", "backend", tc.branch); err != nil || state.Commit != tc.want {
			t.Fatalf("InspectBranch with default branch %q = %+v, %v; want %s", tc.branch, state, err, tc.want)
		}
	}

	// A name that is neither a branch nor a tag is missing, even when its digits are the start of a commit.
	for _, branch := range []string{"no-such-branch", "2026", second[:8]} {
		cfg := Config{Name: "backend", URL: src, ProdBranch: branch}
		if _, err := svc.Snapshot(ctx, "ERP", cfg); !errors.Is(err, ErrRefNotFound) {
			t.Fatalf("Snapshot with default branch %q: %v; want ErrRefNotFound", branch, err)
		}
	}
}

func TestService_EnsureWorktreeIsSharedAndFollowsBranch(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "prod")
	first := commitFile(t, src, "AGENTS.md", "# Backend Guide\n", "init")

	svc := NewService(t.TempDir())
	cfg := Config{Name: "backend", URL: src, ProdBranch: "prod"}
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}
	wt, commit, err := svc.EnsureWorktree(ctx, "ERP", "backend", "prod")
	if err != nil {
		t.Fatalf("EnsureWorktree failed: %v", err)
	}
	if !filepath.IsAbs(wt) || filepath.Dir(wt) != svc.WorktreeRoot("ERP") {
		t.Fatalf("worktree is outside the project mount root: %s", wt)
	}
	if commit != first {
		t.Fatalf("commit = %q, want %q", commit, first)
	}
	if again, againCommit, err := svc.EnsureWorktree(ctx, "ERP", "backend", "prod"); err != nil || again != wt || againCommit != first {
		t.Fatalf("second EnsureWorktree = %q %q %v, want the same checkout", again, againCommit, err)
	}
	if guide := svc.AgentGuidePath(wt); guide != "AGENTS.md" {
		t.Fatalf("expected AGENTS.md path, got %q", guide)
	}

	second := commitFile(t, src, "order/service.go", "package order\n", "add order service")
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatalf("SyncMirror after a new commit failed: %v", err)
	}
	if path, commit, err := svc.EnsureWorktree(ctx, "ERP", "backend", "prod"); err != nil || path != wt || commit != second {
		t.Fatalf("EnsureWorktree after a new commit = %q %q %v, want %q %q", path, commit, err, wt, second)
	}
	if data, err := os.ReadFile(filepath.Join(wt, "order", "service.go")); err != nil || string(data) != "package order\n" {
		t.Fatalf("shared worktree was not moved to the branch tip: %q %v", data, err)
	}
	if _, _, err := svc.EnsureWorktree(ctx, "ERP", "backend", "missing"); err == nil {
		t.Fatal("missing production branch must not fall back to HEAD")
	}
}

func TestService_EnsureWorktreeRebuildsStaleCheckout(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "prod")
	tip := commitFile(t, src, "main.go", "package main\n", "init")

	svc := NewService(t.TempDir())
	cfg := Config{Name: "backend", URL: src, ProdBranch: "prod"}
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}
	wt, _, err := svc.EnsureWorktree(ctx, "ERP", "backend", "prod")
	if err != nil {
		t.Fatalf("EnsureWorktree failed: %v", err)
	}
	// A stale checkout points at a gitdir that no longer exists, so git cannot read its HEAD.
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /nonexistent/worktrees/backend\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if path, commit, err := svc.EnsureWorktree(ctx, "ERP", "backend", "prod"); err != nil || path != wt || commit != tip {
		t.Fatalf("EnsureWorktree on a stale checkout = %q %q %v, want %q %q", path, commit, err, wt, tip)
	}
	if got, err := runGit(ctx, wt, "rev-parse", "--verify", "HEAD"); err != nil || strings.TrimSpace(got) != tip {
		t.Fatalf("rebuilt worktree HEAD = %q %v, want %q", got, err, tip)
	}
}

func TestService_PruneWorktreesKeepsClaimedAndRemovesTheRest(t *testing.T) {
	ctx := context.Background()
	svc := NewService(t.TempDir())
	for _, name := range []string{"backend", "frontend"} {
		src := initSourceRepo(t, "src-"+name, "prod")
		commitFile(t, src, "main.go", "package main\n", "init")
		cfg := Config{Name: name, URL: src, ProdBranch: "prod"}
		if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
			t.Fatalf("SyncMirror %s failed: %v", name, err)
		}
		if _, _, err := svc.EnsureWorktree(ctx, "ERP", name, "prod"); err != nil {
			t.Fatalf("EnsureWorktree %s failed: %v", name, err)
		}
	}
	// Earlier versions checked out one worktree per ticket, under the ticket number.
	legacy := filepath.Join(svc.dataDir, "worktrees", "ERP-1", "backend")
	if _, err := runGit(ctx, svc.mirrorPath("ERP", "backend"), "worktree", "add", "--detach", legacy, "prod"); err != nil {
		t.Fatalf("legacy worktree add failed: %v", err)
	}
	stray := filepath.Join(svc.WorktreeRoot("ERP"), "notes.txt")
	if err := os.WriteFile(stray, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	keep := func(projectKey, repoName string) bool { return projectKey == "ERP" && repoName == "backend" }
	if err := svc.PruneWorktrees(ctx, keep); err != nil {
		t.Fatalf("PruneWorktrees failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(svc.WorktreeRoot("ERP"), "backend", "main.go")); err != nil {
		t.Fatalf("claimed worktree was removed: %v", err)
	}
	for _, gone := range []string{filepath.Join(svc.WorktreeRoot("ERP"), "frontend"), legacy, filepath.Dir(legacy)} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, err=%v", gone, err)
		}
	}
	if data, err := os.ReadFile(stray); err != nil || string(data) != "keep" {
		t.Fatalf("stray file must be left alone: %q %v", data, err)
	}
	listed, err := runGit(ctx, svc.mirrorPath("ERP", "backend"), "worktree", "list", "--porcelain")
	if err != nil || strings.Contains(listed, "ERP-1") {
		t.Fatalf("legacy worktree is still registered: %v\n%s", err, listed)
	}
	listed, err = runGit(ctx, svc.mirrorPath("ERP", "frontend"), "worktree", "list", "--porcelain")
	if err != nil || strings.Contains(listed, filepath.Join("worktrees", "ERP", "frontend")) {
		t.Fatalf("removed worktree is still registered: %v\n%s", err, listed)
	}
}

func TestService_AgentGuidePathOnlyListsFilesInsideWorktree(t *testing.T) {
	dataDir := t.TempDir()
	worktree := filepath.Join(dataDir, "worktree")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(dataDir)
	if got := svc.AgentGuidePath(worktree); got != "" {
		t.Fatalf("expected no guide path for missing file, got %q", got)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "outside.md"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside.md", filepath.Join(worktree, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got := svc.AgentGuidePath(worktree); got != "" {
		t.Fatalf("expected no guide path for a symlink outside the worktree, got %q", got)
	}
}

func TestRedactGitError_HidesURLAndSecret(t *testing.T) {
	cfg := Config{URL: "https://git.example.com/team/backend.git", Secret: "glpat-secret-token"}
	err := errors.New("git fetch https://git.example.com/team/backend.git: 401 for glpat-secret-token")
	if got, want := RedactGitError(err, cfg), "git fetch [remote]: 401 for [redacted]"; got != want {
		t.Fatalf("RedactGitError() = %q, want %q", got, want)
	}
}

func TestService_InspectBranchAndGitHelpers(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	c1 := commitFile(t, src, "app.go", "package main\n// v1\n", "feat: initial")
	if _, err := runGit(ctx, src, "tag", "v1.0.0"); err != nil {
		t.Fatal(err)
	}

	svc := NewService(t.TempDir())
	cfg := Config{Name: "backend", URL: src, ProdBranch: "main"}
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}

	st1, err := svc.InspectBranch(ctx, "ERP", "backend", "main")
	if err != nil {
		t.Fatalf("InspectBranch failed: %v", err)
	}
	if st1.Commit != c1 || len(st1.Tags) != 1 || st1.Tags[0] != "v1.0.0" {
		t.Fatalf("unexpected initial BranchState: %+v", st1)
	}

	// Tagging the same commit must show up as a tag change on the next inspect.
	if _, err := runGit(ctx, src, "tag", "v1.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatal(err)
	}
	st2, err := svc.InspectBranch(ctx, "ERP", "backend", "main")
	if err != nil {
		t.Fatal(err)
	}
	if st2.Commit != c1 || len(st2.Tags) != 2 || st2.Tags[1] != "v1.0.1" {
		t.Fatalf("expected v1.0.1 after tagging same commit, got %+v", st2)
	}

	// New commit + tag on main, and test CommitLog, ShowCommit, TagsContaining.
	c2 := commitFile(t, src, "export.go", "package main\nfunc fixExport() {}\n", "fix: export timeout")
	if _, err := runGit(ctx, src, "tag", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, src, "checkout", "-b", "release/1.1"); err != nil {
		t.Fatal(err)
	}
	c3 := commitFile(t, src, "hotfix.go", "package main\nfunc hotfix() {}\n", "fix: hotfix")
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatal(err)
	}

	logOut, err := svc.CommitLog(ctx, "ERP", "backend", c1, c2, 20)
	if err != nil || !strings.Contains(logOut, "fix: export timeout") || strings.Contains(logOut, "feat: initial") {
		t.Fatalf("unexpected CommitLog: %q err=%v", logOut, err)
	}
	showOut, err := svc.ShowCommit(ctx, "ERP", "backend", c2, 8192)
	if err != nil || !strings.Contains(showOut, "fixExport") {
		t.Fatalf("unexpected ShowCommit: %q err=%v", showOut, err)
	}
	tags, err := svc.TagsContaining(ctx, "ERP", "backend", c2)
	if err != nil || len(tags) != 1 || tags[0] != "v1.1.0" {
		t.Fatalf("unexpected TagsContaining: %v err=%v", tags, err)
	}

	// Switch branch.
	stRel, err := svc.InspectBranch(ctx, "ERP", "backend", "release/1.1")
	if err != nil || stRel.Branch != "release/1.1" || stRel.Commit != c3 {
		t.Fatalf("unexpected release branch state: %+v err=%v", stRel, err)
	}

	// Reject flag-like commit inputs.
	if _, err := svc.CommitLog(ctx, "ERP", "backend", "", "--all", 10); err == nil {
		t.Fatal("expected invalid commit --all to be rejected in CommitLog")
	}
	if _, err := svc.ShowCommit(ctx, "ERP", "backend", "--stat", 1024); err == nil {
		t.Fatal("expected invalid commit --stat to be rejected in ShowCommit")
	}
	if _, err := svc.TagsContaining(ctx, "ERP", "backend", "--merged"); err == nil {
		t.Fatal("expected invalid commit --merged to be rejected in TagsContaining")
	}
}
