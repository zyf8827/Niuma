package domain

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

func NewID(prefix string) string {
	id := ulid.MustNew(ulid.Timestamp(time.Now().UTC()), rand.Reader).String()
	if prefix == "" {
		return id
	}
	return prefix + "_" + id
}

type UserRole string

const (
	RoleSuperAdmin   UserRole = "super_admin"
	RoleProjectAdmin UserRole = "project_admin"
	RoleEngineer     UserRole = "engineer"
	RoleViewer       UserRole = "viewer"
)

type AuthSource string

const (
	AuthLocal AuthSource = "local"
	AuthLDAP  AuthSource = "ldap"
)

type User struct {
	AuthSource     AuthSource `json:"auth_source"`
	ID             string     `json:"id"`
	Username       string     `json:"username"`
	DisplayName    string     `json:"display_name"`
	PasswordHash   string     `json:"-"`
	Role           UserRole   `json:"role"`
	DingTalkUserID string     `json:"dingtalk_user_id,omitempty"`
	Active         bool       `json:"active"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type AgentRole string

const (
	AgentRoleQA            AgentRole = "qa"
	AgentRoleDispatcher    AgentRole = "dispatcher"
	AgentRoleTicket        AgentRole = "ticket"
	AgentRoleCurator       AgentRole = "curator"
	AgentRoleMemoryReflect AgentRole = "memory_reflect"
	AgentRoleKBMigrator    AgentRole = "kb_migrator"
)

type Project struct {
	ID          string             `json:"id"`
	Key         string             `json:"key"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	ProfileMD   string             `json:"profile_md"`
	AgentConfig ProjectAgentConfig `json:"agent_config"`
	Status      string             `json:"status"` // active | archived
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
}

type RepoAuthType string

const (
	RepoAuthNone      RepoAuthType = "none"
	RepoAuthHTTPBasic RepoAuthType = "http_basic"
	RepoAuthToken     RepoAuthType = "token"
)

type ProjectRepo struct {
	ID          string       `json:"id"`
	ProjectID   string       `json:"project_id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	URL         string       `json:"url"`
	ProdBranch  string       `json:"prod_branch"`
	AuthType    RepoAuthType `json:"auth_type"`
	Username    string       `json:"username,omitempty"`
	Secret      string       `json:"-"`
	HasSecret   bool         `json:"has_secret"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	// LastSyncedAt is when the local mirror last synchronized with this configuration.
	LastSyncedAt *time.Time `json:"last_synced_at,omitempty"`
	// LastSyncError is the redacted error of the newest sync attempt; empty once a sync succeeds.
	LastSyncError string `json:"last_sync_error,omitempty"`
}

type ExternalSourceConfig struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"` // mcp | sql | dingtalk_doc
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Enabled     bool              `json:"enabled"`
	Endpoint    string            `json:"endpoint,omitempty"`
	DSN         string            `json:"dsn,omitempty"`
	HasDSN      bool              `json:"has_dsn,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	HasHeaders  bool              `json:"has_headers,omitempty"`
	AllowTools  []string          `json:"allow_tools,omitempty"`
	AllowTables []string          `json:"allow_tables,omitempty"`
	MaxRows     int               `json:"max_rows,omitempty"`
	TimeoutSec  int               `json:"timeout_sec,omitempty"`
	ConfigDir   string            `json:"config_dir,omitempty"`
	SpaceID     string            `json:"space_id,omitempty"`
}

type DingTalkTriggerMode string

const (
	DingTalkTriggerModeMention DingTalkTriggerMode = "mention"
	DingTalkTriggerModeContext DingTalkTriggerMode = "context"
)

type DingTalkGroupBinding struct {
	ConversationID  string              `json:"conversation_id"`
	Name            string              `json:"name"`
	Enabled         bool                `json:"enabled"`
	TriggerMode     DingTalkTriggerMode `json:"trigger_mode,omitempty"`
	TriggerKeywords []string            `json:"trigger_keywords,omitempty"`
}

// EffectiveTriggerMode returns the configured trigger mode, defaulting to mention for backward compatibility.
func (g DingTalkGroupBinding) EffectiveTriggerMode() DingTalkTriggerMode {
	if g.TriggerMode == DingTalkTriggerModeContext {
		return DingTalkTriggerModeContext
	}
	return DingTalkTriggerModeMention
}

type DingTalkBotConfig struct {
	Enabled      bool   `json:"enabled"`
	Mode         string `json:"mode"` // http | stream
	AppKey       string `json:"app_key"`
	AppSecret    string `json:"app_secret,omitempty"`
	HasAppSecret bool   `json:"has_app_secret,omitempty"`
	RobotCode    string `json:"robot_code,omitempty"`
}

type ProjectAgentConfig struct {
	Models          ProjectModelConfig       `json:"models"`
	Sandbox         ProjectSandboxConfig     `json:"sandbox"`
	Dispatcher      DispatcherConfig         `json:"dispatcher"`
	TicketAgent     TicketAgentConfig        `json:"ticket_agent"`
	KBMigrator      KBMigratorConfig         `json:"kb_migrator"`
	Correlation     CorrelationConfig        `json:"correlation"`
	Lifecycle       LifecycleConfig          `json:"lifecycle"`
	Curator         CuratorConfig            `json:"curator"`
	Memory          AgentMemoryReflectConfig `json:"memory"`
	NotifyPolicy    ProjectNotifyPolicy      `json:"notify_policy"`
	ExternalSources []ExternalSourceConfig   `json:"external_sources,omitempty"`
	DingTalkBot     *DingTalkBotConfig       `json:"dingtalk_bot,omitempty"`
	DingTalkGroups  []DingTalkGroupBinding   `json:"dingtalk_groups,omitempty"`
}

// ProjectModelConfig supports per-role LLM override or inheritance (empty string = inherit).
type ProjectModelConfig struct {
	Default       string `json:"default,omitempty"`
	Dispatcher    string `json:"dispatcher,omitempty"`
	Ticket        string `json:"ticket,omitempty"`
	Curator       string `json:"curator,omitempty"`
	MemoryReflect string `json:"memory_reflect,omitempty"`
	Vision        string `json:"vision,omitempty"`
	OCR           string `json:"ocr,omitempty"`
	ASR           string `json:"asr,omitempty"`
	Rerank        string `json:"rerank,omitempty"`
}

type ProjectSandboxConfig struct {
	Image          string `json:"image,omitempty"`
	RunAs          string `json:"run_as,omitempty"`
	CPU            int    `json:"cpu,omitempty"`
	MemoryMB       int    `json:"memory_mb,omitempty"`
	BashTimeoutSec int    `json:"bash_timeout_sec,omitempty"`
}

type DispatcherConfig struct {
	LookbackMinutes     int `json:"lookback_minutes"`
	LookbackMaxMessages int `json:"lookback_max_messages"`
	MaxStepsPerRun      int `json:"max_steps_per_run"`
	MaxTokensPerRun     int `json:"max_tokens_per_run"`
	MaxSecondsPerRun    int `json:"max_seconds_per_run"`
	// DebounceSeconds is the quiet period before one dispatcher run. 0 runs immediately.
	DebounceSeconds int `json:"debounce_seconds"`
	// DebounceMaxSeconds caps how long a busy conversation waits before the run starts.
	DebounceMaxSeconds int    `json:"debounce_max_seconds"`
	ExtraPrompt        string `json:"extra_prompt,omitempty"`
}

// Resolved fills unspecified dispatcher limits and clamps them to the admin UI range.
// DebounceSeconds 0 stays 0 so a caller can turn coalescing off.
func (c DispatcherConfig) Resolved() DispatcherConfig {
	def := defaultDispatcherConfig()
	if c.LookbackMinutes <= 0 {
		c.LookbackMinutes = def.LookbackMinutes
	}
	if c.LookbackMinutes > 24*60 {
		c.LookbackMinutes = 24 * 60
	}
	if c.LookbackMaxMessages <= 0 {
		c.LookbackMaxMessages = def.LookbackMaxMessages
	}
	if c.LookbackMaxMessages > 500 {
		c.LookbackMaxMessages = 500
	}
	if c.MaxStepsPerRun <= 0 {
		c.MaxStepsPerRun = def.MaxStepsPerRun
	}
	if c.MaxStepsPerRun > 40 {
		c.MaxStepsPerRun = 40
	}
	if c.MaxTokensPerRun <= 0 {
		c.MaxTokensPerRun = def.MaxTokensPerRun
	}
	if c.MaxTokensPerRun > 1_000_000 {
		c.MaxTokensPerRun = 1_000_000
	}
	if c.MaxSecondsPerRun <= 0 {
		c.MaxSecondsPerRun = def.MaxSecondsPerRun
	}
	if c.MaxSecondsPerRun > 600 {
		c.MaxSecondsPerRun = 600
	}
	if c.DebounceSeconds < 0 {
		c.DebounceSeconds = 0
	}
	if c.DebounceSeconds > 120 {
		c.DebounceSeconds = 120
	}
	if c.DebounceMaxSeconds < 0 {
		c.DebounceMaxSeconds = 0
	}
	if c.DebounceMaxSeconds > 300 {
		c.DebounceMaxSeconds = 300
	}
	if c.DebounceSeconds > 0 && c.DebounceMaxSeconds < c.DebounceSeconds {
		c.DebounceMaxSeconds = c.DebounceSeconds
	}
	return c
}

func defaultDispatcherConfig() DispatcherConfig {
	return DispatcherConfig{
		LookbackMinutes:     60,
		LookbackMaxMessages: 200,
		MaxStepsPerRun:      16,
		MaxTokensPerRun:     200000,
		MaxSecondsPerRun:    180,
		DebounceSeconds:     8,
		DebounceMaxSeconds:  45,
	}
}

type TicketAgentConfig struct {
	MaxStepsPerRun     int    `json:"max_steps_per_run"`
	MaxTokensPerRun    int    `json:"max_tokens_per_run"`
	MaxMinutesPerRun   int    `json:"max_minutes_per_run"`
	MaxTokensPerTicket int    `json:"max_tokens_per_ticket"`
	MaxConcurrent      int    `json:"max_concurrent"`
	ExtraPrompt        string `json:"extra_prompt,omitempty"`
}

// Resolved fills unspecified ticket-agent limits and clamps them to the admin UI range.
func (c TicketAgentConfig) Resolved() TicketAgentConfig {
	def := defaultTicketAgentConfig()
	if c.MaxStepsPerRun <= 0 {
		c.MaxStepsPerRun = def.MaxStepsPerRun
	}
	if c.MaxStepsPerRun > 120 {
		c.MaxStepsPerRun = 120
	}
	if c.MaxTokensPerRun <= 0 {
		c.MaxTokensPerRun = def.MaxTokensPerRun
	}
	if c.MaxTokensPerRun > 5_000_000 {
		c.MaxTokensPerRun = 5_000_000
	}
	if c.MaxMinutesPerRun <= 0 {
		c.MaxMinutesPerRun = def.MaxMinutesPerRun
	}
	if c.MaxMinutesPerRun > 60 {
		c.MaxMinutesPerRun = 60
	}
	if c.MaxTokensPerTicket <= 0 {
		c.MaxTokensPerTicket = def.MaxTokensPerTicket
	}
	if c.MaxTokensPerTicket > 20_000_000 {
		c.MaxTokensPerTicket = 20_000_000
	}
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = def.MaxConcurrent
	}
	if c.MaxConcurrent > 20 {
		c.MaxConcurrent = 20
	}
	return c
}

func defaultTicketAgentConfig() TicketAgentConfig {
	return TicketAgentConfig{
		MaxStepsPerRun:     40,
		MaxTokensPerRun:    800000,
		MaxMinutesPerRun:   15,
		MaxTokensPerTicket: 3000000,
		MaxConcurrent:      3,
	}
}

type CorrelationConfig struct {
	AffinityWindowMinutes int     `json:"affinity_window_minutes"`
	AnswerWindowMinutes   int     `json:"answer_window_minutes"`
	FileLeadWindowMinutes int     `json:"file_lead_window_minutes"`
	AutoAttachMinScore    float64 `json:"auto_attach_min_score"`
}

type LifecycleConfig struct {
	IntakeTTLMinutes          int `json:"intake_ttl_minutes"`
	FollowupAfterHours        int `json:"followup_after_hours"`
	WaitingInfoAutocloseHours int `json:"waiting_info_autoclose_hours"`
	AnsweredAutocloseDays     int `json:"answered_autoclose_days"`
	MaxInvestigationMinutes   int `json:"max_investigation_minutes"`
}

type KBMigratorConfig struct {
	MaxStepsPerRun   int `json:"max_steps_per_run"`
	MaxTokensPerRun  int `json:"max_tokens_per_run"`
	MaxMinutesPerRun int `json:"max_minutes_per_run"`
}

// Resolved fills unspecified knowledge-migration limits and clamps them to the admin UI range.
func (c KBMigratorConfig) Resolved() KBMigratorConfig {
	def := defaultKBMigratorConfig()
	if c.MaxStepsPerRun <= 0 {
		c.MaxStepsPerRun = def.MaxStepsPerRun
	}
	if c.MaxStepsPerRun > 200 {
		c.MaxStepsPerRun = 200
	}
	if c.MaxTokensPerRun <= 0 {
		c.MaxTokensPerRun = def.MaxTokensPerRun
	}
	if c.MaxTokensPerRun > 5_000_000 {
		c.MaxTokensPerRun = 5_000_000
	}
	if c.MaxMinutesPerRun <= 0 {
		c.MaxMinutesPerRun = def.MaxMinutesPerRun
	}
	if c.MaxMinutesPerRun > 120 {
		c.MaxMinutesPerRun = 120
	}
	return c
}

func defaultKBMigratorConfig() KBMigratorConfig {
	return KBMigratorConfig{
		MaxStepsPerRun:   60,
		MaxTokensPerRun:  1200000,
		MaxMinutesPerRun: 20,
	}
}

type CuratorConfig struct {
	Enabled             bool   `json:"enabled"`
	NightlyCron         string `json:"nightly_cron"`
	LearnFromAutoClosed bool   `json:"learn_from_auto_closed"`
}

type AgentMemoryReflectConfig struct {
	AutoReflectEnabled bool   `json:"auto_reflect_enabled"`
	ReflectCron        string `json:"reflect_cron"`
	MaxCharsPerRole    int    `json:"max_chars_per_role"`
}

// DefaultMemoryMaxCharsPerRole caps one role's MEMORY.md (counted in characters) when a project leaves the limit unset.
const DefaultMemoryMaxCharsPerRole = 10000

type ProjectNotifyPolicy struct {
	TechAssistTargets        *[]TechAssistTarget `json:"tech_assist_targets,omitempty"`
	TechAssistTimeoutMinutes int                 `json:"tech_assist_timeout_minutes"`
	TechAssistOnTimeout      string              `json:"tech_assist_on_timeout"` // remind_only | escalate
	DedupeMinutes            int                 `json:"dedupe_minutes"`
	EscalationWebhookURL     string              `json:"escalation_webhook_url,omitempty"`
	TechAssistWebhookURL     string              `json:"tech_assist_webhook_url,omitempty"`
	IssueConfirmedWebhookURL string              `json:"issue_confirmed_webhook_url,omitempty"`
	NotifyEmails             string              `json:"notify_emails,omitempty"` // Comma-separated
}

func DefaultProjectAgentConfig() ProjectAgentConfig {
	return ProjectAgentConfig{
		Dispatcher:  defaultDispatcherConfig(),
		TicketAgent: defaultTicketAgentConfig(),
		KBMigrator:  defaultKBMigratorConfig(),
		Correlation: CorrelationConfig{
			AffinityWindowMinutes: 30,
			AnswerWindowMinutes:   120,
			FileLeadWindowMinutes: 10,
			AutoAttachMinScore:    0.80,
		},
		Lifecycle: LifecycleConfig{
			IntakeTTLMinutes:          120,
			FollowupAfterHours:        24,
			WaitingInfoAutocloseHours: 72,
			AnsweredAutocloseDays:     3,
			MaxInvestigationMinutes:   45,
		},
		Curator: CuratorConfig{
			Enabled:             true,
			NightlyCron:         "0 2 * * *",
			LearnFromAutoClosed: true,
		},
		Memory: AgentMemoryReflectConfig{
			AutoReflectEnabled: true,
			ReflectCron:        "0 3 * * *",
			MaxCharsPerRole:    DefaultMemoryMaxCharsPerRole,
		},
		NotifyPolicy: ProjectNotifyPolicy{
			TechAssistTimeoutMinutes: 60,
			TechAssistOnTimeout:      "remind_only",
			DedupeMinutes:            10,
		},
	}
}

type TicketStatus string

const (
	TicketStatusInvestigating     TicketStatus = "investigating"
	TicketStatusWaitingInfo       TicketStatus = "waiting_info"
	TicketStatusWaitingTechAssist TicketStatus = "waiting_tech_assist" // HITL: not escalated, AI resumes after tech reply
	TicketStatusConfirmedIssue    TicketStatus = "confirmed_issue"     // Confirmed bug/enhancement awaiting dev fix + fixed_version
	TicketStatusAnswered          TicketStatus = "answered"
	TicketStatusEscalated         TicketStatus = "escalated"      // Immediately locks handling_mode=human; AI silent
	TicketStatusHumanHandling     TicketStatus = "human_handling" // Claimed by human; AI silent
	TicketStatusClosed            TicketStatus = "closed"
)

type HandlingMode string

const (
	HandlingModeAI    HandlingMode = "ai"
	HandlingModeHuman HandlingMode = "human"
)

type IssueKind string

const (
	IssueKindNone        IssueKind = "none"
	IssueKindBug         IssueKind = "bug"
	IssueKindEnhancement IssueKind = "enhancement"
)

type Evidence struct {
	Type         string `json:"type"` // code | log | kb | sql | ticket | tech_assist | media
	Repo         string `json:"repo,omitempty"`
	Path         string `json:"path,omitempty"`
	Lines        string `json:"lines,omitempty"`
	Commit       string `json:"commit,omitempty"`
	FileID       string `json:"file_id,omitempty"`
	Source       string `json:"source,omitempty"`
	TicketNumber string `json:"ticket_number,omitempty"`
	Excerpt      string `json:"excerpt,omitempty"`
}

// Conclusion enforces dual-view output: technical root cause/evidence vs non-technical user advice.
type Conclusion struct {
	Summary        string     `json:"summary"`
	Category       string     `json:"category"` // bug|enhancement|config|usage|data|env|unknown
	IssueKind      IssueKind  `json:"issue_kind"`
	VerifiedFacts  []string   `json:"verified_facts"`
	Evidence       []Evidence `json:"evidence"`
	UnverifiedGaps []string   `json:"unverified_gaps"`
	RootCause      string     `json:"root_cause"`    // Technical view (Web & Dev notifications only)
	SolutionTech   string     `json:"solution_tech"` // Technical fix steps (Web & Dev only)
	UserAdvice     string     `json:"user_advice"`   // Non-technical advice for IM reporter
	Confidence     string     `json:"confidence"`    // high | medium | low
	AffectedScope  string     `json:"affected_scope"`
}

type RepoSnapshot struct {
	RepoName  string    `json:"repo_name"`
	Branch    string    `json:"branch"`
	CommitSHA string    `json:"commit_sha"`
	TakenAt   time.Time `json:"taken_at"`
}

type TicketParticipant struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type Ticket struct {
	Revision          int64               `json:"-"`
	ID                string              `json:"id"`
	ProjectID         string              `json:"project_id"`
	Number            string              `json:"number"`
	Title             string              `json:"title"`
	Summary           string              `json:"summary"`
	Status            TicketStatus        `json:"status"`
	HandlingMode      HandlingMode        `json:"handling_mode"`
	Kind              string              `json:"kind"` // normal | quick
	Priority          string              `json:"priority"`
	Category          string              `json:"category"`
	IssueKind         IssueKind           `json:"issue_kind"`
	AffectedVersion   string              `json:"affected_version,omitempty"`
	FixedVersion      string              `json:"fixed_version,omitempty"`
	FixRef            string              `json:"fix_ref,omitempty"`
	FixedAt           *time.Time          `json:"fixed_at,omitempty"`
	FixedBy           string              `json:"fixed_by,omitempty"`
	ReporterID        string              `json:"reporter_id"`
	ReporterName      string              `json:"reporter_name"`
	Participants      []TicketParticipant `json:"participants,omitempty"`
	ConversationID    string              `json:"conversation_id"`
	SourceChannel     string              `json:"source_channel,omitempty"`    // web | dingtalk
	ConversationType  string              `json:"conversation_type,omitempty"` // "" | group | direct
	AssigneeUserID    string              `json:"assignee_user_id,omitempty"`
	AssigneeName      string              `json:"assignee_name,omitempty"`
	AIConclusion      *Conclusion         `json:"ai_conclusion,omitempty"`
	HumanConclusionMD string              `json:"human_conclusion_md,omitempty"`
	Resolution        string              `json:"resolution,omitempty"`
	RepoSnapshots     []RepoSnapshot      `json:"repo_snapshots,omitempty"`
	TechAssistPrompt  string              `json:"tech_assist_prompt,omitempty"`
	ActiveAssistID    string              `json:"-"`
	// InitialSymptom is consumed only by CreateTicket. It is not stored on the ticket row.
	InitialSymptom    string              `json:"-"`
	AnsweredAt        *time.Time          `json:"answered_at,omitempty"`
	ClosedAt          *time.Time          `json:"closed_at,omitempty"`
	ReopenedCount     int                 `json:"reopened_count"`
	LastActivityAt    time.Time           `json:"last_activity_at"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
}

// AddParticipant records a discussant on the ticket, deduplicated by platform ID.
// Returns true when the participants slice was modified.
func (t *Ticket) AddParticipant(id, name string) bool {
	if t == nil {
		return false
	}
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if id == "" {
		return false
	}
	for i := range t.Participants {
		if t.Participants[i].ID == id {
			if t.Participants[i].Name == "" && name != "" {
				t.Participants[i].Name = name
				return true
			}
			return false
		}
	}
	t.Participants = append(t.Participants, TicketParticipant{ID: id, Name: name})
	return true
}

// ParticipantIDs returns ordered, deduplicated platform IDs of the reporter and all participants.
func (t *Ticket) ParticipantIDs() []string {
	if t == nil {
		return nil
	}
	seen := make(map[string]bool, len(t.Participants)+1)
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(t.ReporterID)
	for _, p := range t.Participants {
		add(p.ID)
	}
	return out
}

type TicketEvent struct {
	AgentTrigger string          `json:"-"`
	SourceKey    string          `json:"source_key,omitempty"`
	ID           string          `json:"id"`
	TicketID     string          `json:"ticket_id"`
	Type         string          `json:"type"`
	Actor        string          `json:"actor"`
	Payload      json.RawMessage `json:"payload"`
	CreatedAt    time.Time       `json:"created_at"`
}

type AgentRun struct {
	ID         string     `json:"id"`
	ProjectID  string     `json:"project_id"`
	TicketID   string     `json:"ticket_id,omitempty"`
	Role       AgentRole  `json:"role"`
	Model      string     `json:"model"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"` // running | completed | failed | cancelled
	StopReason string     `json:"stop_reason,omitempty"`
	TokensIn   int        `json:"tokens_in"`
	TokensOut  int        `json:"tokens_out"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
}

type QAStatus string

const (
	QARunning     QAStatus = "running"
	QAAnswered    QAStatus = "answered"
	QAClarify     QAStatus = "clarify"
	QANoAnswer    QAStatus = "no_answer"
	QANeedsTicket QAStatus = "needs_ticket"
)

type QARecord struct {
	ID                string    `json:"id"`
	ProjectID         string    `json:"project_id"`
	Question          string    `json:"question"`
	Status            QAStatus  `json:"status"`
	Conclusion        string    `json:"conclusion"`
	TicketID          string    `json:"ticket_id,omitempty"`
	TicketNumber      string    `json:"ticket_number,omitempty"`
	TransferFailed    bool      `json:"transfer_failed,omitempty"`
	TokensIn          int       `json:"tokens_in"`
	CachedTokensIn    int       `json:"cached_tokens_in,omitempty"`
	TokensOut         int       `json:"tokens_out"`
	CreatedAt         time.Time `json:"created_at"`
	ConversationID    string    `json:"-"`
	SenderID          string    `json:"-"`
	QuestionMessageID string    `json:"-"`
	AnswerMessageID   string    `json:"-"`
	ConversationInput string    `json:"-"`
	Delivered         bool      `json:"-"`
}

// LLMCall is one successful chat completion. Ticket attribution is only set for the ticket agent.
type LLMCall struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"project_id,omitempty"`
	TicketID       string    `json:"ticket_id,omitempty"`
	RunID          string    `json:"run_id,omitempty"`
	Role           AgentRole `json:"role,omitempty"`
	Profile        string    `json:"profile,omitempty"`
	Model          string    `json:"model"`
	TokensIn       int       `json:"tokens_in"`
	CachedTokensIn int       `json:"cached_tokens_in,omitempty"`
	TokensOut      int       `json:"tokens_out"`
	CreatedAt      time.Time `json:"created_at"`
}

type AgentEvent struct {
	ID        string          `json:"id"`
	RunID     string          `json:"run_id"`
	Seq       int             `json:"seq"`
	Type      string          `json:"type"` // llm_request|llm_response|tool_call|tool_result|compaction|inbox_message|error
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

type AgentMemoryChange struct {
	ID              string    `json:"id"`
	ProjectID       string    `json:"project_id"`
	Role            AgentRole `json:"role"`
	GitCommit       string    `json:"git_commit"`
	SourceTicketIDs []string  `json:"source_ticket_ids,omitempty"`
	Actor           string    `json:"actor"` // reflection | human:<username>
	Summary         string    `json:"summary"`
	RolledBack      bool      `json:"rolled_back"`
	CreatedAt       time.Time `json:"created_at"`
}

type KBImportStatus string

const (
	KBImportStatusQueued    KBImportStatus = "queued"
	KBImportStatusRunning   KBImportStatus = "running"
	KBImportStatusCompleted KBImportStatus = "completed"
	KBImportStatusFailed    KBImportStatus = "failed"
)

type KBImportSourceFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Lines     int    `json:"lines"`
	Ext       string `json:"ext"`
}

type KBImportWrittenDoc struct {
	Op          string   `json:"op"` // created | updated
	Path        string   `json:"path"`
	Title       string   `json:"title"`
	Type        string   `json:"type"`
	GitCommit   string   `json:"git_commit"`
	SourceFiles []string `json:"source_files,omitempty"`
	Reason      string   `json:"reason,omitempty"`
}

type KBImportSkippedItem struct {
	SourcePath string `json:"source_path"`
	Reason     string `json:"reason"`
}

type KBImportJob struct {
	ID           string                `json:"id"`
	ProjectID    string                `json:"project_id"`
	RunID        string                `json:"run_id,omitempty"`
	Filename     string                `json:"filename"`
	ArchiveSize  int64                 `json:"archive_size"`
	Instructions string                `json:"instructions,omitempty"`
	Model        string                `json:"model,omitempty"`
	Status       KBImportStatus        `json:"status"`
	Actor        string                `json:"actor"`
	SourceFiles  []KBImportSourceFile  `json:"source_files,omitempty"`
	WrittenDocs  []KBImportWrittenDoc  `json:"written_docs,omitempty"`
	SkippedItems []KBImportSkippedItem `json:"skipped_items,omitempty"`
	Summary      string                `json:"summary,omitempty"`
	Warnings     []string              `json:"warnings,omitempty"`
	Error        string                `json:"error,omitempty"`
	Steps        int                   `json:"steps"`
	TokensIn     int                   `json:"tokens_in"`
	TokensOut    int                   `json:"tokens_out"`
	CreatedAt    time.Time             `json:"created_at"`
	StartedAt    *time.Time            `json:"started_at,omitempty"`
	CompletedAt  *time.Time            `json:"completed_at,omitempty"`
}
