import type {
  AgentEvent,
  AgentMemoryChange,
  AgentMemoryChangeDiff,
  AgentRuntimeSnapshot,
  AgentMemoryPayload,
  AgentRole,
  AgentRun,
  AuthSource,
  IMAccount,
  IMDebugEntry,
  IMDelivery,
  DwsGroup,
  DwsLoginSession,
  DwsStatusResponse,
  ExternalSourceConfig,
  LDAPSettings,
  KBImportJob,
  ModelUsageReport,
  ModelTestRequest,
  ModelTestResponse,
  NewUserInput,
  Project,
  ProjectAgentConfig,
  ProjectRepo,
  ProjectRepoInput,
  ProjectVersion,
  ProjectVersionInput,
  RepoBranchList,
  RepoBranchQuery,
  SandboxCheckReport,
  SystemConfigPayload,
  TechAssistFile,
  Ticket,
  TicketEvent,
  UpdateUserInput,
  User,
} from '../types/domain';

async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    credentials: 'include',
    ...init,
    headers: {
      ...(init?.body instanceof FormData ? {} : { 'Content-Type': 'application/json' }),
      ...(init?.headers ?? {}),
    },
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error((data as { error?: string }).error || `请求失败 (${res.status})`);
  }
  return data as T;
}

export const api = {
  // Auth
  loginOptions: () => request<{ ldap_enabled: boolean; dev_seed: boolean }>('/api/v1/auth/login-options'),
  login: (username: string, password: string, source: AuthSource = 'local') =>
    request<{ user: User }>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password, source }),
    }),
  logout: () => request<{ ok: boolean }>('/api/v1/auth/logout', { method: 'POST' }),
  me: () => request<{ user: User }>('/api/v1/me'),

  listUsers: () => request<{ items: User[] }>('/api/v1/users'),
  createUser: (body: NewUserInput) =>
    request<User>('/api/v1/users', { method: 'POST', body: JSON.stringify(body) }),
  updateUser: (id: string, body: UpdateUserInput) =>
    request<User>(`/api/v1/users/${id}`, { method: 'PUT', body: JSON.stringify(body) }),
  deleteUser: (id: string) =>
    request<{ deleted: boolean }>(`/api/v1/users/${id}`, { method: 'DELETE' }),
  getLDAPSettings: () => request<LDAPSettings>('/api/v1/system/ldap'),
  updateLDAPSettings: (body: Omit<LDAPSettings, 'has_bind_password'> & { bind_password?: string }) =>
    request<LDAPSettings>('/api/v1/system/ldap', { method: 'PUT', body: JSON.stringify(body) }),
  testLDAPSettings: (body: Omit<LDAPSettings, 'has_bind_password'> & { bind_password?: string }) =>
    request<void>('/api/v1/system/ldap/test', { method: 'POST', body: JSON.stringify(body) }),

  // Projects
  listProjects: () => request<{ items: Project[] }>('/api/v1/projects'),
  createProject: (body: { key: string; name: string; description?: string; profile_md?: string }) =>
    request<Project>('/api/v1/projects', { method: 'POST', body: JSON.stringify(body) }),
  getProject: (id: string) =>
    request<{
      project: Project;
      resolved_models: Record<string, { profile_name: string; source: string; profile: { provider: string; model: string } }>;
    }>(`/api/v1/projects/${id}`),
  renameProject: (id: string, name: string) =>
    request<{ ok: boolean }>(`/api/v1/projects/${id}`, { method: 'PATCH', body: JSON.stringify({ name }) }),
  deleteProject: (id: string, confirmation: string) =>
    request<{ ok: boolean }>(`/api/v1/projects/${id}`, { method: 'DELETE', body: JSON.stringify({ confirmation }) }),
  updateProjectProfile: (id: string, profile_md: string) =>
    request<Project>(`/api/v1/projects/${id}/profile`, { method: 'PUT', body: JSON.stringify({ profile_md }) }),
  updateAgentConfig: (id: string, cfg: ProjectAgentConfig) =>
    request<Project>(`/api/v1/projects/${id}/agent-config`, { method: 'PUT', body: JSON.stringify(cfg) }),
  testExternalSource: (projectId: string, body: ExternalSourceConfig) =>
    request<{ ok: boolean; latency_ms: number; error?: string }>(`/api/v1/projects/${projectId}/external-sources/test`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  // Project Code Repositories
  listProjectRepos: (projectId: string) =>
    request<{ items: ProjectRepo[] }>(`/api/v1/projects/${projectId}/repos`),
  createProjectRepo: (projectId: string, body: ProjectRepoInput) =>
    request<ProjectRepo>(`/api/v1/projects/${projectId}/repos`, { method: 'POST', body: JSON.stringify(body) }),
  updateProjectRepo: (projectId: string, repoId: string, body: ProjectRepoInput) =>
    request<ProjectRepo>(`/api/v1/projects/${projectId}/repos/${repoId}`, { method: 'PUT', body: JSON.stringify(body) }),
  deleteProjectRepo: (projectId: string, repoId: string) =>
    request<{ deleted: boolean }>(`/api/v1/projects/${projectId}/repos/${repoId}`, { method: 'DELETE' }),
  // A POST because the query may carry an address and credentials that are not saved yet.
  listProjectRepoBranches: (projectId: string, query: RepoBranchQuery) =>
    request<RepoBranchList>(`/api/v1/projects/${projectId}/repos/branches`, { method: 'POST', body: JSON.stringify(query) }),
  updateProjectRepoBranch: (projectId: string, repoId: string, prodBranch: string) =>
    request<ProjectRepo>(`/api/v1/projects/${projectId}/repos/${repoId}`, {
      method: 'PATCH',
      body: JSON.stringify({ prod_branch: prodBranch }),
    }),

  // Project Versions
  listProjectVersions: (projectId: string) =>
    request<{ items: ProjectVersion[] }>(`/api/v1/projects/${projectId}/versions`),
  createProjectVersion: (projectId: string, body: ProjectVersionInput) =>
    request<ProjectVersion>(`/api/v1/projects/${projectId}/versions`, { method: 'POST', body: JSON.stringify(body) }),
  setCurrentProjectVersion: (projectId: string, versionId: string) =>
    request<ProjectVersion>(`/api/v1/projects/${projectId}/versions/${versionId}/current`, { method: 'POST' }),
  reviewProjectVersion: (projectId: string, versionId: string) =>
    request<ProjectVersion>(`/api/v1/projects/${projectId}/versions/${versionId}/review`, { method: 'POST' }),
  deleteProjectVersion: (projectId: string, versionId: string) =>
    request<{ deleted: boolean }>(`/api/v1/projects/${projectId}/versions/${versionId}`, { method: 'DELETE' }),

  // Agent Private Memory
  getAgentMemory: (projectId: string, role: AgentRole) =>
    request<AgentMemoryPayload>(`/api/v1/projects/${projectId}/agent-memory/${role}`),
  saveAgentMemory: (projectId: string, role: AgentRole, content: string, summary: string) =>
    request<AgentMemoryChange>(`/api/v1/projects/${projectId}/agent-memory/${role}`, {
      method: 'PUT',
      body: JSON.stringify({ content, summary }),
    }),
  listMemoryChanges: (projectId: string, role: AgentRole, limit: number, offset: number) =>
    request<{ items: AgentMemoryChange[]; total: number }>(
      `/api/v1/projects/${projectId}/agent-memory/${role}/changes?limit=${limit}&offset=${offset}`,
    ),
  getMemoryChangeDiff: (projectId: string, role: AgentRole, commit: string) =>
    request<AgentMemoryChangeDiff>(`/api/v1/projects/${projectId}/agent-memory/${role}/changes/${commit}/diff`),
  triggerMemoryReflect: (projectId: string, role: AgentRole) =>
    request<{ status: 'completed'; git_commit: string; message: string }>(`/api/v1/projects/${projectId}/agent-memory/${role}/reflect`, {
      method: 'POST',
    }),
  rollbackAgentMemory: (projectId: string, role: AgentRole, commit: string) =>
    request<{ rolled_back: string; new_commit: string }>(`/api/v1/projects/${projectId}/agent-memory/${role}/rollback`, {
      method: 'POST',
      body: JSON.stringify({ commit }),
    }),

  // Tickets
  listTickets: (params?: { project_id?: string; status?: string; mode?: string; issue_kind?: string; q?: string }) => {
    const qs = new URLSearchParams();
    if (params?.project_id) qs.set('project_id', params.project_id);
    if (params?.status) qs.set('status', params.status);
    if (params?.mode) qs.set('mode', params.mode);
    if (params?.issue_kind) qs.set('issue_kind', params.issue_kind);
    if (params?.q) qs.set('q', params.q);
    const s = qs.toString();
    return request<{ items: Ticket[] }>(`/api/v1/tickets${s ? `?${s}` : ''}`);
  },
  createTicket: (projectId: string, body: { title: string; summary?: string; priority?: string }) =>
    request<Ticket>(`/api/v1/projects/${projectId}/tickets`, { method: 'POST', body: JSON.stringify(body) }),
  getTicket: (id: string) => request<Ticket>(`/api/v1/tickets/${id}`),
  listTicketTimeline: (id: string) => request<{ items: TicketEvent[] }>(`/api/v1/tickets/${id}/timeline`),
  ticketAction: (id: string, action: string, reason?: string, outcome?: { resolution: string; human_conclusion_md?: string }) =>
    request<Ticket>(`/api/v1/tickets/${id}/actions`, {
      method: 'POST',
      body: JSON.stringify({ action, reason, ...outcome }),
    }),
  submitTechAssist: (id: string, contentMD: string, files: File[]) => {
    const fd = new FormData();
    fd.append('content_md', contentMD);
    for (const f of files) fd.append('files', f);
    return request<{ ticket: Ticket; uploaded_files: string[]; message: string }>(`/api/v1/tickets/${id}/tech-assist`, {
      method: 'POST',
      body: fd,
    });
  },
  listTechAssistFiles: (id: string) =>
    request<{ items: TechAssistFile[] }>(`/api/v1/tickets/${id}/tech-assist/files`),
  techAssistFileURL: (id: string, name: string) =>
    `/api/v1/tickets/${id}/tech-assist/file?name=${encodeURIComponent(name)}`,
  readTechAssistText: async (id: string, name: string) => {
    const res = await fetch(`/api/v1/tickets/${id}/tech-assist/file?name=${encodeURIComponent(name)}`, {
      credentials: 'include',
      headers: { Range: 'bytes=0-262143' },
    });
    if (!res.ok) {
      const data = await res.json().catch(() => ({}));
      throw new Error((data as { error?: string }).error || `请求失败 (${res.status})`);
    }
    const contentType = res.headers.get('content-type') ?? '';
    if (!contentType.startsWith('text/plain')) {
      throw new Error('该文件不能预览');
    }
    const preview = await res.text();
    const range = res.headers.get('content-range')?.match(/^bytes 0-(\d+)\/(\d+)$/);
    return range && Number(range[1]) + 1 < Number(range[2])
      ? `${preview}\n\n（仅显示文件开头的 256 KiB）`
      : preview;
  },
  markFixed: (id: string, body: { fixed_version: string; fix_ref?: string; note_md?: string; notify_reporter?: boolean }) =>
    request<Ticket>(`/api/v1/tickets/${id}/mark-fixed`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  relayTicketReply: (id: string, content: string, clientRequestId: string) =>
    request<{ delivery_id: string }>(`/api/v1/tickets/${id}/relay-reply`, {
      method: 'POST',
      body: JSON.stringify({ content, client_request_id: clientRequestId }),
    }),
  listIMDeliveries: (ticketId: string) =>
    request<{ items: IMDelivery[] }>(`/api/v1/tickets/${ticketId}/im-deliveries`),
  getIMDelivery: (ticketId: string, deliveryId: string) =>
    request<IMDelivery>(
      `/api/v1/tickets/${ticketId}/im-deliveries/${deliveryId}`,
    ),
  saveHumanConclusion: (id: string, human_conclusion_md: string) =>
    request<Ticket>(`/api/v1/tickets/${id}/human-conclusion`, {
      method: 'PUT',
      body: JSON.stringify({ human_conclusion_md }),
    }),

  // Agent runtime
  agentRuntime: () => request<AgentRuntimeSnapshot>('/api/v1/agent-runtime'),
  modelUsage: () => request<ModelUsageReport>('/api/v1/system/model-usage'),
  ticketModelUsage: (ticketId: string) => request<ModelUsageReport>(`/api/v1/tickets/${ticketId}/model-usage`),
  listAgentRuns: (ticketId: string) => request<{ items: AgentRun[] }>(`/api/v1/tickets/${ticketId}/agent/runs`),
  listAgentEvents: (runId: string) => request<{ items: AgentEvent[] }>(`/api/v1/agent-runs/${runId}/events`),

  // Knowledge Base
  kbTree: (projectId: string) =>
    request<{ items: Array<{ path: string; meta: { title: string; type: string; status: string; confidence: string; sources?: string[] } }> }>(
      `/api/v1/projects/${projectId}/kb/tree`,
    ),
  kbRead: (projectId: string, path: string) =>
    request<{ path: string; content: string }>(`/api/v1/projects/${projectId}/kb/file?path=${encodeURIComponent(path)}`),
  kbWrite: (projectId: string, path: string, content: string, reason: string) =>
    request<{ path: string; git_commit: string }>(`/api/v1/projects/${projectId}/kb/file`, {
      method: 'PUT',
      body: JSON.stringify({ path, content, reason }),
    }),
  kbDelete: (projectId: string, path: string) =>
    request<{ deleted: boolean }>(`/api/v1/projects/${projectId}/kb/file?path=${encodeURIComponent(path)}`, {
      method: 'DELETE',
    }),
  kbSearch: (projectId: string, query: string) =>
    request<{ items: Array<{ path: string; title: string; type: string; snippet: string; score: number; confidence: string }> }>(
      `/api/v1/projects/${projectId}/kb/search`,
      { method: 'POST', body: JSON.stringify({ query, top_k: 8 }) },
    ),
  kbHistory: (projectId: string) =>
    request<{ items: Array<{ commit: string; date: string; author: string; message: string }> }>(
      `/api/v1/projects/${projectId}/kb/history`,
    ),
  kbRollback: (projectId: string, commit: string) =>
    request<{ rolled_back: string; new_commit: string }>(`/api/v1/projects/${projectId}/kb/rollback`, {
      method: 'POST',
      body: JSON.stringify({ commit }),
    }),
  kbImportZip: (projectId: string, file: File, instructions?: string) => {
    const fd = new FormData();
    fd.append('file', file);
    if (instructions) fd.append('instructions', instructions);
    return request<KBImportJob>(`/api/v1/projects/${projectId}/kb/import`, {
      method: 'POST',
      body: fd,
    });
  },
  listKBImports: (projectId: string) =>
    request<{ items: KBImportJob[] }>(`/api/v1/projects/${projectId}/kb/imports`),
  getKBImport: (projectId: string, jobId: string) =>
    request<KBImportJob>(`/api/v1/projects/${projectId}/kb/imports/${jobId}`),

  // System
  listIMAccounts: (projectId: string) =>
    request<{ items: IMAccount[] }>(`/api/v1/projects/${projectId}/im/accounts`),
  saveIMAccount: (projectId: string, accountId: string | undefined, body: Partial<IMAccount> & { app_secret?: string; callback_token?: string; callback_aes_key?: string }) =>
    request<IMAccount>(`/api/v1/projects/${projectId}/im/accounts${accountId ? `/${accountId}` : ''}`, {
      method: accountId ? 'PATCH' : 'POST',
      body: JSON.stringify(body),
    }),
  listIMAccountDebug: (projectId: string, accountId: string) =>
    request<{ items: IMDebugEntry[]; dispatcher_model_blocked: boolean }>(`/api/v1/projects/${projectId}/im/accounts/${accountId}/debug`),
  clearIMAccountDebug: (projectId: string, accountId: string) =>
    request<{ cleared: number }>(`/api/v1/projects/${projectId}/im/accounts/${accountId}/debug`, { method: 'DELETE' }),
  getSystemConfig: () => request<SystemConfigPayload>('/api/v1/system/config'),
  updateSystemConfig: (body: Partial<SystemConfigPayload>) =>
    request<SystemConfigPayload>('/api/v1/system/config', { method: 'PUT', body: JSON.stringify(body) }),
  resetSystemConfig: () => request<SystemConfigPayload>('/api/v1/system/config/reset', { method: 'POST' }),
  testModel: (body: ModelTestRequest) =>
    request<ModelTestResponse>('/api/v1/system/models/test', { method: 'POST', body: JSON.stringify(body) }),
  getSystemDefaults: () =>
    request<{
      llm: SystemConfigPayload['llm'];
      sandbox: SystemConfigPayload['sandbox'];
    }>('/api/v1/system/defaults'),
  checkSandbox: (image?: string) =>
    request<SandboxCheckReport>('/api/v1/system/sandboxes/check', {
      method: 'POST',
      body: JSON.stringify({ image }),
    }),
  getDwsStatus: () => request<DwsStatusResponse>('/api/v1/system/dws/status'),
  listDwsGroups: () => request<{ items: DwsGroup[] }>('/api/v1/system/dws/groups'),
  startDwsDeviceLogin: (body: { intl?: boolean; recommend?: boolean; config_dir?: string }) =>
    request<DwsLoginSession>('/api/v1/system/dws/login/device', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  getDwsDeviceLogin: () => request<{ login_session?: DwsLoginSession | null; status?: DwsStatusResponse['status'] }>('/api/v1/system/dws/login/device'),
  cancelDwsDeviceLogin: () =>
    request<{ login_session?: DwsLoginSession | null }>('/api/v1/system/dws/login/cancel', { method: 'POST' }),
  logoutDws: (profile?: string) =>
    request<{ status: DwsStatusResponse['status'] }>('/api/v1/system/dws/logout', {
      method: 'POST',
      body: JSON.stringify({ profile }),
    }),
};
