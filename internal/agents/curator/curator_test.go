package curator

import (
	"context"
	"strings"
	"testing"
	"time"

	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/memory"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

type stubLLM struct{ reply string }

func (s *stubLLM) Chat(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	return &llm.ChatResponse{Model: "stub", Message: llm.Message{Role: "assistant", Content: s.reply}}, nil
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
		reply: "- 旧经验\n- [来自 ERP-99] 库存超时类问题优先检查锁定配置并核对版本号。",
	})
	sha, err := c2.ReflectRoleMemory(ctx, prj, domain.AgentRoleTicket, []*domain.Ticket{tk}, "strong")
	if err != nil || sha == "" {
		t.Fatalf("ReflectRoleMemory failed: sha=%q err=%v", sha, err)
	}
	updated, _ := mem.Read("ERP", domain.AgentRoleTicket)
	sec := memory.Parse(updated)
	if sec.Pinned != "- 置顶规则不可改" || !strings.Contains(sec.Learned, "ERP-99") {
		t.Fatalf("unexpected reflected memory sections: %+v", sec)
	}
}

func TestCurator_ReflectQAMemoryWithoutTickets(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	mem := memory.NewManager(t.TempDir())
	project := &domain.Project{ID: "p1", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.SaveQARecord(ctx, domain.QARecord{ID: "qa1", ProjectID: project.ID, Status: domain.QAAnswered,
		Question: "如何导出？", Conclusion: "在对账页点击导出。"}); err != nil {
		t.Fatal(err)
	}
	c := New(st, nil, mem, &stubLLM{reply: "- 检索导出说明时先确认模块。"})
	if _, err := c.ReflectRoleMemory(ctx, project, domain.AgentRoleQA, nil, "fast"); err != nil {
		t.Fatal(err)
	}
	body, err := mem.Read(project.Key, domain.AgentRoleQA)
	if err != nil || !strings.Contains(memory.Parse(body).Learned, "先确认模块") {
		t.Fatalf("memory = %q, err = %v", body, err)
	}
}
