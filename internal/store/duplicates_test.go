package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestTicketDuplicate_ClosesRaceAndSchedulesReview(t *testing.T) {
	checkDuplicatePersistence(t, NewMemoryStore())
}

func TestTicketDuplicate_Postgres(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkDuplicatePersistence(t, st)
}

func checkDuplicatePersistence(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	p := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("DUP")}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	if pg, ok := st.(*PostgresStore); ok {
		defer func() { _, _ = pg.pool.Exec(context.Background(), "DELETE FROM projects WHERE id=$1", p.ID) }()
	}
	now := time.Now().UTC()
	original := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: p.ID, Number: p.Key + "-1", Status: domain.TicketStatusClosed, Resolution: "fixed", FixedVersion: "2.1", CreatedAt: now, InitialSymptom: "移动端整月导出失败"}
	child := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: p.ID, Number: p.Key + "-2", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: now}
	for _, tk := range []*domain.Ticket{original, child} {
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	history, err := st.ListResolvedHistory(ctx, p.ID, child.ID)
	if err != nil || len(history) != 1 || history[0].Ticket.ID != original.ID || history[0].Symptom != original.InitialSymptom {
		t.Fatalf("resolved history=%+v err=%v", history, err)
	}
	stale, err := st.GetTicket(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel := domain.TicketDuplicate{TicketID: child.ID, TargetID: original.ID, TargetRevision: original.Revision, State: "active", Actor: "agent:ticket", UpdatedAt: now}
	if err := st.ChangeTicketDuplicate(ctx, child, rel); err != nil {
		t.Fatal(err)
	}
	if err := st.ChangeTicketDuplicate(ctx, stale, rel); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write = %v", err)
	}
	review, err := st.ClaimTicketKBReview(ctx, time.Now().UTC(), now.Add(time.Minute), "lease")
	if err != nil || review.OriginalID != original.ID || review.WantedVersion != 1 {
		t.Fatalf("review=%+v err=%v", review, err)
	}
	proposal := TicketKBProposal{Version: review.WantedVersion, Path: "known-issues/example.md", Content: "新现象"}
	if err := st.StageTicketKBReview(ctx, original.ID, "lease", proposal); err != nil {
		t.Fatal(err)
	}
	staged, err := st.GetTicketKBReview(ctx, original.ID)
	if err != nil || staged.Proposal == nil || staged.Proposal.Content != proposal.Content {
		t.Fatalf("proposal=%+v err=%v", staged, err)
	}
	review.KBPath = proposal.Path
	original.Status = domain.TicketStatusInvestigating
	if err := st.UpdateTicket(ctx, original); err != nil {
		t.Fatal(err)
	}
	_, children, err := st.TicketDuplicates(ctx, original.ID)
	if err != nil || len(children) != 1 || children[0].State != "needs_review" {
		t.Fatalf("children=%+v err=%v", children, err)
	}
	review.State = "completed"
	if err := st.FinishTicketKBReview(ctx, review, "lease", time.Time{}, nil); err != nil {
		t.Fatal(err)
	}
	latest, err := st.GetTicketKBReview(ctx, original.ID)
	if err != nil || latest.State != "needs_review" || latest.AppliedVersion != 1 || latest.WantedVersion != 2 {
		t.Fatalf("latest=%+v err=%v", latest, err)
	}
	blocked, err := st.TicketKBPathSuspended(ctx, p.Key, staged.KBPath)
	if err != nil || !blocked {
		t.Fatalf("stale knowledge is usable: %v %v", blocked, err)
	}

	openTarget := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: p.ID, Number: p.Key + "-3", Status: domain.TicketStatusAnswered, CreatedAt: now}
	if err := st.CreateTicket(ctx, openTarget); err != nil {
		t.Fatal(err)
	}
	rel.TargetID, rel.TargetRevision = openTarget.ID, openTarget.Revision
	if err := st.ChangeTicketDuplicate(ctx, child, rel); !errors.Is(err, ErrConflict) {
		t.Fatalf("agent linked an unresolved target: %v", err)
	}
	rel.Actor = "human:engineer"
	if err := st.ChangeTicketDuplicate(ctx, child, rel); err != nil {
		t.Fatalf("manual association to answered ticket failed: %v", err)
	}
	edge, _, err := st.TicketDuplicates(ctx, child.ID)
	if err != nil || edge == nil || edge.TargetID != openTarget.ID || len(edge.Evidence) != 0 {
		t.Fatalf("manual association=%+v err=%v", edge, err)
	}
	if _, err := st.GetTicketKBReview(ctx, openTarget.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unresolved target scheduled for knowledge review: %v", err)
	}

}

func TestAssistDeliveries_ExpiredSendIsUnknown(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Now().UTC()
	prj := &domain.Project{ID: "p", AgentConfig: domain.ProjectAgentConfig{NotifyPolicy: domain.ProjectNotifyPolicy{
		TechAssistTargets: &[]domain.TechAssistTarget{{ID: "email", Type: "email", Address: "eng@example.com"}},
	}}}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{ID: "ticket", ProjectID: prj.ID, Status: domain.TicketStatusInvestigating, CreatedAt: now}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	tk.Status = domain.TicketStatusWaitingTechAssist
	if err := st.UpdateTicket(ctx, tk, &domain.TicketEvent{ID: "request", TicketID: tk.ID, Type: "tech_assist_requested", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	first, err := st.ClaimAssistDelivery(ctx, now, now.Add(time.Minute), "lease")
	if err != nil || first.Attempts != 1 || first.RequestID != "request" {
		t.Fatalf("delivery=%+v err=%v", first, err)
	}
	if _, err := st.ClaimAssistDelivery(ctx, now.Add(2*time.Minute), now.Add(3*time.Minute), "other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired send reclaimed: %v", err)
	}
	items, err := st.ListAssistDeliveries(ctx, tk.ID)
	if err != nil || len(items) != 1 || items[0].State != "unknown" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
}
