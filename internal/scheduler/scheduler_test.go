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
		ID: "t1", ProjectID: "p1", Number: "ERP-1", Status: domain.TicketStatusAnswered,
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
