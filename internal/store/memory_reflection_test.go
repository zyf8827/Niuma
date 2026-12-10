package store_test

import (
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

func TestMemoryReflectionCheckpoint_Memory(t *testing.T) {
	testMemoryReflectionCheckpoint(t, store.NewMemoryStore())
}

func TestMemoryReflectionCheckpoint_Postgres(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := store.NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	testMemoryReflectionCheckpoint(t, st)
}

func testMemoryReflectionCheckpoint(t *testing.T, st store.Store) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	project := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("reflect"), Name: "Reflection", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	const role = domain.AgentRoleTicket
	makeTicket := func(number string) *domain.Ticket {
		t.Helper()
		tk := &domain.Ticket{
			ID: domain.NewID("tkt"), ProjectID: project.ID, Number: number, Status: domain.TicketStatusInvestigating,
			HandlingMode: domain.HandlingModeAI, HumanConclusionMD: "A resolution was recorded.", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		}
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	updateStatus := func(tk *domain.Ticket, status domain.TicketStatus, at time.Time) {
		t.Helper()
		if err := ticket.Transition(tk, status, at); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	pending := func(role domain.AgentRole, limit int, want ...string) []*domain.Ticket {
		t.Helper()
		list, err := st.ListMemoryReflectionSamples(ctx, project.ID, role, limit)
		if err != nil || len(list) != len(want) {
			t.Fatalf("pending samples for %s = %v, want %v, error %v", role, list, want, err)
		}
		for i, number := range want {
			if list[i].Number != number {
				t.Fatalf("sample %d = %s, want %s", i, list[i].Number, number)
			}
		}
		return list
	}

	first, second := makeTicket("REF-1"), makeTicket("REF-2")
	pending(role, 1)
	updateStatus(first, domain.TicketStatusAnswered, now.Add(time.Second))
	updateStatus(second, domain.TicketStatusAnswered, now.Add(2*time.Second))
	batch := pending(role, 1, first.Number)

	// While the first sample is evaluated, its status advances again.
	updateStatus(first, domain.TicketStatusClosed, now.Add(3*time.Second))
	if err := st.CompleteMemoryReflection(ctx, role, batch, nil); err != nil {
		t.Fatal(err)
	}
	batch = pending(role, 2, second.Number, first.Number)
	if batch[1].Status != domain.TicketStatusClosed {
		t.Fatalf("new transition missing from pending work: %+v", batch[1])
	}
	change := &domain.AgentMemoryChange{
		ID: domain.NewID("mchg"), ProjectID: project.ID, Role: role, GitCommit: "abcd", Actor: "reflection",
		Summary: "New experience", SourceTicketIDs: []string{first.ID}, CreatedAt: now,
	}
	if err := st.CompleteMemoryReflection(ctx, role, batch, change); err != nil {
		t.Fatal(err)
	}
	pending(role, 2)
	pending(domain.AgentRoleCurator, 2, second.Number, first.Number)
	count, err := st.CountMemoryChanges(ctx, project.ID, role)
	if err != nil || count != 1 {
		t.Fatalf("history count = %d, want 1, err=%v", count, err)
	}
}
