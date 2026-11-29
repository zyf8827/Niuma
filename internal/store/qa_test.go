package store

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestQARecord_PostgresHandoffAndProjectIsolation(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	st, err := NewPostgresStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	project := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("qa"), Name: "QA", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	record := domain.QARecord{
		ID: domain.NewID("qa"), ProjectID: project.ID, Question: "导出仍报错",
		Status: domain.QAAnswered, SourceAccountID: "bot", SourceChannel: domain.IMFeishu, ConversationType: "group", ConversationID: "conv", SenderID: "asker", AnswerMessageID: "answer", Delivered: true, Conclusion: "需要排查", TokensIn: 10, CachedTokensIn: 4, TokensOut: 3, CreatedAt: now,
	}
	pending := record
	pending.Status = domain.QARunning
	if err := st.SaveQARecord(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveQARecord(ctx, record); err != nil {
		t.Fatal(err)
	}
	ticket := &domain.Ticket{
		ID: domain.NewID("tkt"), ProjectID: project.ID, Number: "QA-1", Title: record.Question,
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	payload, err := json.Marshal(map[string]string{"qa_run_id": record.ID})
	if err != nil {
		t.Fatal(err)
	}
	event := &domain.TicketEvent{ID: domain.NewID("tevt"), TicketID: ticket.ID, Type: "qa_handoff", Payload: payload, CreatedAt: now}
	if err := st.CreateTicket(ctx, ticket, event); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListQARecords(ctx, project.ID, 20, 0)
	if err != nil || len(items) != 1 || items[0].TicketID != ticket.ID || items[0].TicketNumber != "QA-1" ||
		items[0].Status != domain.QAAnswered || items[0].CachedTokensIn != 4 || items[0].TokensIn != 10 || items[0].TokensOut != 3 {
		t.Fatalf("records = %+v, err = %v", items, err)
	}
	match, err := st.FindQAFeedback(ctx, project.ID, "conv", "asker", "answer", now.Add(-time.Minute), "bot", domain.IMFeishu, "group")
	if err != nil || match == nil || match.ID != record.ID || match.TicketID != ticket.ID {
		t.Fatalf("feedback match = %+v, err = %v", match, err)
	}
	if other, err := st.ListQARecords(ctx, domain.NewID("prj"), 20, 0); err != nil || len(other) != 0 {
		t.Fatalf("records outside the project = %+v, err = %v", other, err)
	}
}
