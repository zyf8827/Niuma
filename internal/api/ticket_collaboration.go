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
		if event.Type != "status_changed" && event.Type != "tech_assist_replied" {
			continue
		}
		var payload struct {
			HandlingMode domain.HandlingMode `json:"handling_mode"`
			ResumesAgent *bool               `json:"resumes_agent"`
			ContentMD    string              `json:"content_md"`
			Files        []string            `json:"files"`
		}
		if json.Unmarshal(event.Payload, &payload) != nil {
			continue
		}
		if event.Type == "status_changed" && payload.HandlingMode == domain.HandlingModeAI {
			break
		}
		if event.Type != "tech_assist_replied" || payload.ResumesAgent == nil || *payload.ResumesAgent {
			continue
		}
		summary.Posts++
		if strings.TrimSpace(payload.ContentMD) != "" {
			summary.TextPosts++
		}
		summary.Attachments += len(payload.Files)
		summary.EventIDs = append(summary.EventIDs, event.ID)
	}
	return summary
}
