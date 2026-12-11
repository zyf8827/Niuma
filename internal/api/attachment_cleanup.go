package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"niuma/internal/store"
	"niuma/internal/ticket"
)

// expiredAttachmentsFile records, inside a ticket's attachment directory, the files the
// retention cleanup deleted, so the ticket page can still list them as expired.
const expiredAttachmentsFile = ".expired.json"

// CleanupExpiredAttachments deletes the non-image attachments of tickets past the retention
// window and of tickets that no longer exist. Images stay, and so do the copies in
// symptom_images, which the ticket preview is built from.
func (s *Server) CleanupExpiredAttachments(ctx context.Context) error {
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays())
	root := filepath.Join(dataDir, "attachments")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	removed := 0
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		ticketID := entry.Name()
		if !strings.HasPrefix(ticketID, "tkt_") {
			continue
		}
		tk, err := s.store.GetTicket(ctx, ticketID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		if err == nil && !ticketExpired(tk, cutoff) {
			continue
		}
		n, err := removeExpiredAttachments(dataDir, ticketID)
		if err != nil {
			errs = append(errs, err)
		}
		removed += n
	}
	if removed > 0 && s.logger != nil {
		s.logger.Info("removed expired ticket attachments", "count", removed)
	}
	return errors.Join(errs...)
}

// removeExpiredAttachments deletes every non-image attachment of one ticket and returns how
// many files it removed. Hidden files are bookkeeping and stay, like the symptom image copies.
func removeExpiredAttachments(dataDir, ticketID string) (int, error) {
	root, err := openTicketAttachmentRoot(dataDir, ticketID)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer root.Close()
	expired := loadExpiredAttachments(root)
	removed, recorded := 0, false
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case path == ".":
			return nil
		case d.IsDir():
			if d.Name() == ticket.SymptomImagesDir {
				return fs.SkipDir
			}
			return nil
		case !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") || !validSinglePathName(d.Name()):
			return nil
		case techAssistPreview(d.Name()) == "image":
			return nil
		}
		info, err := d.Info()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := root.Remove(path); err != nil {
			return err
		}
		removed++
		if filepath.Dir(path) == "tech_assist" {
			expired[d.Name()] = info.Size()
			recorded = true
		}
		return nil
	})
	if !recorded {
		return removed, err
	}
	return removed, errors.Join(err, saveExpiredAttachments(root, expired))
}

func loadExpiredAttachments(root *os.Root) map[string]int64 {
	expired := map[string]int64{}
	raw, err := fs.ReadFile(root.FS(), expiredAttachmentsFile)
	if err != nil {
		return expired
	}
	_ = json.Unmarshal(raw, &expired)
	return expired
}

// saveExpiredAttachments replaces the record in place, so a crash never leaves it half written.
func saveExpiredAttachments(root *os.Root, expired map[string]int64) error {
	raw, err := json.Marshal(expired)
	if err != nil {
		return err
	}
	const pending = expiredAttachmentsFile + ".tmp"
	f, err := root.OpenFile(pending, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return root.Rename(pending, expiredAttachmentsFile)
}
