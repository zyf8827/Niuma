package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if _, err := runGit(ctx, repo, "commit", "-m", message); err != nil {
		t.Fatal(err)
	}
	out, err := runGit(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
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
