package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

func TestRecurringReview_UpdatesExistingDocumentAndSuspendsOnCorrection(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "p", Key: "REC", AgentConfig: domain.ProjectAgentConfig{Curator: domain.CuratorConfig{Enabled: true}}}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": `{"aliases":["下载一直转圈"]}`},
		}}})
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	kb := builtin.NewService(cfg.Storage.DataDir)
	s := NewServer(cfg, st, auth.NewService(st), nil, kb, nil, slog.Default())
	now := time.Now().UTC()
	const path = "known-issues/export.md"
	document := "---\ntitle: 月报导出\ntype: known_issue\n---\n\n已验证的处理办法。\n"
	if _, err := kb.Write(prj.Key, path, document, "human", "seed"); err != nil {
		t.Fatal(err)
	}
	original := &domain.Ticket{ID: "original", ProjectID: prj.ID, Number: "REC-1", Title: "月报导出一直显示生成中", Status: domain.TicketStatusClosed, Resolution: "fixed", FixedVersion: "2.4", CreatedAt: now}
	child := &domain.Ticket{ID: "child", ProjectID: prj.ID, Number: "REC-2", Title: "下载一直转圈", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: now}
	seed := newTicketEvent(original.ID, "kb_curated", "agent:curator", map[string]any{"actions": []any{map[string]string{"op": "UPDATE", "path": path}}})
	if err := st.CreateTicket(ctx, original, seed); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, child); err != nil {
		t.Fatal(err)
	}
	rel := domain.TicketDuplicate{TicketID: child.ID, TargetID: original.ID, TargetRevision: original.Revision,
		State: "active", Actor: "agent:ticket", UpdatedAt: now}
	if err := st.ChangeTicketDuplicate(ctx, child, rel); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessRecurringTicketReview(ctx); err != nil {
		t.Fatal(err)
	}
	body, _, err := kb.Read(prj.Key, path)
	if err != nil || !strings.Contains(body, document[:len(document)-1]) || !strings.Contains(body, child.Title) {
		t.Fatalf("document=%q, err=%v", body, err)
	}
	if err := st.ChangeTicketDuplicate(ctx, child, domain.TicketDuplicate{TicketID: child.ID, Actor: "human:engineer", Reason: "核实并非同一问题", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if !kb.IsSuspended(prj.Key, path) {
		t.Fatal("withdrawn source is still available for automated reuse")
	}
	if hits, err := kb.Search(prj.Key, "激活", 5, false); err != nil || slices.ContainsFunc(hits, func(hit builtin.SearchResult) bool { return hit.Path == path }) {
		t.Fatalf("suspended knowledge was returned by search: %v, %v", hits, err)
	}
}
