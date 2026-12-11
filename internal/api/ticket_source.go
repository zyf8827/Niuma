package api

import (
	"context"
	"encoding/json"
	"strings"

	"niuma/internal/domain"
)

type ticketSource struct {
	Platform         string `json:"platform"`
	ConversationType string `json:"conversation_type,omitempty"`
	BotName          string `json:"bot_name,omitempty"`
	ConversationName string `json:"conversation_name,omitempty"`
}

func describeTicketSource(tk *domain.Ticket, events []*domain.TicketEvent) ticketSource {
	source := ticketSource{Platform: tk.SourcePlatform(), ConversationType: tk.ConversationType}
	if source.Platform == "web" {
		source.ConversationType = ""
	} else {
		source.ConversationName = ticketConversationName(tk, events)
	}
	return source
}

func (s *Server) ticketSource(ctx context.Context, tk *domain.Ticket, events []*domain.TicketEvent) ticketSource {
	source := describeTicketSource(tk, events)
	if tk.SourceAccountID != "" {
		if a, err := s.imAccount(ctx, tk.ProjectID, tk.SourceAccountID); err == nil && a.Platform == source.Platform {
			source.BotName = a.Name
		}
	}
	return source
}

func ticketConversationName(tk *domain.Ticket, events []*domain.TicketEvent) string {
	switch tk.ConversationType {
	case "direct":
		name, ok := domain.CleanPublicText(tk.ReporterName)
		if ok && name != strings.TrimSpace(tk.ReporterID) && name != strings.TrimSpace(tk.ConversationID) {
			return name
		}
	case "group":
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Type != "im_message" {
				continue
			}
			var material struct {
				Title string `json:"conversation_title"`
			}
			if json.Unmarshal(events[i].Payload, &material) == nil {
				if name, ok := domain.CleanPublicText(material.Title); ok && name != strings.TrimSpace(tk.ConversationID) {
					return name
				}
			}
		}
	}
	return ""
}

type ticketListItem struct {
	*domain.Ticket
	Source ticketSource `json:"source"`
}

func (s *Server) ticketListItems(ctx context.Context, tickets []*domain.Ticket) []ticketListItem {
	result := make([]ticketListItem, 0, len(tickets))
	byID := map[string]domain.IMAccount{}
	loadedProjects := map[string]bool{}
	for _, tk := range tickets {
		if tk.SourceAccountID != "" && !loadedProjects[tk.ProjectID] {
			loadedProjects[tk.ProjectID] = true
			if accounts, err := s.store.ListIMAccounts(ctx, tk.ProjectID); err == nil {
				for _, a := range accounts {
					byID[a.ID] = a
				}
			}
		}
		var events []*domain.TicketEvent
		if tk.ConversationType == "group" {
			events, _ = s.store.ListTicketEvents(ctx, tk.ID)
		}
		source := describeTicketSource(tk, events)
		if a, ok := byID[tk.SourceAccountID]; ok && a.ProjectID == tk.ProjectID && a.Platform == source.Platform {
			source.BotName = a.Name
		}
		result = append(result, ticketListItem{Ticket: domain.CloneNormalizedTicket(tk), Source: source})
	}
	return result
}
