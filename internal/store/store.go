package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"niuma/internal/domain"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrDuplicate    = errors.New("duplicate")
	ErrInvalidInput = errors.New("invalid input")
)

// WriteResult is the body committed with a ticket write, or the first body for a replayed key.
type WriteResult struct {
	Body     []byte
	Status   int
	Replayed bool
}

type TicketFilter struct {
	ConversationID string
	AccountID      string
	ProjectID      string
	Status         domain.TicketStatus
	HandlingMode   domain.HandlingMode
	IssueKind      domain.IssueKind
	Query          string
}

// LLMUsageFilter narrows usage aggregation. The zero value covers every agent.
type LLMUsageFilter struct {
	// TicketID keeps only the ticket agent of this ticket.
	TicketID string
}

// LLMUsage is usage summed over one Beijing calendar day, model and role.
// Day is YYYY-MM-DD, or empty for an in-memory record that has no timestamp.
type LLMUsage struct {
	Day            string
	Model          string
	Role           string
	Calls          int64
	TokensIn       int64
	CachedTokensIn int64
	TokensOut      int64
}

// TicketLLMUsage is the whole usage of one ticket's ticket agent.
type TicketLLMUsage struct {
	TicketID       string
	Calls          int64
	TokensIn       int64
	CachedTokensIn int64
	TokensOut      int64
}

// Store defines the persistence contract implemented by PostgreSQL and in-memory adapters.
type Store interface {
	// Users
	CreateUser(ctx context.Context, u *domain.User) error
	GetOrCreateLDAPUser(ctx context.Context, u *domain.User) (*domain.User, error)
	GetUserByID(ctx context.Context, id string) (*domain.User, error)
	GetUserByUsername(ctx context.Context, username string) (*domain.User, error)
	ListUsers(ctx context.Context) ([]*domain.User, error)
	UpdateUser(ctx context.Context, u *domain.User) error
	DeleteUser(ctx context.Context, id string) error

	// Projects
	CreateProject(ctx context.Context, p *domain.Project) error
	GetProject(ctx context.Context, id string) (*domain.Project, error)
	ListProjects(ctx context.Context) ([]*domain.Project, error)
	// UpdateProject saves settings; RenameProject is the only display name writer.
	UpdateProject(ctx context.Context, p *domain.Project) error
	RenameProject(ctx context.Context, id, name string) error
	DeleteProject(ctx context.Context, id, confirmation string) error

	ListIMAccounts(ctx context.Context, projectID string) ([]domain.IMAccount, error)
	SaveIMAccount(ctx context.Context, item *domain.IMAccount) error
	ClaimIMGroup(ctx context.Context, projectID, conversationID, messageID, accountID string) (bool, error)
	AcceptIMInbound(ctx context.Context, in domain.IMInbound) error
	ListDwsMessages(ctx context.Context, session string, since time.Time, limit int) ([]domain.IMInbound, error)
	ApplyDwsReviews(ctx context.Context, reviews []domain.DwsReview) error
	ListIMContext(ctx context.Context, session string, before time.Time, limit int, includeDws bool) ([]json.RawMessage, error)
	ClaimIMInbound(ctx context.Context, now, until time.Time, token string) (domain.IMInbound, error)
	HasLaterPendingIMInbound(ctx context.Context, sessionKey, afterID, senderID string) (bool, error)
	MarkIMPendingClarification(ctx context.Context, sessionKey string, platformMsgIDs []string) error
	ListIMPendingClarification(ctx context.Context, sessionKey string, since time.Time) ([]json.RawMessage, error)
	ClearIMPendingClarification(ctx context.Context, sessionKey string, platformMsgIDs []string) error
	HasBlockedIMInbound(ctx context.Context, accountID string) (bool, error)
	FinishIMInbound(ctx context.Context, in domain.IMInbound) error
	QueueIMDelivery(ctx context.Context, out domain.IMDelivery) (string, error)
	RecordIMReply(ctx context.Context, in domain.IMInbound, out domain.IMDelivery) (string, error)
	ClaimIMDelivery(ctx context.Context, now, until time.Time) (domain.IMDelivery, error)
	GetIMDelivery(ctx context.Context, id string) (domain.IMDelivery, error)
	ListTicketIMDeliveries(ctx context.Context, ticketID string) ([]domain.IMDelivery, error)
	FinishIMDelivery(ctx context.Context, out domain.IMDelivery, event *domain.TicketEvent) error

	// Project Code Repositories
	// While a project has a current version, the default branch of a repository that version lists is the
	// ref the version holds for it: the listing and GetProjectRepo return that branch, and what is stored
	// with the repository only applies while no version is current.
	ListProjectRepos(ctx context.Context, projectID string) ([]*domain.ProjectRepo, error)
	GetProjectRepo(ctx context.Context, projectID, repoID string) (*domain.ProjectRepo, error)
	CreateProjectRepo(ctx context.Context, r *domain.ProjectRepo) error
	UpdateProjectRepo(ctx context.Context, r *domain.ProjectRepo) error
	// RecordProjectRepoSync saves the outcome of one mirror sync. A zero syncedAt means the
	// attempt failed: LastSyncError is replaced and the last successful time is kept.
	RecordProjectRepoSync(ctx context.Context, projectID, repoID string, syncedAt time.Time, syncErr string) error
	DeleteProjectRepo(ctx context.Context, projectID, repoID string) error

	// Project Versions
	// ListProjectVersions returns the product versions of a project, newest first, each with its review.
	ListProjectVersions(ctx context.Context, projectID string) ([]*domain.ProjectVersion, error)
	GetProjectVersion(ctx context.Context, projectID, versionID string) (*domain.ProjectVersion, error)
	// CreateProjectVersion stores a new version. The version number has to be unique in its project. A new
	// current version leaves the project with no other current one.
	CreateProjectVersion(ctx context.Context, v *domain.ProjectVersion) error
	// SetCurrentProjectVersion makes one version the current one of its project, and the only current one.
	SetCurrentProjectVersion(ctx context.Context, projectID, versionID string) error
	// UpdateProjectVersionRefs saves where the repositories of a version stand. The refs of a version change
	// with the default branches of its repositories while it is current.
	UpdateProjectVersionRefs(ctx context.Context, v *domain.ProjectVersion) error
	// UpdateProjectVersionReview saves the outcome of a review: status, run, error, summary, items and time.
	UpdateProjectVersionReview(ctx context.Context, v *domain.ProjectVersion) error
	// DeleteProjectVersion removes a version. When the current one goes, the newest one left is current
	// after it; when none is left, the repositories keep the branches they had.
	DeleteProjectVersion(ctx context.Context, projectID, versionID string) error

	// Tickets & Timeline
	CreateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error
	GetTicket(ctx context.Context, id string) (*domain.Ticket, error)
	ListTickets(ctx context.Context, f TicketFilter) ([]*domain.Ticket, error)
	UpdateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error
	NextTicketNumber(ctx context.Context, projectID, projectKey string) (string, error)
	AppendTicketEvent(ctx context.Context, ev *domain.TicketEvent) error
	ListTicketEvents(ctx context.Context, ticketID string) ([]*domain.TicketEvent, error)
	ClaimTicketAgentEvent(ctx context.Context, now, until time.Time, token string) (*domain.TicketEvent, error)
	ListTicketSteeringEvents(ctx context.Context, ticketID string) ([]*domain.TicketEvent, error)
	RenewTicketAgentLease(ctx context.Context, id, token string, until time.Time) error
	CompleteTicketAgentEvent(ctx context.Context, id, token string, steeredIDs ...string) error

	ListResolvedHistory(ctx context.Context, projectID, excludeID string) ([]ResolvedHistoryItem, error)
	TicketDuplicates(ctx context.Context, id string) (*domain.TicketDuplicate, []domain.TicketDuplicate, error)
	ChangeTicketDuplicate(ctx context.Context, t *domain.Ticket, r domain.TicketDuplicate, events ...*domain.TicketEvent) error

	GetTicketKBReview(ctx context.Context, id string) (TicketKBReview, error)
	ClaimTicketKBReview(ctx context.Context, now, until time.Time, token string) (TicketKBReview, error)
	StageTicketKBReview(ctx context.Context, id, token string, proposal TicketKBProposal) error
	FinishTicketKBReview(ctx context.Context, review TicketKBReview, token string, retry time.Time, event *domain.TicketEvent) error
	RecheckTicketKBReview(ctx context.Context, id string, version int64, keep bool, event *domain.TicketEvent) error
	TicketKBPathSuspended(ctx context.Context, project, path string) (bool, error)

	EnqueueAssistDeliveries(ctx context.Context, items []domain.AssistDelivery) error
	ClaimAssistDelivery(ctx context.Context, now, until time.Time, token string) (domain.AssistDelivery, error)
	FinishAssistDelivery(ctx context.Context, item domain.AssistDelivery) error
	ListAssistDeliveries(ctx context.Context, ticketID string) ([]domain.AssistDelivery, error)
	RetryAssistDelivery(ctx context.Context, id, ticketID, requestID, version string, now time.Time) error

	// Symptom, findings, and assist requests. These commits do not bump Ticket.Revision.
	GetSymptom(ctx context.Context, ticketID string) (*domain.Symptom, error)
	ApplySymptomRevision(ctx context.Context, in domain.SymptomRevision) (domain.Symptom, error)
	ClaimSymptomBatch(ctx context.Context, now, until time.Time, token string) (*domain.SymptomBatch, error)
	ReleaseSymptomBatch(ctx context.Context, ticketID, token string, retryAt time.Time) error
	ProposeFinding(ctx context.Context, in domain.FindingProposal) error
	ClaimFindingPublication(ctx context.Context, now, until time.Time, token string) (*domain.FindingClaim, error)
	FinishFindingPublication(ctx context.Context, in domain.FindingFinish) (*domain.TicketEvent, error)
	ReleaseFindingPublication(ctx context.Context, proposalID, token string, retryAt time.Time) error
	PublishHumanFinding(ctx context.Context, in domain.HumanFinding) (*domain.TicketEvent, error)
	// EnsureActiveAssist binds a waiting ticket to its request time without sending a notification.
	EnsureActiveAssist(ctx context.Context, ticketID string) (time.Time, error)
	// CommitTicketWrite is UpdateTicket plus an optional idempotency key stored in the same commit.
	LookupTicketWrite(ctx context.Context, ticketID string, key domain.RequestKey) (WriteResult, bool, error)
	CommitTicketWrite(ctx context.Context, t *domain.Ticket, key *domain.RequestKey, status int, events []*domain.TicketEvent, build func() ([]byte, error)) (WriteResult, error)

	// Agent Runs & Events

	CreateAgentRun(ctx context.Context, r *domain.AgentRun) error
	UpdateAgentRun(ctx context.Context, r *domain.AgentRun) error
	GetAgentRunProjectID(ctx context.Context, runID string) (string, error)
	ListAgentRuns(ctx context.Context, ticketID string) ([]*domain.AgentRun, error)
	AppendAgentEvent(ctx context.Context, ev *domain.AgentEvent) error
	ListAgentEvents(ctx context.Context, runID string) ([]*domain.AgentEvent, error)
	// DeleteAgentEventsBefore removes run detail events written before the cutoff and
	// returns how many rows were removed. Runs themselves are kept.
	DeleteAgentEventsBefore(ctx context.Context, cutoff time.Time) (int64, error)
	AppendLLMCall(ctx context.Context, c *domain.LLMCall) error
	// SumLLMUsage aggregates usage by Beijing day, model and role. A run that
	// carries tokens but no recorded call adds tokens without calls. PostgreSQL
	// only sees such a run in a ticket report, which reads llm_calls; its
	// rollups count recorded calls.
	SumLLMUsage(ctx context.Context, f LLMUsageFilter) ([]LLMUsage, error)
	// SumLLMUsageByTicket aggregates the ticket agent usage of every ticket.
	SumLLMUsageByTicket(ctx context.Context) ([]TicketLLMUsage, error)

	// Agent Memory Changes
	RecordMemoryChange(ctx context.Context, c *domain.AgentMemoryChange) error
	// ListMemoryChanges returns one page of changes, newest first: at most
	// limit rows after skipping offset. CountMemoryChanges counts the rows a
	// caller could page through for the same project and role.
	ListMemoryChanges(ctx context.Context, projectID string, role domain.AgentRole, limit, offset int) ([]*domain.AgentMemoryChange, error)
	CountMemoryChanges(ctx context.Context, projectID string, role domain.AgentRole) (int, error)
	// LastMemoryReflectionAt returns the most recent reflection timestamp (actor="reflection")
	// for the given project and role, or the zero time if the role has never been reflected.
	LastMemoryReflectionAt(ctx context.Context, projectID string, role domain.AgentRole) (time.Time, error)

	// Reflection samples are pending actual status changes for this role.
	ListMemoryReflectionSamples(ctx context.Context, projectID string, role domain.AgentRole, limit int) ([]*domain.Ticket, error)
	// CompleteMemoryReflection acknowledges the exact sampled status revisions and optionally records a real change.
	CompleteMemoryReflection(ctx context.Context, role domain.AgentRole, samples []*domain.Ticket, change *domain.AgentMemoryChange) error

	// Release Review State
	GetReleaseReviewState(ctx context.Context, projectID string) (*domain.ReleaseReviewState, error)
	SaveReleaseReviewState(ctx context.Context, state *domain.ReleaseReviewState) error

	// Auth Sessions
	CreateSession(ctx context.Context, token, userID string, expiresAt time.Time) error
	GetSession(ctx context.Context, token string) (userID string, expiresAt time.Time, err error)
	DeleteSession(ctx context.Context, token string) error

	// Knowledge Base Migration Jobs
	CreateKBImportJob(ctx context.Context, j *domain.KBImportJob) error
	UpdateKBImportJob(ctx context.Context, j *domain.KBImportJob) error
	GetKBImportJob(ctx context.Context, id string) (*domain.KBImportJob, error)
	ListKBImportJobs(ctx context.Context, projectID string) ([]*domain.KBImportJob, error)

	// FailInterruptedRuns marks any queued/running kb_import_jobs, running agent_runs and in-flight
	// project version reviews left behind by a previous process exit as failed/interrupted.
	FailInterruptedRuns(ctx context.Context, reason string) (int, error)

	// SetChangeNotifier reports ticket, run, and knowledge-import writes after they commit.
	// Model calls do not notify; the API rate-limits its own usage notices.
	// A nil notifier disables it. The callback must not be invoked while a store lock is held.
	SetChangeNotifier(Notifier)
}
