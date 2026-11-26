package repo

import (
	"context"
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

	svc := NewService(t.TempDir())
	sha, err := svc.SyncMirror(ctx, "ERP", Config{Name: "backend", URL: srcRepo, ProdBranch: "prod"})
	if err != nil || len(sha) < 7 {
		t.Fatalf("SyncMirror failed: sha=%q err=%v", sha, err)
	}

	wt, err := svc.CreateWorktree(ctx, "ERP", "ERP-1", "backend", sha)
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	guide := svc.ReadGuideFile(wt, "")
	if !strings.Contains(guide, "Backend Guide") {
		t.Fatalf("expected AGENTS.md content, got %q", guide)
	}
	if err := svc.RemoveWorktree(ctx, "ERP", "ERP-1", "backend"); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}
}
