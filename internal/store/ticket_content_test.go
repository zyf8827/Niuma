package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestTicketContent_Memory(t *testing.T) { checkTicketContent(t, NewMemoryStore()) }
func TestTicketContent_Postgres(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkTicketContent(t, st)
}

func checkTicketContent(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	p := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("CONTENT")}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	if pg, ok := st.(*PostgresStore); ok {
		defer func() { _, _ = pg.pool.Exec(context.Background(), "DELETE FROM projects WHERE id=$1", p.ID) }()
	}
	tk := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: p.ID, Number: p.Key + "-1", Status: domain.TicketStatusInvestigating,
		HandlingMode: domain.HandlingModeAI, CreatedAt: now, InitialSymptom: "整月导出失败"}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	before, err := st.GetSymptom(ctx, tk.ID)
	if err != nil || before.Text != tk.InitialSymptom || before.Version != 1 {
		t.Fatalf("initial=%+v err=%v", before, err)
	}
	source := &domain.TicketEvent{ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "tech_assist_replied", SourceKey: "unique", CreatedAt: now,
		Payload: []byte(`{"content_md":"单日报表可以导出"}`)}
	if err := st.AppendTicketEvent(ctx, source); err != nil {
		t.Fatal(err)
	}
	sourceCopy := *source
	sourceCopy.ID = domain.NewID("tevt")
	if err := st.AppendTicketEvent(ctx, &sourceCopy); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("repeat source: %v", err)
	}
	batch, err := st.ClaimSymptomBatch(ctx, time.Now().UTC(), now.Add(time.Minute), "symptom-test")
	if err != nil || batch.TicketID != tk.ID || len(batch.EventIDs) != 1 {
		t.Fatalf("batch=%+v err=%v", batch, err)
	}
	current, err := st.ApplySymptomRevision(ctx, domain.SymptomRevision{TicketID: tk.ID, ExpectedVersion: 1,
		Decision: "revise", Text: "整月导出失败，单日报表可以导出", SourceEventIDs: batch.EventIDs, LeaseToken: "symptom-test"})
	if err != nil || current.Version != 2 {
		t.Fatalf("revision=%+v err=%v", current, err)
	}
	stored, err := st.GetTicket(ctx, tk.ID)
	if err != nil || stored.Revision != tk.Revision {
		t.Fatalf("background symptom changed ticket revision: %+v %v", stored, err)
	}
	proposal := domain.FindingProposal{TicketID: tk.ID, Finding: "单日报表可以导出", Evidence: []domain.Evidence{{Type: "tech_assist", Source: source.ID, Excerpt: "单日报表可以导出"}}, Actor: "agent:ticket"}
	if err := st.ProposeFinding(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	finding, err := st.ClaimFindingPublication(ctx, time.Now().UTC(), now.Add(time.Minute), "finding-test")
	if err != nil {
		t.Fatal(err)
	}
	stored.HandlingMode, stored.Status = domain.HandlingModeHuman, domain.TicketStatusHumanHandling
	if err := st.UpdateTicket(ctx, stored); err != nil {
		t.Fatal(err)
	}
	published, err := st.FinishFindingPublication(ctx, domain.FindingFinish{ProposalID: finding.ProposalID, LeaseToken: "finding-test", PublicText: "单日报表可以导出"})
	if err != nil || published != nil {
		t.Fatalf("finding published after takeover: %+v %v", published, err)
	}
	manual, err := st.ApplySymptomRevision(ctx, domain.SymptomRevision{TicketID: tk.ID, ExpectedVersion: current.Version,
		Decision: "revise", Text: "月度报表无法导出", Actor: "human:tech"})
	if err != nil || manual.Version != current.Version+1 || manual.Text != "月度报表无法导出" {
		t.Fatalf("manual description without sources: %+v %v", manual, err)
	}
}
