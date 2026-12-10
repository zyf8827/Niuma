package store

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"niuma/internal/domain"
)

type findingPub struct {
	TicketID         string
	State            string
	RetryAt          time.Time
	LeaseToken       string
	LeaseUntil       time.Time
	PublishedEventID string
}

type storedRequest struct {
	Hash   string
	Status int
	Body   []byte
}

func requestMapKey(ticketID string, key domain.RequestKey) string {
	return ticketID + "\x00" + key.Actor + "\x00" + key.Operation + "\x00" + key.ClientRequestID
}

func (m *MemoryStore) CommitTicketWrite(ctx context.Context, t *domain.Ticket, key *domain.RequestKey, status int, events []*domain.TicketEvent, build func() ([]byte, error)) (WriteResult, error) {
	m.mu.Lock()
	result, err := m.commitTicketWriteLocked(ctx, t, key, status, events, build)
	var projectID, ticketID string
	if t != nil {
		projectID, ticketID = t.ProjectID, t.ID
	}
	m.mu.Unlock()
	if err == nil && !result.Replayed {
		m.changes.emit(Change{Kind: "ticket", ProjectID: projectID, TicketID: ticketID})
	}
	return result, err
}

func (m *MemoryStore) commitTicketWriteLocked(ctx context.Context, t *domain.Ticket, key *domain.RequestKey, status int, events []*domain.TicketEvent, build func() ([]byte, error)) (WriteResult, error) {
	if t == nil {
		return WriteResult{}, ErrNotFound
	}
	if key != nil && key.Valid() {
		if rec, ok := m.requests[requestMapKey(t.ID, *key)]; ok {
			if rec.Hash != key.Hash {
				return WriteResult{}, ErrConflict
			}
			return WriteResult{Body: append([]byte(nil), rec.Body...), Status: rec.Status, Replayed: true}, nil
		}
	}
	existing := m.tickets[t.ID]
	if existing == nil {
		return WriteResult{}, ErrNotFound
	}
	snapshot := cloneTicket(existing)
	eventCount := len(m.ticketEvents[t.ID])
	priorRevision := t.Revision
	if err := m.updateTicketLocked(t, events); err != nil {
		return WriteResult{}, err
	}
	var body []byte
	if build != nil {
		built, err := build()
		if err != nil {
			m.restoreTicketLocked(t, snapshot, eventCount, priorRevision)
			return WriteResult{}, err
		}
		body = built
	}
	if err := m.recordIMEffectLocked(ctx, t.ID); err != nil {
		m.restoreTicketLocked(t, snapshot, eventCount, priorRevision)
		return WriteResult{}, err
	}
	if out := imAppendAcknowledgement(ctx, t); out.ID != "" {
		_, _ = m.queueIMDeliveryLocked(out)
	}
	m.afterTicketUpdateLocked(existing, t, events)
	if key != nil && key.Valid() {
		m.requests[requestMapKey(t.ID, *key)] = storedRequest{Hash: key.Hash, Status: status, Body: append([]byte(nil), body...)}
	}
	return WriteResult{Body: body, Status: status}, nil
}

func (m *MemoryStore) updateTicketLocked(t *domain.Ticket, events []*domain.TicketEvent) error {
	existing := m.tickets[t.ID]
	if existing == nil {
		return ErrNotFound
	}
	if existing.Revision != t.Revision {
		return ErrConflict
	}
	if err := m.checkSourceKeysLocked(t.ID, events); err != nil {
		return err
	}
	m.saveTicketRevisionLocked(existing, t)
	for _, event := range events {
		if event != nil && event.SteersTicketAgent() {
			cp := *event
			cp.AgentInputRevision = t.Revision
			event = &cp
		}
		m.appendTicketEventLocked(event, false)
	}
	return nil
}

func (m *MemoryStore) saveTicketRevisionLocked(existing, t *domain.Ticket) {
	t.Revision++
	next := cloneTicket(t)
	next.StatusRevision = existing.StatusRevision
	if existing.Status != t.Status {
		next.StatusRevision = t.Revision
	}
	m.tickets[t.ID] = next
}

func (m *MemoryStore) restoreTicketLocked(t *domain.Ticket, snapshot *domain.Ticket, eventCount int, revision int64) {
	extra := append([]*domain.TicketEvent(nil), m.ticketEvents[t.ID][eventCount:]...)
	m.ticketEvents[t.ID] = m.ticketEvents[t.ID][:eventCount]
	for _, ev := range extra {
		if ev.SourceKey != "" {
			delete(m.sourceKeys, t.ID+"\x00"+ev.SourceKey)
		}
		delete(m.symptomInputs, t.ID+"\x00"+ev.ID)
	}
	m.tickets[t.ID] = snapshot
	t.Revision = revision
}

func (m *MemoryStore) GetSymptom(_ context.Context, ticketID string) (*domain.Symptom, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	item := m.symptoms[ticketID]
	if item == nil {
		return nil, ErrNotFound
	}
	cp := *item
	return &cp, nil
}

func (m *MemoryStore) ApplySymptomRevision(_ context.Context, in domain.SymptomRevision) (domain.Symptom, error) {
	m.mu.Lock()
	view, notify, err := m.applySymptomLocked(in)
	m.mu.Unlock()
	if notify {
		m.changes.emit(Change{Kind: "ticket", TicketID: in.TicketID})
	}
	return view, err
}

func (m *MemoryStore) applySymptomLocked(in domain.SymptomRevision) (domain.Symptom, bool, error) {
	tk := m.tickets[in.TicketID]
	if tk == nil {
		return domain.Symptom{}, false, ErrNotFound
	}
	if in.Request != nil && in.Request.Valid() {
		if rec, ok := m.requests[requestMapKey(in.TicketID, *in.Request)]; ok {
			if rec.Hash != in.Request.Hash {
				return domain.Symptom{}, false, ErrConflict
			}
			var view domain.Symptom
			if json.Unmarshal(rec.Body, &view) != nil {
				return domain.Symptom{}, false, ErrConflict
			}
			return view, false, nil
		}
	}
	human := in.LeaseToken == ""
	if !human && (tk.HandlingMode == domain.HandlingModeHuman || tk.Status == domain.TicketStatusClosed) {
		return domain.Symptom{}, false, ErrConflict
	}
	current := m.symptoms[in.TicketID]
	var version int64
	text := ""
	if current != nil {
		version = current.Version
		text = current.Text
	}
	if version != in.ExpectedVersion {
		return domain.Symptom{}, false, ErrConflict
	}
	if !human && len(in.SourceEventIDs) == 0 {
		return domain.Symptom{}, false, ErrInvalidInput
	}
	for _, id := range in.SourceEventIDs {
		ev := m.eventLocked(in.TicketID, id)
		if ev == nil {
			return domain.Symptom{}, false, ErrNotFound
		}
		if !domain.IsSymptomSource(ev.Type) {
			return domain.Symptom{}, false, ErrInvalidInput
		}
		if !human {
			input := m.symptomInputs[in.TicketID+"\x00"+id]
			if input == nil || input.State != "pending" || input.LeaseToken != in.LeaseToken || !time.Now().UTC().Before(input.LeaseUntil) {
				return domain.Symptom{}, false, ErrConflict
			}
		}
	}
	sources := in.SourceEventIDs
	if len(in.ChangeSources) > 0 {
		for _, id := range in.ChangeSources {
			if !slices.Contains(in.SourceEventIDs, id) {
				return domain.Symptom{}, false, ErrInvalidInput
			}
		}
		sources = in.ChangeSources
	}
	next, revise, ok := domain.DecideSymptomRevision(text, in.Text, in.Decision, human)
	if !ok {
		return domain.Symptom{}, false, ErrInvalidInput
	}
	now := time.Now().UTC()
	view := domain.Symptom{TicketID: in.TicketID, Text: text, Version: version, UpdatedAt: now}
	if current != nil {
		view.UpdatedAt = current.UpdatedAt
		view.LastEventID = current.LastEventID
	}
	if revise {
		payload, _ := json.Marshal(map[string]any{
			"before": text, "after": next, "source_event_ids": sources,
			"reason": in.Reason, "version": version + 1,
		})
		ev := &domain.TicketEvent{
			ID: domain.NewID("tevt"), TicketID: in.TicketID, Type: "symptom_revised",
			Actor: in.Actor, Payload: payload, CreatedAt: now,
		}
		m.appendTicketEventLocked(ev, false)
		view = domain.Symptom{TicketID: in.TicketID, Text: next, Version: version + 1, UpdatedAt: now, LastEventID: ev.ID}
		m.symptoms[in.TicketID] = &view
	}
	if !human {
		for _, id := range in.SourceEventIDs {
			if input := m.symptomInputs[in.TicketID+"\x00"+id]; input != nil {
				input.State = "done"
				input.LeaseToken = ""
				input.LeaseUntil = time.Time{}
			}
		}
	}
	if in.Request != nil && in.Request.Valid() {
		raw, _ := json.Marshal(view)
		m.requests[requestMapKey(in.TicketID, *in.Request)] = storedRequest{Hash: in.Request.Hash, Status: 200, Body: raw}
	}
	cp := view
	return cp, true, nil
}

func (m *MemoryStore) eventLocked(ticketID, eventID string) *domain.TicketEvent {
	for _, ev := range m.ticketEvents[ticketID] {
		if ev.ID == eventID {
			return ev
		}
	}
	return nil
}

func (m *MemoryStore) ClaimSymptomBatch(_ context.Context, now, until time.Time, token string) (*domain.SymptomBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	best := ""
	var bestRetry time.Time
	seen := map[string]bool{}
	for _, input := range m.symptomInputs {
		if seen[input.TicketID] || input.State != "pending" {
			continue
		}
		seen[input.TicketID] = true
		tk := m.tickets[input.TicketID]
		if tk == nil || tk.Status == domain.TicketStatusClosed || tk.HandlingMode == domain.HandlingModeHuman {
			continue
		}
		if m.symptomLeaseBusy(input.TicketID, now) {
			continue
		}
		retry := m.symptomRetry(input.TicketID)
		if !retry.IsZero() && retry.After(now) {
			continue
		}
		if best == "" || retry.Before(bestRetry) || (retry.Equal(bestRetry) && input.TicketID < best) {
			best = input.TicketID
			bestRetry = retry
		}
	}
	if best == "" {
		return nil, ErrNotFound
	}
	var ids []string
	for _, input := range m.symptomInputs {
		if input.TicketID != best || input.State != "pending" {
			continue
		}
		if !input.RetryAt.IsZero() && input.RetryAt.After(now) {
			continue
		}
		input.LeaseToken = token
		input.LeaseUntil = until
		ids = append(ids, input.SourceEventID)
	}
	if len(ids) == 0 {
		return nil, ErrNotFound
	}
	sort.Strings(ids)
	batch := &domain.SymptomBatch{TicketID: best, LeaseToken: token, EventIDs: ids}
	if symptom := m.symptoms[best]; symptom != nil {
		batch.Text = symptom.Text
		batch.Version = symptom.Version
	}
	for _, id := range ids {
		if ev := m.eventLocked(best, id); ev != nil {
			batch.Materials = append(batch.Materials, domain.SymptomMaterial{EventID: id, Text: domain.EventMaterialText(ev)})
		}
	}
	return batch, nil
}

func (m *MemoryStore) symptomLeaseBusy(ticketID string, now time.Time) bool {
	for _, input := range m.symptomInputs {
		if input.TicketID == ticketID && input.State == "pending" && input.LeaseToken != "" && input.LeaseUntil.After(now) {
			return true
		}
	}
	return false
}

func (m *MemoryStore) symptomRetry(ticketID string) time.Time {
	var retry time.Time
	for _, input := range m.symptomInputs {
		if input.TicketID != ticketID || input.State != "pending" {
			continue
		}
		if retry.IsZero() || (!input.RetryAt.IsZero() && input.RetryAt.Before(retry)) {
			retry = input.RetryAt
		}
	}
	return retry
}

func (m *MemoryStore) ReleaseSymptomBatch(_ context.Context, ticketID, token string, retryAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	matched := false
	for _, input := range m.symptomInputs {
		if input.TicketID != ticketID || input.LeaseToken != token || input.State != "pending" {
			continue
		}
		input.LeaseToken = ""
		input.LeaseUntil = time.Time{}
		input.RetryAt = retryAt
		matched = true
	}
	if !matched {
		return ErrConflict
	}
	return nil
}

func (m *MemoryStore) ProposeFinding(_ context.Context, in domain.FindingProposal) error {
	m.mu.Lock()
	err := m.proposeFindingLocked(in)
	m.mu.Unlock()
	if err == nil {
		m.changes.emit(Change{Kind: "ticket", TicketID: in.TicketID})
	}
	return err
}

func (m *MemoryStore) proposeFindingLocked(in domain.FindingProposal) error {
	tk := m.tickets[in.TicketID]
	if tk == nil {
		return ErrNotFound
	}
	if tk.HandlingMode != domain.HandlingModeAI || tk.Status != domain.TicketStatusInvestigating || (in.ExpectedRevision != nil && tk.Revision != *in.ExpectedRevision) {
		return ErrConflict
	}
	if strings.TrimSpace(in.Finding) == "" || !slices.ContainsFunc(in.Evidence, domain.EvidenceCanSupportFinding) {
		return ErrInvalidInput
	}
	if in.SupersedesEventID != "" && !m.publishedLocked(in.TicketID, in.SupersedesEventID) {
		return ErrNotFound
	}
	if in.ProposalID == "" {
		in.ProposalID = domain.NewID("tevt")
	}
	if m.eventLocked(in.TicketID, in.ProposalID) != nil || m.findingPubs[in.ProposalID] != nil {
		return ErrConflict
	}
	now := in.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	payload, _ := json.Marshal(map[string]any{
		"finding": in.Finding, "evidence": in.Evidence,
		"revision": m.tickets[in.TicketID].Revision, "supersedes_event_id": in.SupersedesEventID,
	})
	m.appendTicketEventLocked(&domain.TicketEvent{
		ID: in.ProposalID, TicketID: in.TicketID, Type: "finding_proposed",
		Actor: in.Actor, Payload: payload, CreatedAt: now,
	}, false)
	m.findingPubs[in.ProposalID] = &findingPub{TicketID: in.TicketID, State: "pending", RetryAt: now}
	return nil
}

func (m *MemoryStore) publishedLocked(ticketID, eventID string) bool {
	ev := m.eventLocked(ticketID, eventID)
	return ev != nil && ev.Type == "finding_published"
}

func (m *MemoryStore) ClaimFindingPublication(_ context.Context, now, until time.Time, token string) (*domain.FindingClaim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var proposalID string
	var retry time.Time
	for id, pub := range m.findingPubs {
		if pub.State != "pending" {
			continue
		}
		if !pub.RetryAt.IsZero() && pub.RetryAt.After(now) {
			continue
		}
		if pub.LeaseToken != "" && pub.LeaseUntil.After(now) {
			continue
		}
		if proposalID == "" || pub.RetryAt.Before(retry) || (pub.RetryAt.Equal(retry) && id < proposalID) {
			proposalID = id
			retry = pub.RetryAt
		}
	}
	if proposalID == "" {
		return nil, ErrNotFound
	}
	pub := m.findingPubs[proposalID]
	pub.LeaseToken = token
	pub.LeaseUntil = until
	ev := m.eventLocked(pub.TicketID, proposalID)
	if ev == nil {
		return nil, ErrNotFound
	}
	claim := findingClaimFrom(ev, token)
	return &claim, nil
}

func findingClaimFrom(ev *domain.TicketEvent, token string) domain.FindingClaim {
	var payload struct {
		Finding    string            `json:"finding"`
		Evidence   []domain.Evidence `json:"evidence"`
		Supersedes string            `json:"supersedes_event_id"`
	}
	_ = json.Unmarshal(ev.Payload, &payload)
	return domain.FindingClaim{
		ProposalID: ev.ID, TicketID: ev.TicketID, Finding: payload.Finding,
		Evidence: payload.Evidence, SupersedesEventID: payload.Supersedes, ProposedAt: ev.CreatedAt, LeaseToken: token,
	}
}

func (m *MemoryStore) FinishFindingPublication(_ context.Context, in domain.FindingFinish) (*domain.TicketEvent, error) {
	m.mu.Lock()
	ev, ticketID, notify, err := m.finishFindingLocked(in)
	m.mu.Unlock()
	if notify {
		m.changes.emit(Change{Kind: "ticket", TicketID: ticketID})
	}
	return ev, err
}

func (m *MemoryStore) finishFindingLocked(in domain.FindingFinish) (*domain.TicketEvent, string, bool, error) {
	pub := m.findingPubs[in.ProposalID]
	if pub == nil || pub.State != "pending" || pub.LeaseToken != in.LeaseToken || !time.Now().UTC().Before(pub.LeaseUntil) {
		return nil, "", false, ErrConflict
	}
	proposal := m.eventLocked(pub.TicketID, in.ProposalID)
	tk := m.tickets[pub.TicketID]
	if proposal == nil || tk == nil {
		return nil, pub.TicketID, false, ErrNotFound
	}
	claim := findingClaimFrom(proposal, in.LeaseToken)
	stop := in.Stop || tk.HandlingMode != domain.HandlingModeAI || tk.Status == domain.TicketStatusClosed || crossedTakeover(m.ticketEvents[pub.TicketID], proposal) ||
		!evidenceStillHolds(m.ticketEvents[pub.TicketID], claim.Evidence) ||
		(claim.SupersedesEventID != "" && !m.publishedLocked(pub.TicketID, claim.SupersedesEventID))
	if stop {
		pub.State = "stopped"
		pub.LeaseToken = ""
		pub.LeaseUntil = time.Time{}
		return nil, pub.TicketID, true, nil
	}
	if strings.TrimSpace(in.PublicText) == "" {
		return nil, pub.TicketID, false, ErrInvalidInput
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{
		"public_text": in.PublicText, "evidence": claim.Evidence,
		"proposal_id": in.ProposalID, "supersedes_event_id": claim.SupersedesEventID,
	})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: pub.TicketID, Type: "finding_published",
		Actor: in.Actor, Payload: payload, CreatedAt: now,
	}
	m.appendTicketEventLocked(ev, false)
	pub.State = "done"
	pub.PublishedEventID = ev.ID
	pub.LeaseToken = ""
	pub.LeaseUntil = time.Time{}
	cp := *ev
	return &cp, pub.TicketID, true, nil
}

func (m *MemoryStore) ReleaseFindingPublication(_ context.Context, proposalID, token string, retryAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pub := m.findingPubs[proposalID]
	if pub == nil || pub.State != "pending" || pub.LeaseToken != token {
		return ErrConflict
	}
	pub.LeaseToken = ""
	pub.LeaseUntil = time.Time{}
	pub.RetryAt = retryAt
	return nil
}

func (m *MemoryStore) PublishHumanFinding(_ context.Context, in domain.HumanFinding) (*domain.TicketEvent, error) {
	m.mu.Lock()
	ev, replayed, err := m.publishHumanLocked(in)
	m.mu.Unlock()
	if err == nil && !replayed {
		m.changes.emit(Change{Kind: "ticket", TicketID: in.TicketID})
	}
	return ev, err
}

func (m *MemoryStore) publishHumanLocked(in domain.HumanFinding) (*domain.TicketEvent, bool, error) {
	tk := m.tickets[in.TicketID]
	if tk == nil {
		return nil, false, ErrNotFound
	}
	if in.Request != nil && in.Request.Valid() {
		if rec, ok := m.requests[requestMapKey(in.TicketID, *in.Request)]; ok {
			if rec.Hash != in.Request.Hash {
				return nil, false, ErrConflict
			}
			var ev domain.TicketEvent
			if json.Unmarshal(rec.Body, &ev) != nil {
				return nil, false, ErrConflict
			}
			return &ev, true, nil
		}
	}
	if tk.Revision != in.ExpectedRevision {
		return nil, false, ErrConflict
	}
	if strings.TrimSpace(in.PublicText) == "" || !slices.ContainsFunc(in.Evidence, domain.EvidenceCanSupportHumanFinding) {
		return nil, false, ErrInvalidInput
	}
	if in.SupersedesEventID != "" && !m.publishedLocked(in.TicketID, in.SupersedesEventID) {
		return nil, false, ErrNotFound
	}
	if !evidenceStillHolds(m.ticketEvents[in.TicketID], in.Evidence) {
		return nil, false, ErrInvalidInput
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
	m.appendTicketEventLocked(ev, false)
	if in.Request != nil && in.Request.Valid() {
		raw, _ := json.Marshal(ev)
		m.requests[requestMapKey(in.TicketID, *in.Request)] = storedRequest{Hash: in.Request.Hash, Status: 201, Body: raw}
	}
	cp := *ev
	return &cp, false, nil
}

func (m *MemoryStore) EnsureActiveAssist(_ context.Context, ticketID string) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tk := m.tickets[ticketID]
	if tk == nil {
		return time.Time{}, ErrNotFound
	}
	if tk.Status != domain.TicketStatusWaitingTechAssist {
		return time.Time{}, nil
	}
	if tk.ActiveAssistID != "" {
		if ev := m.eventLocked(ticketID, tk.ActiveAssistID); ev != nil {
			return ev.CreatedAt, nil
		}
	}
	var latest *domain.TicketEvent
	for _, ev := range m.ticketEvents[ticketID] {
		if ev.Type != "tech_assist_requested" {
			continue
		}
		if latest == nil || ev.CreatedAt.After(latest.CreatedAt) || (ev.CreatedAt.Equal(latest.CreatedAt) && ev.ID > latest.ID) {
			latest = ev
		}
	}
	if latest != nil {
		tk.ActiveAssistID = latest.ID
		return latest.CreatedAt, nil
	}
	started := assistStarted(m.ticketEvents[ticketID], tk)
	payload, _ := json.Marshal(map[string]any{"prompt": tk.TechAssistPrompt, "backfill": true})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: ticketID, Type: "tech_assist_requested",
		Actor: "system", Payload: payload, CreatedAt: started,
	}
	m.appendTicketEventLocked(ev, false)
	tk.ActiveAssistID = ev.ID
	return started, nil
}

func assistStarted(events []*domain.TicketEvent, tk *domain.Ticket) time.Time {
	var started time.Time
	for _, ev := range events {
		if ev.Type != "status_changed" {
			continue
		}
		var payload struct {
			To string `json:"to"`
		}
		if json.Unmarshal(ev.Payload, &payload) != nil || payload.To != string(domain.TicketStatusWaitingTechAssist) {
			continue
		}
		if started.IsZero() || ev.CreatedAt.After(started) {
			started = ev.CreatedAt
		}
	}
	if !started.IsZero() {
		return started
	}
	if tk != nil && !tk.LastActivityAt.IsZero() {
		return tk.LastActivityAt
	}
	if tk != nil && !tk.CreatedAt.IsZero() {
		return tk.CreatedAt
	}
	return time.Now().UTC()
}

func crossedTakeover(events []*domain.TicketEvent, proposal *domain.TicketEvent) bool {
	for _, ev := range events {
		if ev.Type != "status_changed" || !eventAfter(ev, proposal) {
			continue
		}
		var payload struct {
			To           string `json:"to"`
			HandlingMode string `json:"handling_mode"`
		}
		if json.Unmarshal(ev.Payload, &payload) != nil {
			continue
		}
		if payload.HandlingMode == string(domain.HandlingModeHuman) ||
			payload.To == string(domain.TicketStatusHumanHandling) ||
			payload.To == string(domain.TicketStatusEscalated) {
			return true
		}
	}
	return false
}

func eventAfter(ev, mark *domain.TicketEvent) bool {
	if ev == nil || mark == nil {
		return false
	}
	if ev.CreatedAt.After(mark.CreatedAt) {
		return true
	}
	return ev.CreatedAt.Equal(mark.CreatedAt) && ev.ID > mark.ID
}

func evidenceStillHolds(events []*domain.TicketEvent, evidence []domain.Evidence) bool {
	strong := 0
	for _, item := range evidence {
		if !domain.EvidenceCanSupportFinding(item) {
			continue
		}
		if item.Type == "tech_assist" {
			ok := false
			for _, ev := range events {
				if ev.ID == item.Source && ev.Type == "tech_assist_replied" && strings.Contains(domain.EventMaterialText(ev), strings.TrimSpace(item.Excerpt)) {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		strong++
	}
	return strong > 0
}

func (m *MemoryStore) afterTicketUpdateLocked(existing, t *domain.Ticket, events []*domain.TicketEvent) {
	if t.HandlingMode == domain.HandlingModeHuman {
		m.cancelPendingIMLocked(t.ID)
	}
	if out := imStatusDelivery(t, existing.Status, events); out.ID != "" {
		_, _ = m.queueIMDeliveryLocked(out)
	}
	if originalChanged(existing, t) {
		if m.kbReviews[t.ID] != nil {
			m.enqueueKBReview(t.ID, true)
		}
		for _, relation := range m.duplicates {
			if relation.TargetID == t.ID {
				markDuplicateReview(relation)
			}
		}
	}
	if r := m.duplicates[t.ID]; r != nil && r.State == "active" && existing.Status != t.Status && t.Status == domain.TicketStatusClosed {
		m.enqueueKBReview(r.TargetID, t.Resolution == "unresolved")
	}
	if ev := assistRequestEvent(events); ev != nil {
		if prj := m.projects[t.ProjectID]; prj != nil && prj.AgentConfig.NotifyPolicy.TechAssistTargets != nil {
			m.enqueueAssistDeliveries(NewAssistDeliveries(*prj.AgentConfig.NotifyPolicy.TechAssistTargets, t.ID, ev.ID, "initial", ev.CreatedAt))
		}
	}
}

func (m *MemoryStore) LookupTicketWrite(_ context.Context, ticketID string, key domain.RequestKey) (WriteResult, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	record, ok := m.requests[requestMapKey(ticketID, key)]
	if !ok {
		return WriteResult{}, false, nil
	}
	if record.Hash != key.Hash {
		return WriteResult{}, false, ErrConflict
	}
	return WriteResult{Body: append([]byte(nil), record.Body...), Status: record.Status, Replayed: true}, true, nil
}
