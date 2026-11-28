package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"mendora/internal/domain"
)

func (m *MemoryStore) EnqueueAssistDeliveries(_ context.Context, items []domain.AssistDelivery) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enqueueAssistDeliveries(items)
	return nil
}

func (m *MemoryStore) enqueueAssistDeliveries(items []domain.AssistDelivery) {
	if m.assistDeliveries == nil {
		m.assistDeliveries = make(map[string]domain.AssistDelivery)
	}
	for _, item := range items {
		found := false
		for _, existing := range m.assistDeliveries {
			if existing.RequestID == item.RequestID && existing.Round == item.Round && existing.TargetID == item.TargetID {
				found = true
				break
			}
		}
		if !found {
			m.assistDeliveries[item.ID] = item
		}
	}
}

func (m *MemoryStore) ClaimAssistDelivery(_ context.Context, now, until time.Time, token string) (domain.AssistDelivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var chosen domain.AssistDelivery
	for id, item := range m.assistDeliveries {
		if item.State == "sending" && !now.Before(item.LeaseUntil) {
			item.State, item.LastError, item.UpdatedAt = "unknown", "lease_expired", now
			m.assistDeliveries[id] = item
		}
		if item.State == "pending" && !now.Before(item.NextAt) &&
			(chosen.ID == "" || item.NextAt.Before(chosen.NextAt) || (item.NextAt.Equal(chosen.NextAt) && id < chosen.ID)) {
			chosen = item
		}
	}
	if chosen.ID == "" {
		return chosen, ErrNotFound
	}
	chosen.State, chosen.LeaseToken, chosen.LeaseUntil, chosen.UpdatedAt = "sending", token, until, now
	chosen.Attempts++
	m.assistDeliveries[chosen.ID] = chosen
	return chosen, nil
}

func (m *MemoryStore) FinishAssistDelivery(_ context.Context, item domain.AssistDelivery) error {
	m.mu.Lock()
	current, ok := m.assistDeliveries[item.ID]
	if !ok || current.State != "sending" || current.LeaseToken != item.LeaseToken || !time.Now().UTC().Before(current.LeaseUntil) {
		m.mu.Unlock()
		return ErrConflict
	}
	item.LeaseToken = ""
	m.assistDeliveries[item.ID] = item
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "ticket", TicketID: item.TicketID})
	return nil
}

func (m *MemoryStore) ListAssistDeliveries(_ context.Context, id string) ([]domain.AssistDelivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.AssistDelivery, 0)
	for _, item := range m.assistDeliveries {
		if item.TicketID == id {
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *MemoryStore) RetryAssistDelivery(_ context.Context, id, ticketID, requestID, version string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.assistDeliveries[id]
	if !ok || item.TicketID != ticketID {
		return ErrNotFound
	}
	if item.RequestID != requestID || !retryableDelivery(item.State) {
		return ErrConflict
	}
	item.State, item.TargetVersion, item.LastError, item.Attempts, item.NextAt, item.UpdatedAt = "pending", version, "", 0, now, now
	m.assistDeliveries[id] = item
	return nil
}

func retryableDelivery(state string) bool {
	return state == "unknown" || state == "failed" || state == "cancelled"
}

func (p *PostgresStore) EnqueueAssistDeliveries(ctx context.Context, items []domain.AssistDelivery) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := insertAssistDeliveries(ctx, tx, items); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertAssistDeliveries(ctx context.Context, tx pgx.Tx, items []domain.AssistDelivery) error {
	for _, item := range items {
		_, err := tx.Exec(ctx, `INSERT INTO assist_deliveries(id,ticket_id,request_id,round,target_id,target_version,channel,state,next_at,updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$9) ON CONFLICT(request_id,round,target_id) DO NOTHING`, item.ID, item.TicketID, item.RequestID, item.Round, item.TargetID, item.TargetVersion, item.Channel, item.State, item.NextAt)
		if err != nil {
			return err
		}
	}
	return nil
}

const assistColumns = "id,ticket_id,request_id,round,target_id,target_version,channel,state,attempts,next_at,lease_token,lease_until,last_error,updated_at"

func scanAssist(row pgx.Row) (domain.AssistDelivery, error) {
	var item domain.AssistDelivery
	err := row.Scan(&item.ID, &item.TicketID, &item.RequestID, &item.Round, &item.TargetID, &item.TargetVersion, &item.Channel, &item.State, &item.Attempts, &item.NextAt, &item.LeaseToken, &item.LeaseUntil, &item.LastError, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return item, err
}

func (p *PostgresStore) ClaimAssistDelivery(ctx context.Context, now, until time.Time, token string) (domain.AssistDelivery, error) {
	_, err := p.pool.Exec(ctx, `UPDATE assist_deliveries SET state='unknown',last_error='lease_expired',updated_at=$1
	WHERE state='sending' AND lease_until<=$1`, now)
	if err != nil {
		return domain.AssistDelivery{}, err
	}
	return scanAssist(p.pool.QueryRow(ctx, `UPDATE assist_deliveries SET state='sending',lease_until=$2,lease_token=$3,attempts=attempts+1,updated_at=$1
	WHERE id=(SELECT id FROM assist_deliveries WHERE state='pending' AND next_at<=$1 ORDER BY next_at,id FOR UPDATE SKIP LOCKED LIMIT 1)
	RETURNING `+assistColumns, now, until, token))
}

func (p *PostgresStore) FinishAssistDelivery(ctx context.Context, item domain.AssistDelivery) error {
	c, err := p.pool.Exec(ctx, `UPDATE assist_deliveries SET state=$3,next_at=$4,lease_token='',last_error=$5,updated_at=$6
	WHERE id=$1 AND lease_token=$2 AND state='sending' AND lease_until>now()`, item.ID, item.LeaseToken, item.State, item.NextAt, item.LastError, item.UpdatedAt)
	if err != nil {
		return err
	}
	if c.RowsAffected() == 0 {
		return ErrConflict
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: item.TicketID})
	return nil
}

func (p *PostgresStore) ListAssistDeliveries(ctx context.Context, id string) ([]domain.AssistDelivery, error) {
	rows, err := p.pool.Query(ctx, "SELECT "+assistColumns+" FROM assist_deliveries WHERE ticket_id=$1 ORDER BY id DESC", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.AssistDelivery, 0)
	for rows.Next() {
		item, err := scanAssist(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (p *PostgresStore) RetryAssistDelivery(ctx context.Context, id, ticketID, requestID, version string, now time.Time) error {
	c, err := p.pool.Exec(ctx, `UPDATE assist_deliveries SET state='pending',target_version=$4,last_error='',attempts=0,next_at=$5,updated_at=$5
	WHERE id=$1 AND ticket_id=$2 AND request_id=$3 AND state IN ('unknown','failed','cancelled')`, id, ticketID, requestID, version, now)
	if err != nil {
		return err
	}
	if c.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

func NewAssistDeliveries(targets []domain.TechAssistTarget, ticketID, requestID, round string, now time.Time) []domain.AssistDelivery {
	items := make([]domain.AssistDelivery, 0, len(targets))
	for _, target := range targets {
		items = append(items, domain.AssistDelivery{ID: domain.NewID("adel"), TicketID: ticketID, RequestID: requestID,
			Round: round, TargetID: target.ID, TargetVersion: AssistTargetVersion(target), Channel: target.Type, State: "pending", NextAt: now, UpdatedAt: now})
	}
	return items
}

func AssistTargetVersion(target domain.TechAssistTarget) string {
	raw, _ := json.Marshal(target)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func assistRequestEvent(events []*domain.TicketEvent) *domain.TicketEvent {
	for _, event := range events {
		if event.Type == "tech_assist_requested" {
			return event
		}
	}
	return nil
}
