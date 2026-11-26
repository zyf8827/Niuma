package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildRunArgs_HardenedSecurityFlags(t *testing.T) {
	args := BuildRunArgs(ContainerSpec{
		ProjectKey:   "ERP",
		TicketNumber: "ERP-102",
		Mounts: MountSpec{
			ReposDir:     "/data/wt/ERP-102",
			AttachDir:    "/data/att/ERP-102",
			KBDir:        "/data/kb/ERP",
			WorkspaceDir: "/data/ws/ERP-102",
		},
	})
	for _, want := range []string{"--network=none", "--read-only", "10001:10001", "/data/wt/ERP-102:/repos:ro", "/data/ws/ERP-102:/workspace:rw"} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected hardened arg %q in %v", want, args)
		}
	}
}

func TestTruncateOrSpill(t *testing.T) {
	ws := t.TempDir()
	big := strings.Repeat("log line error timeout\n", 2000) // ~46KB
	out := TruncateOrSpill(big, ws)
	if !strings.Contains(out, "/workspace/.out/") {
		t.Fatalf("expected spill path in output, got len=%d", len(out))
	}
	entries, err := os.ReadDir(filepath.Join(ws, ".out"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 spilled file, got entries=%v err=%v", entries, err)
	}
}
