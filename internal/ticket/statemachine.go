package ticket

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"niuma/internal/domain"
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

// CanMarkResolved allows confirmation of an active ticket or correction of a non-resolved archive.
func CanMarkResolved(t *domain.Ticket) bool {
	switch t.Status {
	case domain.TicketStatusConfirmedIssue:
		return false
	case domain.TicketStatusClosed:
		switch t.Resolution {
		case "", "manual", "auto_closed", "unresolved", "waiting_info_timeout":
			return true
		default:
			return false
		}
	default:
		return CanTransition(t.Status, domain.TicketStatusClosed)
	}
}

// MarkResolved records a resolution while preserving the original closure time on archived tickets.
func MarkResolved(t *domain.Ticket, now time.Time) error {
	if !CanMarkResolved(t) {
		return fmt.Errorf("%w: %s cannot be marked resolved", ErrInvalidTransition, t.Status)
	}
	if !HasConclusion(t) {
		return ErrMissingOutcome
	}
	if t.Status != domain.TicketStatusClosed {
		if err := Transition(t, domain.TicketStatusClosed, now); err != nil {
			return err
		}
	} else {
		t.LastActivityAt, t.UpdatedAt = now, now
	}
	t.Resolution = "resolved"
	return nil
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
	if from == domain.TicketStatusWaitingTechAssist && to != domain.TicketStatusWaitingTechAssist {
		t.ActiveAssistID = ""
	}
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

// Milestone is one public business step. Payload and actor stay off this view.
type Milestone struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Text       string    `json:"text"`
	CreatedAt  time.Time `json:"created_at"`
	Superseded bool      `json:"superseded"`
}

// IgnoredSupplementEventIDs collects supplement event IDs that were dismissed as unrelated,
// retracted, or reassigned to another ticket.
func IgnoredSupplementEventIDs(events []*domain.TicketEvent) map[string]bool {
	ignored := map[string]bool{}
	for _, ev := range events {
		if ev == nil {
			continue
		}
		if ev.Type != "supplement_dismissed" && ev.Type != "material_retracted" && ev.Type != "material_reassigned" {
			continue
		}
		var payload struct {
			EventIDs []string `json:"event_ids"`
		}
		if json.Unmarshal(ev.Payload, &payload) != nil {
			continue
		}
		for _, id := range payload.EventIDs {
			if id = strings.TrimSpace(id); id != "" {
				ignored[id] = true
			}
		}
	}
	return ignored
}

// ProjectMilestones builds the visible timeline. Unknown events and raw payloads are omitted.
func ProjectMilestones(events []*domain.TicketEvent) []Milestone {
	ignored := IgnoredSupplementEventIDs(events)
	superseded := map[string]bool{}
	for _, ev := range events {
		if ev == nil {
			continue
		}
		var payload struct {
			Supersedes string `json:"supersedes_event_id"`
		}
		if ev.Type == "finding_published" && json.Unmarshal(ev.Payload, &payload) == nil && payload.Supersedes != "" {
			superseded[payload.Supersedes] = true
		}
	}
	out := make([]Milestone, 0)
	for _, ev := range events {
		if ev == nil || ignored[ev.ID] {
			continue
		}
		text, ok := milestoneText(ev)
		if !ok {
			continue
		}
		out = append(out, Milestone{
			ID: ev.ID, Kind: ev.Type, Text: text, CreatedAt: ev.CreatedAt, Superseded: superseded[ev.ID],
		})
	}
	// The question a ticket was accepted for is not a later supplement. User material from
	// the second of acceptance or earlier is that question, including the conversation
	// linked to it, which the timeline stamps with when each message was sent.
	var acceptedAt time.Time
	for _, item := range out {
		if item.Text == "已受理" {
			acceptedAt = item.CreatedAt.Truncate(time.Second)
			break
		}
	}
	if !acceptedAt.IsZero() {
		filtered := out[:0]
		for _, item := range out {
			if (item.Kind == "im_message" || item.Kind == "web_question") && !item.CreatedAt.Truncate(time.Second).After(acceptedAt) {
				continue
			}
			filtered = append(filtered, item)
		}
		out = filtered
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// LatestPublicFinding is the newest public finding that has not been superseded.
func LatestPublicFinding(events []*domain.TicketEvent) string {
	if item := LatestFindingMilestone(ProjectMilestones(events)); item != nil {
		return item.Text
	}
	return ""
}

func LatestFindingMilestone(items []Milestone) *Milestone {
	for i := len(items) - 1; i >= 0; i-- {
		m := items[i]
		if m.Kind == "finding_published" && !m.Superseded {
			return &m
		}
	}
	return nil
}

func milestoneText(ev *domain.TicketEvent) (string, bool) {
	switch ev.Type {
	case "status_changed":
		return statusMilestone(ev.Payload)
	case "conclusion_set":
		return "已形成排查结论", true
	case "im_message":
		return "已收到补充", true
	case "supplement_received", "web_question":
		return "已收到补充材料", true
	case "symptom_revised":
		return "现象描述已更新", true
	case "tech_assist_requested":
		return "已请求技术协助", true
	case "tech_assist_replied":
		var payload struct {
			Resumes *bool `json:"resumes_agent"`
		}
		_ = json.Unmarshal(ev.Payload, &payload)
		if payload.Resumes != nil && !*payload.Resumes {
			return "技术人员已补充信息", true
		}
		return "技术人员已补充信息，智能体继续排查", true
	case "finding_published":
		var payload struct {
			PublicText string `json:"public_text"`
		}
		if json.Unmarshal(ev.Payload, &payload) != nil {
			return "", false
		}
		text, ok := domain.CleanPublicText(payload.PublicText)
		return text, ok
	case "duplicate_linked", "duplicate_unlinked":
		var link struct {
			TicketID string `json:"ticket_id"`
		}
		if json.Unmarshal(ev.Payload, &link) != nil || link.TicketID != ev.TicketID {
			return "", false
		}
		if ev.Type == "duplicate_unlinked" {
			return "已撤销工单关联", true
		}
		return "已关联工单", true
	default:
		return "", false
	}
}

func statusMilestone(raw []byte) (string, bool) {
	var payload struct {
		Action string `json:"action"`
		From   string `json:"from"`
		To     string `json:"to"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.To == "" && payload.Action == "" {
		return "", false
	}
	switch payload.Action {
	case "takeover", "claim":
		return "已由技术人员接手", true
	case "return_to_ai":
		return "已交回智能体继续排查", true
	case "mark_resolved", "reporter_confirmed":
		return "已确认解决", true
	case "close":
		return "已结案", true
	case "reopen":
		return "已重新打开", true
	}
	switch payload.To {
	case string(domain.TicketStatusInvestigating):
		if payload.From == string(domain.TicketStatusClosed) {
			return "已重新打开", true
		}
		if payload.From == string(domain.TicketStatusHumanHandling) || payload.From == string(domain.TicketStatusEscalated) {
			return "已交回智能体继续排查", true
		}
		if payload.From == string(domain.TicketStatusWaitingInfo) {
			return "已收到补充，继续排查", true
		}
		if payload.From == "" || strings.Contains(payload.Reason, "created") {
			return "已受理", true
		}
		return "继续排查", true
	case string(domain.TicketStatusWaitingInfo):
		return "正在等待补充信息", true
	case string(domain.TicketStatusWaitingTechAssist):
		return "等待技术协助", true
	case string(domain.TicketStatusHumanHandling):
		return "已由技术人员接手", true
	case string(domain.TicketStatusEscalated):
		return "已升级人工处理", true
	case string(domain.TicketStatusClosed):
		return "已结案", true
	default:
		return "", false
	}
}
