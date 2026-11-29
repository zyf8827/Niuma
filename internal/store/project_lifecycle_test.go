package store

import (
	"errors"
	"os"
	"testing"

	"niuma/internal/domain"
)

func TestProjectLifecycle_Memory(t *testing.T) {
	checkProjectLifecycle(t, NewMemoryStore())
}

func TestProjectLifecycle_Postgres(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkProjectLifecycle(t, st)
}

func checkProjectLifecycle(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	p := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("TEST"), Name: "原名"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	ticket := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: p.ID, Number: p.Key + "-1"}
	if err := st.CreateTicket(ctx, ticket); err != nil {
		t.Fatal(err)
	}
	if err := st.RenameProject(ctx, p.ID, "新名称"); err != nil {
		t.Fatal(err)
	}
	p.ProfileMD = "更新档案"
	if err := st.UpdateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetProject(ctx, p.ID)
	if err != nil || got.Name != "新名称" || got.Key != p.Key || got.ProfileMD != p.ProfileMD {
		t.Fatalf("project after rename and settings save = %+v, %v", got, err)
	}
	for _, wrong := range []string{p.Key + "/原名", p.Key + "/新名称 "} {
		if err := st.DeleteProject(ctx, p.ID, wrong); !errors.Is(err, ErrConflict) {
			t.Fatalf("delete with confirmation %q = %v", wrong, err)
		}
	}
	if _, err := st.GetTicket(ctx, ticket.ID); err != nil {
		t.Fatalf("wrong confirmation removed ticket: %v", err)
	}
	if err := st.DeleteProject(ctx, p.ID, p.Key+"/新名称"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetProject(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted project lookup = %v", err)
	}
	if _, err := st.GetTicket(ctx, ticket.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted ticket lookup = %v", err)
	}
	p.ID = domain.NewID("prj")
	if err := st.CreateProject(ctx, p); !errors.Is(err, ErrConflict) {
		t.Fatalf("create with retired project key = %v", err)
	}
}
