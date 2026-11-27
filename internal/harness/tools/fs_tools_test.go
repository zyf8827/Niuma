package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mendora/internal/harness/sandbox"
	"mendora/internal/harness/tool"
)

func TestStandardToolset_ReadWriteEditBoundaryAndRepair(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	repos := filepath.Join(root, "repos")
	_ = os.MkdirAll(ws, 0o755)
	_ = os.MkdirAll(repos, 0o755)
	_ = os.WriteFile(filepath.Join(repos, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)

	bridge := NewFSBridge(sandbox.MountSpec{WorkspaceDir: ws, ReposDir: repos}, "", nil)
	reg := tool.NewRegistry(StandardToolset(bridge)...)
	ctx := context.Background()

	// 1. Read from /readonly/repos works
	res, _ := reg.Execute(ctx, "read", json.RawMessage(`{"path":"/readonly/repos/main.go"}`), nil)
	if res.IsError || !strings.Contains(res.Output, "package main") {
		t.Fatalf("expected read from /readonly/repos to succeed, got %+v", res)
	}

	// 2. Write to /readonly/repos is strictly forbidden
	res, _ = reg.Execute(ctx, "write", json.RawMessage(`{"path":"/readonly/repos/main.go","content":"hacked"}`), nil)
	if !res.IsError {
		t.Fatalf("expected write to /readonly/repos to fail")
	}

	// 3. Write to /workspace works (with CRLF + BOM)
	res, _ = reg.Execute(ctx, "write", json.RawMessage(`{"path":"script.py","content":"\ufeffa = 1\r\nb = 2\r\n"}`), nil)
	if res.IsError {
		t.Fatalf("expected write to /workspace/script.py to succeed, got %+v", res)
	}

	// 4. Edit with legacy top-level oldText/newText (pi prepareEditArguments repair) preserves BOM & CRLF
	res, _ = reg.Execute(ctx, "edit", json.RawMessage(`{"path":"/workspace/script.py","oldText":"b = 2","newText":"b = 42"}`), nil)
	if res.IsError {
		t.Fatalf("expected repaired edit to succeed, got %+v", res)
	}
	after, _ := os.ReadFile(filepath.Join(ws, "script.py"))
	if string(after) != "\ufeffa = 1\r\nb = 42\r\n" {
		t.Fatalf("expected BOM and CRLF preserved, got %q", string(after))
	}

	// 5. Bash executes in /workspace and reports non-zero exit code clearly
	res, _ = reg.Execute(ctx, "bash", json.RawMessage(`{"command":"echo ok && exit 2"}`), nil)
	if !res.IsError || !strings.Contains(res.Output, "exited with code 2") {
		t.Fatalf("expected bash non-zero exit error, got %+v", res)
	}
}

func TestWriteRejectsWorkspaceSymlinkEscape(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workspace, "link")); err != nil {
		t.Fatal(err)
	}
	bridge := NewFSBridge(sandbox.MountSpec{WorkspaceDir: workspace}, "", nil)
	result, err := (&WriteTool{bridge: bridge}).Run(t.Context(), json.RawMessage(`{"path":"link","content":"changed"}`), nil)
	if err != nil || !result.IsError {
		t.Fatalf("expected symlink to be blocked: %+v %v", result, err)
	}
	got, err := os.ReadFile(outside)
	if err != nil || string(got) != "unchanged" {
		t.Fatalf("outside file changed: %q %v", got, err)
	}
}
