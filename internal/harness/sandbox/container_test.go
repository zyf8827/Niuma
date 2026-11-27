package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
