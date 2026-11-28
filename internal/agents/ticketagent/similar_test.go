package ticketagent

import (
	"context"
	"testing"
	"time"

	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestSimilarResolved_RanksErrorCodesBeforeBroadMatches(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	now := time.Now().UTC()
	for _, item := range []struct{ id, title, resolution, project string }{
		{"broad", "整月导出仍在生成中", "fixed", "p"},
		{"correct", "移动端报 E4012，导出整月报告", "fixed", "p"},
		{"unresolved", "移动端整月导出 E4012", "unresolved", "p"},
		{"other", "移动端整月导出 E4012", "fixed", "other"},
	} {
		tk := &domain.Ticket{ID: item.id, Title: item.title, ProjectID: item.project, Status: domain.TicketStatusClosed, Resolution: item.resolution, FixedVersion: "2.4", ClosedAt: &now}
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	tool := ticketSearchTool{store: st, projectID: "p", ticketID: "current"}
	result, err := tool.similarResolved(ctx, "移动端导出整月报错 E4012", 1)
	if err != nil || len(result) != 1 || result[0].ID != "correct" {
		t.Fatalf("hits=%+v err=%v", result, err)
	}
}
