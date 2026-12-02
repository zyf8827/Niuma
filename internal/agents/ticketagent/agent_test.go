package ticketagent

import (
	"context"
	"testing"
	"time"

	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

type scriptedProvider struct {
	step int
}

func (p *scriptedProvider) Chat(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	p.step++
	switch p.step {
	case 1:
		// Step 1: Agent tries to guess without evidence -> EvidenceGuard rejects!
		return &llm.ChatResponse{
			Model: "scripted",
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:   "c1",
					Type: "function",
					Function: llm.ToolCallFunction{
						Name:      "submit_conclusion",
						Arguments: `{"problem_phenomenon":"操作时出现异常","summary":"猜测是网络问题","user_advice":"重试一下","confidence":"high","evidence":[]}`,
					},
				}},
			},
		}, nil
	case 2:
		// Step 2: Agent searches KB and submits valid evidence-backed bug conclusion!
		return &llm.ChatResponse{
			Model: "scripted",
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:   "c2",
					Type: "function",
					Function: llm.ToolCallFunction{
						Name:      "submit_conclusion",
						Arguments: `{"problem_phenomenon":"操作时出现异常","summary":"导出OOM缺陷","category":"bug","issue_kind":"bug","root_cause":"内存溢出","user_advice":"请分批导出，每次不超过5000条","confidence":"high","evidence":[{"type":"kb","path":"known-issues/export.md"}]}`,
					},
				}},
			},
		}, nil
	default:
		return &llm.ChatResponse{Model: "scripted", Message: llm.Message{Role: "assistant", Content: "done"}}, nil
	}
}

func TestTicketAgent_BlocksGuessingThenConfirmsBug(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	tmp := t.TempDir()
	kb := builtin.NewService(tmp)
	mem := memory.NewManager(tmp)

	now := time.Now().UTC()
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", AgentConfig: domain.DefaultProjectAgentConfig(), CreatedAt: now, UpdatedAt: now}
	_ = st.CreateProject(ctx, prj)
	tk := &domain.Ticket{ID: "t1", ProjectID: "p1", Number: "ERP-1", Title: "导出失败", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: now, UpdatedAt: now}
	_ = st.CreateTicket(ctx, tk)

	orch := NewOrchestrator(st, kb, mem, &scriptedProvider{})
	run, res, err := orch.RunOnce(ctx, prj, tk, "strong", "ticket.created", "用户反馈导出订单失败", nil, RunOptions{})
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if res.Steps != 2 || res.StopReason != "yield" || run.Status != "completed" {
		t.Fatalf("expected 2 steps (1 blocked guess + 1 valid conclusion), got steps=%d stop=%s status=%s", res.Steps, res.StopReason, run.Status)
	}

	updated, _ := st.GetTicket(ctx, "t1")
	if updated.Status != domain.TicketStatusConfirmedIssue || updated.IssueKind != domain.IssueKindBug {
		t.Fatalf("expected ticket confirmed_issue/bug, got status=%s issue_kind=%s", updated.Status, updated.IssueKind)
	}
}

func TestRequestInfo_RejectsBlankQuestion(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	tk := &domain.Ticket{ID: "ticket", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	request := requestInfoTool{store: st, ticketID: tk.ID}
	result, err := request.Run(ctx, []byte(`{"questions":[" "],"why":"入口不清楚"}`), nil)
	if err != nil || !result.IsError || result.Yields {
		t.Fatalf("blank request result = %+v, %v", result, err)
	}
	current, err := st.GetTicket(ctx, tk.ID)
	if err != nil || current.Status != domain.TicketStatusInvestigating {
		t.Fatalf("ticket after blank question = %+v, %v", current, err)
	}
}
