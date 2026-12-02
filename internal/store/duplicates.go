package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niuma/internal/domain"
)

func ResolvedOriginal(t *domain.Ticket) bool {
	if t == nil || t.Status != domain.TicketStatusClosed {
		return false
	}
	switch t.Resolution {
	case "fixed":
		return strings.TrimSpace(t.FixedVersion) != ""
	case "resolved", "reporter_confirmed":
		return strings.TrimSpace(t.HumanConclusionMD) != "" ||
			(t.AIConclusion != nil && len(t.AIConclusion.Evidence) > 0)
	default:
		return false
	}
}

func originalChanged(before, after *domain.Ticket) bool {
	return ResolvedOriginal(before) && (!ResolvedOriginal(after) ||
		before.Resolution != after.Resolution || before.HumanConclusionMD != after.HumanConclusionMD ||
		before.FixedVersion != after.FixedVersion || before.AffectedVersion != after.AffectedVersion ||
		before.FixRef != after.FixRef || !reflect.DeepEqual(before.AIConclusion, after.AIConclusion))
}

func duplicateEvent(ticketID string, relation *domain.TicketDuplicate, kind string) *domain.TicketEvent {
	payload, _ := json.Marshal(relation)
	return &domain.TicketEvent{ID: domain.NewID("tevt"), TicketID: ticketID, Type: kind,
		Actor: relation.Actor, Payload: payload, CreatedAt: relation.UpdatedAt}
}

func (m *MemoryStore) TicketDuplicates(_ context.Context, id string) (*domain.TicketDuplicate, []domain.TicketDuplicate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []domain.TicketDuplicate
	for _, relation := range m.duplicates {
		if relation.TargetID == id {
			out = append(out, *copyDuplicate(relation))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TicketID < out[j].TicketID })
	return copyDuplicate(m.duplicates[id]), out, nil
}

func copyDuplicate(r *domain.TicketDuplicate) *domain.TicketDuplicate {
	if r == nil {
		return nil
	}
	copy := *r
	copy.Request = nil
	copy.Evidence = append([]domain.Evidence(nil), r.Evidence...)
	return &copy
}

func (p *PostgresStore) TicketDuplicates(ctx context.Context, id string) (*domain.TicketDuplicate, []domain.TicketDuplicate, error) {
	rows, err := p.pool.Query(ctx, "SELECT payload FROM ticket_duplicates WHERE ticket_id=$1 OR original_id=$1 ORDER BY ticket_id", id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var forward *domain.TicketDuplicate
	var reverse []domain.TicketDuplicate
	for rows.Next() {
		var r domain.TicketDuplicate
		if err := rows.Scan(&r); err != nil {
			return nil, nil, err
		}
		if r.TicketID == id {
			forward = &r
		} else {
			reverse = append(reverse, r)
		}
	}
	return forward, reverse, rows.Err()
}

// ChangeTicketDuplicate commits the relationship, both timelines and an optional conclusion together.
func (m *MemoryStore) ChangeTicketDuplicate(_ context.Context, t *domain.Ticket, r domain.TicketDuplicate, events ...*domain.TicketEvent) error {
	m.mu.Lock()
	affected, err := m.changeTicketDuplicate(t, &r, events)
	m.mu.Unlock()
	if err == nil {
		for _, id := range affected {
			m.changes.emit(Change{Kind: "ticket", ProjectID: t.ProjectID, TicketID: id})
		}
	}
	return err
}

func (m *MemoryStore) changeTicketDuplicate(t *domain.Ticket, r *domain.TicketDuplicate, events []*domain.TicketEvent) ([]string, error) {
	current := m.tickets[t.ID]
	if current == nil {
		return nil, ErrNotFound
	}
	if r.Request != nil && r.Request.Valid() {
		if prior, ok := m.requests[requestMapKey(t.ID, *r.Request)]; ok {
			if prior.Hash != r.Request.Hash {
				return nil, ErrConflict
			}
			return nil, nil
		}
	}
	if current.Revision != t.Revision || (r.Actor == "agent:ticket" && (current.Status != domain.TicketStatusInvestigating || current.HandlingMode != domain.HandlingModeAI)) {
		return nil, ErrConflict
	}
	old := m.duplicates[t.ID]
	if r.TargetID == "" && old == nil {
		if r.Request != nil && r.Request.Valid() {
			m.requests[requestMapKey(t.ID, *r.Request)] = storedRequest{Hash: r.Request.Hash, Status: 200}
		}
		return nil, nil
	}
	var targetResolved bool
	if r.TargetID != "" {
		target := m.tickets[r.TargetID]
		if target == nil || target.ProjectID != current.ProjectID {
			return nil, ErrNotFound
		}
		targetResolved = ResolvedOriginal(target)
		if (r.Actor == "agent:ticket" && !targetResolved) || target.Revision != r.TargetRevision || m.duplicates[target.ID] != nil || target.ID == t.ID {
			return nil, ErrConflict
		}
		if review := m.kbReviews[target.ID]; review != nil && (review.State == "needs_review" || review.State == "rechecking") && r.Actor == "agent:ticket" {
			return nil, ErrConflict
		}
		for _, edge := range m.duplicates {
			if edge.TargetID == t.ID {
				return nil, ErrConflict
			}
		}
	}
	if m.duplicates == nil {
		m.duplicates = make(map[string]*domain.TicketDuplicate)
	}
	if old != nil {
		if old.TargetID != r.TargetID && m.kbReviews[old.TargetID] != nil {
			m.enqueueKBReview(old.TargetID, true)
		}
		delete(m.duplicates, t.ID)
	}
	if r.TargetID != "" {
		m.duplicates[t.ID] = copyDuplicate(r)
		if targetResolved {
			m.enqueueKBReview(r.TargetID, false)
		}
	}
	t.Revision++
	m.tickets[t.ID] = cloneTicket(t)
	affected, relationEvents := duplicateEvents(t.ID, r, old)
	for _, ev := range append(events, relationEvents...) {
		m.appendTicketEventLocked(ev, false)
	}
	if r.Request != nil && r.Request.Valid() {
		m.requests[requestMapKey(t.ID, *r.Request)] = storedRequest{Hash: r.Request.Hash, Status: 200}
	}
	return affected, nil
}

func duplicateEvents(id string, r, old *domain.TicketDuplicate) ([]string, []*domain.TicketEvent) {
	affected := []string{id}
	var events []*domain.TicketEvent
	if old != nil && old.TargetID != r.TargetID {
		removed := *old
		removed.Actor, removed.UpdatedAt, removed.Reason = r.Actor, r.UpdatedAt, r.Reason
		events = append(events, duplicateEvent(id, &removed, "duplicate_unlinked"), duplicateEvent(old.TargetID, &removed, "duplicate_unlinked"))
		affected = append(affected, old.TargetID)
	}
	if r.TargetID != "" {
		events = append(events, duplicateEvent(id, r, "duplicate_linked"), duplicateEvent(r.TargetID, r, "duplicate_linked"))
		affected = append(affected, r.TargetID)
	}
	return affected, events
}

func (p *PostgresStore) ChangeTicketDuplicate(ctx context.Context, t *domain.Ticket, r domain.TicketDuplicate, events ...*domain.TicketEvent) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The lock also makes an original's ordinary UPDATE serialize with a link.
	var old *domain.TicketDuplicate
	var previous domain.TicketDuplicate
	err = tx.QueryRow(ctx, "SELECT payload FROM ticket_duplicates WHERE ticket_id=$1", t.ID).Scan(&previous)
	if err == nil {
		old = &previous
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	ids := []string{t.ID}
	if r.TargetID != "" {
		ids = append(ids, r.TargetID)
	}
	if old != nil {
		ids = append(ids, old.TargetID)
	}
	sort.Strings(ids)
	for i, id := range ids {
		if i > 0 && ids[i-1] == id {
			continue
		}
		var project string
		if err := tx.QueryRow(ctx, "SELECT project_id FROM tickets WHERE id=$1 FOR UPDATE", id).Scan(&project); errors.Is(err, pgx.ErrNoRows) || (err == nil && project != t.ProjectID) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
	}
	if r.Request != nil && r.Request.Valid() {
		if _, found, err := loadRequest(ctx, tx, t.ID, *r.Request); err != nil {
			return err
		} else if found {
			return nil
		}
	}
	var rev int64
	var status, mode string
	if err := tx.QueryRow(ctx, "SELECT revision,status,handling_mode FROM tickets WHERE id=$1", t.ID).Scan(&rev, &status, &mode); err != nil {
		return err
	}
	if rev != t.Revision || (r.Actor == "agent:ticket" && (status != "investigating" || mode != "ai")) {
		return ErrConflict
	}
	if old == nil && r.TargetID == "" {
		if r.Request != nil && r.Request.Valid() {
			if err := saveRequest(ctx, tx, t.ID, *r.Request, 200, nil); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		return nil
	}
	var targetResolved bool
	if r.TargetID != "" {
		if r.TargetID == t.ID {
			return ErrConflict
		}
		var valid bool
		err := tx.QueryRow(ctx, `SELECT status='closed' AND (
			(resolution='fixed' AND btrim(fixed_version)<>'') OR
			(resolution IN ('resolved','reporter_confirmed') AND
			 (btrim(human_conclusion_md)<>'' OR CASE WHEN jsonb_typeof(ai_conclusion->'evidence')='array' THEN jsonb_array_length(ai_conclusion->'evidence')>0 ELSE false END))),
			revision=$2 AND NOT EXISTS(SELECT 1 FROM ticket_duplicates WHERE ticket_id=$1 OR original_id=$3)
			AND NOT ($4='agent:ticket' AND EXISTS(SELECT 1 FROM ticket_kb_reviews WHERE original_id=$1 AND state IN ('needs_review','rechecking')))
			FROM tickets WHERE id=$1`, r.TargetID, r.TargetRevision, t.ID, r.Actor).Scan(&targetResolved, &valid)
		if err != nil {
			return err
		}
		if !valid || (r.Actor == "agent:ticket" && !targetResolved) {
			return ErrConflict
		}
		data, err := json.Marshal(&r)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO ticket_duplicates(ticket_id,original_id,payload) VALUES($1,$2,$3)
			ON CONFLICT(ticket_id) DO UPDATE SET original_id=excluded.original_id,payload=excluded.payload`, t.ID, r.TargetID, data)
		if err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, "DELETE FROM ticket_duplicates WHERE ticket_id=$1", t.ID); err != nil {
		return err
	}
	if old != nil && old.TargetID != r.TargetID {
		if err := queueKBReview(ctx, tx, old.TargetID, true, true); err != nil {
			return err
		}
	}
	if targetResolved {
		if err := queueKBReview(ctx, tx, r.TargetID, false, false); err != nil {
			return err
		}
	}
	affected, relationEvents := duplicateEvents(t.ID, &r, old)
	revision, err := p.updateTicketTx(ctx, tx, t, append(events, relationEvents...))
	if err != nil {
		return err
	}
	if r.Request != nil && r.Request.Valid() {
		if err := saveRequest(ctx, tx, t.ID, *r.Request, 200, nil); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	t.Revision = revision
	for _, id := range affected {
		p.changes.emit(Change{Kind: "ticket", ProjectID: t.ProjectID, TicketID: id})
	}
	return nil
}

func markDuplicateReview(r *domain.TicketDuplicate) {
	r.State = "needs_review"
	r.UpdatedAt = time.Now().UTC()
}
