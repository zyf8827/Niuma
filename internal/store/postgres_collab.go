package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"niuma/internal/domain"
)

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func mapWriteErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "source_key") {
		return ErrDuplicate
	}
	return err
}

func insertEvent(ctx context.Context, tx pgx.Tx, ev *domain.TicketEvent, consumed bool) error {
	if ev == nil {
		return nil
	}
	payload := ev.Payload
	if len(payload) == 0 {
		payload = []byte(`{}`)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO ticket_events (id, ticket_id, type, actor, payload, created_at, agent_trigger, source_key, agent_input_revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		ev.ID, ev.TicketID, ev.Type, ev.Actor, payload, ev.CreatedAt, ev.AgentTrigger, nullIfEmpty(ev.SourceKey), ev.AgentInputRevision)
	if err != nil {
		return mapWriteErr(err)
	}
	if !domain.IsSymptomSource(ev.Type) {
		return nil
	}
	state := "pending"
	if consumed {
		state = "done"
	}
	retry := ev.CreatedAt
	if retry.IsZero() {
		retry = time.Now().UTC()
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO symptom_inputs (ticket_id, source_event_id, state, retry_at)
		VALUES ($1,$2,$3,$4)`, ev.TicketID, ev.ID, state, retry)
	return err
}

func seedSymptom(ctx context.Context, tx pgx.Tx, t *domain.Ticket, events []*domain.TicketEvent) error {
	var texts []string
	var sources int
	for _, ev := range events {
		if ev == nil || !domain.IsSymptomSource(ev.Type) {
			continue
		}
		sources++
		if text := domain.EventMaterialText(ev); text != "" {
			texts = append(texts, text)
		}
	}
	if strings.TrimSpace(t.InitialSymptom) == "" && sources == 0 {
		return nil
	}
	now := t.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO ticket_symptoms (ticket_id, text, version, updated_at, last_event_id)
		VALUES ($1,$2,1,$3,'')`,
		t.ID, domain.FirstSymptom(t.InitialSymptom, texts), now)
	return err
}

func (p *PostgresStore) CommitTicketWrite(ctx context.Context, t *domain.Ticket, key *domain.RequestKey, status int, events []*domain.TicketEvent, build func() ([]byte, error)) (WriteResult, error) {
	if t == nil {
		return WriteResult{}, ErrNotFound
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return WriteResult{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockTicket(ctx, tx, t.ID); err != nil {
		return WriteResult{}, err
	}
	if key != nil && key.Valid() {
		if rec, ok, err := loadRequest(ctx, tx, t.ID, *key); err != nil {
			return WriteResult{}, err
		} else if ok {
			return rec, nil
		}
	}
	revision, err := p.updateTicketTx(ctx, tx, t, events)
	if err != nil {
		return WriteResult{}, err
	}
	var body []byte
	if build != nil {
		body, err = build()
		if err != nil {
			return WriteResult{}, err
		}
	}
	if key != nil && key.Valid() {
		if err := saveRequest(ctx, tx, t.ID, *key, status, body); err != nil {
			return WriteResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return WriteResult{}, err
	}
	t.Revision = revision
	p.changes.emit(Change{Kind: "ticket", ProjectID: t.ProjectID, TicketID: t.ID})
	return WriteResult{Body: body, Status: status}, nil
}

func lockTicket(ctx context.Context, tx pgx.Tx, id string) error {
	var found string
	err := tx.QueryRow(ctx, `SELECT id FROM tickets WHERE id=$1 FOR UPDATE`, id).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func loadRequest(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, ticketID string, key domain.RequestKey) (WriteResult, bool, error) {
	var hash string
	var status int
	var body []byte
	err := tx.QueryRow(ctx, `
		SELECT request_hash, status, result_json
		FROM ticket_request_results
		WHERE ticket_id=$1 AND actor=$2 AND operation=$3 AND client_request_id=$4`,
		ticketID, key.Actor, key.Operation, key.ClientRequestID).Scan(&hash, &status, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return WriteResult{}, false, nil
	}
	if err != nil {
		return WriteResult{}, false, err
	}
	if hash != key.Hash {
		return WriteResult{}, false, ErrConflict
	}
	return WriteResult{Body: append([]byte(nil), body...), Status: status, Replayed: true}, true, nil
}

func saveRequest(ctx context.Context, tx pgx.Tx, ticketID string, key domain.RequestKey, status int, body []byte) error {
	if body == nil {
		body = []byte(`null`)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO ticket_request_results (ticket_id, actor, operation, client_request_id, request_hash, status, result_json)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		ticketID, key.Actor, key.Operation, key.ClientRequestID, key.Hash, status, body)
	return err
}

func updateTicketRow(ctx context.Context, tx pgx.Tx, t *domain.Ticket) (int64, error) {
	var concRaw []byte
	if t.AIConclusion != nil {
		concRaw, _ = json.Marshal(t.AIConclusion)
	}
	snapRaw, _ := json.Marshal(t.RepoSnapshots)
	partRaw := marshalParticipants(t.Participants)
	var revision int64
	err := tx.QueryRow(ctx, `
		UPDATE tickets SET
			title=$2, summary=$3, status=$4, handling_mode=$5, priority=$6, category=$7,
			status_revision=CASE WHEN status IS DISTINCT FROM $4 THEN revision+1 ELSE status_revision END,
			issue_kind=$8, affected_version=$9, fixed_version=$10, fix_ref=$11, fixed_at=$12, fixed_by=$13,
			assignee_user_id=$14, ai_conclusion=$15, human_conclusion_md=$16, resolution=$17,
			repo_snapshots=$18, tech_assist_prompt=$19, answered_at=$20, closed_at=$21,
			reopened_count=$22, last_activity_at=$23, updated_at=$24, participants=$25,
			active_assist_id=$26, source_account_id=$28, source_channel=$29, conversation_type=$30, revision=revision+1
		WHERE id=$1 AND revision=$27 RETURNING revision`,
		t.ID, t.Title, t.Summary, string(t.Status), string(t.HandlingMode), t.Priority, t.Category,
		string(t.IssueKind), t.AffectedVersion, t.FixedVersion, t.FixRef, t.FixedAt, t.FixedBy,
		t.AssigneeUserID, concRaw, t.HumanConclusionMD, t.Resolution,
		snapRaw, t.TechAssistPrompt, t.AnsweredAt, t.ClosedAt,
		t.ReopenedCount, t.LastActivityAt, t.UpdatedAt, partRaw, nullIfEmpty(t.ActiveAssistID), t.Revision, t.SourceAccountID, t.SourceChannel, t.ConversationType).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrConflict
	}
	return revision, err
}

func (p *PostgresStore) GetSymptom(ctx context.Context, ticketID string) (*domain.Symptom, error) {
	var s domain.Symptom
	err := p.pool.QueryRow(ctx, `
		SELECT ticket_id, text, version, updated_at, last_event_id
		FROM ticket_symptoms WHERE ticket_id=$1`, ticketID).
		Scan(&s.TicketID, &s.Text, &s.Version, &s.UpdatedAt, &s.LastEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (p *PostgresStore) ApplySymptomRevision(ctx context.Context, in domain.SymptomRevision) (domain.Symptom, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.Symptom{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockTicket(ctx, tx, in.TicketID); err != nil {
		return domain.Symptom{}, err
	}
	if in.Request != nil && in.Request.Valid() {
		if rec, ok, err := loadRequest(ctx, tx, in.TicketID, *in.Request); err != nil {
			return domain.Symptom{}, err
		} else if ok {
			var view domain.Symptom
			if json.Unmarshal(rec.Body, &view) != nil {
				return domain.Symptom{}, ErrConflict
			}
			return view, nil
		}
	}
	var status, mode string
	if err := tx.QueryRow(ctx, `SELECT status, handling_mode FROM tickets WHERE id=$1`, in.TicketID).Scan(&status, &mode); err != nil {
		return domain.Symptom{}, err
	}
	human := in.LeaseToken == ""
	if !human && (mode == string(domain.HandlingModeHuman) || status == string(domain.TicketStatusClosed)) {
		return domain.Symptom{}, ErrConflict
	}
	view, err := loadSymptom(ctx, tx, in.TicketID)
	if err != nil {
		return domain.Symptom{}, err
	}
	if view.Version != in.ExpectedVersion {
		return domain.Symptom{}, ErrConflict
	}
	if !human && len(in.SourceEventIDs) == 0 {
		return domain.Symptom{}, ErrInvalidInput
	}
	if len(in.SourceEventIDs) > 0 {
		if err := checkSymptomSources(ctx, tx, in, human); err != nil {
			return domain.Symptom{}, err
		}
	}
	sources := in.SourceEventIDs
	if len(in.ChangeSources) > 0 {
		for _, id := range in.ChangeSources {
			if !slices.Contains(in.SourceEventIDs, id) {
				return domain.Symptom{}, ErrInvalidInput
			}
		}
		sources = in.ChangeSources
	}
	next, revise, ok := domain.DecideSymptomRevision(view.Text, in.Text, in.Decision, human)
	if !ok {
		return domain.Symptom{}, ErrInvalidInput
	}
	now := time.Now().UTC()
	if revise {
		payload, _ := json.Marshal(map[string]any{
			"before": view.Text, "after": next, "source_event_ids": sources,
			"reason": in.Reason, "version": view.Version + 1,
		})
		ev := &domain.TicketEvent{
			ID: domain.NewID("tevt"), TicketID: in.TicketID, Type: "symptom_revised",
			Actor: in.Actor, Payload: payload, CreatedAt: now,
		}
		if err := insertEvent(ctx, tx, ev, false); err != nil {
			return domain.Symptom{}, err
		}
		view = domain.Symptom{TicketID: in.TicketID, Text: next, Version: view.Version + 1, UpdatedAt: now, LastEventID: ev.ID}
		if _, err := tx.Exec(ctx, `
			INSERT INTO ticket_symptoms (ticket_id, text, version, updated_at, last_event_id)
			VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (ticket_id) DO UPDATE
			SET text=EXCLUDED.text, version=EXCLUDED.version, updated_at=EXCLUDED.updated_at, last_event_id=EXCLUDED.last_event_id`,
			view.TicketID, view.Text, view.Version, view.UpdatedAt, view.LastEventID); err != nil {
			return domain.Symptom{}, err
		}
	}
	if !human {
		_, err := tx.Exec(ctx, `
			UPDATE symptom_inputs
			SET state='done', lease_token=NULL, lease_until=NULL
			WHERE ticket_id=$1 AND source_event_id = ANY($2) AND state='pending' AND lease_token=$3`,
			in.TicketID, in.SourceEventIDs, in.LeaseToken)
		if err != nil {
			return domain.Symptom{}, err
		}
	}
	if in.Request != nil && in.Request.Valid() {
		raw, _ := json.Marshal(view)
		if err := saveRequest(ctx, tx, in.TicketID, *in.Request, 200, raw); err != nil {
			return domain.Symptom{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Symptom{}, err
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: in.TicketID})
	return view, nil
}

func loadSymptom(ctx context.Context, tx pgx.Tx, ticketID string) (domain.Symptom, error) {
	var s domain.Symptom
	err := tx.QueryRow(ctx, `
		SELECT ticket_id, text, version, updated_at, last_event_id
		FROM ticket_symptoms WHERE ticket_id=$1`, ticketID).
		Scan(&s.TicketID, &s.Text, &s.Version, &s.UpdatedAt, &s.LastEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Symptom{TicketID: ticketID}, nil
	}
	return s, err
}

func checkSymptomSources(ctx context.Context, tx pgx.Tx, in domain.SymptomRevision, human bool) error {
	rows, err := tx.Query(ctx, `SELECT id, type FROM ticket_events WHERE ticket_id=$1 AND id = ANY($2)`, in.TicketID, in.SourceEventIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var id, typ string
		if err := rows.Scan(&id, &typ); err != nil {
			return err
		}
		found[id] = typ
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range in.SourceEventIDs {
		typ, ok := found[id]
		if !ok {
			return ErrNotFound
		}
		if !domain.IsSymptomSource(typ) {
			return ErrInvalidInput
		}
	}
	if human {
		return nil
	}
	rows2, err := tx.Query(ctx, `
		SELECT source_event_id, state, COALESCE(lease_token, ''), coalesce(lease_until>now(),false)
		FROM symptom_inputs WHERE ticket_id=$1 AND source_event_id = ANY($2)`, in.TicketID, in.SourceEventIDs)
	if err != nil {
		return err
	}
	defer rows2.Close()
	inputs := map[string]struct {
		state, token string
		active       bool
	}{}
	for rows2.Next() {
		var id, state, token string
		var active bool
		if err := rows2.Scan(&id, &state, &token, &active); err != nil {
			return err
		}
		inputs[id] = struct {
			state, token string
			active       bool
		}{state, token, active}
	}
	if err := rows2.Err(); err != nil {
		return err
	}
	for _, id := range in.SourceEventIDs {
		input, ok := inputs[id]
		if !ok || input.state != "pending" || input.token != in.LeaseToken || !input.active {
			return ErrConflict
		}
	}
	return nil
}

func (p *PostgresStore) ClaimSymptomBatch(ctx context.Context, now, until time.Time, token string) (*domain.SymptomBatch, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var ticketID string
	err = tx.QueryRow(ctx, `
		SELECT t.id
		FROM tickets t
		WHERE t.status <> $2 AND t.handling_mode <> $3
		  AND EXISTS (
		    SELECT 1 FROM symptom_inputs si
		    WHERE si.ticket_id=t.id AND si.state='pending' AND (si.retry_at IS NULL OR si.retry_at <= $1)
		  )
		  AND NOT EXISTS (
		    SELECT 1 FROM symptom_inputs b
		    WHERE b.ticket_id=t.id AND b.state='pending'
		      AND COALESCE(b.lease_token,'') <> '' AND b.lease_until > $1
		  )
		ORDER BY (
		  SELECT MIN(si.retry_at) FROM symptom_inputs si
		  WHERE si.ticket_id=t.id AND si.state='pending'
		) NULLS FIRST, t.id
		LIMIT 1
		FOR UPDATE OF t SKIP LOCKED`, now, string(domain.TicketStatusClosed), string(domain.HandlingModeHuman)).Scan(&ticketID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		UPDATE symptom_inputs SET lease_token=$3, lease_until=$4
		WHERE ticket_id=$1 AND state='pending' AND (retry_at IS NULL OR retry_at <= $2)
		RETURNING source_event_id`, ticketID, now, token, until)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, ErrNotFound
	}
	slices.Sort(ids)
	batch := &domain.SymptomBatch{TicketID: ticketID, LeaseToken: token, EventIDs: ids}
	sym, err := loadSymptom(ctx, tx, ticketID)
	if err != nil {
		return nil, err
	}
	batch.Text = sym.Text
	batch.Version = sym.Version
	events, err := loadEvents(ctx, tx, ticketID)
	if err != nil {
		return nil, err
	}
	byID := map[string]*domain.TicketEvent{}
	for _, ev := range events {
		byID[ev.ID] = ev
	}
	for _, id := range ids {
		if ev := byID[id]; ev != nil {
			batch.Materials = append(batch.Materials, domain.SymptomMaterial{EventID: id, Text: domain.EventMaterialText(ev)})
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return batch, nil
}

func (p *PostgresStore) ReleaseSymptomBatch(ctx context.Context, ticketID, token string, retryAt time.Time) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE symptom_inputs
		SET lease_token=NULL, lease_until=NULL, retry_at=$3
		WHERE ticket_id=$1 AND lease_token=$2 AND state='pending'`, ticketID, token, retryAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

func (p *PostgresStore) ProposeFinding(ctx context.Context, in domain.FindingProposal) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockTicket(ctx, tx, in.TicketID); err != nil {
		return err
	}
	if strings.TrimSpace(in.Finding) == "" || !slices.ContainsFunc(in.Evidence, domain.EvidenceCanSupportFinding) {
		return ErrInvalidInput
	}
	var revision int64
	var status, mode string
	if err := tx.QueryRow(ctx, `SELECT revision,status,handling_mode FROM tickets WHERE id=$1`, in.TicketID).Scan(&revision, &status, &mode); err != nil {
		return err
	}
	if status != "investigating" || mode != "ai" || (in.ExpectedRevision != nil && revision != *in.ExpectedRevision) {
		return ErrConflict
	}
	if in.SupersedesEventID != "" {
		ok, err := publishedEvent(ctx, tx, in.TicketID, in.SupersedesEventID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
	}
	if in.ProposalID == "" {
		in.ProposalID = domain.NewID("tevt")
	}
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM ticket_events WHERE id=$1)
		    OR EXISTS(SELECT 1 FROM finding_publications WHERE proposal_id=$1)`, in.ProposalID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrConflict
	}
	now := in.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	payload, _ := json.Marshal(map[string]any{
		"finding": in.Finding, "evidence": in.Evidence,
		"revision": revision, "supersedes_event_id": in.SupersedesEventID,
	})
	if err := insertEvent(ctx, tx, &domain.TicketEvent{
		ID: in.ProposalID, TicketID: in.TicketID, Type: "finding_proposed",
		Actor: in.Actor, Payload: payload, CreatedAt: now,
	}, false); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO finding_publications (proposal_id, ticket_id, state, retry_at)
		VALUES ($1,$2,'pending',$3)`, in.ProposalID, in.TicketID, now); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: in.TicketID})
	return nil
}

func publishedEvent(ctx context.Context, tx pgx.Tx, ticketID, eventID string) (bool, error) {
	var typ string
	err := tx.QueryRow(ctx, `SELECT type FROM ticket_events WHERE id=$1 AND ticket_id=$2`, eventID, ticketID).Scan(&typ)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return typ == "finding_published", nil
}

func (p *PostgresStore) ClaimFindingPublication(ctx context.Context, now, until time.Time, token string) (*domain.FindingClaim, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var proposalID, ticketID string
	err = tx.QueryRow(ctx, `
		SELECT proposal_id, ticket_id
		FROM finding_publications
		WHERE state='pending'
		  AND (retry_at IS NULL OR retry_at <= $1)
		  AND (COALESCE(lease_token,'') = '' OR lease_until IS NULL OR lease_until <= $1)
		ORDER BY retry_at NULLS FIRST, proposal_id
		LIMIT 1
		FOR UPDATE SKIP LOCKED`, now).Scan(&proposalID, &ticketID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE finding_publications SET lease_token=$2, lease_until=$3 WHERE proposal_id=$1`, proposalID, token, until); err != nil {
		return nil, err
	}
	ev, err := loadEvent(ctx, tx, ticketID, proposalID)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, ErrNotFound
	}
	claim := findingClaimFrom(ev, token)
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &claim, nil
}

func (p *PostgresStore) FinishFindingPublication(ctx context.Context, in domain.FindingFinish) (*domain.TicketEvent, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var ticketID, state, lease string
	var active bool
	err = tx.QueryRow(ctx, `
		SELECT ticket_id, state, COALESCE(lease_token,''), coalesce(lease_until>now(),false)
		FROM finding_publications WHERE proposal_id=$1 FOR UPDATE`, in.ProposalID).Scan(&ticketID, &state, &lease, &active)
	if errors.Is(err, pgx.ErrNoRows) || state != "pending" || lease != in.LeaseToken || !active {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, ErrConflict
	}
	proposal, err := loadEvent(ctx, tx, ticketID, in.ProposalID)
	if err != nil {
		return nil, err
	}
	var status, mode string
	if err := tx.QueryRow(ctx, `SELECT status,handling_mode FROM tickets WHERE id=$1 FOR UPDATE`, ticketID).Scan(&status, &mode); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if proposal == nil {
		return nil, ErrNotFound
	}
	events, err := loadEvents(ctx, tx, ticketID)
	if err != nil {
		return nil, err
	}
	claim := findingClaimFrom(proposal, in.LeaseToken)
	superseded := true
	if claim.SupersedesEventID != "" {
		superseded = false
		for _, ev := range events {
			if ev.ID == claim.SupersedesEventID && ev.Type == "finding_published" {
				superseded = true
			}
		}
	}
	stop := in.Stop || mode != "ai" || status == string(domain.TicketStatusClosed) || crossedTakeover(events, proposal) ||
		!evidenceStillHolds(events, claim.Evidence) || !superseded
	if stop {
		_, err = tx.Exec(ctx, `
			UPDATE finding_publications
			SET state='stopped', lease_token=NULL, lease_until=NULL
			WHERE proposal_id=$1`, in.ProposalID)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		p.changes.emit(Change{Kind: "ticket", TicketID: ticketID})
		return nil, nil
	}
	if strings.TrimSpace(in.PublicText) == "" {
		return nil, ErrInvalidInput
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{
		"public_text": in.PublicText, "evidence": claim.Evidence,
		"proposal_id": in.ProposalID, "supersedes_event_id": claim.SupersedesEventID,
	})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: ticketID, Type: "finding_published",
		Actor: in.Actor, Payload: payload, CreatedAt: now,
	}
	if err := insertEvent(ctx, tx, ev, false); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE finding_publications
		SET state='done', published_event_id=$2, lease_token=NULL, lease_until=NULL
		WHERE proposal_id=$1`, in.ProposalID, ev.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: ticketID})
	return ev, nil
}

func (p *PostgresStore) ReleaseFindingPublication(ctx context.Context, proposalID, token string, retryAt time.Time) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE finding_publications
		SET lease_token=NULL, lease_until=NULL, retry_at=$3
		WHERE proposal_id=$1 AND lease_token=$2 AND state='pending'`, proposalID, token, retryAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

func (p *PostgresStore) PublishHumanFinding(ctx context.Context, in domain.HumanFinding) (*domain.TicketEvent, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := lockTicket(ctx, tx, in.TicketID); err != nil {
		return nil, err
	}
	if in.Request != nil && in.Request.Valid() {
		if rec, ok, err := loadRequest(ctx, tx, in.TicketID, *in.Request); err != nil {
			return nil, err
		} else if ok {
			var ev domain.TicketEvent
			if json.Unmarshal(rec.Body, &ev) != nil {
				return nil, ErrConflict
			}
			return &ev, nil
		}
	}
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM tickets WHERE id=$1`, in.TicketID).Scan(&revision); err != nil {
		return nil, err
	}
	if revision != in.ExpectedRevision {
		return nil, ErrConflict
	}
	if strings.TrimSpace(in.PublicText) == "" || !slices.ContainsFunc(in.Evidence, domain.EvidenceCanSupportHumanFinding) {
		return nil, ErrInvalidInput
	}
	events, err := loadEvents(ctx, tx, in.TicketID)
	if err != nil {
		return nil, err
	}
	if in.SupersedesEventID != "" {
		ok := false
		for _, ev := range events {
			if ev.ID == in.SupersedesEventID && ev.Type == "finding_published" {
				ok = true
			}
		}
		if !ok {
			return nil, ErrNotFound
		}
	}
	if !evidenceStillHolds(events, in.Evidence) {
		return nil, ErrInvalidInput
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{
		"public_text": in.PublicText, "evidence": in.Evidence,
		"proposal_id": "", "supersedes_event_id": in.SupersedesEventID, "author": in.Actor,
	})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: in.TicketID, Type: "finding_published",
		Actor: in.Actor, Payload: payload, CreatedAt: now,
	}
	if err := insertEvent(ctx, tx, ev, false); err != nil {
		return nil, err
	}
	if in.Request != nil && in.Request.Valid() {
		raw, _ := json.Marshal(ev)
		if err := saveRequest(ctx, tx, in.TicketID, *in.Request, 201, raw); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: in.TicketID})
	return ev, nil
}

func (p *PostgresStore) EnsureActiveAssist(ctx context.Context, ticketID string) (time.Time, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx)
	var status, active, prompt string
	var last, created time.Time
	err = tx.QueryRow(ctx, `
		SELECT status, COALESCE(active_assist_id,''), tech_assist_prompt, last_activity_at, created_at
		FROM tickets WHERE id=$1 FOR UPDATE`, ticketID).Scan(&status, &active, &prompt, &last, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	if status != string(domain.TicketStatusWaitingTechAssist) {
		return time.Time{}, nil
	}
	events, err := loadEvents(ctx, tx, ticketID)
	if err != nil {
		return time.Time{}, err
	}
	if active != "" {
		if ev := eventByID(events, active); ev != nil {
			return ev.CreatedAt, nil
		}
	}
	var latest *domain.TicketEvent
	for _, ev := range events {
		if ev.Type != "tech_assist_requested" {
			continue
		}
		if latest == nil || ev.CreatedAt.After(latest.CreatedAt) || (ev.CreatedAt.Equal(latest.CreatedAt) && ev.ID > latest.ID) {
			latest = ev
		}
	}
	if latest != nil {
		if _, err := tx.Exec(ctx, `UPDATE tickets SET active_assist_id=$2 WHERE id=$1`, ticketID, latest.ID); err != nil {
			return time.Time{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return time.Time{}, err
		}
		return latest.CreatedAt, nil
	}
	tk := &domain.Ticket{LastActivityAt: last, CreatedAt: created}
	started := assistStarted(events, tk)
	payload, _ := json.Marshal(map[string]any{"prompt": prompt, "backfill": true})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: ticketID, Type: "tech_assist_requested",
		Actor: "system", Payload: payload, CreatedAt: started,
	}
	if err := insertEvent(ctx, tx, ev, false); err != nil {
		return time.Time{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE tickets SET active_assist_id=$2 WHERE id=$1`, ticketID, ev.ID); err != nil {
		return time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, err
	}
	return started, nil
}

func eventByID(events []*domain.TicketEvent, id string) *domain.TicketEvent {
	for _, ev := range events {
		if ev.ID == id {
			return ev
		}
	}
	return nil
}

func loadEvent(ctx context.Context, tx pgx.Tx, ticketID, id string) (*domain.TicketEvent, error) {
	var ev domain.TicketEvent
	err := tx.QueryRow(ctx, `
		SELECT id, ticket_id, type, actor, payload, created_at, COALESCE(source_key,'')
		FROM ticket_events WHERE ticket_id=$1 AND id=$2`, ticketID, id).
		Scan(&ev.ID, &ev.TicketID, &ev.Type, &ev.Actor, &ev.Payload, &ev.CreatedAt, &ev.SourceKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ev, nil
}

func loadEvents(ctx context.Context, tx pgx.Tx, ticketID string) ([]*domain.TicketEvent, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, ticket_id, type, actor, payload, created_at, COALESCE(source_key,'')
		FROM ticket_events WHERE ticket_id=$1 ORDER BY created_at ASC, id ASC`, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.TicketEvent
	for rows.Next() {
		var ev domain.TicketEvent
		if err := rows.Scan(&ev.ID, &ev.TicketID, &ev.Type, &ev.Actor, &ev.Payload, &ev.CreatedAt, &ev.SourceKey); err != nil {
			return nil, err
		}
		out = append(out, &ev)
	}
	return out, rows.Err()
}

func (p *PostgresStore) LookupTicketWrite(ctx context.Context, ticketID string, key domain.RequestKey) (WriteResult, bool, error) {
	return loadRequest(ctx, p.pool, ticketID, key)
}
