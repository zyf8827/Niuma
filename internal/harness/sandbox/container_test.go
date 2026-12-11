package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBuildRunArgs_IsolatedWorkspaceAndUnifiedReadOnlyRoot(t *testing.T) {
	args, err := BuildRunArgs(ContainerSpec{
		ProjectKey: "ERP",
		AgentID:    "ERP-102",
		Mounts: MountSpec{
			WorkspaceDir: "/data/workspaces/ERP/ERP-102",
			ReposDir:     "/data/wt/ERP-102",
			AttachDir:    "/data/att/ERP-102",
			KBDir:        "/data/kb/ERP",
			ExtraReadOnly: []ReadOnlyMount{
				{HostPath: "/data/external/prod-config.yaml", Name: "prod-config.yaml"},
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildRunArgs failed: %v", err)
	}
	for _, want := range []string{
		"--network=none",
		"--read-only",
		"10001:10001",
		"/data/workspaces/ERP/ERP-102:/workspace:rw",
		"/data/wt/ERP-102:/readonly/repos:ro",
		"/data/att/ERP-102:/readonly/attachments:ro",
		"/data/kb/ERP:/readonly/kb:ro",
		"/data/external/prod-config.yaml:/readonly/external/prod-config.yaml:ro",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected arg %q in %v", want, args)
		}
	}
}

func TestGitViewReadsHistoryInSandbox(t *testing.T) {
	image := os.Getenv("NIUMA_TEST_SANDBOX_IMAGE")
	if image == "" {
		t.Skip("set NIUMA_TEST_SANDBOX_IMAGE to run the Git bind integration check")
	}
	ctx := t.Context()
	root := t.TempDir()
	source, repos := filepath.Join(root, "source"), filepath.Join(root, "repos")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repos, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = source
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-qm", "sandbox git history")
	mirror := filepath.Join(root, "mirror.git")
	git("clone", "--mirror", "--", source, mirror)
	git("--git-dir", mirror, "config", "remote.origin.url", "sentinel-private-remote")
	git("--git-dir", mirror, "worktree", "add", "--detach", filepath.Join(repos, "repo"), "HEAD")
	entries := []GitRepo{{Name: "repo", Commit: git("rev-parse", "HEAD"), MirrorDir: mirror}}
	view, err := PrepareGitView(root, entries)
	if err != nil {
		t.Fatal(err)
	}
	spec := ContainerSpec{ProjectKey: "test", AgentID: filepath.Base(view), Image: image, Mounts: MountSpec{
		WorkspaceDir: filepath.Join(root, "workspace"), ReposDir: repos, GitViewDir: view, GitRepos: entries,
	}}
	m := &Manager{}
	if err := m.StartContainer(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.RemoveContainer(ctx, spec.Name())
	})
	out, err := m.Exec(ctx, spec.Name(), spec.Mounts.WorkspaceDir,
		"cd /readonly/repos/repo && git log -1 --format=%s && git remote -v && test ! -e "+mirror+"/config", 10*time.Second)
	if err != nil || strings.TrimSpace(out) != "sandbox git history" {
		t.Fatalf("unexpected Git view %q: %v", out, err)
	}
}

func TestValidateWorkspaceWritePath(t *testing.T) {
	if p, err := ValidateWorkspaceWritePath("/workspace/analyze.py"); err != nil || p != "/workspace/analyze.py" {
		t.Fatalf("expected /workspace/analyze.py allowed, got p=%q err=%v", p, err)
	}
	if p, err := ValidateWorkspaceWritePath("scripts/parse.sh"); err != nil || p != "/workspace/scripts/parse.sh" {
		t.Fatalf("expected relative path inside workspace allowed, got p=%q err=%v", p, err)
	}
	for _, forbidden := range []string{"/readonly/repos/backend/main.go", "/workspace/../readonly/kb/a.md", "/etc/hosts"} {
		if _, err := ValidateWorkspaceWritePath(forbidden); !errors.Is(err, ErrWriteOutsideWorkspace) {
			t.Fatalf("expected ErrWriteOutsideWorkspace for %q, got %v", forbidden, err)
		}
	}
}

func TestTruncateOrSpill_UTF8AndLineSafe(t *testing.T) {
	ws := t.TempDir()
	// Chinese multi-byte UTF-8 lines > 16KB
	big := strings.Repeat("2026-11-26 错误日志：订单库存扣减超时，请检查网关状态\n", 600)
	out := TruncateOrSpill(big, ws)
	if !strings.Contains(out, "/workspace/.out/") {
		t.Fatalf("expected spill path in output")
	}
	if !utf8.ValidString(out) {
		t.Fatalf("truncated output must remain valid UTF-8")
	}
	entries, err := os.ReadDir(filepath.Join(ws, ".out"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 spilled file, got entries=%v err=%v", entries, err)
	}
}

func TestExecPreservesDockerFailureOutput(t *testing.T) {
	bin := t.TempDir()
	fake := "#!/bin/sh\nprintf 'partial stdout\\n'\nprintf 'container is not running\\n' >&2\nexit 17\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	m := &Manager{}
	output, err := m.Exec(t.Context(), "test-container", "", "echo hello", 0)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("expected Docker exit 17, got %v", err)
	}
	if !strings.Contains(output, "container is not running") || !strings.Contains(output, "partial stdout") {
		t.Fatalf("missing Docker diagnostic output: %q", output)
	}
}

func TestPrepareWorkspaceSharesLegacyFilesWithSandboxGroup(t *testing.T) {
	workspace := t.TempDir()
	file := filepath.Join(workspace, "script.sh")
	if err := os.WriteFile(file, []byte("echo hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prepareWorkspace(workspace); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(workspace)
	if err != nil || dirInfo.Mode()&(os.ModeSetgid|0o770) != os.ModeSetgid|0o770 {
		t.Fatalf("workspace lacks group inheritance: %v %v", dirInfo, err)
	}
	fileInfo, err := os.Stat(file)
	if err != nil || fileInfo.Mode().Perm()&0o020 == 0 {
		t.Fatalf("existing file lacks group write: %v %v", fileInfo, err)
	}
}

func TestBuildWorkspaceCleanupArgs_UsesHardenedIsolatedContainer(t *testing.T) {
	args, err := BuildWorkspaceCleanupArgs("", "", "/data/workspaces/tkt_1")
	if err != nil {
		t.Fatalf("BuildWorkspaceCleanupArgs failed: %v", err)
	}
	for _, want := range []string{
		"run",
		"--rm",
		"--network=none",
		"--read-only",
		"--user",
		"10001:10001",
		"--group-add",
		"--cpus",
		"--memory",
		"--pids-limit",
		"/data/workspaces/tkt_1:/workspace:rw",
		"niuma-agent-runtime:3.12",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected arg %q in %v", want, args)
		}
	}
	for _, arg := range args {
		if strings.Contains(arg, "/readonly") {
			t.Fatalf("cleanup container must not mount /readonly: %v", args)
		}
	}
}

func TestClearWorkspace_RejectsSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	m := &Manager{}
	if err := m.ClearWorkspace(t.Context(), link); err == nil {
		t.Fatalf("expected symlink workspace to be rejected")
	}
}
