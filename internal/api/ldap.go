package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"niuma/internal/config"
)

func (s *Server) handleLoginOptions(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.RLock()
	ldap, devSeed := s.cfg.LDAP, s.cfg.Server.DevSeed
	s.cfgMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]bool{
		"ldap_enabled": ldap.Enabled && ldap.Validate() == nil,
		"dev_seed":     devSeed,
	})
}

func (s *Server) handleGetLDAP(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.RLock()
	cfg := s.cfg.LDAP
	s.cfgMu.RUnlock()
	writeLDAPConfig(w, cfg)
}

func (s *Server) handleUpdateLDAP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		config.LDAPConfig
		Password string `json:"bind_password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "LDAP 设置格式有误")
		return
	}

	cfg := body.LDAPConfig
	cfg.URL = strings.TrimSpace(cfg.URL)
	cfg.BaseDN = strings.TrimSpace(cfg.BaseDN)
	cfg.BindDN = strings.TrimSpace(cfg.BindDN)
	cfg.UserAttribute = strings.TrimSpace(cfg.UserAttribute)
	if cfg.UserAttribute == "" {
		cfg.UserAttribute = "uid"
	}
	s.cfgMu.Lock()
	cfg.BindPassword = body.Password
	previous := s.cfg.LDAP
	if cfg.BindPassword == "" && cfg.URL == previous.URL && cfg.BindDN == previous.BindDN {
		cfg.BindPassword = previous.BindPassword
	}
	if err := cfg.Validate(); err != nil {
		s.cfgMu.Unlock()
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.cfg.LDAP = cfg
	persistErr := config.SaveRuntimeConfig(s.cfg.Storage.DataDir, s.cfg)
	s.cfgMu.Unlock()
	if persistErr != nil {
		s.logger.Warn("persist ldap settings failed", "error", persistErr)
	}
	writeLDAPConfig(w, cfg)
}

func writeLDAPConfig(w http.ResponseWriter, cfg config.LDAPConfig) {
	writeJSON(w, http.StatusOK, struct {
		config.LDAPConfig
		HasBindPassword bool `json:"has_bind_password"`
	}{cfg, cfg.BindPassword != ""})
}
