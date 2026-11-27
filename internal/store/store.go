package store

import (
	"context"
	"errors"
	"time"

	"mendora/internal/domain"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

type TicketFilter struct {
	ProjectID    string
	Status       domain.TicketStatus
	HandlingMode domain.HandlingMode
	IssueKind    domain.IssueKind
	Query        string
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
	UpdateProject(ctx context.Context, p *domain.Project) error

	// Project Code Repositories
	ListProjectRepos(ctx context.Context, projectID string) ([]*domain.ProjectRepo, error)
	GetProjectRepo(ctx context.Context, projectID, repoID string) (*domain.ProjectRepo, error)
	CreateProjectRepo(ctx context.Context, r *domain.ProjectRepo) error
	UpdateProjectRepo(ctx context.Context, r *domain.ProjectRepo) error
	DeleteProjectRepo(ctx context.Context, projectID, repoID string) error

	// Tickets & Timeline
	CreateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error
	GetTicket(ctx context.Context, id string) (*domain.Ticket, error)
	ListTickets(ctx context.Context, f TicketFilter) ([]*domain.Ticket, error)
	UpdateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error
	NextTicketNumber(ctx context.Context, projectID, projectKey string) (string, error)
	AppendTicketEvent(ctx context.Context, ev *domain.TicketEvent) error
	ListTicketEvents(ctx context.Context, ticketID string) ([]*domain.TicketEvent, error)
	ClaimTicketAgentEvent(ctx context.Context, now, until time.Time, token string) (*domain.TicketEvent, error)
	RenewTicketAgentLease(ctx context.Context, id, token string, until time.Time) error
	CompleteTicketAgentEvent(ctx context.Context, id, token string) error

	// Agent Runs & Events
	CreateAgentRun(ctx context.Context, r *domain.AgentRun) error
	UpdateAgentRun(ctx context.Context, r *domain.AgentRun) error
	GetAgentRunProjectID(ctx context.Context, runID string) (string, error)
	ListAgentRuns(ctx context.Context, ticketID string) ([]*domain.AgentRun, error)
	AppendAgentEvent(ctx context.Context, ev *domain.AgentEvent) error
	ListAgentEvents(ctx context.Context, runID string) ([]*domain.AgentEvent, error)
	AppendLLMCall(ctx context.Context, c *domain.LLMCall) error
	ListLLMCalls(ctx context.Context) ([]*domain.LLMCall, error)

	// Agent Memory Changes
	RecordMemoryChange(ctx context.Context, c *domain.AgentMemoryChange) error
	ListMemoryChanges(ctx context.Context, projectID string, role domain.AgentRole) ([]*domain.AgentMemoryChange, error)

	// Auth Sessions
	CreateSession(ctx context.Context, token, userID string, expiresAt time.Time) error
	GetSession(ctx context.Context, token string) (userID string, expiresAt time.Time, err error)
	DeleteSession(ctx context.Context, token string) error

	// Knowledge Base Migration Jobs
	CreateKBImportJob(ctx context.Context, j *domain.KBImportJob) error
	UpdateKBImportJob(ctx context.Context, j *domain.KBImportJob) error
	GetKBImportJob(ctx context.Context, id string) (*domain.KBImportJob, error)
	ListKBImportJobs(ctx context.Context, projectID string) ([]*domain.KBImportJob, error)

	// FailInterruptedRuns marks any queued/running kb_import_jobs and running agent_runs
	// left behind by a previous process exit as failed/interrupted.
	FailInterruptedRuns(ctx context.Context, reason string) (int, error)

	// SetChangeNotifier reports ticket, run, and knowledge-import writes after they commit.
	// A nil notifier disables it. The callback must not be invoked while a store lock is held.
	SetChangeNotifier(Notifier)
}
