package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"niuma/internal/domain"
)

// MemoryStore is a concurrency-safe in-memory Store for unit tests and zero-dependency local dev.
type ticketAgentLease struct {
	ticketID string
	token    string
	until    time.Time
	done     bool
}

type authSessionRecord struct {
	userID    string
	expiresAt time.Time
}

type MemoryStore struct {
	assistDeliveries map[string]domain.AssistDelivery
	kbReviews        map[string]*TicketKBReview
	duplicates       map[string]*domain.TicketDuplicate
	mu               sync.RWMutex
	users            map[string]*domain.User
	sessions         map[string]authSessionRecord
	projectKeys      map[string]struct{}
	projects         map[string]*domain.Project
	imAccounts       map[string]domain.IMAccount
	imInbox          map[string]domain.IMInbound
	imOutbox         map[string]domain.IMDelivery
	imGroupClaims    map[[3]string]string
	projectRepos     map[string]*domain.ProjectRepo
	agentLeases      map[string]ticketAgentLease
	tickets          map[string]*domain.Ticket
	ticketSeq        map[string]int
	ticketEvents     map[string][]*domain.TicketEvent
	sourceKeys       map[string]string
	symptoms         map[string]*domain.Symptom
	symptomInputs    map[string]*domain.SymptomInput
	findingPubs      map[string]*findingPub
	requests         map[string]storedRequest
	agentRuns        map[string]*domain.AgentRun
	agentEvents      map[string][]*domain.AgentEvent
	llmCalls         []*domain.LLMCall
	memoryChanges    []*domain.AgentMemoryChange
	reflectedStatus  map[[2]string]int64
	kbImportJobs     map[string]*domain.KBImportJob
	releaseReviews   map[string]*domain.ReleaseReviewState
	projectVersions  map[string]*domain.ProjectVersion
	changes          changeBus
}

func (m *MemoryStore) SetChangeNotifier(fn Notifier) { m.changes.set(fn) }

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		users:         make(map[string]*domain.User),
		imInbox:       make(map[string]domain.IMInbound),
		imOutbox:      make(map[string]domain.IMDelivery),
		sessions:      make(map[string]authSessionRecord),
		projectKeys:   make(map[string]struct{}),
		projects:      make(map[string]*domain.Project),
		projectRepos:  make(map[string]*domain.ProjectRepo),
		agentLeases:   make(map[string]ticketAgentLease),
		tickets:       make(map[string]*domain.Ticket),
		ticketSeq:     make(map[string]int),
		ticketEvents:  make(map[string][]*domain.TicketEvent),
		sourceKeys:    make(map[string]string),
		symptoms:      make(map[string]*domain.Symptom),
		symptomInputs: make(map[string]*domain.SymptomInput),
		findingPubs:   make(map[string]*findingPub),
		requests:      make(map[string]storedRequest),
		agentRuns:     make(map[string]*domain.AgentRun),
		agentEvents:    make(map[string][]*domain.AgentEvent),
		kbImportJobs:   make(map[string]*domain.KBImportJob),
		releaseReviews: make(map[string]*domain.ReleaseReviewState),

		reflectedStatus: make(map[[2]string]int64),
		projectVersions: make(map[string]*domain.ProjectVersion),
	}
}

func (m *MemoryStore) CreateUser(_ context.Context, u *domain.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.users {
		if existing.AuthSource == domain.AuthLocal && existing.Username == u.Username {
			return ErrConflict
		}
	}
	cp := *u
	cp.AuthSource = domain.AuthLocal
	m.users[u.ID] = &cp
	return nil
}

func (m *MemoryStore) GetOrCreateLDAPUser(_ context.Context, u *domain.User) (*domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.users {
		if existing.AuthSource == domain.AuthLDAP && existing.Username == u.Username {
			cp := *existing
			return &cp, nil
		}
	}
	cp := *u
	cp.AuthSource = domain.AuthLDAP
	cp.Role = domain.RoleEngineer
	cp.PasswordHash = ""
	m.users[cp.ID] = &cp
	result := cp
	return &result, nil
}

func (m *MemoryStore) GetUserByID(_ context.Context, id string) (*domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *u
	return &cp, nil
}

func (m *MemoryStore) GetUserByUsername(_ context.Context, username string) (*domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.AuthSource == domain.AuthLocal && u.Username == username {
			cp := *u
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) ListUsers(_ context.Context) ([]*domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.User, 0, len(m.users))
	for _, u := range m.users {
		cp := *u
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) UpdateUser(_ context.Context, u *domain.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[u.ID]; !ok {
		return ErrNotFound
	}
	cp := *u
	m.users[u.ID] = &cp
	return nil
}

func (m *MemoryStore) DeleteUser(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[id]; !ok {
		return ErrNotFound
	}
	delete(m.users, id)
	return nil
}

func cloneProject(p *domain.Project) *domain.Project {
	cp := *p
	fallbacks := maps.Clone(p.AgentConfig.Models.RoleFallbackProfiles)
	for role, names := range fallbacks {
		fallbacks[role] = slices.Clone(names)
	}
	cp.AgentConfig.Models.RoleFallbackProfiles = fallbacks
	return &cp
}

func (m *MemoryStore) CreateProject(_ context.Context, p *domain.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToUpper(p.Key)
	if _, exists := m.projectKeys[key]; exists || m.projects[p.ID] != nil {
		return ErrConflict
	}
	m.projectKeys[key] = struct{}{}
	cp := cloneProject(p)
	m.projects[p.ID] = cp
	return nil
}

func (m *MemoryStore) GetProject(_ context.Context, id string) (*domain.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.projects[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneProject(p)
	return cp, nil
}

func (m *MemoryStore) ListProjects(_ context.Context) ([]*domain.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.Project, 0, len(m.projects))
	for _, p := range m.projects {
		cp := cloneProject(p)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) UpdateProject(_ context.Context, p *domain.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[p.ID]; !ok {
		return ErrNotFound
	}
	cp := cloneProject(p)
	cp.Name = m.projects[p.ID].Name
	m.projects[p.ID] = cp
	return nil
}

func (m *MemoryStore) RenameProject(_ context.Context, id, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.projects[id]
	if p == nil {
		return ErrNotFound
	}
	p.Name, p.UpdatedAt = name, time.Now().UTC()
	return nil
}

func (m *MemoryStore) DeleteProject(_ context.Context, id, confirmation string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.projects[id]
	if p == nil {
		return ErrNotFound
	}
	if confirmation != p.Key+"/"+p.Name {
		return ErrConflict
	}

	deletedTickets := make(map[string]bool)
	for ticketID, ticket := range m.tickets {
		if ticket.ProjectID != id {
			continue
		}
		deletedTickets[ticketID] = true
		for _, event := range m.ticketEvents[ticketID] {
			delete(m.agentLeases, event.ID)
			delete(m.sourceKeys, ticketID+"\x00"+event.SourceKey)
		}
		delete(m.tickets, ticketID)
		delete(m.ticketEvents, ticketID)
		delete(m.symptoms, ticketID)
		delete(m.kbReviews, ticketID)
	}
	maps.DeleteFunc(m.reflectedStatus, func(key [2]string, _ int64) bool { return deletedTickets[key[0]] })
	maps.DeleteFunc(m.duplicates, func(_ string, d *domain.TicketDuplicate) bool {
		return deletedTickets[d.TicketID] || deletedTickets[d.TargetID]
	})
	maps.DeleteFunc(m.assistDeliveries, func(_ string, d domain.AssistDelivery) bool { return deletedTickets[d.TicketID] })
	maps.DeleteFunc(m.findingPubs, func(_ string, f *findingPub) bool { return deletedTickets[f.TicketID] })
	maps.DeleteFunc(m.symptomInputs, func(_ string, input *domain.SymptomInput) bool { return deletedTickets[input.TicketID] })
	maps.DeleteFunc(m.requests, func(key string, _ storedRequest) bool {
		ticketID, _, _ := strings.Cut(key, "\x00")
		return deletedTickets[ticketID]
	})
	for runID, run := range m.agentRuns {
		if run.ProjectID == id {
			delete(m.agentEvents, runID)
			delete(m.agentRuns, runID)
		}
	}
	maps.DeleteFunc(m.projectRepos, func(_ string, repo *domain.ProjectRepo) bool { return repo.ProjectID == id })
	maps.DeleteFunc(m.kbImportJobs, func(_ string, job *domain.KBImportJob) bool { return job.ProjectID == id })
	maps.DeleteFunc(m.projectVersions, func(_ string, version *domain.ProjectVersion) bool { return version.ProjectID == id })
	m.memoryChanges = slices.DeleteFunc(m.memoryChanges, func(change *domain.AgentMemoryChange) bool { return change.ProjectID == id })
	maps.DeleteFunc(m.imAccounts, func(_ string, account domain.IMAccount) bool { return account.ProjectID == id })
	maps.DeleteFunc(m.imGroupClaims, func(key [3]string, _ string) bool { return key[0] == id })
	maps.DeleteFunc(m.imInbox, func(_ string, item domain.IMInbound) bool {
		var payload struct{ ProjectID string }
		return json.Unmarshal(item.Payload, &payload) == nil && payload.ProjectID == id
	})
	maps.DeleteFunc(m.imOutbox, func(_ string, delivery domain.IMDelivery) bool { return delivery.ProjectID == id })
	delete(m.ticketSeq, id)
	delete(m.releaseReviews, id)
	delete(m.projects, id)
	return nil
}

func (m *MemoryStore) ListProjectRepos(_ context.Context, projectID string) ([]*domain.ProjectRepo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.ProjectRepo, 0)
	for _, r := range m.projectRepos {
		if r.ProjectID == projectID {
			cp := *r
			cp.HasSecret = cp.Secret != ""
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	followVersion(out, m.currentVersionRefsLocked(projectID))
	return out, nil
}

func (m *MemoryStore) GetProjectRepo(_ context.Context, projectID, repoID string) (*domain.ProjectRepo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.projectRepos[repoID]
	if !ok || r.ProjectID != projectID {
		return nil, ErrNotFound
	}
	cp := *r
	cp.HasSecret = cp.Secret != ""
	followVersion([]*domain.ProjectRepo{&cp}, m.currentVersionRefsLocked(projectID))
	return &cp, nil
}

func (m *MemoryStore) CreateProjectRepo(_ context.Context, r *domain.ProjectRepo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[r.ProjectID]; !ok {
		return ErrNotFound
	}
	for _, existing := range m.projectRepos {
		if existing.ProjectID == r.ProjectID && strings.EqualFold(existing.Name, r.Name) {
			return ErrConflict
		}
	}
	cp := *r
	cp.HasSecret = cp.Secret != ""
	m.projectRepos[r.ID] = &cp
	return nil
}

func (m *MemoryStore) UpdateProjectRepo(_ context.Context, r *domain.ProjectRepo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.projectRepos[r.ID]
	if !ok || existing.ProjectID != r.ProjectID {
		return ErrNotFound
	}
	for _, other := range m.projectRepos {
		if other.ProjectID == r.ProjectID && other.ID != r.ID && strings.EqualFold(other.Name, r.Name) {
			return ErrConflict
		}
	}
	cp := *r
	cp.HasSecret = cp.Secret != ""
	m.projectRepos[r.ID] = &cp
	return nil
}

func (m *MemoryStore) RecordProjectRepoSync(_ context.Context, projectID, repoID string, syncedAt time.Time, syncErr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.projectRepos[repoID]
	if !ok || existing.ProjectID != projectID {
		return ErrNotFound
	}
	cp := *existing
	if !syncedAt.IsZero() {
		at := syncedAt
		cp.LastSyncedAt = &at
	}
	cp.LastSyncError = syncErr
	m.projectRepos[repoID] = &cp
	return nil
}

func (m *MemoryStore) DeleteProjectRepo(_ context.Context, projectID, repoID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.projectRepos[repoID]
	if !ok || existing.ProjectID != projectID {
		return ErrNotFound
	}
	delete(m.projectRepos, repoID)
	return nil
}

func (m *MemoryStore) NextTicketNumber(_ context.Context, projectID, projectKey string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, initialized := m.ticketSeq[projectID]; !initialized {
		for _, tk := range m.tickets {
			if tk.ProjectID != projectID {
				continue
			}
			suffix, ok := strings.CutPrefix(tk.Number, projectKey+"-")
			if n, err := strconv.Atoi(suffix); ok && err == nil {
				m.ticketSeq[projectID] = max(m.ticketSeq[projectID], n)
			}
		}
	}
	m.ticketSeq[projectID]++
	return fmt.Sprintf("%s-%d", projectKey, m.ticketSeq[projectID]), nil
}

func cloneTicket(t *domain.Ticket) *domain.Ticket {
	cp := *t
	cp.Priority = domain.NormalizePriority(cp.Priority)
	if len(t.Participants) > 0 {
		cp.Participants = append([]domain.TicketParticipant(nil), t.Participants...)
	}
	if t.AIConclusion != nil {
		c := *t.AIConclusion
		c.Evidence = append([]domain.Evidence(nil), c.Evidence...)
		c.VerifiedFacts = append([]string(nil), c.VerifiedFacts...)
		c.UnverifiedGaps = append([]string(nil), c.UnverifiedGaps...)
		cp.AIConclusion = &c
	}
	if len(t.RepoSnapshots) > 0 {
		cp.RepoSnapshots = append([]domain.RepoSnapshot(nil), t.RepoSnapshots...)
	}
	return &cp
}

func (m *MemoryStore) CreateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error {
	m.mu.Lock()
	if err := m.checkSourceKeysLocked(t.ID, events); err != nil {
		m.mu.Unlock()
		return err
	}
	if err := m.recordIMEffectLocked(ctx, t.ID); err != nil {
		m.mu.Unlock()
		return err
	}
	if ack := imAcknowledgement(ctx, t); ack.ID != "" {
		_, _ = m.queueIMDeliveryLocked(ack)
	}
	initial := cloneTicket(t)
	initial.StatusRevision = 0
	m.tickets[t.ID] = initial
	for _, event := range events {
		m.appendTicketEventLocked(event, true)
	}
	m.seedSymptomLocked(t, events)
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "ticket", ProjectID: t.ProjectID, TicketID: t.ID})
	return nil
}

func (m *MemoryStore) GetTicket(_ context.Context, id string) (*domain.Ticket, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tickets[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneTicket(t), nil
}

func (m *MemoryStore) ListTickets(_ context.Context, f TicketFilter) ([]*domain.Ticket, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(f.Query))
	var out []*domain.Ticket
	for _, t := range m.tickets {
		if f.ProjectID != "" && t.ProjectID != f.ProjectID || f.ConversationID != "" && f.ConversationID != t.ConversationID || f.AccountID != "" && f.AccountID != t.SourceAccountID {
			continue
		}
		if f.Status != "" && t.Status != f.Status {
			continue
		}
		if f.HandlingMode != "" && t.HandlingMode != f.HandlingMode {
			continue
		}
		if f.IssueKind != "" && t.IssueKind != f.IssueKind {
			continue
		}
		if q != "" {
			hay := strings.ToLower(t.Number + " " + t.Title + " " + t.Summary + " " + t.ReporterName)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, cloneTicket(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryStore) UpdateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error {
	_, err := m.CommitTicketWrite(ctx, t, nil, 0, events, nil)
	return err
}

func (m *MemoryStore) AppendTicketEvent(_ context.Context, ev *domain.TicketEvent) error {
	m.mu.Lock()
	if err := m.checkSourceKeysLocked(ev.TicketID, []*domain.TicketEvent{ev}); err != nil {
		m.mu.Unlock()
		return err
	}
	m.appendTicketEventLocked(ev, false)
	ticketID := ev.TicketID
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "ticket", TicketID: ticketID})
	return nil
}

func (m *MemoryStore) checkSourceKeysLocked(ticketID string, events []*domain.TicketEvent) error {
	seen := map[string]bool{}
	for _, ev := range events {
		if ev == nil || ev.SourceKey == "" {
			continue
		}
		key := ticketID + "\x00" + ev.SourceKey
		if seen[key] || m.sourceKeys[key] != "" {
			return ErrDuplicate
		}
		seen[key] = true
	}
	return nil
}

func (m *MemoryStore) appendTicketEventLocked(ev *domain.TicketEvent, consumed bool) {
	if ev == nil {
		return
	}
	cp := *ev
	if cp.Payload == nil {
		cp.Payload = []byte(`{}`)
	}
	m.ticketEvents[ev.TicketID] = append(m.ticketEvents[ev.TicketID], &cp)
	if ev.SourceKey != "" {
		m.sourceKeys[ev.TicketID+"\x00"+ev.SourceKey] = ev.ID
	}
	if !domain.IsSymptomSource(ev.Type) {
		return
	}
	state := "pending"
	if consumed {
		state = "done"
	}
	now := ev.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	m.symptomInputs[ev.TicketID+"\x00"+ev.ID] = &domain.SymptomInput{
		TicketID: ev.TicketID, SourceEventID: ev.ID, State: state, RetryAt: now,
	}
}

func (m *MemoryStore) seedSymptomLocked(t *domain.Ticket, events []*domain.TicketEvent) {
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
		return
	}
	now := t.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	m.symptoms[t.ID] = &domain.Symptom{
		TicketID: t.ID, Text: domain.FirstSymptom(t.InitialSymptom, texts), Version: 1, UpdatedAt: now,
	}
}

func (m *MemoryStore) ListTicketEvents(_ context.Context, ticketID string) ([]*domain.TicketEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := m.ticketEvents[ticketID]
	out := make([]*domain.TicketEvent, len(src))
	for i, ev := range src {
		cp := *ev
		out[i] = &cp
	}
	return out, nil
}

func (m *MemoryStore) CreateAgentRun(_ context.Context, r *domain.AgentRun) error {
	m.mu.Lock()
	cp := *r
	m.agentRuns[r.ID] = &cp
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "run", ProjectID: r.ProjectID, TicketID: r.TicketID, RunID: r.ID})
	return nil
}

func (m *MemoryStore) UpdateAgentRun(_ context.Context, r *domain.AgentRun) error {
	m.mu.Lock()
	if _, ok := m.agentRuns[r.ID]; !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	cp := *r
	m.agentRuns[r.ID] = &cp
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "run", ProjectID: r.ProjectID, TicketID: r.TicketID, RunID: r.ID})
	return nil
}

func (m *MemoryStore) ListAgentRuns(_ context.Context, ticketID string) ([]*domain.AgentRun, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*domain.AgentRun
	for _, r := range m.agentRuns {
		if ticketID == "" || r.TicketID == ticketID {
			cp := *r
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

func (m *MemoryStore) AppendAgentEvent(_ context.Context, ev *domain.AgentEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *ev
	m.agentEvents[ev.RunID] = append(m.agentEvents[ev.RunID], &cp)
	return nil
}

func (m *MemoryStore) ListAgentEvents(_ context.Context, runID string) ([]*domain.AgentEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := m.agentEvents[runID]
	out := make([]*domain.AgentEvent, len(src))
	for i, ev := range src {
		cp := *ev
		out[i] = &cp
	}
	return out, nil
}

func (m *MemoryStore) DeleteAgentEventsBefore(_ context.Context, cutoff time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var removed int64
	for runID, events := range m.agentEvents {
		kept := events[:0]
		for _, ev := range events {
			if ev.CreatedAt.Before(cutoff) {
				removed++
				continue
			}
			kept = append(kept, ev)
		}
		if len(kept) == 0 {
			delete(m.agentEvents, runID)
			continue
		}
		m.agentEvents[runID] = kept
	}
	return removed, nil
}

func (m *MemoryStore) AppendLLMCall(_ context.Context, c *domain.LLMCall) error {
	m.mu.Lock()
	cp := *c
	m.llmCalls = append(m.llmCalls, &cp)
	m.mu.Unlock()
	return nil
}

// usageKey is the finest bucket usage is summed into.
type usageKey struct {
	ticketID string
	day      string
	model    string
	role     string
}

// beijing is fixed at UTC+8. Beijing has no daylight saving.
var beijing = time.FixedZone("Asia/Shanghai", 8*60*60)

func usageDay(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.In(beijing).Format("2006-01-02")
}

// sumLLMUsage sums every call, and every run without a recorded call, in one pass.
// shortcut: usage is summed again on every read; Postgres keeps rollups.
func (m *MemoryStore) sumLLMUsage() map[usageKey]*LLMUsage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	// shortcut: runs recorded before llm_calls contribute tokens only, with zero calls.
	covered := make(map[string]struct{}, len(m.agentRuns))
	out := make(map[usageKey]*LLMUsage)
	add := func(k usageKey, calls, in, cached, outTokens int64) {
		u := out[k]
		if u == nil {
			u = &LLMUsage{}
			out[k] = u
		}
		u.Calls += calls
		u.TokensIn += in
		u.CachedTokensIn += cached
		u.TokensOut += outTokens
	}
	for _, c := range m.llmCalls {
		if c == nil {
			continue
		}
		if c.RunID != "" {
			covered[c.RunID] = struct{}{}
		}
		add(usageKey{c.TicketID, usageDay(c.CreatedAt), c.Model, string(c.Role)}, 1, int64(c.TokensIn), int64(c.CachedTokensIn), int64(c.TokensOut))
	}
	for _, run := range m.agentRuns {
		if run == nil {
			continue
		}
		if _, ok := covered[run.ID]; ok {
			continue
		}
		if run.TokensIn == 0 && run.TokensOut == 0 {
			continue
		}
		add(usageKey{run.TicketID, usageDay(run.StartedAt), run.Model, string(run.Role)}, 0, int64(run.TokensIn), 0, int64(run.TokensOut))
	}
	return out
}

func (m *MemoryStore) SumLLMUsage(_ context.Context, f LLMUsageFilter) ([]LLMUsage, error) {
	sums := make(map[usageKey]LLMUsage)
	for k, u := range m.sumLLMUsage() {
		if f.TicketID != "" && (k.ticketID != f.TicketID || k.role != string(domain.AgentRoleTicket)) {
			continue
		}
		id := usageKey{day: k.day, model: k.model, role: k.role}
		sum := sums[id]
		sum.Day, sum.Model, sum.Role = k.day, k.model, k.role
		sum.Calls += u.Calls
		sum.TokensIn += u.TokensIn
		sum.CachedTokensIn += u.CachedTokensIn
		sum.TokensOut += u.TokensOut
		sums[id] = sum
	}
	out := make([]LLMUsage, 0, len(sums))
	for _, sum := range sums {
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Role < out[j].Role
	})
	return out, nil
}

func (m *MemoryStore) SumLLMUsageByTicket(_ context.Context) ([]TicketLLMUsage, error) {
	sums := make(map[string]TicketLLMUsage)
	for k, u := range m.sumLLMUsage() {
		if k.ticketID == "" || k.role != string(domain.AgentRoleTicket) {
			continue
		}
		sum := sums[k.ticketID]
		sum.TicketID = k.ticketID
		sum.Calls += u.Calls
		sum.TokensIn += u.TokensIn
		sum.CachedTokensIn += u.CachedTokensIn
		sum.TokensOut += u.TokensOut
		sums[k.ticketID] = sum
	}
	out := make([]TicketLLMUsage, 0, len(sums))
	for _, sum := range sums {
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TicketID < out[j].TicketID })
	return out, nil
}

func (m *MemoryStore) RecordMemoryChange(_ context.Context, c *domain.AgentMemoryChange) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *c
	m.memoryChanges = append(m.memoryChanges, &cp)
	return nil
}

func (m *MemoryStore) ListMemoryChanges(_ context.Context, projectID string, role domain.AgentRole, limit, offset int) ([]*domain.AgentMemoryChange, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.AgentMemoryChange, 0)
	for i := len(m.memoryChanges) - 1; i >= 0 && len(out) < limit; i-- {
		c := m.memoryChanges[i]
		if c.ProjectID != projectID || (role != "" && c.Role != role) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		cp := *c
		out = append(out, &cp)
	}
	return out, nil
}

func (m *MemoryStore) CountMemoryChanges(_ context.Context, projectID string, role domain.AgentRole) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	total := 0
	for _, c := range m.memoryChanges {
		if c.ProjectID == projectID && (role == "" || c.Role == role) {
			total++
		}
	}
	return total, nil
}

func (m *MemoryStore) LastMemoryReflectionAt(_ context.Context, projectID string, role domain.AgentRole) (time.Time, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest time.Time
	for _, c := range m.memoryChanges {
		if c.ProjectID == projectID && c.Role == role && c.Actor == "reflection" {
			if c.CreatedAt.After(latest) {
				latest = c.CreatedAt
			}
		}
	}
	return latest, nil
}

func cloneReleaseReviewState(s *domain.ReleaseReviewState) *domain.ReleaseReviewState {
	if s == nil {
		return nil
	}
	cp := *s
	if s.RepoStates != nil {
		cp.RepoStates = make([]domain.RepoBranchState, len(s.RepoStates))
		for i, rs := range s.RepoStates {
			rs.Tags = append([]string(nil), rs.Tags...)
			cp.RepoStates[i] = rs
		}
	}
	return &cp
}

func (m *MemoryStore) GetReleaseReviewState(_ context.Context, projectID string) (*domain.ReleaseReviewState, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st, ok := m.releaseReviews[projectID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneReleaseReviewState(st), nil
}

func (m *MemoryStore) SaveReleaseReviewState(_ context.Context, state *domain.ReleaseReviewState) error {
	if state == nil || state.ProjectID == "" {
		return ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.releaseReviews == nil {
		m.releaseReviews = make(map[string]*domain.ReleaseReviewState)
	}
	m.releaseReviews[state.ProjectID] = cloneReleaseReviewState(state)
	return nil
}

func cloneKBImportJob(j *domain.KBImportJob) *domain.KBImportJob {
	cp := *j
	if j.SourceFiles != nil {
		cp.SourceFiles = append([]domain.KBImportSourceFile(nil), j.SourceFiles...)
	}
	if j.WrittenDocs != nil {
		cp.WrittenDocs = make([]domain.KBImportWrittenDoc, len(j.WrittenDocs))
		for i, d := range j.WrittenDocs {
			d.SourceFiles = append([]string(nil), d.SourceFiles...)
			cp.WrittenDocs[i] = d
		}
	}
	if j.SkippedItems != nil {
		cp.SkippedItems = append([]domain.KBImportSkippedItem(nil), j.SkippedItems...)
	}
	if j.Warnings != nil {
		cp.Warnings = append([]string(nil), j.Warnings...)
	}
	return &cp
}

func (m *MemoryStore) CreateKBImportJob(_ context.Context, j *domain.KBImportJob) error {
	m.mu.Lock()
	m.kbImportJobs[j.ID] = cloneKBImportJob(j)
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "kb_import", ProjectID: j.ProjectID, RunID: j.RunID})
	return nil
}

func (m *MemoryStore) UpdateKBImportJob(_ context.Context, j *domain.KBImportJob) error {
	m.mu.Lock()
	if _, ok := m.kbImportJobs[j.ID]; !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	m.kbImportJobs[j.ID] = cloneKBImportJob(j)
	m.mu.Unlock()
	m.changes.emit(Change{Kind: "kb_import", ProjectID: j.ProjectID, RunID: j.RunID})
	return nil
}

func (m *MemoryStore) GetKBImportJob(_ context.Context, id string) (*domain.KBImportJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.kbImportJobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneKBImportJob(j), nil
}

func (m *MemoryStore) ListKBImportJobs(_ context.Context, projectID string) ([]*domain.KBImportJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*domain.KBImportJob
	for _, j := range m.kbImportJobs {
		if projectID == "" || j.ProjectID == projectID {
			out = append(out, cloneKBImportJob(j))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) GetAgentRunProjectID(_ context.Context, runID string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if run := m.agentRuns[runID]; run != nil {
		return run.ProjectID, nil
	}
	return "", ErrNotFound
}

func (m *MemoryStore) ClaimTicketAgentEvent(_ context.Context, now, until time.Time, token string) (*domain.TicketEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var next *domain.TicketEvent
	for _, events := range m.ticketEvents {
		if slices.ContainsFunc(events, func(ev *domain.TicketEvent) bool {
			lease := m.agentLeases[ev.ID]
			return !lease.done && lease.until.After(now)
		}) {
			continue
		}
		for _, ev := range events {
			lease := m.agentLeases[ev.ID]
			if ev.AgentTrigger == "" || lease.done {
				continue
			}
			if !lease.until.After(now) && (next == nil || ev.CreatedAt.Before(next.CreatedAt) ||
				(ev.CreatedAt.Equal(next.CreatedAt) && ev.ID < next.ID)) {
				next = ev
			}
			break
		}
	}
	if next == nil {
		return nil, ErrNotFound
	}
	m.agentLeases[next.ID] = ticketAgentLease{ticketID: next.TicketID, token: token, until: until}
	cp := *next
	return &cp, nil
}

func (m *MemoryStore) ListTicketSteeringEvents(_ context.Context, ticketID string) ([]*domain.TicketEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var result []*domain.TicketEvent
	for _, ev := range m.ticketEvents[ticketID] {
		if ev.SteersTicketAgent() && !m.agentLeases[ev.ID].done {
			cp := *ev
			result = append(result, &cp)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].ID < result[j].ID
		}
		return result[i].CreatedAt.Before(result[j].CreatedAt)
	})
	return result, nil
}

func (m *MemoryStore) RenewTicketAgentLease(_ context.Context, id, token string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease := m.agentLeases[id]
	if lease.token == "" || lease.token != token || lease.done {
		return ErrConflict
	}
	lease.until = until
	m.agentLeases[id] = lease
	return nil
}

func (m *MemoryStore) CompleteTicketAgentEvent(_ context.Context, id, token string, steeredIDs ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease := m.agentLeases[id]
	if lease.token == "" || lease.token != token || lease.done {
		return ErrConflict
	}
	lease.done = true
	m.agentLeases[id] = lease
	if len(steeredIDs) > 0 {
		for _, ev := range m.ticketEvents[lease.ticketID] {
			if ev.ID != id && ev.SteersTicketAgent() && slices.Contains(steeredIDs, ev.ID) {
				m.agentLeases[ev.ID] = ticketAgentLease{done: true}
			}
		}
	}
	return nil
}

func (m *MemoryStore) CreateSession(_ context.Context, token, userID string, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[token] = authSessionRecord{userID: userID, expiresAt: expiresAt}
	return nil
}

func (m *MemoryStore) GetSession(_ context.Context, token string) (string, time.Time, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.sessions[token]
	if !ok {
		return "", time.Time{}, ErrNotFound
	}
	return rec.userID, rec.expiresAt, nil
}

func (m *MemoryStore) DeleteSession(_ context.Context, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, token)
	return nil
}

func (m *MemoryStore) FailInterruptedRuns(_ context.Context, reason string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	count := 0
	for _, j := range m.kbImportJobs {
		if j.Status == domain.KBImportStatusQueued || j.Status == domain.KBImportStatusRunning {
			j.Status = domain.KBImportStatusFailed
			j.Error = reason
			j.CompletedAt = &now
			count++
		}
	}
	for _, r := range m.agentRuns {
		if r.Status == "running" {
			r.Status = "failed"
			r.StopReason = "interrupted"
			r.EndedAt = &now
			count++
		}
	}
	count += m.failProjectVersionReviews(reason, now)
	return count, nil
}
