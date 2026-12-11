package api

import (
	"context"
	"time"

	"niuma/internal/domain"
)

// agentEventsRetentionDefault applies when the admin sets the retention window to zero
// or a negative value, matching the config default.
const agentEventsRetentionDefault = 180

// retentionDays returns the retention window in days. Run detail events, ticket workspaces
// and non-image ticket attachments all expire on it.
func (s *Server) retentionDays() int {
	s.cfgMu.RLock()
	days := s.cfg.Retention.AgentEventsDays
	s.cfgMu.RUnlock()
	if days <= 0 {
		days = agentEventsRetentionDefault
	}
	return days
}

// ticketExpired reports whether a ticket has had no update since the cutoff. A ticket
// without timestamps is never treated as expired.
func ticketExpired(tk *domain.Ticket, cutoff time.Time) bool {
	last := ticketLastUpdatedAt(tk, nil)
	return !last.IsZero() && last.Before(cutoff)
}

// CleanupAgentEvents deletes run detail events (model/tool traces) older than the
// configured retention window. Agent runs themselves are kept so usage rollups and
// ticket timelines still resolve.
func (s *Server) CleanupAgentEvents(ctx context.Context) error {
	days := s.retentionDays()
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	n, err := s.store.DeleteAgentEventsBefore(ctx, cutoff)
	if err != nil {
		return err
	}
	if n > 0 {
		s.logger.Info("removed expired agent events", "count", n, "retention_days", days)
	}
	return nil
}
