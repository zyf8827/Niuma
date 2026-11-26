package api

import (
	"strings"

	"mendora/internal/config"
)

func (s *Server) publicBaseURL() string {
	if s == nil || s.cfg == nil {
		return ""
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return config.EffectivePublicBaseURL(s.cfg.Server.Addr, s.cfg.Server.PublicBaseURL)
}

// appendPublicTicketLink adds a markdown ticket link when the public origin is set.
// An empty origin leaves the message unchanged instead of emitting a relative path.
func appendPublicTicketLink(md, publicBase, ticketID string) string {
	url := config.PublicTicketURL(publicBase, ticketID)
	if url == "" || strings.Contains(md, url) {
		return md
	}
	return strings.TrimRight(md, "\n") + "\n\n[查看工单](" + url + ")"
}
