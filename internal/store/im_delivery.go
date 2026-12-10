package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"niuma/internal/domain"
)

func (m *MemoryStore) AcceptIMInbound(_ context.Context, in domain.IMInbound) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k := in.GroupClaim; k[0] != "" && !m.claimIMGroupLocked(k[0], k[1], k[2], k[3]) {
		in.State = "context"
	}
	for id, row := range m.imInbox {
		if row.DedupeKey == in.DedupeKey {
			if row.State == "context" && in.State != "context" {
				row.State, row.Payload, row.NextAt = "pending", bytes.Clone(in.Payload), in.NextAt
				m.imInbox[id] = row
				m.adjustPendingDebounceLocked(row.SessionKey, row.NextAt)
			} else if row.State == "done" && row.Result == domain.IMContextOnly && in.State == "context" && isDwsPayload(in.Payload) {
				row.State, row.Payload, row.NextAt, row.Result, row.Attempts = "context", bytes.Clone(in.Payload), in.NextAt, "", 0
				m.imInbox[id] = row
			}
			return nil
		}
	}
	if in.State != "context" {
		in.State = "pending"
	}
	in.Payload = bytes.Clone(in.Payload)
	m.imInbox[in.ID] = in
	if in.State == "pending" {
		m.adjustPendingDebounceLocked(in.SessionKey, in.NextAt)
	}
	return nil
}

// adjustPendingDebounceLocked wakes earlier debounced messages when an immediate message arrives,
// or slides their debounce deadline forward when another delayed attachment arrives.
func (m *MemoryStore) adjustPendingDebounceLocked(sessionKey string, nextAt time.Time) {
	now := time.Now().UTC()
	for id, row := range m.imInbox {
		if row.SessionKey != sessionKey || row.State != "pending" || row.Attempts != 0 {
			continue
		}
		if nextAt.Sub(now) <= time.Second {
			if row.NextAt.After(nextAt) {
				row.NextAt = nextAt
				m.imInbox[id] = row
			}
		} else if row.NextAt.After(now) && row.NextAt.Before(nextAt) {
			row.NextAt = nextAt
			m.imInbox[id] = row
		}
	}
}

func (p *PostgresStore) AcceptIMInbound(ctx context.Context, in domain.IMInbound) error {
	k := in.GroupClaim
	if k[0] == "" {
		if err := insertIMInbound(ctx, p.pool, in); err != nil {
			return err
		}
		if in.State != "context" {
			return adjustPendingDebounce(ctx, p.pool, in.SessionKey, in.NextAt)
		}
		return nil
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	owns, err := claimIMGroup(ctx, tx, k[0], k[1], k[2], k[3])
	if err != nil {
		return err
	}
	if !owns {
		in.State = "context"
	}
	if err := insertIMInbound(ctx, tx, in); err != nil {
		return err
	}
	if in.State != "context" {
		if err := adjustPendingDebounce(ctx, tx, in.SessionKey, in.NextAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func adjustPendingDebounce(ctx context.Context, q imExecutor, sessionKey string, nextAt time.Time) error {
	now := time.Now().UTC()
	if nextAt.Sub(now) <= time.Second {
		_, err := q.Exec(ctx, `UPDATE im_inbox SET next_at=$2
			WHERE session_key=$1 AND state='pending' AND attempts=0 AND next_at>$2`,
			sessionKey, nextAt)
		return err
	}
	_, err := q.Exec(ctx, `UPDATE im_inbox SET next_at=$3
		WHERE session_key=$1 AND state='pending' AND attempts=0 AND next_at>$2 AND next_at<$3`,
		sessionKey, now, nextAt)
	return err
}

type imExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func insertIMInbound(ctx context.Context, q imExecutor, in domain.IMInbound) error {
	if in.State != "context" {
		in.State = "pending"
	}
	_, err := q.Exec(ctx, `INSERT INTO im_inbox(id,dedupe_key,session_key,payload,next_at,state)
	VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(dedupe_key) DO UPDATE SET state=EXCLUDED.state,payload=EXCLUDED.payload,next_at=EXCLUDED.next_at,result='',attempts=0
    WHERE (im_inbox.state='context' AND EXCLUDED.state='pending')
       OR (im_inbox.state='done' AND im_inbox.result=$7 AND EXCLUDED.state='context' AND EXCLUDED.payload->>'Source'='pull')`, in.ID, in.DedupeKey, in.SessionKey, in.Payload, in.NextAt, in.State, domain.IMContextOnly)
	return err
}

func (m *MemoryStore) ClaimIMInbound(_ context.Context, now, until time.Time, token string) (domain.IMInbound, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	busy := map[string]bool{}
	rows := slices.SortedFunc(maps.Values(m.imInbox), func(a, b domain.IMInbound) int { return strings.Compare(a.ID, b.ID) })
	for _, in := range rows {
		if in.State != "pending" && in.State != "running" || busy[in.SessionKey] {
			continue
		}
		busy[in.SessionKey] = true
		if in.NextAt.After(now) || in.State == "running" && in.LeaseUntil.After(now) {
			continue
		}
		in.State, in.LeaseToken, in.LeaseUntil = "running", token, until
		in.Attempts++
		m.imInbox[in.ID] = in
		in.Payload = bytes.Clone(in.Payload)
		return in, nil
	}
	return domain.IMInbound{}, ErrNotFound
}

func (p *PostgresStore) ClaimIMInbound(ctx context.Context, now, until time.Time, token string) (domain.IMInbound, error) {
	var in domain.IMInbound
	err := p.pool.QueryRow(ctx, `WITH candidate AS (
		SELECT i.id FROM im_inbox i WHERE (i.state='pending' OR i.state='running' AND i.lease_until<=$1)
		AND i.next_at<=$1 AND NOT EXISTS (
			SELECT 1 FROM im_inbox earlier WHERE earlier.session_key=i.session_key AND earlier.id<i.id
			AND earlier.state IN ('pending','running'))
		ORDER BY i.id LIMIT 1 FOR UPDATE OF i SKIP LOCKED
	) UPDATE im_inbox i SET state='running',lease_until=$2,lease_token=$3,attempts=i.attempts+1 FROM candidate
	WHERE i.id=candidate.id RETURNING i.id,i.dedupe_key,i.session_key,i.payload,i.state,i.next_at,i.lease_until,i.lease_token,i.attempts,i.ticket_id,i.reply_id,i.result`, now, until, token).
		Scan(&in.ID, &in.DedupeKey, &in.SessionKey, &in.Payload, &in.State, &in.NextAt, &in.LeaseUntil, &in.LeaseToken, &in.Attempts, &in.TicketID, &in.ReplyID, &in.Result)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return in, err
}

func (m *MemoryStore) FinishIMInbound(_ context.Context, in domain.IMInbound) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.imInbox[in.ID]
	if !ok || row.LeaseToken != in.LeaseToken || row.State != "running" {
		return ErrConflict
	}
	row.State, row.NextAt, row.LeaseToken, row.Result = in.State, in.NextAt, "", in.Result
	if in.Result == "model_unconfigured" {
		row.Attempts--
	}
	m.imInbox[row.ID] = row
	return nil
}

func (p *PostgresStore) FinishIMInbound(ctx context.Context, in domain.IMInbound) error {
	tag, err := p.pool.Exec(ctx, `UPDATE im_inbox SET state=$3,next_at=$4,lease_until=NULL,lease_token='',result=$5,
	attempts=attempts-CASE WHEN $5='model_unconfigured' THEN 1 ELSE 0 END
	WHERE id=$1 AND lease_token=$2 AND state='running'`, in.ID, in.LeaseToken, in.State, in.NextAt, in.Result)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

func (m *MemoryStore) HasBlockedIMInbound(_ context.Context, accountID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, row := range m.imInbox {
		if row.State != "pending" || row.Result != "model_unconfigured" {
			continue
		}
		var msg struct{ AccountID string }
		if json.Unmarshal(row.Payload, &msg) == nil && msg.AccountID == accountID {
			return true, nil
		}
	}
	return false, nil
}

func (p *PostgresStore) HasBlockedIMInbound(ctx context.Context, accountID string) (bool, error) {
	var blocked bool
	err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM im_inbox
		WHERE state='pending' AND result='model_unconfigured' AND payload->>'AccountID'=$1)`, accountID).Scan(&blocked)
	return blocked, err
}

func imPayloadField(raw json.RawMessage) (platformMsgID, senderID string) {
	var msg struct {
		PlatformMsgID string `json:"PlatformMsgID"`
		SenderID      string `json:"SenderID"`
	}
	_ = json.Unmarshal(raw, &msg)
	return msg.PlatformMsgID, msg.SenderID
}

func (m *MemoryStore) HasLaterPendingIMInbound(_ context.Context, sessionKey, afterID, senderID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, row := range m.imInbox {
		if row.SessionKey != sessionKey || row.State != "pending" || row.ID <= afterID {
			continue
		}
		if senderID != "" {
			_, msgSender := imPayloadField(row.Payload)
			if msgSender != senderID {
				continue
			}
		}
		return true, nil
	}
	return false, nil
}

func (p *PostgresStore) HasLaterPendingIMInbound(ctx context.Context, sessionKey, afterID, senderID string) (bool, error) {
	var exists bool
	err := p.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM im_inbox
		WHERE session_key=$1 AND state='pending' AND id>$2
		  AND ($3='' OR payload->>'SenderID'=$3)
	)`, sessionKey, afterID, senderID).Scan(&exists)
	return exists, err
}

func (m *MemoryStore) MarkIMPendingClarification(_ context.Context, sessionKey string, platformMsgIDs []string) error {
	if len(platformMsgIDs) == 0 {
		return nil
	}
	want := make(map[string]bool, len(platformMsgIDs))
	for _, id := range platformMsgIDs {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, row := range m.imInbox {
		if row.SessionKey != sessionKey || (row.State != "done" && row.State != "running" && row.State != "context") {
			continue
		}
		msgID, _ := imPayloadField(row.Payload)
		if want[msgID] {
			row.Result = domain.IMPendingClarification
			m.imInbox[id] = row
		}
	}
	return nil
}

func (p *PostgresStore) MarkIMPendingClarification(ctx context.Context, sessionKey string, platformMsgIDs []string) error {
	if len(platformMsgIDs) == 0 {
		return nil
	}
	_, err := p.pool.Exec(ctx, `UPDATE im_inbox SET result=$3
		WHERE session_key=$1 AND state IN ('done','running','context')
		  AND payload->>'PlatformMsgID' = ANY($2)`, sessionKey, platformMsgIDs, domain.IMPendingClarification)
	return err
}

func (m *MemoryStore) ListIMPendingClarification(_ context.Context, sessionKey string, since time.Time) ([]json.RawMessage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rows := slices.SortedFunc(maps.Values(m.imInbox), func(a, b domain.IMInbound) int { return strings.Compare(a.ID, b.ID) })
	var out []json.RawMessage
	for _, row := range rows {
		if row.SessionKey == sessionKey && row.Result == domain.IMPendingClarification && !row.NextAt.Before(since) {
			out = append(out, bytes.Clone(row.Payload))
		}
	}
	return out, nil
}

func (p *PostgresStore) ListIMPendingClarification(ctx context.Context, sessionKey string, since time.Time) ([]json.RawMessage, error) {
	rows, err := p.pool.Query(ctx, `SELECT payload FROM im_inbox
		WHERE session_key=$1 AND result=$2 AND next_at>=$3
		ORDER BY id ASC`, sessionKey, domain.IMPendingClarification, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}

func (m *MemoryStore) ClearIMPendingClarification(_ context.Context, sessionKey string, platformMsgIDs []string) error {
	want := make(map[string]bool, len(platformMsgIDs))
	for _, id := range platformMsgIDs {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, row := range m.imInbox {
		if row.SessionKey != sessionKey || row.Result != domain.IMPendingClarification {
			continue
		}
		if len(want) > 0 {
			msgID, _ := imPayloadField(row.Payload)
			if !want[msgID] {
				continue
			}
		}
		if row.State == "context" {
			row.Result = domain.IMContextOnly
		} else {
			row.Result = ""
		}
		m.imInbox[id] = row
	}
	return nil
}

func (p *PostgresStore) ClearIMPendingClarification(ctx context.Context, sessionKey string, platformMsgIDs []string) error {
	if len(platformMsgIDs) > 0 {
		_, err := p.pool.Exec(ctx, `UPDATE im_inbox SET result=CASE WHEN state='context' THEN $4 ELSE '' END
			WHERE session_key=$1 AND result=$2 AND payload->>'PlatformMsgID' = ANY($3)`,
			sessionKey, domain.IMPendingClarification, platformMsgIDs, domain.IMContextOnly)
		return err
	}
	_, err := p.pool.Exec(ctx, `UPDATE im_inbox SET result=CASE WHEN state='context' THEN $3 ELSE '' END
		WHERE session_key=$1 AND result=$2`,
		sessionKey, domain.IMPendingClarification, domain.IMContextOnly)
	return err
}

// Only the private persistence record includes address, content and actor.
type imDeliveryData struct {
	ProjectID, AccountID, ConversationID, ConversationType, ReporterID string
	Kind, Title, Text, ManualActor                                     string
	Mentions                                                           []string
}

func imData(d domain.IMDelivery) imDeliveryData {
	return imDeliveryData{d.ProjectID, d.AccountID, d.ConversationID, d.ConversationType, d.ReporterID, d.Kind, d.Title, d.Text, d.ManualActor, d.Mentions}
}

func (s imDeliveryData) apply(d *domain.IMDelivery) {
	d.ProjectID, d.AccountID, d.ConversationID, d.ConversationType, d.ReporterID = s.ProjectID, s.AccountID, s.ConversationID, s.ConversationType, s.ReporterID
	d.Kind, d.Title, d.Text, d.ManualActor, d.Mentions = s.Kind, s.Title, s.Text, s.ManualActor, s.Mentions
}

func (m *MemoryStore) queueIMDeliveryLocked(d domain.IMDelivery) (string, error) {
	for _, prev := range m.imOutbox {
		if prev.ActionKey == d.ActionKey {
			if d.ManualActor != "" && prev.Text != d.Text {
				return "", ErrConflict
			}
			return prev.ID, nil
		}
	}
	d.State = "pending"
	d.Mentions = slices.Clone(d.Mentions)
	m.imOutbox[d.ID] = d
	return d.ID, nil
}

func (m *MemoryStore) QueueIMDelivery(_ context.Context, d domain.IMDelivery) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queueIMDeliveryLocked(d)
}

type imRowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func insertIMDelivery(ctx context.Context, q imRowQuerier, d domain.IMDelivery) (string, error) {
	raw, err := json.Marshal(imData(d))
	if err != nil {
		return "", err
	}
	var id string
	var before []byte
	err = q.QueryRow(ctx, `INSERT INTO im_outbox(id,action_key,session_key,ticket_id,payload,next_at)
	VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(action_key) DO UPDATE SET action_key=im_outbox.action_key
	RETURNING id,payload`, d.ID, d.ActionKey, d.SessionKey, d.TicketID, raw, d.NextAt).Scan(&id, &before)
	if err == nil && d.ManualActor != "" {
		var prev imDeliveryData
		if json.Unmarshal(before, &prev) != nil || prev.Text != d.Text {
			return "", ErrConflict
		}
	}
	return id, err
}

func (p *PostgresStore) QueueIMDelivery(ctx context.Context, d domain.IMDelivery) (string, error) {
	return insertIMDelivery(ctx, p.pool, d)
}

func (m *MemoryStore) ClaimIMDelivery(_ context.Context, now, until time.Time) (domain.IMDelivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	busy := map[string]bool{}
	rows := slices.SortedFunc(maps.Values(m.imOutbox), func(a, b domain.IMDelivery) int { return strings.Compare(a.ID, b.ID) })
	for _, d := range rows {
		if d.State == "sending" && !d.LeaseUntil.After(now) {
			d.State, d.Result = "unknown", "receipt_missing"
			m.imOutbox[d.ID] = d
			continue
		}
		if d.State != "pending" && d.State != "sending" || busy[d.SessionKey] {
			continue
		}
		busy[d.SessionKey] = true
		if d.State != "pending" || d.NextAt.After(now) {
			continue
		}
		d.State, d.LeaseUntil = "sending", until
		d.Attempts++
		m.imOutbox[d.ID] = d
		d.Mentions = slices.Clone(d.Mentions)
		return d, nil
	}
	return domain.IMDelivery{}, ErrNotFound
}

func (p *PostgresStore) ClaimIMDelivery(ctx context.Context, now, until time.Time) (domain.IMDelivery, error) {
	_, err := p.pool.Exec(ctx, `UPDATE im_outbox SET state='unknown',result='receipt_missing' WHERE state='sending' AND lease_until<=$1`, now)
	if err != nil {
		return domain.IMDelivery{}, err
	}
	return scanIMDelivery(p.pool.QueryRow(ctx, `WITH candidate AS (
		SELECT o.id FROM im_outbox o WHERE o.state='pending' AND o.next_at<=$1 AND NOT EXISTS (
			SELECT 1 FROM im_outbox earlier WHERE earlier.session_key=o.session_key AND earlier.id<o.id
			AND earlier.state IN ('pending','sending'))
		ORDER BY o.id LIMIT 1 FOR UPDATE OF o SKIP LOCKED
	) UPDATE im_outbox o SET state='sending',lease_until=$2,attempts=o.attempts+1 FROM candidate WHERE o.id=candidate.id
	RETURNING o.id,o.action_key,o.session_key,o.ticket_id,o.payload,o.state,o.next_at,o.lease_until,o.attempts,o.result,o.receipt`, now, until))
}

func scanIMDelivery(row pgx.Row) (domain.IMDelivery, error) {
	var d domain.IMDelivery
	var raw []byte
	err := row.Scan(&d.ID, &d.ActionKey, &d.SessionKey, &d.TicketID, &raw, &d.State, &d.NextAt, &d.LeaseUntil, &d.Attempts, &d.Result, &d.Receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	var payload imDeliveryData
	if err := json.Unmarshal(raw, &payload); err != nil {
		return d, err
	}
	payload.apply(&d)
	return d, nil
}

func (m *MemoryStore) GetIMDelivery(_ context.Context, id string) (domain.IMDelivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.imOutbox[id]
	if !ok {
		return d, ErrNotFound
	}
	d.Mentions = slices.Clone(d.Mentions)
	return d, nil
}

func (p *PostgresStore) GetIMDelivery(ctx context.Context, id string) (domain.IMDelivery, error) {
	return scanIMDelivery(p.pool.QueryRow(ctx, `SELECT id,action_key,session_key,ticket_id,payload,state,next_at,
	COALESCE(lease_until,next_at),attempts,result,receipt FROM im_outbox WHERE id=$1`, id))
}

func (m *MemoryStore) FinishIMDelivery(_ context.Context, d domain.IMDelivery, event *domain.TicketEvent) error {
	m.mu.Lock()
	row, ok := m.imOutbox[d.ID]
	if !ok || row.Attempts != d.Attempts || row.State != "sending" {
		m.mu.Unlock()
		return ErrConflict
	}
	row.State, row.Result, row.NextAt, row.Receipt = d.State, d.Result, d.NextAt, d.Receipt
	m.imOutbox[d.ID] = row
	if event != nil {
		m.appendTicketEventLocked(event, false)
	}
	m.mu.Unlock()
	if event != nil {
		m.changes.emit(Change{Kind: "ticket", ProjectID: d.ProjectID, TicketID: d.TicketID})
	}
	return nil
}

func (p *PostgresStore) FinishIMDelivery(ctx context.Context, d domain.IMDelivery, event *domain.TicketEvent) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE im_outbox SET state=$2,result=$3,next_at=$4,lease_until=NULL,receipt=$6 WHERE id=$1 AND attempts=$5 AND state='sending'`, d.ID, d.State, d.Result, d.NextAt, d.Attempts, d.Receipt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	if event != nil {
		if err := insertEvent(ctx, tx, event, false); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if event != nil {
		p.changes.emit(Change{Kind: "ticket", ProjectID: d.ProjectID, TicketID: d.TicketID})
	}
	return nil
}

type imInboundContextKey struct{}

func WithIMInbound(ctx context.Context, in domain.IMInbound) context.Context {
	return context.WithValue(ctx, imInboundContextKey{}, in)
}

func IMInboundContext(ctx context.Context) domain.IMInbound {
	in, _ := ctx.Value(imInboundContextKey{}).(domain.IMInbound)
	return in
}

func (m *MemoryStore) recordIMEffectLocked(ctx context.Context, ticketID string) error {
	in := IMInboundContext(ctx)
	if in.ID == "" {
		return nil
	}
	row, ok := m.imInbox[in.ID]
	if !ok || row.State != "running" || row.LeaseToken != in.LeaseToken || row.TicketID != "" {
		return ErrConflict
	}
	row.TicketID = ticketID
	m.imInbox[in.ID] = row
	return nil
}

func recordIMEffect(ctx context.Context, tx pgx.Tx, ticketID string) error {
	in := IMInboundContext(ctx)
	if in.ID == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, `UPDATE im_inbox SET ticket_id=$3 WHERE id=$1 AND lease_token=$2 AND state='running' AND ticket_id=''`, in.ID, in.LeaseToken, ticketID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

func ticketIMDelivery(t *domain.Ticket, key, kind, text string, when time.Time) domain.IMDelivery {
	return domain.IMDelivery{
		ID: domain.NewID("imo"), ActionKey: key, NextAt: when, Kind: kind, Text: text,
		SessionKey: domain.IMSessionKey(t.ProjectID, t.SourceAccountID, t.ConversationType, t.ConversationID, t.ReporterID),
		TicketID:   t.ID, ProjectID: t.ProjectID, AccountID: t.SourceAccountID, ConversationType: t.ConversationType,
		ConversationID: t.ConversationID, ReporterID: t.ReporterID, Mentions: t.ParticipantIDs(),
	}
}

func imAcknowledgement(ctx context.Context, t *domain.Ticket) domain.IMDelivery {
	in := IMInboundContext(ctx)
	if in.ID == "" || t.SourceAccountID == "" {
		return domain.IMDelivery{}
	}
	return ticketIMDelivery(t, in.ID+":reply", "ack", "问题已收到，已为您创建工单 "+t.Number+"，正在为您排查处理中。", t.CreatedAt)
}

// WithIMAppendAcknowledgement queues the user's acknowledgement with the ticket write.
func WithIMAppendAcknowledgement(ctx context.Context) context.Context {
	return context.WithValue(ctx, imAppendAcknowledgementKey{}, true)
}

type imAppendAcknowledgementKey struct{}

func imAppendAcknowledgement(ctx context.Context, t *domain.Ticket) domain.IMDelivery {
	in := IMInboundContext(ctx)
	if ctx.Value(imAppendAcknowledgementKey{}) != true || in.ID == "" || t.SourceAccountID == "" ||
		t.HandlingMode == domain.HandlingModeHuman || t.Status == domain.TicketStatusClosed {
		return domain.IMDelivery{}
	}
	return ticketIMDelivery(t, in.ID+":reply", "append_ack", "补充信息已收到，已关联至工单 "+t.Number+"。", t.UpdatedAt)
}

func imStatusDelivery(t *domain.Ticket, before domain.TicketStatus, events []*domain.TicketEvent) domain.IMDelivery {
	if t.SourceAccountID == "" || before == t.Status || t.HandlingMode == domain.HandlingModeHuman {
		return domain.IMDelivery{}
	}
	if event := domain.IMStatusEvent(t.Status, events); event != nil {
		return ticketIMDelivery(t, event.ID+":status", string(t.Status), event.ID, event.CreatedAt)
	}
	return domain.IMDelivery{}
}

func (m *MemoryStore) RecordIMReply(_ context.Context, in domain.IMInbound, d domain.IMDelivery) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.imInbox[in.ID]
	if !ok || row.State != "running" || row.LeaseToken != in.LeaseToken {
		return "", ErrConflict
	}
	id, err := m.queueIMDeliveryLocked(d)
	if err != nil {
		return "", err
	}
	row.ReplyID = id
	m.imInbox[in.ID] = row
	return id, nil
}

func (p *PostgresStore) RecordIMReply(ctx context.Context, in domain.IMInbound, d domain.IMDelivery) (string, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	id, err := insertIMDelivery(ctx, tx, d)
	if err != nil {
		return "", err
	}
	tag, err := tx.Exec(ctx, `UPDATE im_inbox SET reply_id=$3 WHERE id=$1 AND lease_token=$2 AND state='running'`, in.ID, in.LeaseToken, id)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", ErrConflict
	}
	return id, tx.Commit(ctx)
}

func (m *MemoryStore) ListIMContext(_ context.Context, session string, before time.Time, limit int, includeDws bool) ([]json.RawMessage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rows := slices.SortedFunc(maps.Values(m.imInbox), func(a, b domain.IMInbound) int { return strings.Compare(b.ID, a.ID) })
	messages := make([]json.RawMessage, 0, limit)
	for _, row := range rows {
		if row.SessionKey == session && (row.State == "context" || row.State == "done") && !row.NextAt.Before(before) {
			if !includeDws && row.State == "context" {
				var msg struct{ Source string }
				if json.Unmarshal(row.Payload, &msg) == nil && msg.Source == "pull" {
					continue
				}
			}
			messages = append(messages, bytes.Clone(row.Payload))
			if len(messages) == limit {
				break
			}
		}
	}
	return messages, nil
}

func (p *PostgresStore) ListIMContext(ctx context.Context, session string, before time.Time, limit int, includeDws bool) ([]json.RawMessage, error) {
	rows, err := p.pool.Query(ctx, `SELECT payload FROM im_inbox WHERE session_key=$1 AND next_at>=$2
       AND state IN ('context','done') AND ($4 OR state<>'context' OR payload->>'Source' IS DISTINCT FROM 'pull')
       ORDER BY id DESC LIMIT $3`, session, before, limit, includeDws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}

func (m *MemoryStore) cancelPendingIMLocked(ticketID string) {
	for id, d := range m.imOutbox {
		if d.TicketID == ticketID && d.State == "pending" && d.ManualActor == "" {
			d.State, d.Result = "cancelled", "human_handling"
			m.imOutbox[id] = d
		}
	}
}

func cancelPendingIM(ctx context.Context, tx pgx.Tx, ticketID string) error {
	_, err := tx.Exec(ctx, `UPDATE im_outbox SET state='cancelled', result='human_handling'
        WHERE ticket_id=$1 AND state='pending' AND COALESCE(payload->>'ManualActor','')=''`, ticketID)
	return err
}

func (m *MemoryStore) ListTicketIMDeliveries(_ context.Context, ticketID string) ([]domain.IMDelivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []domain.IMDelivery{}
	for _, item := range m.imOutbox {
		if item.TicketID == ticketID {
			item.Mentions = slices.Clone(item.Mentions)
			out = append(out, item)
		}
	}
	slices.SortFunc(out, func(a, b domain.IMDelivery) int { return strings.Compare(b.ID, a.ID) })
	return out[:min(20, len(out))], nil
}

func (p *PostgresStore) ListTicketIMDeliveries(ctx context.Context, ticketID string) ([]domain.IMDelivery, error) {
	rows, err := p.pool.Query(ctx, `SELECT id,action_key,session_key,ticket_id,payload,state,next_at,
	COALESCE(lease_until,next_at),attempts,result,receipt FROM im_outbox WHERE ticket_id=$1 ORDER BY id DESC LIMIT 20`, ticketID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.IMDelivery, error) { return scanIMDelivery(row) })
}
