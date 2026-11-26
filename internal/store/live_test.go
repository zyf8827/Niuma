package store

import (
	"context"
	"errors"
	"testing"

	"mendora/internal/domain"
)

func TestMemoryStore_NotifiesCommittedWritesOnly(t *testing.T) {
	st := NewMemoryStore()
	var got []Change
	st.SetChangeNotifier(func(c Change) { got = append(got, c) })

	tk := &domain.Ticket{ID: "tkt_1", ProjectID: "prj_1", Revision: 1}
	if err := st.CreateTicket(context.Background(), tk); err != nil {
		t.Fatal(err)
	}
	stale := *tk
	stale.Revision = 0
	if err := st.UpdateTicket(context.Background(), &stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict err %v", err)
	}
	run := &domain.AgentRun{ID: "arun_1", ProjectID: "prj_1", TicketID: "tkt_1", Status: "running"}
	if err := st.CreateAgentRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("notifications %+v", got)
	}
	if got[0].Kind != "ticket" || got[0].TicketID != "tkt_1" || got[0].ProjectID != "prj_1" {
		t.Fatalf("ticket notice %+v", got[0])
	}
	if got[1].Kind != "run" || got[1].RunID != "arun_1" || got[1].TicketID != "tkt_1" {
		t.Fatalf("run notice %+v", got[1])
	}
}
