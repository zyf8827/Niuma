package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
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

func withLDAP(ctx context.Context, cfg config.LDAPConfig, use func(*ldap.Conn) error) error {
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
		return fmt.Errorf("%w: 无法连接 LDAP 服务器，请检查地址、端口和网络", ErrLDAPUnavailable)
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := raw.SetDeadline(deadline); err != nil {
		return fmt.Errorf("%w: 无法设置 LDAP 连接超时", ErrLDAPUnavailable)
	}
	tlsConfig := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	conn := raw
	if u.Scheme == "ldaps" {
		secure := tls.Client(raw, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("%w: LDAP TLS 握手失败，请检查端口、证书主机名和受信任的 CA", ErrLDAPUnavailable)
		}
		conn = secure
	}
	client := ldap.NewConn(conn, u.Scheme == "ldaps")
	client.Start()
	defer client.Close()
	if u.Scheme == "ldap" && !cfg.AllowPlaintext && client.StartTLS(tlsConfig) != nil {
		return fmt.Errorf("%w: LDAP StartTLS 失败，请检查服务器是否支持 StartTLS、证书主机名和受信任的 CA", ErrLDAPUnavailable)
	}
	if err := client.Bind(cfg.BindDN, cfg.BindPassword); err != nil {
		return fmt.Errorf("%w: LDAP 服务账号绑定失败，请检查绑定账号和密码", ErrLDAPUnavailable)
	}
	return use(client)
}

// TestLDAP verifies access to the configured search base with the service account.
func TestLDAP(ctx context.Context, cfg config.LDAPConfig) error {
	return withLDAP(ctx, cfg, func(client *ldap.Conn) error {
		result, err := client.Search(ldap.NewSearchRequest(cfg.BaseDN, ldap.ScopeBaseObject,
			ldap.NeverDerefAliases, 1, 5, false, "(objectClass=*)", []string{"1.1"}, nil))
		if err != nil || len(result.Entries) != 1 {
			return errors.New("LDAP 搜索 Base DN 失败，请检查目录路径和服务账号权限")
		}
		return nil
	})
}

func authenticateLDAP(ctx context.Context, cfg config.LDAPConfig, username, password string) (*ldap.Entry, error) {
	var entry *ldap.Entry
	err := withLDAP(ctx, cfg, func(client *ldap.Conn) error {
		search := ldap.NewSearchRequest(cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 5, false,
			"("+cfg.UserAttribute+"="+ldap.EscapeFilter(username)+")", []string{cfg.UserAttribute, "displayName"}, nil)
		result, err := client.Search(search)
		if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
			return store.ErrNotFound
		}
		if err != nil {
			return ErrLDAPUnavailable
		}
		if len(result.Entries) != 1 || result.Entries[0].DN == "" {
			return store.ErrNotFound
		}
		entry = result.Entries[0]
		if err := client.Bind(entry.DN, password); err != nil {
			if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
				return store.ErrNotFound
			}
			return ErrLDAPUnavailable
		}
		return nil
	})
	return entry, err
}
