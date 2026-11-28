package store

import (
	"context"

	"mendora/internal/domain"
)

type ResolvedHistoryItem struct {
	Ticket  *domain.Ticket
	Symptom string
}

func (m *MemoryStore) ListResolvedHistory(_ context.Context, projectID, excludeID string) ([]ResolvedHistoryItem, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []ResolvedHistoryItem
	for id, tk := range m.tickets {
		if tk.ProjectID != projectID || id == excludeID || !ResolvedOriginal(tk) || m.duplicates[id] != nil {
			continue
		}
		if r := m.kbReviews[id]; r != nil && (r.State == "needs_review" || r.State == "rechecking") {
			continue
		}
		text := ""
		if saved := m.symptoms[id]; saved != nil {
			text = saved.Text
		}
		if text == "" {
			for _, ev := range m.ticketEvents[id] {
				if ev.Type == "im_message" || ev.Type == "web_question" {
					if clean, ok := domain.CleanPublicText(domain.EventMaterialText(ev)); ok {
						text = clean
						break
					}
				}
			}
		}
		out = append(out, ResolvedHistoryItem{Ticket: cloneTicket(tk), Symptom: text})
	}
	return out, nil
}

func (p *PostgresStore) ListResolvedHistory(ctx context.Context, projectID, excludeID string) ([]ResolvedHistoryItem, error) {
	rows, err := p.pool.Query(ctx, `SELECT t.id,t.number,t.title,t.resolution,t.affected_version,t.fixed_version,
		t.closed_at,t.revision,t.human_conclusion_md,t.ai_conclusion,coalesce(s.text,''),coalesce(first.payload,'{}'::jsonb)
	FROM tickets t LEFT JOIN ticket_symptoms s ON s.ticket_id=t.id
	LEFT JOIN LATERAL (
		SELECT payload FROM ticket_events WHERE ticket_id=t.id AND type IN ('im_message','web_question')
		ORDER BY created_at,id LIMIT 1
	) first ON coalesce(s.text,'')=''
	WHERE t.project_id=$1 AND t.id<>$2 AND t.status='closed' AND t.resolution IN ('fixed','resolved','reporter_confirmed')
	AND NOT EXISTS(SELECT 1 FROM ticket_duplicates d WHERE d.ticket_id=t.id)
	AND NOT EXISTS(SELECT 1 FROM ticket_kb_reviews k WHERE k.original_id=t.id AND k.state IN ('needs_review','rechecking'))`, projectID, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ResolvedHistoryItem
	for rows.Next() {
		tk := &domain.Ticket{Status: domain.TicketStatusClosed, ProjectID: projectID}
		var text string
		var payload []byte
		if err := rows.Scan(&tk.ID, &tk.Number, &tk.Title, &tk.Resolution, &tk.AffectedVersion, &tk.FixedVersion,
			&tk.ClosedAt, &tk.Revision, &tk.HumanConclusionMD, &tk.AIConclusion, &text, &payload); err != nil {
			return nil, err
		}
		if !ResolvedOriginal(tk) {
			continue
		}
		if text == "" {
			text, _ = domain.CleanPublicText(domain.EventMaterialText(&domain.TicketEvent{Payload: payload}))
		}
		out = append(out, ResolvedHistoryItem{Ticket: tk, Symptom: text})
	}
	return out, rows.Err()
}
