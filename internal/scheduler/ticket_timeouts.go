package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mendora/internal/domain"
	"mendora/internal/store"
	"mendora/internal/ticket"
)

// ApplyWaitingTimeouts closes unanswered requests and escalates overdue technical
// assistance when automatic escalation is configured.
func ApplyWaitingTimeouts(ctx context.Context, st store.Store, now time.Time) (int, error) {
	projects, err := st.ListProjects(ctx)
	if err != nil {
		return 0, err
	}
	configs := make(map[string]domain.ProjectAgentConfig, len(projects))
	for _, project := range projects {
		configs[project.ID] = project.AgentConfig
	}
	count := 0
	for _, status := range []domain.TicketStatus{domain.TicketStatusWaitingInfo, domain.TicketStatusWaitingTechAssist} {
		items, err := st.ListTickets(ctx, store.TicketFilter{Status: status, HandlingMode: domain.HandlingModeAI})
		if err != nil {
			return count, err
		}
		for _, tk := range items {
			cfg := configs[tk.ProjectID]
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
				if cfg.NotifyPolicy.TechAssistOnTimeout != "escalate" || minutes <= 0 || minutes > 36500*24*60 {
					continue
				}
				age, target, reason = time.Duration(minutes)*time.Minute, domain.TicketStatusEscalated, "tech_assist_timeout"
			}
			if tk.LastActivityAt.IsZero() || now.Sub(tk.LastActivityAt) < age {
				continue
			}
			if err := ticket.Transition(tk, target, now); err != nil {
				return count, err
			}
			if target == domain.TicketStatusClosed {
				tk.Resolution = reason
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
			count++
		}
	}
	return count, nil
}
