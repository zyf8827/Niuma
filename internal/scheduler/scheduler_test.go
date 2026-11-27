package scheduler

import (
	"context"
	"testing"
	"time"

	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestAutoCloseAnswered(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	now := time.Now().UTC()
	old := now.Add(-4 * 24 * time.Hour)

	_ = st.CreateTicket(ctx, &domain.Ticket{
		ID: "t1", ProjectID: "p1", Number: "ERP-1", Status: domain.TicketStatusAnswered, HumanConclusionMD: "已核对并解决",
		HandlingMode: domain.HandlingModeAI, AnsweredAt: &old, CreatedAt: old, UpdatedAt: old,
	})
	_ = st.CreateTicket(ctx, &domain.Ticket{
		ID: "t2", ProjectID: "p1", Number: "ERP-2", Status: domain.TicketStatusConfirmedIssue,
		HandlingMode: domain.HandlingModeAI, IssueKind: domain.IssueKindBug, CreatedAt: old, UpdatedAt: old,
	})

	n, err := AutoCloseAnswered(ctx, st, 72*time.Hour, now)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 auto-closed ticket, got n=%d err=%v", n, err)
	}
	t1, _ := st.GetTicket(ctx, "t1")
	t2, _ := st.GetTicket(ctx, "t2")
	if t1.Status != domain.TicketStatusClosed || t2.Status != domain.TicketStatusConfirmedIssue {
		t.Fatalf("unexpected statuses: t1=%s t2=%s", t1.Status, t2.Status)
	}
}

func TestAutoCloseAnswered_UsesProjectWindowAndRecordsEvent(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	now := time.Now().UTC()
	answered := now.Add(-2 * 24 * time.Hour)
	for _, days := range []int{1, 3} {
		id := domain.NewID("prj")
		project := &domain.Project{ID: id, Key: id}
		project.AgentConfig.Lifecycle.AnsweredAutocloseDays = days
		if err := st.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateTicket(ctx, &domain.Ticket{
			ID: id, ProjectID: id, Number: id + "-1", Status: domain.TicketStatusAnswered, HumanConclusionMD: "已核对并解决",
			HandlingMode: domain.HandlingModeAI, AnsweredAt: &answered,
		}); err != nil {
			t.Fatal(err)
		}
	}
	count, err := AutoCloseAnswered(ctx, st, 72*time.Hour, now)
	if err != nil || count != 1 {
		t.Fatalf("auto-closed %d tickets: %v", count, err)
	}
	closed, err := st.ListTickets(ctx, store.TicketFilter{Status: domain.TicketStatusClosed})
	if err != nil || len(closed) != 1 {
		t.Fatalf("closed tickets: %v, %v", closed, err)
	}
	events, err := st.ListTicketEvents(ctx, closed[0].ID)
	if err != nil || len(events) != 1 || events[0].Type != "status_changed" {
		t.Fatalf("closure timeline: %v, %v", events, err)
	}
}

func TestApplyWaitingTimeouts_RespectsProjectPolicy(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	cfg := domain.DefaultProjectAgentConfig()
	cfg.Lifecycle.WaitingInfoAutocloseHours = 2
	cfg.NotifyPolicy.TechAssistOnTimeout = "escalate"
	prj := &domain.Project{ID: "erp", Key: "ERP", AgentConfig: cfg}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tickets := []*domain.Ticket{
		{ID: "info", Status: domain.TicketStatusWaitingInfo, LastActivityAt: now.Add(-3 * time.Hour)},
		{ID: "assist", Status: domain.TicketStatusWaitingTechAssist, LastActivityAt: now.Add(-3 * time.Hour)},
		{ID: "recent", Status: domain.TicketStatusWaitingTechAssist, LastActivityAt: now.Add(-15 * time.Minute)},
	}
	for _, tk := range tickets {
		tk.Number, tk.ProjectID, tk.HandlingMode = tk.ID, prj.ID, domain.HandlingModeAI
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	n, err := ApplyWaitingTimeouts(ctx, st, now)
	if err != nil || n != 2 {
		t.Fatalf("applied %d timeouts: %v", n, err)
	}
	info, _ := st.GetTicket(ctx, "info")
	assist, _ := st.GetTicket(ctx, "assist")
	recent, _ := st.GetTicket(ctx, "recent")
	if info.Status != domain.TicketStatusClosed || assist.Status != domain.TicketStatusEscalated ||
		assist.HandlingMode != domain.HandlingModeHuman || recent.Status != domain.TicketStatusWaitingTechAssist {
		t.Fatalf("unexpected timeout states: %s %s/%s %s", info.Status, assist.Status, assist.HandlingMode, recent.Status)
	}
	if n, err := ApplyWaitingTimeouts(ctx, st, now); err != nil || n != 0 {
		t.Fatalf("timeouts repeated: %d, %v", n, err)
	}
}
