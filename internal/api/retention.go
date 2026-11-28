package api

import (
	"context"
	"time"
)

// agentEventsRetentionDefault applies when the admin sets the retention window to zero
// or a negative value, matching the config default.
const agentEventsRetentionDefault = 180

// CleanupAgentEvents deletes run detail events (model/tool traces) older than the
// configured retention window. Agent runs themselves are kept so usage rollups and
// ticket timelines still resolve.
func (s *Server) CleanupAgentEvents(ctx context.Context) error {
	s.cfgMu.RLock()
	days := s.cfg.Retention.AgentEventsDays
	s.cfgMu.RUnlock()
	if days <= 0 {
		days = agentEventsRetentionDefault
	}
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
