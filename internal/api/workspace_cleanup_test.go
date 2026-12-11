package api

import (
	"os"
	"path/filepath"
	"testing"

	"niuma/internal/config"
	"niuma/internal/domain"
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
