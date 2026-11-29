package api

import (
	"context"

	"niuma/internal/domain"
)

type ticketSource struct {
	Platform         string `json:"platform"`
	ConversationType string `json:"conversation_type,omitempty"`
	BotName          string `json:"bot_name,omitempty"`
}

func describeTicketSource(tk *domain.Ticket) ticketSource {
	source := ticketSource{Platform: tk.SourcePlatform(), ConversationType: tk.ConversationType}
	if source.Platform == "web" {
		source.ConversationType = ""
	}
	return source
}

func (s *Server) ticketSource(ctx context.Context, tk *domain.Ticket) ticketSource {
	source := describeTicketSource(tk)
	if tk.SourceAccountID != "" {
		if a, err := s.imAccount(ctx, tk.ProjectID, tk.SourceAccountID); err == nil && a.Platform == source.Platform {
			source.BotName = a.Name
		}
	}
	return source
}

type ticketListItem struct {
	*domain.Ticket
	Source ticketSource `json:"source"`
}

func (s *Server) ticketListItems(ctx context.Context, tickets []*domain.Ticket, projectID string) []ticketListItem {
	result := make([]ticketListItem, 0, len(tickets))
	byID := map[string]domain.IMAccount{}
	for _, tk := range tickets {
		if tk.SourceAccountID != "" {
			if accounts, err := s.store.ListIMAccounts(ctx, projectID); err == nil {
				for _, a := range accounts {
					byID[a.ID] = a
				}
			}
			break
		}
	}
	for _, tk := range tickets {
		source := describeTicketSource(tk)
		if a, ok := byID[tk.SourceAccountID]; ok && a.ProjectID == tk.ProjectID && a.Platform == source.Platform {
			source.BotName = a.Name
		}
		result = append(result, ticketListItem{Ticket: tk, Source: source})
	}
	return result
}
