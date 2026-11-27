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

func appendPublicTicketLink(md, url string) string {
	if url == "" || strings.Contains(md, url) {
		return md
	}
	return strings.TrimRight(md, "\n") + "\n\n[查看工单](" + url + ")"
}
