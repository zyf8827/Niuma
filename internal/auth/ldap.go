package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"

	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

var ErrLDAPUnavailable = errors.New("LDAP authentication unavailable")

func (s *Service) LoginLDAP(ctx context.Context, cfg config.LDAPConfig, username, password string) (*domain.User, string, error) {
	if !cfg.Enabled || cfg.Validate() != nil {
		return nil, "", ErrLDAPUnavailable
	}
	if strings.TrimSpace(username) == "" || password == "" {
		return nil, "", store.ErrNotFound
	}
	entry, err := authenticateLDAP(ctx, cfg, username, password)
	if err != nil {
		return nil, "", err
	}
	canonical := entry.GetEqualFoldAttributeValue(cfg.UserAttribute)
	if canonical == "" {
		return nil, "", store.ErrNotFound
	}
	name := entry.GetEqualFoldAttributeValue("displayName")
	if name == "" {
		name = canonical
	}
	now := time.Now().UTC()
	u, err := s.store.GetOrCreateLDAPUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: canonical, DisplayName: name,
		AuthSource: domain.AuthLDAP, Role: domain.RoleEngineer, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		return nil, "", ErrLDAPUnavailable
	}
	if !u.Active {
		return nil, "", store.ErrNotFound
	}
	return u, s.newSession(u), nil
}

func authenticateLDAP(ctx context.Context, cfg config.LDAPConfig, username, password string) (*ldap.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	u, _ := url.Parse(cfg.URL)
	port := u.Port()
	if port == "" {
		port = "389"
		if u.Scheme == "ldaps" {
			port = "636"
		}
	}
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return nil, ErrLDAPUnavailable
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := raw.SetDeadline(deadline); err != nil {
		return nil, ErrLDAPUnavailable
	}
	tlsConfig := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	conn := raw
	if u.Scheme == "ldaps" {
		secure := tls.Client(raw, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return nil, ErrLDAPUnavailable
		}
		conn = secure
	}
	client := ldap.NewConn(conn, u.Scheme == "ldaps")
	client.Start()
	defer client.Close()
	if u.Scheme == "ldap" && client.StartTLS(tlsConfig) != nil {
		return nil, ErrLDAPUnavailable
	}
	if err := client.Bind(cfg.BindDN, cfg.BindPassword); err != nil {
		return nil, ErrLDAPUnavailable
	}
	search := ldap.NewSearchRequest(cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 5, false,
		"("+cfg.UserAttribute+"="+ldap.EscapeFilter(username)+")", []string{cfg.UserAttribute, "displayName"}, nil)
	result, err := client.Search(search)
	if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, ErrLDAPUnavailable
	}
	if len(result.Entries) != 1 || result.Entries[0].DN == "" {
		return nil, store.ErrNotFound
	}
	entry := result.Entries[0]
	if err := client.Bind(entry.DN, password); err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			return nil, store.ErrNotFound
		}
		return nil, ErrLDAPUnavailable
	}
	return entry, nil
}
