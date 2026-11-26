package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

func TestCurateClosedTicket_WritesKBAndSkipsQuickOrTimeout(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: "prj_curate", Key: "CUR", Name: "沉淀测试", Status: "active",
		AgentConfig: domain.ProjectAgentConfig{Curator: domain.CuratorConfig{Enabled: true, LearnFromAutoClosed: true}},
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": `[{"op":"ADD","path":"faq/timeout.md","content":"---\ntitle: 连接池超时\ntype: faq\n---\n\n检查最大连接数设置。","reason":"沉淀连接池排查经验"}]`,
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}

	kb := builtin.NewService(sysCfg.Storage.DataDir)
	mem := memory.NewManager(sysCfg.Storage.DataDir)
	s := NewServer(sysCfg, st, auth.NewService(st), mem, kb, nil, slog.Default())

	now := time.Now().UTC()
	closedAt := now
	normal := &domain.Ticket{
		ID: "tkt_normal", ProjectID: prj.ID, Number: "CUR-1", Title: "接口超时",
		Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeHuman,
		Kind: "normal", Resolution: "manual", HumanConclusionMD: "调大连接池上限",
		ClosedAt: &closedAt, CreatedAt: now, UpdatedAt: now,
	}
	quick := &domain.Ticket{
		ID: "tkt_quick", ProjectID: prj.ID, Number: "CUR-2", Title: "快速咨询",
		Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeAI,
		Kind: "quick", ClosedAt: &closedAt, CreatedAt: now, UpdatedAt: now,
	}
	timeoutTk := &domain.Ticket{
		ID: "tkt_timeout", ProjectID: prj.ID, Number: "CUR-3", Title: "未补充超时",
		Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeAI,
		Kind: "normal", Resolution: "waiting_info_timeout", ClosedAt: &closedAt, CreatedAt: now, UpdatedAt: now,
	}
	for _, tk := range []*domain.Ticket{normal, quick, timeoutTk} {
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.CurateClosedTicket(ctx, normal.ID); err != nil {
		t.Fatalf("curate normal ticket: %v", err)
	}
	// Idempotent on repeat call for the same closure.
	if err := s.CurateClosedTicket(ctx, normal.ID); err != nil {
		t.Fatalf("repeat curate: %v", err)
	}
	if err := s.CurateClosedTicket(ctx, quick.ID); err != nil {
		t.Fatalf("curate quick ticket: %v", err)
	}
	if err := s.CurateClosedTicket(ctx, timeoutTk.ID); err != nil {
		t.Fatalf("curate timeout ticket: %v", err)
	}

	if calls.Load() != 1 {
		t.Fatalf("expected 1 curator LLM call, got %d", calls.Load())
	}
	content, _, err := kb.Read(prj.Key, "faq/timeout.md")
	if err != nil || content == "" {
		t.Fatalf("expected curated KB entry, got err=%v", err)
	}
	runs, err := st.ListAgentRuns(ctx, normal.ID)
	if err != nil || len(runs) != 1 || runs[0].Role != domain.AgentRoleCurator || runs[0].Status != "completed" {
		t.Fatalf("unexpected curator runs: %+v err=%v", runs, err)
	}
	events, err := st.ListTicketEvents(ctx, normal.ID)
	if err != nil || len(events) != 1 || events[0].Type != "kb_curated" {
		t.Fatalf("expected kb_curated event, got %+v err=%v", events, err)
	}
}

func TestCurateClosedTicket_HonorsEnabledAndAutoClosed(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: "prj_off", Key: "OFF", Name: "关闭总结", Status: "active",
		AgentConfig: domain.ProjectAgentConfig{Curator: domain.CuratorConfig{Enabled: false, LearnFromAutoClosed: false}},
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer modelSrv.Close()
	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}
	s := NewServer(sysCfg, st, auth.NewService(st), nil, builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())
	now := time.Now().UTC()
	tk := &domain.Ticket{
		ID: "tkt_off", ProjectID: prj.ID, Number: "OFF-1", Title: "不沉淀",
		Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeHuman,
		Kind: "normal", Resolution: "manual", ClosedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	if err := s.CurateClosedTicket(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	prj.AgentConfig.Curator.Enabled = true
	if err := st.UpdateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	tk.ID = "tkt_auto"
	tk.Number = "OFF-2"
	tk.Resolution = "auto_closed"
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	if err := s.CurateClosedTicket(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("curator ran %d times", calls.Load())
	}
}
