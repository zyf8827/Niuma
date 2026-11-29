package scheduler

import (
	"context"
	"testing"
	"time"

	"niuma/internal/domain"
	"niuma/internal/store"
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

func TestIMCustomerTimeoutStartsAfterConfirmedCurrentDelivery(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	now := time.Now().UTC()
	start := now.Add(-48 * time.Hour)
	project := &domain.Project{ID: "im", Key: "IM"}
	project.AgentConfig.Lifecycle.AnsweredAutocloseDays = 1
	project.AgentConfig.Lifecycle.WaitingInfoAutocloseHours = 24
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	info := &domain.Ticket{ID: "info", ProjectID: project.ID, Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI,
		SourceAccountID: "bot", SourceChannel: domain.IMFeishu, LastActivityAt: start}
	answer := &domain.Ticket{ID: "answer", ProjectID: project.ID, Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI,
		SourceAccountID: "bot", SourceChannel: domain.IMFeishu, AnsweredAt: &start, AIConclusion: &domain.Conclusion{UserAdvice: "刷新页面", Evidence: []domain.Evidence{{Type: "kb"}}}}
	create := func(tk *domain.Ticket, kind string) {
		t.Helper()
		prior := &domain.TicketEvent{ID: tk.ID + "-previous", TicketID: tk.ID, Type: kind, Actor: "agent:ticket", CreatedAt: start.Add(-time.Hour)}
		active := &domain.TicketEvent{ID: tk.ID + "-active", TicketID: tk.ID, Type: kind, Actor: "agent:ticket", CreatedAt: start}
		if err := st.CreateTicket(ctx, tk, prior, active); err != nil {
			t.Fatal(err)
		}
	}
	recordDelivery := func(tk *domain.Ticket, status string, at time.Time) {
		t.Helper()
		ev := &domain.TicketEvent{ID: domain.NewID("tevt"), TicketID: tk.ID, Type: domain.IMDeliveryConfirmedEvent,
			Actor: "system", CreatedAt: at, Payload: []byte(`{"account_id":"bot","status_event_id":"` + tk.ID + "-" + status + `"}`)}
		if err := st.AppendTicketEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	create(info, "agent_report")
	create(answer, "conclusion_set")
	recordDelivery(info, "previous", start.Add(-time.Minute))
	recordDelivery(answer, "previous", start.Add(-time.Minute))
	check := func(at time.Time, want int) {
		t.Helper()
		if count, err := ApplyWaitingTimeouts(ctx, st, at); err != nil || count != want {
			t.Fatalf("waiting info: expected %d closures, got %d, %v", want, count, err)
		}
		if count, err := AutoCloseAnswered(ctx, st, 24*time.Hour, at); err != nil || count != want {
			t.Fatalf("answered: expected %d closures, got %d, %v", want, count, err)
		}
	}
	check(now, 0)
	recordDelivery(info, "active", now)
	recordDelivery(answer, "active", now)
	check(now.Add(23*time.Hour), 0)
	check(now.Add(25*time.Hour), 1)
}
