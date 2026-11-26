package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"mendora/internal/domain"
)

func TestTicketPersistence_Memory(t *testing.T) {
	checkTicketPersistence(t, NewMemoryStore())
}

func TestTicketPersistence_Postgres(t *testing.T) {
	url := os.Getenv("MENDORA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MENDORA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("reapplying migrations: %v", err)
	}
	checkTicketPersistence(t, st)
}

func checkTicketPersistence(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	prj := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("TEST")}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	tk := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: prj.ID, Number: prj.Key + "-7"}
	// Existing projects may already contain tickets when their counter is first allocated.
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	numbers := make(chan string, 8)
	for range cap(numbers) {
		wg.Go(func() {
			number, err := st.NextTicketNumber(ctx, prj.ID, prj.Key)
			if err != nil {
				t.Error(err)
				return
			}
			numbers <- number
		})
	}
	wg.Wait()
	close(numbers)
	seen := map[string]bool{}
	for number := range numbers {
		if number == tk.Number || seen[number] {
			t.Fatalf("duplicate number %s", number)
		}
		seen[number] = true
	}
	if !seen[prj.Key+"-8"] {
		t.Fatalf("counter ignored existing tickets: %v", seen)
	}
	tk.ID = domain.NewID("tkt")
	tk.Number = prj.Key + "-99"
	first := pendingEvent(tk.ID, now)
	if err := st.CreateTicket(ctx, tk, first); err != nil {
		t.Fatal(err)
	}
	stale, err := st.GetTicket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	second := pendingEvent(tk.ID, now.Add(time.Second))
	if err := st.UpdateTicket(ctx, tk, second); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTicket(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update error = %v", err)
	}
	assertClaim(t, st, ctx, now, "first", first.ID)
	if _, err := st.ClaimTicketAgentEvent(ctx, now.Add(time.Second), now.Add(time.Minute), "blocked"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second event ran while first was leased: %v", err)
	}
	assertClaim(t, st, ctx, now.Add(time.Minute), "retry", first.ID)
	if err := st.CompleteTicketAgentEvent(ctx, first.ID, "first"); !errors.Is(err, ErrConflict) {
		t.Fatalf("old lease completed reclaimed job: %v", err)
	}
	if err := st.CompleteTicketAgentEvent(ctx, first.ID, "retry"); err != nil {
		t.Fatal(err)
	}
	assertClaim(t, st, ctx, now.Add(time.Minute), "second", second.ID)
	if err := st.CompleteTicketAgentEvent(ctx, second.ID, "second"); err != nil {
		t.Fatal(err)
	}
	third := pendingEvent(tk.ID, now.Add(2*time.Second))
	if err := st.AppendTicketEvent(ctx, third); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimTicketAgentEvent(ctx, now.Add(2*time.Second), now.Add(3*time.Second), "hold"); err != nil {
		t.Fatal(err)
	}
	if err := st.RenewTicketAgentLease(ctx, third.ID, "other", now.Add(time.Hour)); !errors.Is(err, ErrConflict) {
		t.Fatalf("renew with the wrong token = %v", err)
	}
	if err := st.RenewTicketAgentLease(ctx, third.ID, "hold", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimTicketAgentEvent(ctx, now.Add(time.Minute), now.Add(2*time.Hour), "early"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("renewed lease was claimed early: %v", err)
	}
}

func pendingEvent(ticketID string, at time.Time) *domain.TicketEvent {
	return &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: ticketID, AgentTrigger: "ticket.created",
		Type: "status_changed", Actor: "system", Payload: []byte(`{}`), CreatedAt: at,
	}
}

func assertClaim(t *testing.T, st Store, ctx context.Context, now time.Time, token, id string) {
	t.Helper()
	ev, err := st.ClaimTicketAgentEvent(ctx, now, now.Add(time.Minute), token)
	if err != nil || ev.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", ev, err, id)
	}
}
