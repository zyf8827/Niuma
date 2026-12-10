package curator

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"niuma/internal/agents/kbspec"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

type stubLLM struct{ reply string }

func (s *stubLLM) Chat(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	return &llm.ChatResponse{Model: "stub", Message: llm.Message{Role: "assistant", Content: s.reply}}, nil
}

// promptRecorder keeps every system and user prompt seen by the stub provider.
type promptRecorder struct {
	stubLLM
	systems []string
	users   []string
}

func (p *promptRecorder) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	p.systems = append(p.systems, req.Messages[0].Content)
	p.users = append(p.users, req.Messages[len(req.Messages)-1].Content)
	return p.stubLLM.Chat(ctx, req)
}

func TestCurator_CurateTicketEmbedsKBSpec(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	kb := builtin.NewService(t.TempDir())
	now := time.Now().UTC()
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	tk := &domain.Ticket{ID: "t1", ProjectID: "p1", Number: "ERP-96", Title: "导出报表超时", Status: domain.TicketStatusClosed}

	rec := &promptRecorder{stubLLM: stubLLM{reply: `[{"op":"NOOP","path":"","reason":"nothing reusable"}]`}}
	if _, err := New(st, kb, nil, rec).CurateTicket(ctx, prj, tk, "strong"); err != nil {
		t.Fatalf("CurateTicket failed: %v", err)
	}
	got := rec.systems[len(rec.systems)-1]
	if !strings.Contains(got, kbspec.Prompt) {
		t.Fatalf("expected the knowledge base spec in the system prompt, got %q", got)
	}
	for _, want := range []string{"kb_erp_known_issue_fixed-export-timeout", "author 写 curator", "ERP-96"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in the system prompt, got %q", want, got)
		}
	}
}

// seedEntry writes a known-issue entry whose body is fillerLen runes of padding
// followed by one distinctive last entry, so the entry sits outside the search
// snippet (the first 220 body characters).
func seedEntry(t *testing.T, kb *builtin.Service, fillerLen int) string {
	t.Helper()
	unit := "这是与工单无关的背景说明。"
	filler := string([]rune(strings.Repeat(unit, fillerLen/utf8.RuneCountInString(unit)+1))[:fillerLen])
	doc := "---\nid: kb_erp_known_issue_inventory_lock\ntype: known_issue\ntitle: 库存锁定超时\ntags: [库存, 锁定, 超时]\nsymptoms: [库存锁定超时, 结账时库存报超时]\nmodules: [库存]\nstatus: active\nconfidence: high\nsources: []\nauthor: human:admin\nupdated_at: \"2026-12-01\"\n---\n" +
		filler + "\n## 事务隔离级别导致的偶发超时\n- 处置：调大锁等待时间。\n"
	if _, err := kb.Write("ERP", "known-issues/inventory-lock.md", doc, "admin", "init"); err != nil {
		t.Fatalf("seed KB failed: %v", err)
	}
	return doc
}

func TestCurator_CurateTicketGivesExistingEntryInFull(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	kb := builtin.NewService(t.TempDir())
	now := time.Now().UTC()
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	seedEntry(t, kb, 600)
	tk := &domain.Ticket{ID: "t1", ProjectID: "p1", Number: "ERP-97", Title: "库存锁定超时", Status: domain.TicketStatusClosed}

	rec := &promptRecorder{stubLLM: stubLLM{reply: `[{"op":"NOOP","path":"","reason":"nothing new"}]`}}
	if _, err := New(st, kb, nil, rec).CurateTicket(ctx, prj, tk, "strong"); err != nil {
		t.Fatalf("CurateTicket failed: %v", err)
	}
	user := rec.users[len(rec.users)-1]
	if !strings.Contains(user, `"path":"known-issues/inventory-lock.md"`) {
		t.Fatalf("expected the existing entry among the candidates, got %q", user)
	}
	if !strings.Contains(user, "事务隔离级别导致的偶发超时") {
		t.Fatalf("expected the full text of the existing entry, not only its snippet, got %q", user)
	}
}

func TestCurator_CurateTicketTruncatesOversizedEntry(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	kb := builtin.NewService(t.TempDir())
	now := time.Now().UTC()
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	seedEntry(t, kb, existingDocMaxRunes+2000)
	tk := &domain.Ticket{ID: "t1", ProjectID: "p1", Number: "ERP-97", Title: "库存锁定超时", Status: domain.TicketStatusClosed}

	rec := &promptRecorder{stubLLM: stubLLM{reply: `[{"op":"NOOP","path":"","reason":"nothing new"}]`}}
	if _, err := New(st, kb, nil, rec).CurateTicket(ctx, prj, tk, "strong"); err != nil {
		t.Fatalf("CurateTicket failed: %v", err)
	}
	user := rec.users[len(rec.users)-1]
	if !strings.Contains(user, "内容过长，已截断") {
		t.Fatalf("expected the oversized entry to be cut and marked, got tail %q", user[len(user)-200:])
	}
	if strings.Contains(user, "事务隔离级别导致的偶发超时") {
		t.Fatalf("expected the end of the oversized entry to be cut off, got %q", user)
	}
}

func TestCurator_CurateTicketInjectsRoleMemory(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st := store.NewMemoryStore()
	kb := builtin.NewService(tmp)
	mem := memory.NewManager(tmp)
	now := time.Now().UTC()
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	tk := &domain.Ticket{ID: "t1", ProjectID: "p1", Number: "ERP-98", Title: "导出报表超时", Status: domain.TicketStatusClosed}
	noop := `[{"op":"NOOP","path":"","reason":"nothing reusable"}]`
	pinned, learned := "- 已知问题固定写：现场现象原话、处置口径、修复状态", "- 测试单不沉淀"

	// 1. No curator memory yet: Read falls back to the default template, so the
	// project-specific rule must not appear.
	rec := &promptRecorder{stubLLM: stubLLM{reply: noop}}
	if _, err := New(st, kb, mem, rec).CurateTicket(ctx, prj, tk, "strong"); err != nil {
		t.Fatalf("CurateTicket without memory failed: %v", err)
	}
	if got := rec.systems[len(rec.systems)-1]; !strings.Contains(got, "只输出严格 JSON 数组") || strings.Contains(got, pinned) {
		t.Fatalf("expected only built-in rules and the default template, got %q", got)
	}

	// 2. Curator Pinned and Learned rules are appended after the built-in rules.
	content := memory.Render(domain.AgentRoleCurator, 10000, pinned, learned, now)
	if _, err := mem.SaveHuman(ctx, "ERP", domain.AgentRoleCurator, content, "admin", "init"); err != nil {
		t.Fatalf("SaveHuman failed: %v", err)
	}
	rec = &promptRecorder{stubLLM: stubLLM{reply: noop}}
	if _, err := New(st, kb, mem, rec).CurateTicket(ctx, prj, tk, "strong"); err != nil {
		t.Fatalf("CurateTicket with memory failed: %v", err)
	}
	got := rec.systems[len(rec.systems)-1]
	if !strings.Contains(got, pinned) || !strings.Contains(got, learned) {
		t.Fatalf("expected curator role memory in prompt, got %q", got)
	}
	if strings.Index(got, pinned) < strings.Index(got, "只输出严格 JSON 数组") {
		t.Fatalf("role memory must follow the built-in rules: %q", got)
	}
}

func TestCurator_CurateTicketAndReflectMemory(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st := store.NewMemoryStore()
	kb := builtin.NewService(tmp)
	mem := memory.NewManager(tmp)

	now := time.Now().UTC()
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	tk := &domain.Ticket{
		ID: "t1", ProjectID: "p1", Number: "ERP-99", Title: "库存锁定超时",
		Status: domain.TicketStatusClosed, FixedVersion: "v2.5.0",
		HumanConclusionMD: "已将库存锁超时调整为 10 秒并发布 v2.5.0",
	}

	// 1. Curate public KB
	c1 := New(st, kb, mem, &stubLLM{
		reply: `[{"op":"ADD","path":"known-issues/inventory-lock.md","content":"---\nid: kb_inv\ntype: known_issue\ntitle: 库存锁定超时\nstatus: active\nconfidence: high\n---\n已修复于 v2.5.0","reason":"record fixed bug"}]`,
	})
	acts, err := c1.CurateTicket(ctx, prj, tk, "strong")
	if err != nil || len(acts) != 1 {
		t.Fatalf("CurateTicket failed: acts=%+v err=%v", acts, err)
	}
	raw, _, err := kb.Read("ERP", "known-issues/inventory-lock.md")
	if err != nil || !strings.Contains(raw, "v2.5.0") {
		t.Fatalf("expected KB file written with fixed version, got %q err=%v", raw, err)
	}

	// 2. Reflect Agent Private Memory while preserving Pinned section
	_, _ = mem.SaveHuman(ctx, "ERP", domain.AgentRoleTicket, memory.Render(domain.AgentRoleTicket, 4000, "- 置顶规则不可改", "- 旧经验", now), "admin", "init")
	c2 := New(st, kb, mem, &stubLLM{
		reply: `[{"ticket":"ERP-99","evidence":"已将库存锁超时调整为 10 秒","rule":"库存超时类问题优先检查锁定配置并核对版本号。"}]`,
	})
	sha, err := c2.ReflectRoleMemory(ctx, prj, domain.AgentRoleTicket, []*domain.Ticket{tk}, "strong")
	if err != nil || sha == "" {
		t.Fatalf("ReflectRoleMemory failed: sha=%q err=%v", sha, err)
	}
	updated, _ := mem.Read("ERP", domain.AgentRoleTicket)
	sec := memory.Parse(updated)
	if sec.Pinned != "- 置顶规则不可改" || !strings.Contains(sec.Learned, "- 旧经验\n- 库存超时类问题优先检查锁定配置并核对版本号。") {
		t.Fatalf("unexpected reflected memory sections: %+v", sec)
	}
}

func TestCurator_ReflectionRejectsUnsupportedCitation(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	mem := memory.NewManager(t.TempDir())
	prj := &domain.Project{ID: "p1", Key: "ERP"}
	tk := &domain.Ticket{ID: "t1", ProjectID: prj.ID, Number: "ERP-1", HumanConclusionMD: "Adjusting the lock timeout resolved the issue."}
	model := &stubLLM{reply: `[{"ticket":"ERP-1","evidence":"The database had no free memory.","rule":"Restart the database on export timeouts."}]`}
	c := New(st, nil, mem, model)

	commit, err := c.ReflectRoleMemory(ctx, prj, domain.AgentRoleTicket, []*domain.Ticket{tk}, "strong")
	if err == nil || commit != "" {
		t.Fatalf("unsupported rule returned commit=%q, err=%v", commit, err)
	}
	count, err := st.CountMemoryChanges(ctx, prj.ID, domain.AgentRoleTicket)
	if err != nil || count != 0 {
		t.Fatalf("unsupported rule recorded %d changes, err=%v", count, err)
	}
	history, err := mem.History(prj.Key, domain.AgentRoleTicket, 10)
	if err != nil || len(history) != 0 {
		t.Fatalf("unsupported rule created Git history: %+v, err=%v", history, err)
	}
}
