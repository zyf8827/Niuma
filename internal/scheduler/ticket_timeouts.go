package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"niuma/internal/domain"
	"niuma/internal/notify"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

// TimeoutNotifyFunc is invoked when a timeout triggers a notification (escalation or reminder).
type TimeoutNotifyFunc func(ctx context.Context, prj *domain.Project, tk *domain.Ticket, kind notify.Kind, level, reason string)

// ApplyWaitingTimeouts closes unanswered requests and escalates overdue technical
// assistance when automatic escalation is configured.
func ApplyWaitingTimeouts(ctx context.Context, st store.Store, now time.Time) (int, error) {
	return ApplyWaitingTimeoutsWithNotify(ctx, st, now, nil)
}

// ApplyWaitingTimeoutsWithNotify applies waiting timeouts and dispatches escalation or remind_only notifications.
func ApplyWaitingTimeoutsWithNotify(ctx context.Context, st store.Store, now time.Time, onNotify TimeoutNotifyFunc) (int, error) {
	projects, err := st.ListProjects(ctx)
	if err != nil {
		return 0, err
	}
	projectMap := make(map[string]*domain.Project, len(projects))
	for _, project := range projects {
		projectMap[project.ID] = project
	}
	count := 0
	for _, status := range []domain.TicketStatus{domain.TicketStatusWaitingInfo, domain.TicketStatusWaitingTechAssist} {
		items, err := st.ListTickets(ctx, store.TicketFilter{Status: status, HandlingMode: domain.HandlingModeAI})
		if err != nil {
			return count, err
		}
		for _, tk := range items {
			prj := projectMap[tk.ProjectID]
			var cfg domain.ProjectAgentConfig
			if prj != nil {
				cfg = prj.AgentConfig
			}
			var age time.Duration
			var target domain.TicketStatus
			var reason string
			switch status {
			case domain.TicketStatusWaitingInfo:
				hours := cfg.Lifecycle.WaitingInfoAutocloseHours
				if hours <= 0 || hours > 36500*24 {
					continue
				}
				age, target, reason = time.Duration(hours)*time.Hour, domain.TicketStatusClosed, "waiting_info_timeout"
			case domain.TicketStatusWaitingTechAssist:
				minutes := cfg.NotifyPolicy.TechAssistTimeoutMinutes
				if minutes <= 0 || minutes > 36500*24*60 {
					continue
				}
				age = time.Duration(minutes) * time.Minute
				started, err := st.EnsureActiveAssist(ctx, tk.ID)
				if err != nil {
					return count, err
				}
				if started.IsZero() || now.Sub(started) < age {
					continue
				}
				if cfg.NotifyPolicy.TechAssistOnTimeout != "escalate" {
					if onNotify != nil && prj != nil {
						onNotify(ctx, prj, tk, notify.KindTechAssist, "remind", "tech_assist_timeout_remind")
					}
					continue
				}
				target, reason = domain.TicketStatusEscalated, "tech_assist_timeout"
			}
			if status == domain.TicketStatusWaitingInfo {
				started, err := customerResponseWindow(ctx, st, tk, tk.LastActivityAt)
				if err != nil {
					return count, err
				}
				if started.IsZero() || now.Sub(started) < age {
					continue
				}
			}
			if target == domain.TicketStatusClosed {
				tk.Resolution = reason
			}
			if err := ticket.Transition(tk, target, now); err != nil {
				return count, err
			}
			event := &domain.TicketEvent{
				ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "status_changed", Actor: "system", CreatedAt: now,
				Payload: []byte(fmt.Sprintf(`{"from":%q,"to":%q,"reason":%q}`, status, target, reason)),
			}
			if err := st.UpdateTicket(ctx, tk, event); err != nil {
				if errors.Is(err, store.ErrConflict) {
					continue
				}
				return count, err
			}
			if target == domain.TicketStatusEscalated && onNotify != nil && prj != nil {
				onNotify(ctx, prj, tk, notify.KindEscalation, "timeout", reason)
			}
			count++
		}
	}
	return count, nil
}

// customerResponseWindow uses confirmed delivery for IM tickets and supports later ticket activity.
func customerResponseWindow(ctx context.Context, st store.Store, tk *domain.Ticket, activity time.Time) (time.Time, error) {
	if tk.SourcePlatform() == "web" {
		return activity, nil
	}
	if tk.SourceAccountID == "" {
		return time.Time{}, nil
	}
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil {
		return time.Time{}, err
	}
	sent := domain.IMStatusSentAt(tk, events)
	if !sent.IsZero() && activity.After(sent) {
		sent = activity
	}
	return sent, nil
}
