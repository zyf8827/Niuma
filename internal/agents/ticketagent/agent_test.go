package ticketagent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/harness/tool"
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

func TestDismissUnrelatedSupplement_RestoresWaitingInfoWithoutIMDelivery(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	now := time.Now().UTC().Add(-5 * time.Minute)
	tk := &domain.Ticket{
		ID: "tkt_w", ProjectID: "p1", Number: "TJ-4",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		SourceAccountID: "ima_1", SourceChannel: "dingtalk", ConversationID: "cid_1", ConversationType: "direct", ReporterID: "u1",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	evInit := &domain.TicketEvent{
		ID: "tevt_1", TicketID: tk.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: now,
	}
	evAsk := &domain.TicketEvent{
		ID: "tevt_2", TicketID: tk.ID, Type: "agent_report", Actor: "agent:ticket",
		Payload: []byte(`{"questions":["请提供麦克风型号"]}`), CreatedAt: now.Add(time.Minute),
	}
	evWrong := &domain.TicketEvent{
		ID: "tevt_3", TicketID: tk.ID, Type: "im_message", Actor: "im:u1",
		Payload: []byte(`{"platform_msg_id":"m_wrong","text":"[文件]","prev_status":"waiting_info"}`), CreatedAt: now.Add(2 * time.Minute),
	}
	if err := st.CreateTicket(ctx, tk, evInit, evAsk, evWrong); err != nil {
		t.Fatal(err)
	}

	dismiss := dismissUnrelatedSupplementTool{store: st, ticketID: tk.ID}
	res, err := dismiss.Run(ctx, []byte(`{"event_ids":["tevt_3"],"reason":"与麦克风问题无关，系发错的日志"}`), nil)
	if err != nil || res.IsError || !res.Yields {
		t.Fatalf("dismiss result = %+v, err = %v", res, err)
	}
	after, err := st.GetTicket(ctx, tk.ID)
	if err != nil || after.Status != domain.TicketStatusWaitingInfo {
		t.Fatalf("expected ticket restored to waiting_info, got %+v err=%v", after, err)
	}
	deliveries, err := st.ListTicketIMDeliveries(ctx, tk.ID)
	if err != nil || len(deliveries) != 0 {
		t.Fatalf("restoring waiting_info must not queue duplicate IM delivery, got %+v err=%v", deliveries, err)
	}
	events, _ := st.ListTicketEvents(ctx, tk.ID)
	last := events[len(events)-1]
	if last.Type != "supplement_dismissed" || !strings.Contains(string(last.Payload), "waiting_info") {
		t.Fatalf("unexpected last event: %+v", last)
	}
}

func TestDismissUnrelatedSupplement_RestoresAnsweredPreservingAnsweredAt(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	now := time.Now().UTC().Add(-10 * time.Minute)
	answeredAt := now.Add(2 * time.Minute)
	tk := &domain.Ticket{
		ID: "tkt_a", ProjectID: "p1", Number: "TJ-5",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		AnsweredAt: &answeredAt, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	evInit := &domain.TicketEvent{
		ID: "tevt_1", TicketID: tk.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: now,
	}
	evWrong := &domain.TicketEvent{
		ID: "tevt_2", TicketID: tk.ID, Type: "im_message", Actor: "im:u1",
		Payload: []byte(`{"platform_msg_id":"m_wrong","text":"无关文件","prev_status":"answered"}`), CreatedAt: now.Add(3 * time.Minute),
	}
	if err := st.CreateTicket(ctx, tk, evInit, evWrong); err != nil {
		t.Fatal(err)
	}

	dismiss := dismissUnrelatedSupplementTool{store: st, ticketID: tk.ID}
	res, err := dismiss.Run(ctx, []byte(`{"event_ids":["tevt_2"],"reason":"无关补充"}`), nil)
	if err != nil || res.IsError || !res.Yields {
		t.Fatalf("dismiss result = %+v, err = %v", res, err)
	}
	after, err := st.GetTicket(ctx, tk.ID)
	if err != nil || after.Status != domain.TicketStatusAnswered || after.AnsweredAt == nil || !after.AnsweredAt.Equal(answeredAt) {
		t.Fatalf("expected answered restored with original AnsweredAt (%v), got %+v err=%v", answeredAt, after, err)
	}
}

func TestDismissUnrelatedSupplement_ContinuesWhenAlreadyInvestigating(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	now := time.Now().UTC().Add(-5 * time.Minute)
	tk := &domain.Ticket{
		ID: "tkt_i", ProjectID: "p1", Number: "TJ-6",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	evInit := &domain.TicketEvent{
		ID: "tevt_1", TicketID: tk.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: now,
	}
	evWrong := &domain.TicketEvent{
		ID: "tevt_2", TicketID: tk.ID, Type: "im_message", Actor: "im:u1",
		Payload: []byte(`{"platform_msg_id":"m_wrong","text":"无关文件"}`), CreatedAt: now.Add(time.Minute),
	}
	if err := st.CreateTicket(ctx, tk, evInit, evWrong); err != nil {
		t.Fatal(err)
	}

	rev := tk.Revision
	env := &tool.Env{TicketRevision: &rev}
	dismiss := dismissUnrelatedSupplementTool{store: st, ticketID: tk.ID}
	res, err := dismiss.Run(ctx, []byte(`{"event_ids":["tevt_2"],"reason":"与当前排查无关"}`), env)
	if err != nil || res.IsError || res.Yields {
		t.Fatalf("expected non-yielding dismissal while investigating, got %+v err=%v", res, err)
	}
	after, _ := st.GetTicket(ctx, tk.ID)
	if after.Status != domain.TicketStatusInvestigating || atomic.LoadInt64(&rev) != after.Revision {
		t.Fatalf("expected investigating status and synced revision %d, got status=%s rev=%d", after.Revision, after.Status, atomic.LoadInt64(&rev))
	}
}
