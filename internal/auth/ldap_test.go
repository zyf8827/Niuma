package auth

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestLDAPLogin_ProtectsSameNameLocalAccount(t *testing.T) {
	urls := strings.Fields(os.Getenv("NIUMA_TEST_LDAP_URLS"))
	if len(urls) == 0 {
		t.Skip("NIUMA_TEST_LDAP_URLS is unset")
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
			BaseDN: os.Getenv("NIUMA_TEST_LDAP_BASE_DN"), BindDN: os.Getenv("NIUMA_TEST_LDAP_BIND_DN"),
			BindPassword: os.Getenv("NIUMA_TEST_LDAP_BIND_PASSWORD"),
		}
		if _, _, err := svc.LoginLDAP(ctx, cfg, "admin", "invalid"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("invalid directory credentials: %v", err)
		}
		u, token, err := svc.LoginLDAP(ctx, cfg, "admin", os.Getenv("NIUMA_TEST_LDAP_USER_PASSWORD"))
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

func TestLDAP_TransportUsesPlaintextOnlyWhenEnabled(t *testing.T) {
	check := func(t *testing.T, plaintext bool, want ber.Tag) {
		t.Helper()
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() {
			done <- TestLDAP(t.Context(), config.LDAPConfig{
				URL: "ldap://" + listener.Addr().String(), AllowPlaintext: plaintext,
				BindDN: "cn=service", BindPassword: "fake-test-password",
			})
		}()
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		packet, err := ber.ReadPacket(conn)
		if err != nil {
			t.Fatal(err)
		}
		if len(packet.Children) < 2 || packet.Children[1].Tag != want {
			t.Fatalf("unexpected LDAP request, want application tag %d", want)
		}
		conn.Close()
		if err := <-done; !errors.Is(err, ErrLDAPUnavailable) {
			t.Fatalf("unexpected error after server disconnect: %v", err)
		}
	}
	t.Run("default starts TLS", func(t *testing.T) { check(t, false, ldap.ApplicationExtendedRequest) })
	t.Run("explicit plaintext binds directly", func(t *testing.T) { check(t, true, ldap.ApplicationBindRequest) })
}
