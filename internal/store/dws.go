package store

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niuma/internal/domain"
)

func isDwsPayload(payload json.RawMessage) bool {
	var msg struct{ Source string }
	return json.Unmarshal(payload, &msg) == nil && msg.Source == "pull"
}

func (m *MemoryStore) ListDwsMessages(_ context.Context, session string, since time.Time, limit int) ([]domain.IMInbound, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	pendingSenders := make(map[string]bool)
	for _, row := range m.imInbox {
		if row.SessionKey != session || row.State != "pending" && row.State != "running" {
			continue
		}
		var msg struct {
			SenderID    string
			MentionsBot bool
			DwsQAID     string `json:"dws_qa_id"`
		}
		if json.Unmarshal(row.Payload, &msg) == nil && (msg.MentionsBot || msg.DwsQAID != "") {
			pendingSenders[msg.SenderID] = true
		}
	}
	var rows []domain.IMInbound
	for _, row := range m.imInbox {
		if row.SessionKey == session && (row.State == "context" || row.State == "done") && !row.NextAt.Before(since) && isDwsPayload(row.Payload) {
			var msg struct{ SenderID string }
			if len(pendingSenders) != 0 && json.Unmarshal(row.Payload, &msg) == nil && pendingSenders[msg.SenderID] {
				continue
			}
			row.Payload = bytes.Clone(row.Payload)
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b domain.IMInbound) int {
		if order := b.NextAt.Compare(a.NextAt); order != 0 {
			return order
		}
		return strings.Compare(b.ID, a.ID)
	})
	return rows[:min(len(rows), limit)], nil
}

func (p *PostgresStore) ListDwsMessages(ctx context.Context, session string, since time.Time, limit int) ([]domain.IMInbound, error) {
	rows, err := p.pool.Query(ctx, `SELECT i.id, i.payload, i.state, i.dws_review_key, i.next_at FROM im_inbox i
		WHERE i.session_key=$1 AND i.next_at >= $2 AND i.state IN ('context','done') AND i.payload->>'Source'='pull'
			AND NOT EXISTS (SELECT 1 FROM im_inbox pending WHERE pending.session_key=i.session_key
				AND pending.state IN ('pending','running')
				AND (pending.payload->>'MentionsBot'='true' OR pending.payload ? 'dws_qa_id')
				AND pending.payload->>'SenderID'=i.payload->>'SenderID')
		ORDER BY i.next_at DESC, i.id DESC LIMIT $3`, session, since, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (item domain.IMInbound, err error) {
		err = row.Scan(&item.ID, &item.Payload, &item.State, &item.DwsReviewKey, &item.NextAt)
		return
	})
}

// ApplyDwsReviews commits the entire batch so grouped QA supplements are queued once.
func (m *MemoryStore) ApplyDwsReviews(_ context.Context, reviews []domain.DwsReview) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, review := range reviews {
		row, ok := m.imInbox[review.ID]
		if !ok || row.State != "context" || row.DwsReviewKey != review.PreviousKey {
			return ErrConflict
		}
	}
	for _, review := range reviews {
		row := m.imInbox[review.ID]
		row.DwsReviewKey = review.Key
		if len(review.Payload) != 0 {
			row.State, row.Payload = "pending", bytes.Clone(review.Payload)
		} else if review.Consumed {
			row.State = "done"
		}
		m.imInbox[review.ID] = row
	}
	return nil
}

func (p *PostgresStore) ApplyDwsReviews(ctx context.Context, reviews []domain.DwsReview) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, review := range reviews {
		tag, err := tx.Exec(ctx, `UPDATE im_inbox SET dws_review_key=$3, payload=COALESCE($4::jsonb,payload),
			state=CASE WHEN $4::jsonb IS NOT NULL THEN 'pending' WHEN $5 THEN 'done' ELSE state END
			WHERE id=$1 AND state='context' AND dws_review_key=$2`, review.ID, review.PreviousKey, review.Key, review.Payload, review.Consumed)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConflict
		}
	}
	return tx.Commit(ctx)
}

func (m *MemoryStore) ListDwsQA(_ context.Context, projectID, accountID, conversationID string, since time.Time) ([]domain.QARecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var records []domain.QARecord
	for _, record := range m.qaRecords {
		if record.ProjectID != projectID || record.SourceAccountID != accountID || record.ConversationID != conversationID ||
			record.SourceChannel != domain.IMDingTalk || record.ConversationType != "group" || record.CreatedAt.Before(since) {
			continue
		}
		record.TicketID = m.qaTickets[record.ID]
		records = append(records, record)
	}
	slices.SortFunc(records, func(a, b domain.QARecord) int {
		if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(b.ID, a.ID)
	})
	return records, nil
}

func (p *PostgresStore) ListDwsQA(ctx context.Context, projectID, accountID, conversationID string, since time.Time) ([]domain.QARecord, error) {
	rows, err := p.pool.Query(ctx, `SELECT q.id, q.sender_id, q.question, q.conclusion, q.status, q.created_at,
		q.question_message_id, q.answer_message_id, q.conversation_input, q.delivered, COALESCE(e.ticket_id,'')
		FROM qa_records q LEFT JOIN ticket_events e ON e.type='qa_handoff' AND e.payload->>'qa_run_id'=q.id
		WHERE q.project_id=$1 AND q.source_account_id=$2 AND q.conversation_id=$3 AND q.created_at >= $4
			AND q.source_channel='dingtalk' AND q.conversation_type='group'
		ORDER BY q.created_at DESC, q.id DESC`, projectID, accountID, conversationID, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (record domain.QARecord, err error) {
		err = row.Scan(&record.ID, &record.SenderID, &record.Question, &record.Conclusion, &record.Status, &record.CreatedAt,
			&record.QuestionMessageID, &record.AnswerMessageID, &record.ConversationInput, &record.Delivered, &record.TicketID)
		return
	})
}
