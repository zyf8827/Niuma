export type UserRole = 'super_admin' | 'project_admin' | 'engineer' | 'viewer';

export type AuthSource = 'local' | 'ldap';

export interface LDAPSettings {
  allow_plaintext: boolean;
  enabled: boolean;
  url: string;
  base_dn: string;
  bind_dn: string;
  user_attribute: string;
  has_bind_password: boolean;
}

export interface User {
  auth_source: AuthSource;
  id: string;
  username: string;
  display_name: string;
  role: UserRole;
  dingtalk_user_id?: string;
  active: boolean;
  created_at?: string;
  updated_at?: string;
}

export type NewUserInput = Pick<User, 'username' | 'display_name' | 'role' | 'dingtalk_user_id'> & {
  password: string;
};

export interface UpdateUserInput {
  display_name?: string;
  role?: UserRole;
  dingtalk_user_id?: string;
  active?: boolean;
  password?: string;
}

export type AgentRole = 'dispatcher' | 'ticket' | 'curator' | 'memory_reflect' | 'kb_migrator' | 'dws_correlation';

export interface ProjectModelConfig {
  role_fallback_profiles?: Record<string, string[]>;
  default?: string;
  dispatcher?: string;
  dws_correlation?: string;
  ticket?: string;
  curator?: string;
  memory_reflect?: string;
  kb_migrator?: string;
  vision?: string;
  ocr?: string;
  asr?: string;
  rerank?: string;
}

export interface ProjectAgentConfig {
  models: ProjectModelConfig;
  sandbox: {
    image?: string;
    run_as?: string;
    cpu?: number;
    memory_mb?: number;
    bash_timeout_sec?: number;
  };
  dispatcher: {
    lookback_minutes: number;
    lookback_max_messages: number;
    max_steps_per_run: number;
    max_tokens_per_run: number;
    max_seconds_per_run: number;
  };
  ticket_agent: {
    max_concurrent: number;
    extra_prompt?: string;
  };
  kb_migrator: {
    max_steps_per_run: number;
    max_tokens_per_run: number;
    max_minutes_per_run: number;
  };
  correlation: {
    affinity_window_minutes: number;
    answer_window_minutes: number;
    file_lead_window_minutes: number;
    auto_attach_min_score: number;
  };
  lifecycle: {
    intake_ttl_minutes: number;
    followup_after_hours: number;
    waiting_info_autoclose_hours: number;
    answered_autoclose_days: number;
    max_investigation_minutes: number;
  };
  curator: {
    enabled: boolean;
    nightly_cron: string;
    learn_from_auto_closed: boolean;
  };
  memory: {
    auto_reflect_enabled: boolean;
    reflect_cron: string;
    max_chars_per_role: number;
  };
  notify_policy: {
    ticket_event_emails?: string;
    ticket_event_webhook_url?: string;
    ticket_event_sign_secret?: string;
    ticket_event_keyword?: string;
    tech_assist_targets?: TechAssistTarget[];
    tech_assist_timeout_minutes: number;
    tech_assist_on_timeout: 'remind_only' | 'escalate';
    dedupe_minutes: number;
    escalation_webhook_url?: string;
    tech_assist_webhook_url?: string;
    issue_confirmed_webhook_url?: string;
    notify_emails?: string;
  };
  external_sources?: ExternalSourceConfig[];
}

export interface TechAssistTarget {
  id?: string;
  type: 'email' | 'dingtalk_user' | 'dingtalk_group';
  address?: string;
  user_id?: string;
  keyword?: string;
  webhook_url?: string;
  sign_secret?: string;
  has_webhook?: boolean;
  has_sign_secret?: boolean;
  clear_webhook?: boolean;
  clear_sign_secret?: boolean;
}

export interface DwsGroup {
  conversation_id: string;
  name: string;
  owner?: string;
  member_count?: number;
  type?: string;
}

export interface ExternalSourceConfig {
  id: string;
  kind: 'mcp' | 'sql' | 'dingtalk_doc';
  name: string;
  description?: string;
  enabled: boolean;
  endpoint?: string;
  dsn?: string;
  has_dsn?: boolean;
  headers?: Record<string, string>;
  has_headers?: boolean;
  allow_tools?: string[];
  allow_tables?: string[];
  max_rows?: number;
  timeout_sec?: number;
  config_dir?: string;
  space_id?: string;
}

export type ModelKind = 'llm' | 'vision' | 'ocr' | 'asr' | 'embedding' | 'rerank';
export type ThinkingReplay = 'auto' | 'off' | 'tool_calls' | 'all';

export interface ProviderConfig {
  preset?: string;
  name?: string;
  base_url: string;
  api_key_env?: string;
  api_key?: string;
  has_api_key?: boolean;
}

export type InputModality = 'image' | 'audio' | 'video';

export interface ModelProfile {
  kind: ModelKind;
  provider: string;
  model: string;
  max_context?: number;
  supports_vision?: boolean;
  input_modalities?: InputModality[];
  thinking_replay?: ThinkingReplay;
  dims?: number;
  params?: Record<string, unknown>;
  fallback?: string[];
}

export interface ModelTestRequest {
  provider_key: string;
  provider?: ProviderConfig;
  profile: ModelProfile;
}

export interface ModelTestResponse {
  ok: boolean;
  latency_ms: number;
  model?: string;
  message?: string;
  error?: string;
}

export interface SystemConfigPayload {
  server: {
    public_base_url: string;
    default_public_base_url?: string;
  };
  llm: {
    default_model_profile: string;
    role_default_profiles: Record<string, string>;
    default_fallback_profiles?: string[];
    role_fallback_profiles?: Record<string, string[]>;
    providers: Record<string, ProviderConfig>;
    model_profiles: Record<string, ModelProfile>;
  };
  embedding_changed?: boolean;
  warnings?: string[];
  sandbox: {
    default_image: string;
    run_as: string;
    default_cpu: number;
    default_memory_mb: number;
    default_pids_limit: number;
    bash_default_timeout_sec: number;
    bash_max_timeout_sec: number;
    max_global_concurrent_agents: number;
  };
  channel: {
    dws_config_dir?: string;
    dingtalk_poll_interval_sec: number;
    max_archive_extract_mb: number;
    max_archive_extract_files: number;
    max_archive_compression_ratio: number;
    repo_fetch_interval_minutes: number;
  };
  harness: {
    compaction_trigger_ratio: number;
    compaction_keep_recent_tokens: number;
    max_inline_output_kb: number;
    max_inline_output_lines: number;
    llm_retry_max: number;
    log_llm_call_details: boolean;
    simulate_pi: boolean;
    llm_timeout_sec: number;
  };
  notify: {
    smtp_host: string;
    smtp_port: number;
    smtp_username: string;
    smtp_password?: string;
    has_smtp_password?: boolean;
    smtp_from: string;
    default_dedupe_minutes: number;
    default_tech_assist_timeout_minutes: number;
    default_tech_assist_on_timeout: 'remind_only' | 'escalate';
  };
  retention: {
    agent_events_days: number;
    ticket_pool_idle_days: number;
  };
}

export interface Project {
  id: string;
  key: string;
  name: string;
  description: string;
  profile_md: string;
  agent_config: ProjectAgentConfig;
  status: string;
  created_at: string;
  updated_at: string;
}

export type RepoAuthType = 'none' | 'http_basic' | 'token';

export interface ProjectRepo {
  id: string;
  project_id: string;
  name: string;
  description: string;
  url: string;
  prod_branch: string;
  auth_type: RepoAuthType;
  username?: string;
  has_secret: boolean;
  created_at: string;
  updated_at: string;
  last_synced_at?: string;
  last_sync_error?: string;
}

export interface ProjectRepoInput {
  name: string;
  description?: string;
  url: string;
  prod_branch?: string;
  auth_type: RepoAuthType;
  username?: string;
  secret?: string;
  clear_secret?: boolean;
}

export interface RepoBranch {
  name: string;
  commit: string;
  // Commit time as the local mirror knows it; absent for a commit it has not fetched yet.
  updated_at?: string;
}

export interface RepoBranchList {
  // The branch the remote checks out by default.
  head?: string;
  items: RepoBranch[];
  // The tags, newest first; an annotated tag stands by the commit it points at.
  tags: RepoBranch[];
}

// What a branch picker asks the remote with. Fields left blank are filled in from the saved repository.
export interface RepoBranchQuery {
  repo_id?: string;
  url: string;
  auth_type: RepoAuthType;
  username?: string;
  secret?: string;
}

export type ProjectVersionReviewStatus = 'pending' | 'running' | 'completed' | 'failed' | 'skipped';

// One repository's place in a product version.
export interface ProjectVersionRepo {
  repo_id: string;
  repo_name: string;
  // The branch, tag or commit the administrator picked.
  ref: string;
  commit: string;
  // The commit the previous version had; absent when the repository had none.
  from_commit?: string;
  commit_count: number;
}

export type ProjectVersionVerdict = 'updated' | 'unchanged' | 'needs_human';

// What a version review concluded about one knowledge entry or one role's memory.
export interface ProjectVersionReviewItem {
  // `kb` names a knowledge entry by path, `memory` a role's memory by role.
  kind: 'kb' | 'memory';
  target: string;
  verdict: ProjectVersionVerdict;
  reason: string;
  // Commit hashes and other checkable references.
  evidence?: string[];
  // The git commit of the write, when the review updated the entry.
  ref?: string;
}

export interface ProjectVersion {
  id: string;
  project_id: string;
  version: string;
  // The repositories of the project follow the current version: the default branch of a repository is
  // its ref in that version. A project has one current version as soon as it has any.
  is_current: boolean;
  repo_refs: ProjectVersionRepo[];
  review_status: ProjectVersionReviewStatus;
  review_run_id?: string;
  review_error?: string;
  summary?: string;
  review_items: ProjectVersionReviewItem[];
  reviewed_at?: string;
  created_by: string;
  created_at: string;
}

export interface ProjectVersionInput {
  version: string;
  // Where every repository of the project stands in the version; none may be left out.
  repos: { repo_id: string; ref: string }[];
  // Asks for the new version to be the current one. The first version of a project is current anyway.
  current?: boolean;
}

export type TicketStatus =
  | 'investigating'
  | 'waiting_info'
  | 'waiting_tech_assist'
  | 'confirmed_issue'
  | 'answered'
  | 'escalated'
  | 'human_handling'
  | 'closed';

export type HandlingMode = 'ai' | 'human';
export type IssueKind = 'none' | 'bug' | 'enhancement';

export interface Evidence {
  type: string;
  repo?: string;
  path?: string;
  lines?: string;
  commit?: string;
  file_id?: string;
  source?: string;
  ticket_number?: string;
  excerpt?: string;
}

export interface Conclusion {
  problem_phenomenon?: string;
  summary: string;
  category: string;
  issue_kind: IssueKind;
  verified_facts: string[];
  evidence: Evidence[];
  unverified_gaps: string[];
  root_cause: string;
  solution_tech: string;
  user_advice: string;
  confidence: 'high' | 'medium' | 'low';
  affected_scope: string;
}

export interface RepoSnapshot {
  repo_name: string;
  branch: string;
  commit_sha: string;
  taken_at: string;
}

export interface TicketParticipant {
  id: string;
  name?: string;
}

export interface TicketFinding {
  id?: string;
  public_text?: string;
  text?: string;
  created_at?: string;
}

export interface TicketMilestone {
  id: string;
  kind: string;
  text: string;
  created_at: string;
  superseded?: boolean;
}

export interface Ticket {
  can_mark_resolved?: boolean;
  revision?: number;
  active_assist_id?: string;
  symptom_text?: string;
  symptom_images?: string[];
  symptom_version?: number;
  latest_finding?: TicketFinding | string;
  id: string;
  project_id: string;
  number: string;
  title: string;
  summary: string;
  status: TicketStatus;
  handling_mode: HandlingMode;
  kind: string;
  priority: string;
  category: string;
  issue_kind: IssueKind;
  affected_version?: string;
  fixed_version?: string;
  fix_ref?: string;
  fixed_at?: string;
  fixed_by?: string;
  conversation_id?: string;
  source_account_id?: string;
  source_channel?: 'web' | 'dingtalk' | 'feishu' | 'wecom' | string;
  source?: TicketSource;
  conversation_type?: 'group' | 'direct' | '' | string;
  reporter_name: string;
  participants?: TicketParticipant[];
  assignee_name?: string;
  ai_conclusion?: Conclusion;
  human_conclusion_md?: string;
  resolution?: string;
  repo_snapshots?: RepoSnapshot[];
  tech_assist_prompt?: string;
  last_activity_at?: string;
  created_at: string;
  updated_at: string;
}

export interface TechAssistFile {
  name: string;
  size: number;
  // expired: 已过保留期被清理的附件，只保留名称和大小
  preview: 'text' | 'image' | 'download' | 'expired';
}

export type IMPlatform = 'dingtalk' | 'feishu' | 'wecom';

export interface TicketSource {
  platform: string;
  conversation_type?: string;
  conversation_name?: string;
  bot_name?: string;
}

export type PublicTicket = Pick<Ticket, 'number' | 'title' | 'status' | 'priority' | 'created_at' | 'updated_at' | 'fixed_version' | 'human_conclusion_md' | 'resolution'> & {
  problem_phenomenon?: string;
  symptom_text?: string;
  symptom_images?: string[];
  latest_finding?: TicketFinding | string;
  milestones?: TicketMilestone[];
  user_advice?: string;
  source: TicketSource;
  pending_questions?: string[];
  latest_reply?: { content: string; created_at: string };
};

export interface TicketEvent {
  id: string;
  ticket_id: string;
  type: string;
  actor: string;
  payload: Record<string, unknown>;
  created_at: string;
}

export type AgentRuntimeStatus =
  | 'running'
  | 'queued'
  | 'waiting_human'
  | 'waiting_info'
  | 'idle'
  | 'silenced'
  | 'failed'
  | 'offline'
  | 'disabled'
  | 'standby'
  | 'active';

export type AgentRuntimeKind = 'im' | 'web' | 'dispatcher' | 'ticket' | 'curator' | 'memory_reflect' | 'kb_migrator';

export type AgentRuntimeFactTone = 'default' | 'info' | 'success' | 'warning' | 'danger' | 'accent';

export interface AgentRuntimeFact {
  label: string;
  value: string;
  tone?: AgentRuntimeFactTone;
}

export interface RuntimeFlow {
  project_id: string;
  from: string;
  to: string;
}

export interface AgentRuntimeNode {
  id: string;
  kind: AgentRuntimeKind;
  title: string;
  status: AgentRuntimeStatus;
  detail?: string;
  current_action?: string;
  next_run_at?: string;
  schedule_hint?: string;
  facts?: AgentRuntimeFact[];
  ticket_id?: string;
  ticket_number?: string;
  ticket_status?: TicketStatus;
  handling_mode?: HandlingMode;
  priority?: string;
  run_id?: string;
  run_status?: string;
  model?: string;
  tokens_in?: number;
  cached_tokens_in?: number;
  tokens_out?: number;
  calls?: number;
  started_at?: string;
  ended_at?: string;
}

export interface ModelUsageTotals {
  calls: number;
  tokens_in: number;
  cached_tokens_in?: number;
  tokens_out: number;
}

export interface ModelUsageRow {
  key: string;
  calls: number;
  tokens_in: number;
  cached_tokens_in?: number;
  tokens_out: number;
}

export interface ModelUsageBucket {
  start: string;
  calls: number;
  tokens_in: number;
  cached_tokens_in?: number;
  tokens_out: number;
  models?: ModelUsageRow[];
}

export interface ModelUsageReport {
  totals: ModelUsageTotals;
  models: ModelUsageRow[];
  roles?: ModelUsageRow[];
  days?: ModelUsageBucket[];
  weeks?: ModelUsageBucket[];
  months?: ModelUsageBucket[];
}

export interface ProjectAgentRuntime {
  project_id: string;
  project_key: string;
  project_name: string;
  project_status: string;
  channels: AgentRuntimeNode[];
  dispatcher: AgentRuntimeNode;
  agents: AgentRuntimeNode[];
}

export interface AgentRuntimeSnapshot {
  summary: {
    projects: number;
    running: number;
    queued: number;
    waiting_human: number;
    waiting_info: number;
    silenced: number;
    failed: number;
  };
  ticket_pool_idle_days?: number;
  projects: ProjectAgentRuntime[];
}

export interface AgentRun {
  id: string;
  project_id: string;
  ticket_id: string;
  role: AgentRole;
  model: string;
  trigger: string;
  status: string;
  stop_reason?: string;
  tokens_in: number;
  tokens_out: number;
  started_at: string;
  ended_at?: string;
}

export interface AgentEvent {
  id: string;
  run_id: string;
  seq: number;
  type: string;
  payload: Record<string, unknown>;
  created_at: string;
}

export interface AgentMemoryPayload {
  role: AgentRole;
  content: string;
  pinned: string;
  learned: string;
  max_chars: number;
}

export interface AgentMemoryChange {
  id: string;
  project_id: string;
  role: AgentRole;
  git_commit: string;
  actor: string;
  summary: string;
  created_at: string;
}

// The change one memory commit applied to the role's memory file, as a unified diff.
export interface AgentMemoryChangeDiff {
  commit: string;
  date: string;
  author: string;
  message: string;
  diff: string;
}

export interface SandboxCheckReport {
  image: string;
  run_as: string;
  docker_ok: boolean;
  image_exists: boolean;
  tools?: Record<string, string>;
  error?: string;
  checked_at: string;
}

export type KBImportStatus = 'queued' | 'running' | 'completed' | 'failed';

export interface KBImportSourceFile {
  path: string;
  size_bytes: number;
  lines: number;
  ext: string;
}

export interface KBImportWrittenDoc {
  op: 'created' | 'updated';
  path: string;
  title: string;
  type: string;
  git_commit: string;
  source_files?: string[];
  reason?: string;
}

export interface KBImportSkippedItem {
  source_path: string;
  reason: string;
}

export interface KBImportJob {
  id: string;
  project_id: string;
  run_id?: string;
  filename: string;
  archive_size: number;
  instructions?: string;
  model?: string;
  status: KBImportStatus;
  actor: string;
  source_files?: KBImportSourceFile[];
  written_docs?: KBImportWrittenDoc[];
  skipped_items?: KBImportSkippedItem[];
  summary?: string;
  warnings?: string[];
  error?: string;
  steps: number;
  tokens_in: number;
  tokens_out: number;
  created_at: string;
  started_at?: string;
  completed_at?: string;
}

export interface DingTalkStreamStatus {
  mode: 'http' | 'stream' | string;
  state: 'stopped' | 'connecting' | 'connected' | 'error' | string;
  endpoint?: string;
  connected_at?: string;
  last_heartbeat_at?: string;
  last_message_at?: string;
  last_error?: string;
  messages_received: number;
  reconnect_count?: number;
}

export interface IMDelivery {
  id: string;
  kind: string;
  state: 'pending' | 'sending' | 'sent' | 'failed' | 'unknown' | 'cancelled';
}

export interface IMDebugEntry {
  account_id?: string;
  id: number;
  received_at: string;
  source: 'http' | 'stream' | string;
  ok: boolean;
  error?: string;
  duplicate?: boolean;
  msg_id?: string;
  msg_type?: string;
  conversation_id?: string;
  conversation_type?: string;
  conversation_title?: string;
  sender_id?: string;
  sender_name?: string;
  text?: string;
  mentions_bot: boolean;
  raw: string;
  raw_truncated?: boolean;
}

export interface DwsAuthStatus {
  installed: boolean;
  binary_path?: string;
  version?: string;
  config_dir: string;
  authenticated: boolean;
  profile?: string;
  corp_name?: string;
  corp_id?: string;
  user_name?: string;
  user_id?: string;
  message?: string;
}

export interface DwsLoginSession {
  id: string;
  status: 'starting' | 'waiting_user' | 'completed' | 'failed' | 'cancelled';
  verification_url?: string;
  user_code?: string;
  error?: string;
  started_at: string;
  ended_at?: string;
}

export interface DwsStatusResponse {
  status: DwsAuthStatus;
  login_session?: DwsLoginSession | null;
}

export interface IMAccount {
  platform: IMPlatform;
  id: string;
  project_id: string;
  name: string;
  mode: 'http' | 'stream';
  app_key: string;
  robot_code?: string;
  enabled: boolean;
  dws_group_ids: string[];
  revision: number;
  has_app_secret: boolean;
  has_callback_token: boolean;
  has_callback_aes_key: boolean;
  pull_context: boolean;
  webhook_url: string;
  online: boolean;
}
