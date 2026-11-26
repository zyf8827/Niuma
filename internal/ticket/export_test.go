package ticket

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestExportZip(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	tmp := t.TempDir()
	now := time.Now().UTC()

	tk := &domain.Ticket{
		ID: "tkt_1", ProjectID: "p1", Number: "ERP-9", Title: "导出测试",
		Status: domain.TicketStatusConfirmedIssue, HandlingMode: domain.HandlingModeAI,
		IssueKind: domain.IssueKindBug, CreatedAt: now, UpdatedAt: now,
	}
	_ = st.CreateTicket(ctx, tk)
	assistDir := filepath.Join(tmp, "attachments", "tkt_1", "tech_assist")
	_ = os.MkdirAll(assistDir, 0o755)
	_ = os.WriteFile(filepath.Join(assistDir, "gateway.log"), []byte("ERROR timeout"), 0o644)

	var buf bytes.Buffer
	name, err := ExportZip(ctx, st, tmp, "tkt_1", &buf)
	if err != nil || !strings.HasSuffix(name, ".zip") {
		t.Fatalf("ExportZip failed: name=%q err=%v", name, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	found := map[string]bool{}
	for _, f := range zr.File {
		parts := strings.SplitN(f.Name, "/", 2)
		if len(parts) == 2 {
			found[parts[1]] = true
		}
	}
	for _, want := range []string{"ticket.json", "README.md", "timeline.jsonl", "agent/runs.json", "attachments/tech_assist/gateway.log"} {
		if !found[want] {
			t.Fatalf("missing %s in exported zip; got %+v", want, found)
		}
	}
}
