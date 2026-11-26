package store

import (
	"os"
	"testing"
	"time"

	"mendora/internal/domain"
)

func TestLDAPIdentity_Memory(t *testing.T) {
	checkLDAPIdentity(t, NewMemoryStore())
}

func TestLDAPIdentity_Postgres(t *testing.T) {
	url := os.Getenv("MENDORA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MENDORA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkLDAPIdentity(t, st)
}

func checkLDAPIdentity(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	username := domain.NewID("username")
	local := &domain.User{ID: domain.NewID("usr"), Username: username, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateUser(ctx, local); err != nil {
		t.Fatal(err)
	}
	candidate := *local
	candidate.ID = domain.NewID("usr")
	user, err := st.GetOrCreateLDAPUser(ctx, &candidate)
	if err != nil || user.ID == local.ID || user.Role != domain.RoleEngineer || user.AuthSource != domain.AuthLDAP || user.PasswordHash != "" {
		t.Fatalf("LDAP user = %+v, %v", user, err)
	}
	candidate.ID = domain.NewID("usr")
	again, err := st.GetOrCreateLDAPUser(ctx, &candidate)
	if err != nil || again.ID != user.ID {
		t.Fatalf("LDAP identity was not reused: %+v, %v", again, err)
	}
	found, err := st.GetUserByUsername(ctx, username)
	if err != nil || found.ID != local.ID || found.AuthSource != domain.AuthLocal {
		t.Fatalf("local account lookup = %+v, %v", found, err)
	}
}
