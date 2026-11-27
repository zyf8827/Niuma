package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestService_MirrorSnapshotAndWorktree(t *testing.T) {
	ctx := context.Background()
	srcRepo := filepath.Join(t.TempDir(), "src-backend")
	if err := os.MkdirAll(srcRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, srcRepo, "init", "-b", "prod"); err != nil {
		t.Fatal(err)
	}
	_, _ = runGit(ctx, srcRepo, "config", "user.name", "test")
	_, _ = runGit(ctx, srcRepo, "config", "user.email", "test@local")
	_ = os.WriteFile(filepath.Join(srcRepo, "AGENTS.md"), []byte("# Backend Guide\nOrder module in order/"), 0o644)
	_, _ = runGit(ctx, srcRepo, "add", ".")
	if _, err := runGit(ctx, srcRepo, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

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
	sha, err := svc.SyncMirror(ctx, "ERP", cfg)
	if err != nil || len(sha) < 7 {
		t.Fatalf("SyncMirror failed: sha=%q err=%v", sha, err)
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

	wt, err := svc.CreateWorktree(ctx, "ERP", "ERP-1", "backend", sha)
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	if got := filepath.Dir(wt); got != svc.WorktreeRoot("ERP-1") || !filepath.IsAbs(wt) {
		t.Fatalf("worktree is outside the mount root: %s", wt)
	}
	if _, err := svc.CreateWorktree(ctx, "ERP", "ERP-1", "backend", rewritten); err == nil {
		t.Fatal("existing worktree with a different commit should be rejected")
	}
	guide := svc.ReadGuideFile(wt, "")
	if !strings.Contains(guide, "Backend Guide") {
		t.Fatalf("expected AGENTS.md content, got %q", guide)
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

	if err := svc.RemoveWorktree(ctx, "ERP", "ERP-1", "backend"); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}
}

func TestRedactGitError_HidesURLAndSecret(t *testing.T) {
	cfg := Config{URL: "https://git.example.com/team/backend.git", Secret: "glpat-secret-token"}
	err := errors.New("git fetch https://git.example.com/team/backend.git: 401 for glpat-secret-token")
	if got, want := RedactGitError(err, cfg), "git fetch [remote]: 401 for [redacted]"; got != want {
		t.Fatalf("RedactGitError() = %q, want %q", got, want)
	}
}
