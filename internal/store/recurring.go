package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"mendora/internal/domain"
)

type TicketKBProposal struct {
	Version   int64    `json:"version"`
	Path      string   `json:"path"`
	Before    string   `json:"before"`
	Content   string   `json:"content"`
	SourceIDs []string `json:"source_ids"`
}

type TicketKBReview struct {
	Proposal       *TicketKBProposal `json:"-"`
	OriginalID     string            `json:"original_id"`
	WantedVersion  int64             `json:"wanted_version"`
	AppliedVersion int64             `json:"applied_version"`
	State          string            `json:"state"`
	KBPath         string            `json:"kb_path"`
	LastCommit     string            `json:"last_commit"`
	LastResult     string            `json:"last_result"`
	nextAt         time.Time
	leaseToken     string
	leaseUntil     time.Time
}

func (m *MemoryStore) enqueueKBReview(id string, suspend bool) {
	if m.kbReviews == nil {
		m.kbReviews = make(map[string]*TicketKBReview)
	}
	review := m.kbReviews[id]
	if review == nil {
		review = &TicketKBReview{OriginalID: id, State: "pending"}
		m.kbReviews[id] = review
	}
	review.WantedVersion++
	review.nextAt = time.Time{}
	if suspend {
		review.State = "needs_review"
	} else if review.State == "completed" {
		review.State = "pending"
	}
}

func (m *MemoryStore) GetTicketKBReview(_ context.Context, id string) (TicketKBReview, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if review := m.kbReviews[id]; review != nil {
		return copyKBReview(*review), nil
	}
	return TicketKBReview{}, ErrNotFound
}

func (m *MemoryStore) ClaimTicketKBReview(_ context.Context, now, until time.Time, token string) (TicketKBReview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var chosen *TicketKBReview
	var num int
	for _, review := range m.kbReviews {
		if !reviewDue(*review, now) {
			continue
		}
		count := 0
		for _, edge := range m.duplicates {
			if edge.TargetID == review.OriginalID && edge.State == "active" {
				count++
			}
		}
		if chosen == nil || (review.State == "needs_review" && chosen.State != "needs_review") ||
			(review.State == chosen.State && (count > num || (count == num && (review.nextAt.Before(chosen.nextAt) || (review.nextAt.Equal(chosen.nextAt) && review.OriginalID < chosen.OriginalID))))) {
			chosen, num = review, count
		}
	}
	if chosen == nil {
		return TicketKBReview{}, ErrNotFound
	}
	chosen.leaseToken, chosen.leaseUntil = token, until
	return copyKBReview(*chosen), nil
}

func reviewDue(review TicketKBReview, now time.Time) bool {
	return review.WantedVersion > review.AppliedVersion && !now.Before(review.nextAt) && !now.Before(review.leaseUntil)
}

func (m *MemoryStore) FinishTicketKBReview(_ context.Context, review TicketKBReview, token string, retry time.Time, event *domain.TicketEvent) error {
	m.mu.Lock()
	current := m.kbReviews[review.OriginalID]
	if current == nil || current.leaseToken != token || time.Now().UTC().After(current.leaseUntil) {
		m.mu.Unlock()
		return ErrConflict
	}
	current.leaseToken, current.leaseUntil = "", time.Time{}
	if retry.IsZero() {
		current.AppliedVersion = review.WantedVersion
		if current.WantedVersion == review.WantedVersion {
			current.State = review.State
		}
		current.KBPath, current.LastCommit, current.LastResult = review.KBPath, review.LastCommit, review.LastResult
		current.Proposal = nil
		if event != nil {
			m.appendTicketEventLocked(event, false)
		}
	} else {
		current.nextAt = retry
	}
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "ticket", TicketID: review.OriginalID})
	return nil
}

func (m *MemoryStore) TicketKBPathSuspended(_ context.Context, project, path string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for id, review := range m.kbReviews {
		if review.KBPath == path && (review.State == "needs_review" || review.State == "rechecking") {
			if p := m.projects[m.tickets[id].ProjectID]; p != nil && p.Key == project {
				return true, nil
			}
		}
	}
	return false, nil
}

func queueKBReview(ctx context.Context, tx pgx.Tx, id string, suspend bool, existingOnly bool) error {
	if existingOnly {
		_, err := tx.Exec(ctx, `UPDATE ticket_kb_reviews SET wanted_version=wanted_version+1,next_at=now(),
			state=CASE WHEN $2 THEN 'needs_review' WHEN state='completed' THEN 'pending' ELSE state END WHERE original_id=$1`, id, suspend)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO ticket_kb_reviews(original_id,state) VALUES($1,CASE WHEN $2 THEN 'needs_review' ELSE 'pending' END)
	ON CONFLICT(original_id) DO UPDATE SET wanted_version=ticket_kb_reviews.wanted_version+1,next_at=now(),
	state=CASE WHEN $2 THEN 'needs_review' WHEN ticket_kb_reviews.state='completed' THEN 'pending' ELSE ticket_kb_reviews.state END`, id, suspend)
	return err
}

const reviewColumns = "original_id,wanted_version,applied_version,state,next_at,lease_token,lease_until,kb_path,last_commit,last_result,proposal"

func scanKBReview(row pgx.Row) (TicketKBReview, error) {
	var x TicketKBReview
	err := row.Scan(&x.OriginalID, &x.WantedVersion, &x.AppliedVersion, &x.State, &x.nextAt, &x.leaseToken, &x.leaseUntil, &x.KBPath, &x.LastCommit, &x.LastResult, &x.Proposal)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return x, err
}

func (p *PostgresStore) GetTicketKBReview(ctx context.Context, id string) (TicketKBReview, error) {
	return scanKBReview(p.pool.QueryRow(ctx, "SELECT "+reviewColumns+" FROM ticket_kb_reviews WHERE original_id=$1", id))
}

func (p *PostgresStore) ClaimTicketKBReview(ctx context.Context, now, until time.Time, token string) (TicketKBReview, error) {
	return scanKBReview(p.pool.QueryRow(ctx, `UPDATE ticket_kb_reviews SET lease_until=$2,lease_token=$3
	WHERE original_id=(SELECT r.original_id FROM ticket_kb_reviews r
	WHERE wanted_version>applied_version AND next_at<=$1 AND lease_until<=$1
	ORDER BY (state='needs_review') DESC,
	(SELECT count(*) FROM ticket_duplicates d WHERE d.original_id=r.original_id AND payload->>'state'='active') DESC,
	next_at,r.original_id FOR UPDATE OF r SKIP LOCKED LIMIT 1)
	RETURNING `+reviewColumns, now, until, token))
}

func (p *PostgresStore) FinishTicketKBReview(ctx context.Context, review TicketKBReview, token string, retry time.Time, event *domain.TicketEvent) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var updated string
	if retry.IsZero() {
		err = tx.QueryRow(ctx, `UPDATE ticket_kb_reviews SET lease_until=now(),lease_token='',applied_version=$3,
		state=CASE WHEN wanted_version=$3 THEN $4 ELSE state END,kb_path=$5,last_commit=$6,last_result=$7,proposal=NULL
		WHERE original_id=$1 AND lease_token=$2 AND lease_until>now() RETURNING original_id`,
			review.OriginalID, token, review.WantedVersion, review.State, review.KBPath, review.LastCommit, review.LastResult).Scan(&updated)
	} else {
		err = tx.QueryRow(ctx, `UPDATE ticket_kb_reviews SET lease_until=now(),lease_token='',next_at=$3
		WHERE original_id=$1 AND lease_token=$2 AND lease_until>now() RETURNING original_id`, review.OriginalID, token, retry).Scan(&updated)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if event != nil && retry.IsZero() {
		if err := insertEvent(ctx, tx, event, false); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: review.OriginalID})
	return nil
}

func (p *PostgresStore) TicketKBPathSuspended(ctx context.Context, project, path string) (bool, error) {
	var exists bool
	err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ticket_kb_reviews r JOIN tickets t ON t.id=r.original_id JOIN projects p ON p.id=t.project_id
	WHERE p.key=$1 AND r.kb_path=$2 AND r.state IN ('needs_review','rechecking'))`, project, path).Scan(&exists)
	return exists, err
}

func (m *MemoryStore) RecheckTicketKBReview(_ context.Context, id string, version int64, keep bool, event *domain.TicketEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	review := m.kbReviews[id]
	if review == nil {
		return ErrNotFound
	}
	if review.WantedVersion != version || !ResolvedOriginal(m.tickets[id]) || (review.State != "needs_review" && review.State != "rechecking") {
		return ErrConflict
	}
	if keep {
		review.State = "needs_review"
	} else {
		review.State = "rechecking"
	}
	m.enqueueKBReview(id, false)
	m.appendTicketEventLocked(event, false)
	return nil
}

func (p *PostgresStore) RecheckTicketKBReview(ctx context.Context, id string, version int64, keep bool, event *domain.TicketEvent) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status, resolution string
	err = tx.QueryRow(ctx, "SELECT status,resolution FROM tickets WHERE id=$1 FOR UPDATE", id).Scan(&status, &resolution)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status != "closed" || (resolution != "fixed" && resolution != "resolved" && resolution != "reporter_confirmed") {
		return ErrConflict
	}
	c, err := tx.Exec(ctx, `UPDATE ticket_kb_reviews SET wanted_version=wanted_version+1,next_at=now(),
		state=CASE WHEN $3 THEN 'needs_review' ELSE 'rechecking' END
		WHERE original_id=$1 AND wanted_version=$2 AND state IN ('needs_review','rechecking')`, id, version, keep)
	if err != nil {
		return err
	}
	if c.RowsAffected() == 0 {
		return ErrConflict
	}
	if err := insertEvent(ctx, tx, event, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func copyKBReview(review TicketKBReview) TicketKBReview {
	if review.Proposal != nil {
		cp := *review.Proposal
		cp.SourceIDs = append([]string(nil), cp.SourceIDs...)
		review.Proposal = &cp
	}
	return review
}

func (m *MemoryStore) StageTicketKBReview(_ context.Context, id, token string, proposal TicketKBProposal) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.kbReviews[id]
	if r == nil || r.leaseToken != token || r.WantedVersion != proposal.Version || !time.Now().UTC().Before(r.leaseUntil) {
		return ErrConflict
	}
	proposal.SourceIDs = append([]string(nil), proposal.SourceIDs...)
	r.Proposal = &proposal
	r.KBPath = proposal.Path
	return nil
}

func (p *PostgresStore) StageTicketKBReview(ctx context.Context, id, token string, proposal TicketKBProposal) error {
	c, err := p.pool.Exec(ctx, `UPDATE ticket_kb_reviews SET proposal=$4,kb_path=$5
	WHERE original_id=$1 AND lease_token=$2 AND wanted_version=$3 AND lease_until>now()`, id, token, proposal.Version, proposal, proposal.Path)
	if err != nil {
		return err
	}
	if c.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}
