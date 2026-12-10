package ticket

import (
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestStateMachine_TechAssistHITL(t *testing.T) {
	now := time.Now()
	tk := &domain.Ticket{
		Status:       domain.TicketStatusInvestigating,
		HandlingMode: domain.HandlingModeAI,
	}

	if err := Transition(tk, domain.TicketStatusWaitingTechAssist, now); err != nil {
		t.Fatalf("expected valid transition to waiting_tech_assist: %v", err)
	}
	if tk.HandlingMode != domain.HandlingModeAI {
		t.Fatalf("HITL tech assist must keep handling_mode=ai, got %s", tk.HandlingMode)
	}

	if err := ApplyTechAssistReply(tk, now.Add(time.Minute)); err != nil {
		t.Fatalf("tech assist reply should resume investigating: %v", err)
	}
	if tk.Status != domain.TicketStatusInvestigating || tk.HandlingMode != domain.HandlingModeAI {
		t.Fatalf("unexpected state after tech assist reply: status=%s mode=%s", tk.Status, tk.HandlingMode)
	}
}

func TestStateMachine_EscalationLocksHumanMode(t *testing.T) {
	now := time.Now()
	tk := &domain.Ticket{
		Status:       domain.TicketStatusInvestigating,
		HandlingMode: domain.HandlingModeAI,
	}
	if err := Transition(tk, domain.TicketStatusEscalated, now); err != nil {
		t.Fatalf("expected valid escalation: %v", err)
	}
	if tk.HandlingMode != domain.HandlingModeHuman {
		t.Fatalf("escalated must immediately lock handling_mode=human, got %s", tk.HandlingMode)
	}
	if err := ApplyTechAssistReply(tk, now.Add(time.Minute)); err == nil {
		t.Fatalf("expected error submitting tech assist to human-locked ticket")
	}
}

func TestStateMachine_ConfirmedIssueAndMarkFixed(t *testing.T) {
	now := time.Now()
	tk := &domain.Ticket{
		Status:       domain.TicketStatusInvestigating,
		HandlingMode: domain.HandlingModeAI,
		IssueKind:    domain.IssueKindBug,
	}
	if err := Transition(tk, domain.TicketStatusConfirmedIssue, now); err != nil {
		t.Fatalf("expected valid confirmed_issue: %v", err)
	}
	if ShouldAutoClose(tk, now.Add(30*24*time.Hour), 72*time.Hour) {
		t.Fatalf("confirmed_issue must never auto-close")
	}
	if err := MarkConfirmedIssueFixed(tk, "", "", "dev1", now); err == nil {
		t.Fatalf("expected error when fixed_version is empty")
	}
	if err := MarkConfirmedIssueFixed(tk, "v2.4.1", "commit abc123", "dev1", now.Add(time.Hour)); err != nil {
		t.Fatalf("expected mark fixed to succeed: %v", err)
	}
	if tk.Status != domain.TicketStatusClosed || tk.FixedVersion != "v2.4.1" || tk.Resolution != "fixed" {
		t.Fatalf("unexpected closed bug state: %+v", tk)
	}
}

// Conversation linked while a ticket is created is stamped with when each message was sent,
// so it precedes the acceptance. Publicly it is the question itself, not a later supplement.
func TestProjectMilestones_AcceptanceHidesTheLinkedQuestion(t *testing.T) {
	accept := time.Date(2026, 11, 30, 17, 13, 5, 0, time.UTC)
	events := []*domain.TicketEvent{
		{ID: "tevt_2", Type: "im_message", Payload: []byte(`{"text":"登录激活扫码的地方"}`), CreatedAt: accept.Add(-4 * time.Minute)},
		{ID: "tevt_1", Type: "im_message", Payload: []byte(`{"text":"[图片]"}`), CreatedAt: accept.Add(-8 * time.Minute)},
		{ID: "tevt_3", Type: "im_message", Payload: []byte(`{"text":"升级到工单排查"}`), CreatedAt: accept.Add(-time.Minute)},
		{ID: "tevt_4", Type: "status_changed", Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: accept},
		{ID: "tevt_5", Type: "im_message", Payload: []byte(`{"text":"扫码后页面空白"}`), CreatedAt: accept.Add(2 * time.Minute)},
	}
	items := ProjectMilestones(events)
	var texts []string
	for _, item := range items {
		texts = append(texts, item.Text)
	}
	if len(texts) != 2 || texts[0] != "已受理" || texts[1] != "已收到补充" || !items[0].CreatedAt.Equal(accept) {
		t.Fatalf("milestones = %+v", items)
	}
}

// A web question is written just after the acceptance in the same transaction.
func TestProjectMilestones_WebQuestionIsNotASupplement(t *testing.T) {
	accept := time.Date(2026, 11, 30, 17, 13, 5, 0, time.UTC)
	events := []*domain.TicketEvent{
		{ID: "tevt_1", Type: "status_changed", Payload: []byte(`{"to":"investigating","reason":"ticket created"}`), CreatedAt: accept},
		{ID: "tevt_2", Type: "web_question", Payload: []byte(`{"text":"导出失败"}`), CreatedAt: accept.Add(50 * time.Microsecond)},
	}
	items := ProjectMilestones(events)
	if len(items) != 1 || items[0].Text != "已受理" {
		t.Fatalf("milestones = %+v", items)
	}
}

func TestProjectMilestones_HidesDismissedAndRetractedSupplements(t *testing.T) {
	accept := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)
	events := []*domain.TicketEvent{
		{ID: "tevt_1", Type: "status_changed", Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: accept},
		{ID: "tevt_2", Type: "im_message", Payload: []byte(`{"text":"无关日志"}`), CreatedAt: accept.Add(time.Minute)},
		{ID: "tevt_3", Type: "supplement_dismissed", Payload: []byte(`{"event_ids":["tevt_2"],"reason":"unrelated"}`), CreatedAt: accept.Add(2 * time.Minute)},
		{ID: "tevt_4", Type: "im_message", Payload: []byte(`{"text":"发错工单的截图"}`), CreatedAt: accept.Add(3 * time.Minute)},
		{ID: "tevt_5", Type: "material_reassigned", Payload: []byte(`{"event_ids":["tevt_4"],"to_ticket_id":"tkt_other","reason":"user clarified"}`), CreatedAt: accept.Add(4 * time.Minute)},
		{ID: "tevt_6", Type: "im_message", Payload: []byte(`{"text":"有效的补充说明"}`), CreatedAt: accept.Add(5 * time.Minute)},
	}
	ignored := IgnoredSupplementEventIDs(events)
	if !ignored["tevt_2"] || !ignored["tevt_4"] || ignored["tevt_6"] {
		t.Fatalf("unexpected ignored set: %+v", ignored)
	}
	items := ProjectMilestones(events)
	if len(items) != 2 || items[0].ID != "tevt_1" || items[1].ID != "tevt_6" {
		t.Fatalf("expected only acceptance and valid supplement, got %+v", items)
	}
}
