package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestEnsureBootstrapAdmin_CreatesOnce(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()

	created, err := EnsureBootstrapAdmin(ctx, st)
	if err != nil || !created {
		t.Fatalf("first create: created=%v err=%v", created, err)
	}
	user, err := st.GetUserByUsername(ctx, BootstrapAdminUsername)
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	if user.Role != domain.RoleSuperAdmin || !user.Active || user.DisplayName != "系统管理员" {
		t.Fatalf("admin = %+v", user)
	}
	if !auth.CheckPassword(user.PasswordHash, BootstrapAdminPassword) {
		t.Fatal("password does not match the bootstrap password")
	}

	created, err = EnsureBootstrapAdmin(ctx, st)
	if err != nil || created {
		t.Fatalf("second create: created=%v err=%v", created, err)
	}
	again, err := st.GetUserByUsername(ctx, BootstrapAdminUsername)
	if err != nil {
		t.Fatalf("get admin again: %v", err)
	}
	if again.PasswordHash != user.PasswordHash || again.ID != user.ID {
		t.Fatal("second start rewrote the admin")
	}
}

func TestEnsureBootstrapAdmin_SkipsExistingSuperAdmin(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()
	hash, err := auth.HashPassword("other-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		ID: "usr_ops", Username: "ops", DisplayName: "运维",
		PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	created, err := EnsureBootstrapAdmin(ctx, st)
	if err != nil || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if _, err := st.GetUserByUsername(ctx, BootstrapAdminUsername); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("default admin lookup: %v", err)
	}
}

func TestEnsureBootstrapAdmin_RejectsTakenUsername(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()
	hash, err := auth.HashPassword("engineer-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		ID: "usr_admin", Username: BootstrapAdminUsername, DisplayName: "普通的 admin",
		PasswordHash: hash, Role: domain.RoleEngineer, Active: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	created, err := EnsureBootstrapAdmin(ctx, st)
	if created || err == nil || !strings.Contains(err.Error(), "no super admin") {
		t.Fatalf("created=%v err=%v", created, err)
	}
}
