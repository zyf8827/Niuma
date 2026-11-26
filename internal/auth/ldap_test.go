package auth

import (
	"errors"
	"os"
	"strings"
	"testing"

	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestLDAPLogin_ProtectsSameNameLocalAccount(t *testing.T) {
	urls := strings.Fields(os.Getenv("MENDORA_TEST_LDAP_URLS"))
	if len(urls) == 0 {
		t.Skip("MENDORA_TEST_LDAP_URLS is unset")
	}

	st := store.NewMemoryStore()
	hash, err := HashPassword("local-test-password")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	admin := &domain.User{ID: "local", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, admin); err != nil {
		t.Fatal(err)
	}
	svc := NewService(st)
	var ldapID string
	for _, url := range urls {
		cfg := config.LDAPConfig{
			Enabled: true, URL: url, UserAttribute: "uid",
			BaseDN: os.Getenv("MENDORA_TEST_LDAP_BASE_DN"), BindDN: os.Getenv("MENDORA_TEST_LDAP_BIND_DN"),
			BindPassword: os.Getenv("MENDORA_TEST_LDAP_BIND_PASSWORD"),
		}
		if _, _, err := svc.LoginLDAP(ctx, cfg, "admin", "invalid"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("invalid directory credentials: %v", err)
		}
		u, token, err := svc.LoginLDAP(ctx, cfg, "admin", os.Getenv("MENDORA_TEST_LDAP_USER_PASSWORD"))
		if err != nil || u.ID == admin.ID || u.AuthSource != domain.AuthLDAP || u.Role != domain.RoleEngineer || u.PasswordHash != "" {
			t.Fatalf("LDAP authentication did not produce an independent ordinary account: %v", err)
		}
		if sessionUser, ok := svc.Resolve(ctx, token); !ok || sessionUser.ID != u.ID {
			t.Fatal("LDAP session did not identify the directory user")
		}
		if ldapID != "" && ldapID != u.ID {
			t.Fatal("LDAP user identity changed between transport methods")
		}
		ldapID = u.ID
	}
	local, _, err := svc.Login(ctx, "admin", "local-test-password")
	if err != nil || local.ID != admin.ID || local.Role != domain.RoleSuperAdmin {
		t.Fatalf("local authentication changed: %v", err)
	}
}
