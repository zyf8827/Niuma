package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"niuma/internal/domain"
	"niuma/internal/store"
)

// CleanupTicketWorkspaces removes the sandbox workspace of closed tickets, of tickets past the
// retention window and of tickets that no longer exist. It holds what the ticket agent downloaded
// or extracted while investigating; the published evidence is in the timeline, and a reopened
// ticket starts from an empty workspace.
// Release reviews and knowledge imports use workspaces of their own and clean up after themselves.
func (s *Server) CleanupTicketWorkspaces(ctx context.Context) error {
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays())
	root := filepath.Join(dataDir, "workspaces")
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
		// Reserve the workspace before checking ticket state so a ticket reopened and updated
		// between GetTicket and removal cannot have its fresh workspace deleted.
		if !s.claimTicketWorkspace(ticketID) {
			continue
		}
		didRemove, err := func() (bool, error) {
			defer s.releaseTicketWorkspace(ticketID)
			tk, err := s.store.GetTicket(ctx, ticketID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return false, err
			}
			if err == nil && tk.Status != domain.TicketStatusClosed && !ticketExpired(tk, cutoff) {
				return false, nil
			}
			if err := s.removeTicketWorkspace(ctx, filepath.Join(root, ticketID)); err != nil {
				return false, err
			}
			return true, nil
		}()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if didRemove {
			removed++
		}
	}
	if removed > 0 && s.logger != nil {
		s.logger.Info("removed workspaces of closed and expired tickets", "count", removed)
	}
	return errors.Join(errs...)
}

func (s *Server) removeTicketWorkspace(ctx context.Context, dir string) error {
	err := os.RemoveAll(dir)
	if err == nil || !errors.Is(err, os.ErrPermission) || s.sandbox == nil {
		return err
	}
	if clearErr := s.sandbox.ClearWorkspace(ctx, dir); clearErr != nil {
		return errors.Join(err, clearErr)
	}
	return os.RemoveAll(dir)
}
