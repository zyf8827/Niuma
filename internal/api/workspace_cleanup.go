package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"niuma/internal/domain"
	"niuma/internal/store"
)

// CleanupTicketWorkspaces removes the sandbox workspace of closed tickets and of tickets that no
// longer exist. It holds what the ticket agent downloaded or extracted while investigating; the
// published evidence is in the timeline, and a reopened ticket starts from an empty workspace.
// Release reviews and knowledge imports use workspaces of their own and clean up after themselves.
func (s *Server) CleanupTicketWorkspaces(ctx context.Context) error {
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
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
		tk, err := s.store.GetTicket(ctx, ticketID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		if err == nil && tk.Status != domain.TicketStatusClosed {
			continue
		}
		// A run of the ticket, or an earlier pass still removing the directory, holds the workspace.
		if !s.claimTicketWorkspace(ticketID) {
			continue
		}
		err = os.RemoveAll(filepath.Join(root, ticketID))
		s.releaseTicketWorkspace(ticketID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	if removed > 0 && s.logger != nil {
		s.logger.Info("removed workspaces of closed tickets", "count", removed)
	}
	return errors.Join(errs...)
}
