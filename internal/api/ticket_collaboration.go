package api

import (
	"encoding/json"
	"strings"

	"mendora/internal/domain"
)

type humanCollaborationSummary struct {
	Posts       int      `json:"posts"`
	TextPosts   int      `json:"text_posts"`
	Attachments int      `json:"attachments"`
	EventIDs    []string `json:"event_ids,omitempty"`
}

func summarizeHumanCollaboration(timeline []*domain.TicketEvent) humanCollaborationSummary {
	var summary humanCollaborationSummary
	for i := len(timeline) - 1; i >= 0; i-- {
		event := timeline[i]
		if event.Type == "status_changed" {
			var status struct {
				From         domain.TicketStatus `json:"from"`
				To           domain.TicketStatus `json:"to"`
				HandlingMode domain.HandlingMode `json:"handling_mode"`
			}
			_ = json.Unmarshal(event.Payload, &status)
			if status.HandlingMode == domain.HandlingModeAI ||
				((status.To == domain.TicketStatusHumanHandling || status.To == domain.TicketStatusEscalated) &&
					status.From != domain.TicketStatusHumanHandling && status.From != domain.TicketStatusEscalated) {
				break
			}
			continue
		}
		if event.Type != "tech_assist_replied" && event.Type != "supplement_received" && event.Type != "im_message" {
			continue
		}
		var payload struct {
			ContentMD string   `json:"content_md"`
			Text      string   `json:"text"`
			Files     []string `json:"files"`
		}
		if json.Unmarshal(event.Payload, &payload) != nil {
			continue
		}
		hasText := strings.TrimSpace(payload.ContentMD) != "" || strings.TrimSpace(payload.Text) != ""
		if !hasText && len(payload.Files) == 0 {
			continue
		}
		summary.Posts++
		if hasText {
			summary.TextPosts++
		}
		summary.Attachments += len(payload.Files)
		summary.EventIDs = append(summary.EventIDs, event.ID)
	}
	return summary
}
