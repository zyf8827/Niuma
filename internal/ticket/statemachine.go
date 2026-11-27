package ticket

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"mendora/internal/domain"
)

var (
	ErrInvalidTransition = errors.New("invalid ticket state transition")
	ErrAlreadyHumanMode  = errors.New("ticket is locked in human handling mode")
	ErrMissingFixedVer   = errors.New("fixed_version is required to mark confirmed issue as fixed")
	ErrMissingOutcome    = errors.New("关闭工单前必须记录处理结论")
)

var allowedTransitions = map[domain.TicketStatus][]domain.TicketStatus{
	domain.TicketStatusInvestigating: {
		domain.TicketStatusWaitingInfo,
		domain.TicketStatusWaitingTechAssist,
		domain.TicketStatusConfirmedIssue,
		domain.TicketStatusAnswered,
		domain.TicketStatusEscalated,
		domain.TicketStatusHumanHandling,
		domain.TicketStatusClosed,
	},
	domain.TicketStatusWaitingInfo: {
		domain.TicketStatusInvestigating,
		domain.TicketStatusEscalated,
		domain.TicketStatusHumanHandling,
		domain.TicketStatusClosed,
	},
	domain.TicketStatusWaitingTechAssist: {
		domain.TicketStatusInvestigating, // Tech replied in Web -> AI resumes
		domain.TicketStatusEscalated,
		domain.TicketStatusHumanHandling,
		domain.TicketStatusClosed,
	},
	domain.TicketStatusConfirmedIssue: {
		domain.TicketStatusInvestigating, // New collaboration material reopens investigation.
		domain.TicketStatusClosed,        // Dev marks fixed + fixed_version
		domain.TicketStatusEscalated,
		domain.TicketStatusHumanHandling,
	},
	domain.TicketStatusAnswered: {
		domain.TicketStatusClosed,
		domain.TicketStatusInvestigating,
		domain.TicketStatusEscalated,
		domain.TicketStatusHumanHandling,
	},
	domain.TicketStatusEscalated: {
		domain.TicketStatusHumanHandling,
		domain.TicketStatusClosed,
		domain.TicketStatusInvestigating, // Explicit return_to_ai
	},
	domain.TicketStatusHumanHandling: {
		domain.TicketStatusClosed,
		domain.TicketStatusInvestigating, // Explicit return_to_ai
	},
	domain.TicketStatusClosed: {
		domain.TicketStatusInvestigating,
		domain.TicketStatusHumanHandling,
	},
}

func CanTransition(from, to domain.TicketStatus) bool {
	for _, next := range allowedTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// HasConclusion reports whether a ticket has a recorded human or evidence-backed AI conclusion.
func HasConclusion(t *domain.Ticket) bool {
	if strings.TrimSpace(t.HumanConclusionMD) != "" {
		return true
	}
	c := t.AIConclusion
	return c != nil && len(c.Evidence) > 0 && (strings.TrimSpace(c.Summary) != "" || strings.TrimSpace(c.UserAdvice) != "")
}

// Transition validates and applies a ticket state change, enforcing hard rules:
// 1. Entering escalated or human_handling immediately locks handling_mode = human (AI silenced).
// 2. waiting_tech_assist keeps handling_mode = ai (HITL, not escalated).
// 3. Reopening increments reopened_count.
func Transition(t *domain.Ticket, to domain.TicketStatus, now time.Time) error {
	if !CanTransition(t.Status, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, t.Status, to)
	}
	from := t.Status
	if to == domain.TicketStatusClosed && !HasConclusion(t) &&
		!(t.Resolution == "fixed" && strings.TrimSpace(t.FixedVersion) != "") &&
		!(from == domain.TicketStatusWaitingInfo && t.Resolution == "waiting_info_timeout") {
		return ErrMissingOutcome
	}
	t.Status = to
	t.LastActivityAt = now
	t.UpdatedAt = now

	switch to {
	case domain.TicketStatusEscalated, domain.TicketStatusHumanHandling:
		// Hard rule (D35): once escalated or taken over, immediately silence AI.
		t.HandlingMode = domain.HandlingModeHuman
	case domain.TicketStatusWaitingTechAssist:
		// Hard rule (D36): HITL keeps AI in charge.
		t.HandlingMode = domain.HandlingModeAI
	case domain.TicketStatusAnswered:
		t.AnsweredAt = &now
	case domain.TicketStatusClosed:
		t.ClosedAt = &now
	case domain.TicketStatusInvestigating:
		if from == domain.TicketStatusClosed {
			t.ReopenedCount++
			t.ClosedAt = nil
			t.Resolution = ""
			t.HandlingMode = domain.HandlingModeAI
		}
		if from == domain.TicketStatusEscalated || from == domain.TicketStatusHumanHandling {
			t.HandlingMode = domain.HandlingModeAI
		}
	}
	if from == domain.TicketStatusClosed && to == domain.TicketStatusHumanHandling {
		t.ReopenedCount++
		t.ClosedAt = nil
		t.Resolution = ""
	}
	return nil
}

// ApplyTechAssistReply transitions a waiting_tech_assist ticket back to investigating so AI resumes.
func ApplyTechAssistReply(t *domain.Ticket, now time.Time) error {
	if t.HandlingMode == domain.HandlingModeHuman {
		return ErrAlreadyHumanMode
	}
	if t.Status == domain.TicketStatusWaitingTechAssist {
		return Transition(t, domain.TicketStatusInvestigating, now)
	}
	// If already investigating, allow proactive tech assist without status error.
	if t.Status == domain.TicketStatusInvestigating {
		t.LastActivityAt = now
		t.UpdatedAt = now
		return nil
	}
	return fmt.Errorf("%w: cannot submit tech assist in status %s", ErrInvalidTransition, t.Status)
}

// ApplyCollaboration queues a new investigation when AI is in charge.
func ApplyCollaboration(t *domain.Ticket, now time.Time) error {
	if t.Status == domain.TicketStatusClosed {
		return fmt.Errorf("%w: cannot add materials to a closed ticket", ErrInvalidTransition)
	}
	if t.HandlingMode == domain.HandlingModeHuman {
		t.LastActivityAt = now
		t.UpdatedAt = now
		return nil
	}
	if t.Status == domain.TicketStatusInvestigating {
		return ApplyTechAssistReply(t, now)
	}
	return Transition(t, domain.TicketStatusInvestigating, now)
}

// MarkConfirmedIssueFixed records fixed_version and closes a confirmed bug/enhancement ticket.
func MarkConfirmedIssueFixed(t *domain.Ticket, fixedVersion, fixRef, fixedBy string, now time.Time) error {
	if fixedVersion == "" {
		return ErrMissingFixedVer
	}
	if t.Status != domain.TicketStatusConfirmedIssue && t.Status != domain.TicketStatusHumanHandling {
		return fmt.Errorf("%w: cannot mark fixed from status %s", ErrInvalidTransition, t.Status)
	}
	t.FixedVersion = fixedVersion
	t.FixRef = fixRef
	t.FixedBy = fixedBy
	t.FixedAt = &now
	t.Resolution = "fixed"
	return Transition(t, domain.TicketStatusClosed, now)
}

// ShouldAutoClose returns true only for answered tickets past the auto-close threshold.
// Confirmed issues never auto-close until resolved by engineering.
func ShouldAutoClose(t *domain.Ticket, now time.Time, after time.Duration) bool {
	if t.Status != domain.TicketStatusAnswered || t.AnsweredAt == nil || !HasConclusion(t) {
		return false
	}
	return now.Sub(*t.AnsweredAt) >= after
}
