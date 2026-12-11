package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func attachmentCleanupServer(t *testing.T) (*Server, store.Store, string) {
	t.Helper()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	st := store.NewMemoryStore()
	return NewServer(cfg, st, nil, nil, nil, nil, nil), st, cfg.Storage.DataDir
}

func createTicketLastActive(t *testing.T, st store.Store, id, number string, status domain.TicketStatus, lastActive time.Time) {
	t.Helper()
	if err := st.CreateTicket(t.Context(), &domain.Ticket{ID: id, Number: number, Status: status, LastActivityAt: lastActive}); err != nil {
		t.Fatal(err)
	}
}

// seedAttachments fills one ticket's attachment directory with a file of each kind.
func seedAttachments(t *testing.T, dataDir, ticketID string) {
	t.Helper()
	for rel, body := range map[string]string{
		"tech_assist/app.log":      "log",
		"tech_assist/shot.PNG":     "png",
		"tech_assist/dump.zip":     "zip",
		"symptom_images/img_1.jpg": "jpg",
		".retracted/wrong.pdf":     "pdf",
		".msg_files.json":          `{}`,
	} {
		path := filepath.Join(dataDir, "attachments", ticketID, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func attachmentExists(dataDir, ticketID, rel string) bool {
	_, err := os.Stat(filepath.Join(dataDir, "attachments", ticketID, filepath.FromSlash(rel)))
	return err == nil
}

func TestCleanupExpiredAttachments_RemovesNonImagesOfExpiredTicket(t *testing.T) {
	s, st, dataDir := attachmentCleanupServer(t)
	createTicketLastActive(t, st, "tkt_old", "TJ-1", domain.TicketStatusEscalated, time.Now().UTC().AddDate(0, 0, -400))
	seedAttachments(t, dataDir, "tkt_old")

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	for _, rel := range []string{"tech_assist/app.log", "tech_assist/dump.zip", ".retracted/wrong.pdf"} {
		if attachmentExists(dataDir, "tkt_old", rel) {
			t.Fatalf("%s is still present", rel)
		}
	}
}

func TestCleanupExpiredAttachments_KeepsImagesAndBookkeeping(t *testing.T) {
	s, st, dataDir := attachmentCleanupServer(t)
	createTicketLastActive(t, st, "tkt_old", "TJ-1", domain.TicketStatusClosed, time.Now().UTC().AddDate(0, 0, -400))
	seedAttachments(t, dataDir, "tkt_old")

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	for _, rel := range []string{"tech_assist/shot.PNG", "symptom_images/img_1.jpg", ".msg_files.json"} {
		if !attachmentExists(dataDir, "tkt_old", rel) {
			t.Fatalf("%s was removed", rel)
		}
	}
}

func TestCleanupExpiredAttachments_KeepsTicketsInsideRetentionWindow(t *testing.T) {
	s, st, dataDir := attachmentCleanupServer(t)
	// 30 days old with the default 180-day window, and a ticket without timestamps.
	createTicketLastActive(t, st, "tkt_recent", "TJ-1", domain.TicketStatusEscalated, time.Now().UTC().AddDate(0, 0, -30))
	createTicketLastActive(t, st, "tkt_undated", "TJ-2", domain.TicketStatusClosed, time.Time{})
	seedAttachments(t, dataDir, "tkt_recent")
	seedAttachments(t, dataDir, "tkt_undated")

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	for _, id := range []string{"tkt_recent", "tkt_undated"} {
		for _, rel := range []string{"tech_assist/app.log", "tech_assist/dump.zip", ".retracted/wrong.pdf"} {
			if !attachmentExists(dataDir, id, rel) {
				t.Fatalf("%s of %s was removed", rel, id)
			}
		}
		if attachmentExists(dataDir, id, ".expired.json") {
			t.Fatalf("%s got an expired record without expired attachments", id)
		}
	}
}

func TestCleanupExpiredAttachments_RemovesNonImagesOfMissingTicket(t *testing.T) {
	s, _, dataDir := attachmentCleanupServer(t)
	seedAttachments(t, dataDir, "tkt_gone")

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if attachmentExists(dataDir, "tkt_gone", "tech_assist/app.log") {
		t.Fatal("app.log of the missing ticket is still present")
	}
	if !attachmentExists(dataDir, "tkt_gone", "tech_assist/shot.PNG") {
		t.Fatal("image of the missing ticket was removed")
	}
}

func TestCleanupExpiredAttachments_RecordsExpiredFiles(t *testing.T) {
	s, st, dataDir := attachmentCleanupServer(t)
	createTicketLastActive(t, st, "tkt_old", "TJ-1", domain.TicketStatusClosed, time.Now().UTC().AddDate(0, 0, -400))
	seedAttachments(t, dataDir, "tkt_old")

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	// Only files under tech_assist/ are listed on the ticket page, so only they are recorded.
	raw, err := os.ReadFile(filepath.Join(dataDir, "attachments", "tkt_old", expiredAttachmentsFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"app.log":3,"dump.zip":3}`; string(raw) != want {
		t.Fatalf("expired record = %q, want %s", raw, want)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "attachments", "tkt_old", expiredAttachmentsFile+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temporary record is still present: %v", err)
	}
}

func TestCleanupExpiredAttachments_RepeatsWithoutFurtherChanges(t *testing.T) {
	s, st, dataDir := attachmentCleanupServer(t)
	createTicketLastActive(t, st, "tkt_old", "TJ-1", domain.TicketStatusClosed, time.Now().UTC().AddDate(0, 0, -400))
	seedAttachments(t, dataDir, "tkt_old")
	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("first cleanup failed: %v", err)
	}
	record := filepath.Join(dataDir, "attachments", "tkt_old", expiredAttachmentsFile)
	before, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(record)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("second cleanup failed: %v", err)
	}
	after, err := os.ReadFile(record)
	if err != nil || string(after) != string(before) {
		t.Fatalf("expired record changed on the second pass: %q, %v", after, err)
	}
	if again, err := os.Stat(record); err != nil || !again.ModTime().Equal(info.ModTime()) {
		t.Fatalf("expired record was rewritten on the second pass: %v", err)
	}
}

func TestCleanupExpiredAttachments_ToleratesMissingDirectory(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, store.NewMemoryStore(), nil, nil, nil, nil, nil)

	if err := s.CleanupExpiredAttachments(t.Context()); err != nil {
		t.Fatalf("cleanup without an attachments directory failed: %v", err)
	}
}
