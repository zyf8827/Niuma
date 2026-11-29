package store

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"niuma/internal/domain"
)

func qaRunID(event *domain.TicketEvent) string {
	if event.Type != "qa_handoff" {
		return ""
	}
	var payload struct {
		RunID string `json:"qa_run_id"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return ""
	}
	return payload.RunID
}

func (m *MemoryStore) SaveQARecord(_ context.Context, record domain.QARecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if previous, exists := m.qaRecords[record.ID]; exists {
		if previous.ProjectID != record.ProjectID {
			return nil
		}
		record.Question = previous.Question
		record.CreatedAt = previous.CreatedAt
	}
	m.qaRecords[record.ID] = record
	return nil
}

func (m *MemoryStore) ListQARecords(_ context.Context, projectID string, limit, offset int) ([]domain.QARecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	items := make([]domain.QARecord, 0)
	for _, record := range m.qaRecords {
		if record.ProjectID == projectID {
			items = append(items, record)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID > items[j].ID
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	items = items[min(len(items), offset):min(len(items), offset+limit)]
	for i, record := range items {
		if ticket := m.tickets[m.qaTickets[record.ID]]; ticket != nil && ticket.ProjectID == projectID {
			items[i].TicketID = ticket.ID
			items[i].TicketNumber = ticket.Number
			items[i].TransferFailed = false
		}
	}
	return items, nil
}

func (p *PostgresStore) SaveQARecord(ctx context.Context, r domain.QARecord) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO qa_records (id, project_id, question, status, conclusion, transfer_failed, tokens_in, cached_tokens_in, tokens_out, created_at, conversation_id, sender_id, question_message_id, answer_message_id, conversation_input, delivered, source_account_id, source_channel, conversation_type)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
		ON CONFLICT (id) DO UPDATE SET status=EXCLUDED.status, conclusion=EXCLUDED.conclusion,
		  transfer_failed=EXCLUDED.transfer_failed, tokens_in=EXCLUDED.tokens_in,
		  cached_tokens_in=EXCLUDED.cached_tokens_in, tokens_out=EXCLUDED.tokens_out,
		  answer_message_id=EXCLUDED.answer_message_id, delivered=EXCLUDED.delivered
		WHERE qa_records.project_id=EXCLUDED.project_id`,
		r.ID, r.ProjectID, r.Question, r.Status, r.Conclusion, r.TransferFailed, r.TokensIn, r.CachedTokensIn, r.TokensOut, r.CreatedAt,
		r.ConversationID, r.SenderID, r.QuestionMessageID, r.AnswerMessageID, r.ConversationInput, r.Delivered, r.SourceAccountID, r.SourceChannel, r.ConversationType)
	return err
}

func (p *PostgresStore) ListQARecords(ctx context.Context, projectID string, limit, offset int) ([]domain.QARecord, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT q.id, q.project_id, q.question, q.status, q.conclusion, COALESCE(t.id,''), COALESCE(t.number,''),
		       q.transfer_failed AND t.id IS NULL, q.tokens_in, q.cached_tokens_in, q.tokens_out, q.created_at
		FROM (SELECT * FROM qa_records WHERE project_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3) q
		LEFT JOIN ticket_events e ON e.type='qa_handoff' AND e.payload->>'qa_run_id'=q.id
		LEFT JOIN tickets t ON t.id=e.ticket_id AND t.project_id=q.project_id
		ORDER BY q.created_at DESC, q.id DESC`, projectID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.QARecord, 0)
	for rows.Next() {
		var r domain.QARecord
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.Question, &r.Status, &r.Conclusion, &r.TicketID, &r.TicketNumber,
			&r.TransferFailed, &r.TokensIn, &r.CachedTokensIn, &r.TokensOut, &r.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (m *MemoryStore) FindQAFeedback(_ context.Context, projectID, conversationID, senderID, quoteID string, since time.Time, accountID, platform, conversationType string) (*domain.QARecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var match *domain.QARecord
	for _, r := range m.qaRecords {
		if !r.Delivered || r.Status != domain.QAAnswered || r.ProjectID != projectID ||
			r.ConversationID != conversationID || r.SenderID != senderID || r.SourceAccountID != accountID || r.SourceChannel != platform || r.ConversationType != conversationType {
			continue
		}
		if quoteID != "" {
			if r.AnswerMessageID != quoteID && r.QuestionMessageID != quoteID {
				continue
			}
		} else if r.CreatedAt.Before(since) {
			continue
		}
		if match != nil {
			return nil, nil
		}
		r.TicketID = m.qaTickets[r.ID]
		match = &r
	}
	return match, nil
}

func (p *PostgresStore) FindQAFeedback(ctx context.Context, projectID, conversationID, senderID, quoteID string, since time.Time, accountID, platform, conversationType string) (*domain.QARecord, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT q.id, q.question, q.conclusion, q.question_message_id, q.answer_message_id, q.conversation_input, COALESCE(e.ticket_id,'')
		FROM qa_records q
		LEFT JOIN ticket_events e ON e.type='qa_handoff' AND e.payload->>'qa_run_id'=q.id
		WHERE q.project_id=$1 AND q.conversation_id=$2 AND q.sender_id=$3 AND q.delivered AND q.status='answered'
          AND q.source_account_id=$6 AND q.source_channel=$7 AND q.conversation_type=$8
		  AND (($4 <> '' AND $4 IN (q.question_message_id, q.answer_message_id)) OR ($4 = '' AND q.created_at >= $5))
		LIMIT 2`, projectID, conversationID, senderID, quoteID, since, accountID, platform, conversationType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var match *domain.QARecord
	for rows.Next() {
		var r domain.QARecord
		if err := rows.Scan(&r.ID, &r.Question, &r.Conclusion, &r.QuestionMessageID, &r.AnswerMessageID, &r.ConversationInput, &r.TicketID); err != nil {
			return nil, err
		}
		if match != nil {
			return nil, nil
		}
		match = &r
	}
	return match, rows.Err()
}
