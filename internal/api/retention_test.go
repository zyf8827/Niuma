package api

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestCleanupAgentEventsDeletesExpiredEventsOnly(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	if err := st.CreateProject(ctx, &domain.Project{ID: "p1", Key: "ERP"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &domain.AgentRun{ID: "run1", ProjectID: "p1", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "strong", Trigger: "ticket", Status: "completed", StartedAt: now}
	if err := st.CreateAgentRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	old := now.AddDate(0, 0, -400)
	fresh := now.Add(-time.Hour)
	for i, ts := range []time.Time{old, old, fresh} {
		if err := st.AppendAgentEvent(ctx, &domain.AgentEvent{ID: domain.NewID("aevt"), RunID: "run1", Seq: i, Type: "tool_call", CreatedAt: ts}); err != nil {
			t.Fatal(err)
		}
	}

	// Zero retention falls back to the built-in 180-day window.
	cfg := config.Default()
	cfg.Retention.AgentEventsDays = 0
	srv := NewServer(cfg, st, nil, nil, nil, nil, slog.Default())
	if err := srv.CleanupAgentEvents(ctx); err != nil {
		t.Fatal(err)
	}

	events, err := st.ListAgentEvents(ctx, "run1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].CreatedAt.Equal(fresh) == false {
		t.Fatalf("expected only the fresh event to survive, got %d events", len(events))
	}

	// A custom retention window still keeps recent events...
	cfg.Retention.AgentEventsDays = 200
	srv2 := NewServer(cfg, st, nil, nil, nil, nil, slog.Default())
	if err := srv2.CleanupAgentEvents(ctx); err != nil {
		t.Fatal(err)
	}
	events, err = st.ListAgentEvents(ctx, "run1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected the fresh event to survive a 200-day window, got %d", len(events))
	}

	// ...while the store-level cutoff deletes everything remaining.
	if _, err := st.DeleteAgentEventsBefore(ctx, now); err != nil {
		t.Fatal(err)
	}
	events, err = st.ListAgentEvents(ctx, "run1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("expected all events removed by the explicit cutoff, got %d", len(events))
	}
}

func TestDeleteAgentEventsBeforeKeepsRuns(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	now := time.Now().UTC()
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{ID: "run1", ProjectID: "p1", Role: domain.AgentRoleTicket, Model: "strong", Trigger: "ticket", Status: "completed", StartedAt: now.AddDate(0, 0, -400)}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendAgentEvent(ctx, &domain.AgentEvent{ID: domain.NewID("aevt"), RunID: "run1", Seq: 0, Type: "llm_request", CreatedAt: now.AddDate(0, 0, -400)}); err != nil {
		t.Fatal(err)
	}

	removed, err := st.DeleteAgentEventsBefore(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("expected 1 removed row, got %d", removed)
	}
	runs, err := st.ListAgentRuns(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("expected the agent run itself to be kept, got %d runs", len(runs))
	}
}
