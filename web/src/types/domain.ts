export type UserRole = 'super_admin' | 'project_admin' | 'engineer' | 'viewer';

export interface User {
  id: string;
  username: string;
  display_name: string;
  role: UserRole;
  dingtalk_user_id?: string;
  active: boolean;
}

export type AgentRole = 'dispatcher' | 'ticket' | 'curator' | 'memory_reflect';

export interface ProjectModelConfig {
  default?: string;
  dispatcher?: string;
  ticket?: string;
  curator?: string;
  memory_reflect?: string;
  vision?: string;
  asr?: string;
  embedding?: string;
  rerank?: string;
}

export interface ProjectAgentConfig {
  models: ProjectModelConfig;
  sandbox: {
    image?: string;
    run_as?: string;
    cpu?: number;
    memory_mb?: number;
  };
  dispatcher: {
    lookback_minutes: number;
    lookback_max_messages: number;
    allow_quick_answer: boolean;
    quick_answer_min_score: number;
    extra_prompt?: string;
  };
  ticket_agent: {
    max_steps_per_run: number;
    max_tokens_per_run: number;
    max_minutes_per_run: number;
    max_tokens_per_ticket: number;
    max_concurrent: number;
    extra_prompt?: string;
  };
  memory: {
    auto_reflect_enabled: boolean;
    reflect_cron: string;
    max_chars_per_role: number;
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

export interface Ticket {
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
  reporter_name: string;
  assignee_name?: string;
  ai_conclusion?: Conclusion;
  human_conclusion_md?: string;
  resolution?: string;
  repo_snapshots?: RepoSnapshot[];
  tech_assist_prompt?: string;
  created_at: string;
  updated_at: string;
}

export interface TicketEvent {
  id: string;
  ticket_id: string;
  type: string;
  actor: string;
  payload: Record<string, unknown>;
  created_at: string;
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

export interface SandboxCheckReport {
  image: string;
  run_as: string;
  docker_ok: boolean;
  image_exists: boolean;
  tools?: Record<string, string>;
  error?: string;
  checked_at: string;
}
