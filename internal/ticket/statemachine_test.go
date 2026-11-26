package ticket

import (
	"testing"
	"time"

	"mendora/internal/domain"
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
