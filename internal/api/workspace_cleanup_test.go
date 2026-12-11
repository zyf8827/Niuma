package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/sandbox"
	"niuma/internal/store"
)

func workspaceCleanupServer(t *testing.T) (*Server, store.Store, string) {
	t.Helper()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	root := filepath.Join(cfg.Storage.DataDir, "workspaces")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemoryStore()
	return NewServer(cfg, st, nil, nil, nil, nil, nil), st, root
}

func seedWorkspace(t *testing.T, root, name string) {
	t.Helper()
	dir := filepath.Join(root, name, ".media")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "frame.txt"), []byte("frame"), 0o640); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupTicketWorkspaces_RemovesClosedAndMissingTickets(t *testing.T) {
	s, st, root := workspaceCleanupServer(t)
	if err := st.CreateTicket(t.Context(), &domain.Ticket{ID: "tkt_closed", Number: "TJ-1", Status: domain.TicketStatusClosed}); err != nil {
		t.Fatal(err)
	}
	seedWorkspace(t, root, "tkt_closed")
	seedWorkspace(t, root, "tkt_gone")

	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	for _, name := range []string{"tkt_closed", "tkt_gone"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("workspace %s is still present: %v", name, err)
		}
	}
}

func TestCleanupTicketWorkspaces_KeepsOpenTicketsAndOtherWorkspaces(t *testing.T) {
	s, st, root := workspaceCleanupServer(t)
	if err := st.CreateTicket(t.Context(), &domain.Ticket{ID: "tkt_open", Number: "TJ-2", Status: domain.TicketStatusInvestigating}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tkt_open", "release-review-prj_1", "kbimp_1"} {
		seedWorkspace(t, root, name)
	}

	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	for _, name := range []string{"tkt_open", "release-review-prj_1", "kbimp_1"} {
		raw, err := os.ReadFile(filepath.Join(root, name, ".media", "frame.txt"))
		if err != nil || string(raw) != "frame" {
			t.Fatalf("workspace %s was touched: %q, %v", name, raw, err)
		}
	}
}

func TestCleanupTicketWorkspaces_RemovesWorkspaceOfExpiredTicket(t *testing.T) {
	s, st, root := workspaceCleanupServer(t)
	// 400 days old with the default 180-day window; a ticket without timestamps never expires.
	tickets := []*domain.Ticket{
		{ID: "tkt_stale", Number: "TJ-8", Status: domain.TicketStatusEscalated, LastActivityAt: time.Now().UTC().AddDate(0, 0, -400)},
		{ID: "tkt_active", Number: "TJ-9", Status: domain.TicketStatusEscalated, LastActivityAt: time.Now().UTC()},
		{ID: "tkt_undated", Number: "TJ-10", Status: domain.TicketStatusInvestigating},
	}
	for _, tk := range tickets {
		if err := st.CreateTicket(t.Context(), tk); err != nil {
			t.Fatal(err)
		}
		seedWorkspace(t, root, tk.ID)
	}

	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tkt_stale")); !os.IsNotExist(err) {
		t.Fatalf("workspace of the expired ticket is still present: %v", err)
	}
	for _, name := range []string{"tkt_active", "tkt_undated"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("workspace %s was removed: %v", name, err)
		}
	}
}

func TestCleanupTicketWorkspaces_SkipsWorkspaceHeldByRun(t *testing.T) {
	s, st, root := workspaceCleanupServer(t)
	if err := st.CreateTicket(t.Context(), &domain.Ticket{ID: "tkt_reopened", Number: "TJ-3", Status: domain.TicketStatusClosed}); err != nil {
		t.Fatal(err)
	}
	seedWorkspace(t, root, "tkt_reopened")
	if !s.claimTicketWorkspace("tkt_reopened") {
		t.Fatal("workspace could not be reserved")
	}

	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tkt_reopened")); err != nil {
		t.Fatalf("workspace in use was removed: %v", err)
	}

	s.releaseTicketWorkspace("tkt_reopened")
	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("second cleanup failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tkt_reopened")); !os.IsNotExist(err) {
		t.Fatalf("workspace is still present after it was released: %v", err)
	}
}

func TestCleanupTicketWorkspaces_ToleratesMissingDirectory(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, store.NewMemoryStore(), nil, nil, nil, nil, nil)

	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("cleanup without a workspaces directory failed: %v", err)
	}
}

func TestCleanupTicketWorkspaces_FallsBackToSandboxOnPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permission bits")
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	root := filepath.Join(cfg.Storage.DataDir, "workspaces")
	lockedDir := filepath.Join(root, "tkt_locked", "dlog", "desktop-crash")
	if err := os.MkdirAll(lockedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockedDir, "crash.log"), []byte("boom"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockedDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(lockedDir, 0o700)
	})

	bin := t.TempDir()
	fakeDocker := `#!/bin/sh
set -eu
ws=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-v" ]; then
    shift
    case "$1" in
      *:/workspace:rw) ws="${1%:/workspace:rw}" ;;
    esac
  fi
  shift
done
[ -n "$ws" ] || exit 2
chmod -R u+rwX "$ws"
find "$ws" -mindepth 1 -delete
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fakeDocker), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	st := store.NewMemoryStore()
	if err := st.CreateTicket(t.Context(), &domain.Ticket{ID: "tkt_locked", Number: "TJ-4", Status: domain.TicketStatusClosed}); err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, nil, nil, nil, sandbox.NewManager(cfg.Sandbox), nil)

	if err := s.CleanupTicketWorkspaces(t.Context()); err != nil {
		t.Fatalf("cleanup with sandbox fallback failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tkt_locked")); !os.IsNotExist(err) {
		t.Fatalf("locked workspace is still present: %v", err)
	}
}
