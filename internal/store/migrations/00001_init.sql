-- NiuMa PostgreSQL + pgvector schema.
-- Initial schema for the first NiuMa release.
-- Fresh databases run this file once. Do not put BEGIN/COMMIT in this file.

CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS users (
  id TEXT PRIMARY KEY,
  auth_source TEXT NOT NULL DEFAULT 'local',
  username TEXT NOT NULL,
  display_name TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL,
  dingtalk_user_id TEXT NOT NULL DEFAULT '',
  active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_auth_source_username ON users(auth_source, username);

COMMENT ON TABLE users IS '内部登录账号，包含本地口令账号和 LDAP 映射账号';
COMMENT ON COLUMN users.id IS '用户 ID，前缀 usr';
COMMENT ON COLUMN users.auth_source IS '登录来源：local 本地口令，ldap 目录账号';
COMMENT ON COLUMN users.username IS '登录名；与 auth_source 联合唯一';
COMMENT ON COLUMN users.display_name IS '界面显示名';
COMMENT ON COLUMN users.password_hash IS '本地口令哈希；LDAP 账号为空串，接口不返回';
COMMENT ON COLUMN users.role IS '角色：super_admin、project_admin、engineer、viewer';
COMMENT ON COLUMN users.dingtalk_user_id IS '绑定的钉钉 userId，未绑定时为空串';
COMMENT ON COLUMN users.active IS '是否允许登录';
COMMENT ON COLUMN users.created_at IS '创建时间，UTC';
COMMENT ON COLUMN users.updated_at IS '最近一次资料变更时间，UTC';

CREATE TABLE IF NOT EXISTS projects (
  id TEXT PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  profile_md TEXT NOT NULL DEFAULT '',
  agent_config JSONB NOT NULL DEFAULT '{}'::jsonb,
  status TEXT NOT NULL DEFAULT 'active',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE projects IS '技术支持项目，知识库、代码仓库和 Agent 配置都挂在项目上';
COMMENT ON COLUMN projects.id IS '项目 ID，前缀 prj';
COMMENT ON COLUMN projects.key IS '项目代号，全局唯一；数据目录中使用其大写形式';
COMMENT ON COLUMN projects.name IS '项目名称';
COMMENT ON COLUMN projects.description IS '项目说明';
COMMENT ON COLUMN projects.profile_md IS '给 Agent 阅读的项目画像 Markdown';
COMMENT ON COLUMN projects.agent_config IS '项目 Agent 配置 JSON：模型档位、沙箱、调度、工单、知识库、通知和外部源';
COMMENT ON COLUMN projects.status IS '项目状态：active 使用中，archived 已归档';
COMMENT ON COLUMN projects.created_at IS '创建时间，UTC';
COMMENT ON COLUMN projects.updated_at IS '最近一次项目变更时间，UTC';

CREATE TABLE IF NOT EXISTS project_repos (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL,
  prod_branch TEXT NOT NULL DEFAULT 'main',
  auth_type TEXT NOT NULL DEFAULT 'none',
  username TEXT NOT NULL DEFAULT '',
  secret TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  last_synced_at TIMESTAMPTZ,
  last_sync_error TEXT NOT NULL DEFAULT '',
  UNIQUE (project_id, name)
);
CREATE INDEX IF NOT EXISTS idx_project_repos_project ON project_repos(project_id, created_at ASC);

COMMENT ON TABLE project_repos IS '项目关联的代码仓库配置，以及本地镜像最近一次同步结果';
COMMENT ON COLUMN project_repos.id IS '仓库配置 ID';
COMMENT ON COLUMN project_repos.project_id IS '所属项目';
COMMENT ON COLUMN project_repos.name IS '仓库名，同一项目内唯一';
COMMENT ON COLUMN project_repos.description IS '仓库说明';
COMMENT ON COLUMN project_repos.url IS 'Git 远程地址';
COMMENT ON COLUMN project_repos.prod_branch IS '生产分支，默认 main';
COMMENT ON COLUMN project_repos.auth_type IS '拉仓认证：none、http_basic、token';
COMMENT ON COLUMN project_repos.username IS 'HTTP Basic 用户名，其他认证方式为空串';
COMMENT ON COLUMN project_repos.secret IS '访问凭证，不进入接口响应、提示词和日志';
COMMENT ON COLUMN project_repos.created_at IS '配置创建时间，UTC';
COMMENT ON COLUMN project_repos.updated_at IS '配置最近变更时间，UTC';
COMMENT ON COLUMN project_repos.last_synced_at IS '本地镜像最近一次同步时间；尚未同步时为空';
COMMENT ON COLUMN project_repos.last_sync_error IS '最近一次同步的脱敏错误；同步成功后为空串';

CREATE TABLE IF NOT EXISTS tickets (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  number TEXT NOT NULL,
  title TEXT NOT NULL,
  summary TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  handling_mode TEXT NOT NULL DEFAULT 'ai',
  kind TEXT NOT NULL DEFAULT 'normal',
  priority TEXT NOT NULL DEFAULT 'P3',
  category TEXT NOT NULL DEFAULT 'unknown',
  issue_kind TEXT NOT NULL DEFAULT 'none',
  affected_version TEXT NOT NULL DEFAULT '',
  fixed_version TEXT NOT NULL DEFAULT '',
  fix_ref TEXT NOT NULL DEFAULT '',
  fixed_at TIMESTAMPTZ,
  fixed_by TEXT NOT NULL DEFAULT '',
  reporter_id TEXT NOT NULL DEFAULT '',
  reporter_name TEXT NOT NULL DEFAULT '',
  participants JSONB NOT NULL DEFAULT '[]'::jsonb,
  conversation_id TEXT NOT NULL DEFAULT '',
  source_channel TEXT NOT NULL DEFAULT '',
  conversation_type TEXT NOT NULL DEFAULT '',
  assignee_user_id TEXT NOT NULL DEFAULT '',
  ai_conclusion JSONB,
  human_conclusion_md TEXT NOT NULL DEFAULT '',
  resolution TEXT NOT NULL DEFAULT '',
  repo_snapshots JSONB NOT NULL DEFAULT '[]'::jsonb,
  tech_assist_prompt TEXT NOT NULL DEFAULT '',
  active_assist_id TEXT,
  answered_at TIMESTAMPTZ,
  closed_at TIMESTAMPTZ,
  reopened_count INT NOT NULL DEFAULT 0,
  revision BIGINT NOT NULL DEFAULT 0,
  last_activity_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  source_account_id TEXT NOT NULL DEFAULT '',
  UNIQUE (project_id, number)
);
CREATE INDEX IF NOT EXISTS tickets_im_conversation
  ON tickets (project_id, source_channel, source_account_id, conversation_id, conversation_type)
  WHERE status <> 'closed';

COMMENT ON TABLE tickets IS '工单主表。状态只经状态机变更；escalated 与 human_handling 锁定人工处理';
COMMENT ON COLUMN tickets.id IS '工单 ID，前缀 tkt';
COMMENT ON COLUMN tickets.project_id IS '所属项目';
COMMENT ON COLUMN tickets.number IS '项目内工单编号，与 project_id 联合唯一';
COMMENT ON COLUMN tickets.title IS '工单标题';
COMMENT ON COLUMN tickets.summary IS '调度侧摘要';
COMMENT ON COLUMN tickets.status IS '工单状态：investigating、waiting_info、waiting_tech_assist、confirmed_issue、answered、escalated、human_handling、closed';
COMMENT ON COLUMN tickets.handling_mode IS '处理方：ai 由 Agent 处理，human 转人工后静默';
COMMENT ON COLUMN tickets.kind IS '工单种类：normal 普通排查，quick 快速答复';
COMMENT ON COLUMN tickets.priority IS '优先级 P1 到 P4，缺省 P3';
COMMENT ON COLUMN tickets.category IS '问题分类：bug、enhancement、config、usage、data、env、unknown';
COMMENT ON COLUMN tickets.issue_kind IS '是否确认缺陷：none、bug、enhancement';
COMMENT ON COLUMN tickets.affected_version IS '受影响版本';
COMMENT ON COLUMN tickets.fixed_version IS '修复版本';
COMMENT ON COLUMN tickets.fix_ref IS '修复引用，如提交或合并请求';
COMMENT ON COLUMN tickets.fixed_at IS '标记已修复的时间，UTC';
COMMENT ON COLUMN tickets.fixed_by IS '标记已修复的操作者';
COMMENT ON COLUMN tickets.reporter_id IS '报告人平台 ID';
COMMENT ON COLUMN tickets.reporter_name IS '报告人显示名';
COMMENT ON COLUMN tickets.participants IS '参与讨论者 JSON 数组，元素含 id 与 name';
COMMENT ON COLUMN tickets.conversation_id IS '来源会话 ID';
COMMENT ON COLUMN tickets.source_channel IS '来源渠道：web、dingtalk、feishu 或 wecom';
COMMENT ON COLUMN tickets.source_account_id IS '来源 IM 账号，Web 工单为空串';
COMMENT ON COLUMN tickets.conversation_type IS '会话类型：group、direct，或空串';
COMMENT ON COLUMN tickets.assignee_user_id IS '领取工单的内部用户 ID';
COMMENT ON COLUMN tickets.ai_conclusion IS 'Agent 结论 JSON：摘要、证据、未验证缺口、技术原因、用户建议和置信度';
COMMENT ON COLUMN tickets.human_conclusion_md IS '人工结论 Markdown';
COMMENT ON COLUMN tickets.resolution IS '结案方式，如 fixed、resolved、reporter_confirmed';
COMMENT ON COLUMN tickets.repo_snapshots IS '排查时的仓库快照 JSON 数组：仓库、分支、提交和时间';
COMMENT ON COLUMN tickets.tech_assist_prompt IS '发给技术人员的协助说明';
COMMENT ON COLUMN tickets.active_assist_id IS '当前有效的技术协助请求事件 ID；没有进行中的协助时为空';
COMMENT ON COLUMN tickets.answered_at IS '首次给出答复的时间，UTC';
COMMENT ON COLUMN tickets.closed_at IS '关闭时间，UTC';
COMMENT ON COLUMN tickets.reopened_count IS '重新打开次数';
COMMENT ON COLUMN tickets.revision IS '乐观锁版本，每次成功更新加一';
COMMENT ON COLUMN tickets.last_activity_at IS '最近一次业务活动时间，UTC';
COMMENT ON COLUMN tickets.created_at IS '创建时间，UTC';
COMMENT ON COLUMN tickets.updated_at IS '最近一次主表更新时间，UTC';

CREATE TABLE IF NOT EXISTS ticket_counters (
  project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
  last_number BIGINT NOT NULL
);

COMMENT ON TABLE ticket_counters IS '每个项目已发出的最大工单序号';
COMMENT ON COLUMN ticket_counters.project_id IS '项目 ID';
COMMENT ON COLUMN ticket_counters.last_number IS '该项目已分配的最大序号；建单失败可以留下空号';

CREATE TABLE IF NOT EXISTS ticket_events (
  id TEXT PRIMARY KEY,
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  type TEXT NOT NULL,
  actor TEXT NOT NULL,
  payload JSONB NOT NULL DEFAULT '{}'::jsonb,
  agent_trigger TEXT NOT NULL DEFAULT '',
  lease_token TEXT,
  lease_until TIMESTAMPTZ,
  agent_completed BOOLEAN NOT NULL DEFAULT FALSE,
  source_key TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_ticket_events_pending ON ticket_events(ticket_id, created_at, id)
  WHERE agent_trigger <> '' AND NOT agent_completed;
CREATE INDEX IF NOT EXISTS idx_ticket_events_ticket_id ON ticket_events(ticket_id, created_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_events_qa_handoff
  ON ticket_events ((payload->>'qa_run_id'))
  WHERE type = 'qa_handoff';
CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_events_source_key
  ON ticket_events (ticket_id, source_key)
  WHERE source_key IS NOT NULL AND source_key <> '';

COMMENT ON TABLE ticket_events IS '工单时间线，只追加；也承载待调度的 Agent 触发';
COMMENT ON COLUMN ticket_events.id IS '事件 ID，前缀 tevt';
COMMENT ON COLUMN ticket_events.ticket_id IS '所属工单';
COMMENT ON COLUMN ticket_events.type IS '事件类型，如 im_message、web_question、status_changed、symptom_revised、finding_published、tech_assist_requested、qa_handoff';
COMMENT ON COLUMN ticket_events.actor IS '操作者：用户、human:用户名或 agent:角色';
COMMENT ON COLUMN ticket_events.payload IS '事件内容 JSON，结构随 type 变化';
COMMENT ON COLUMN ticket_events.agent_trigger IS '非空时表示这条事件要触发 Agent 运行';
COMMENT ON COLUMN ticket_events.lease_token IS '调度领取这条触发时持有的租约；空闲时为空';
COMMENT ON COLUMN ticket_events.lease_until IS '触发租约到期时间，UTC';
COMMENT ON COLUMN ticket_events.agent_completed IS '这条触发是否已由 Agent 处理完';
COMMENT ON COLUMN ticket_events.source_key IS '同一工单内的来源去重键；空值不参与唯一约束';
COMMENT ON COLUMN ticket_events.created_at IS '事件写入时间，UTC';

CREATE TABLE IF NOT EXISTS ticket_symptoms (
  ticket_id TEXT PRIMARY KEY REFERENCES tickets(id) ON DELETE CASCADE,
  text TEXT NOT NULL DEFAULT '',
  version BIGINT NOT NULL DEFAULT 0,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  last_event_id TEXT NOT NULL DEFAULT ''
);

COMMENT ON TABLE ticket_symptoms IS '面向用户的现象描述，版本独立于工单 revision';
COMMENT ON COLUMN ticket_symptoms.ticket_id IS '所属工单；没有改写记录时可以没有这一行';
COMMENT ON COLUMN ticket_symptoms.text IS '当前对外现象描述';
COMMENT ON COLUMN ticket_symptoms.version IS '现象版本，从 0 起，每次保留或改写加一';
COMMENT ON COLUMN ticket_symptoms.updated_at IS '最近一次现象写入时间，UTC';
COMMENT ON COLUMN ticket_symptoms.last_event_id IS '产生当前版本的 symptom_revised 事件 ID';

CREATE TABLE IF NOT EXISTS symptom_inputs (
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  source_event_id TEXT NOT NULL REFERENCES ticket_events(id) ON DELETE CASCADE,
  state TEXT NOT NULL,
  retry_at TIMESTAMPTZ,
  lease_token TEXT,
  lease_until TIMESTAMPTZ,
  PRIMARY KEY (ticket_id, source_event_id)
);
CREATE INDEX IF NOT EXISTS idx_symptom_inputs_claim ON symptom_inputs (state, retry_at);

COMMENT ON TABLE symptom_inputs IS '等待折进现象描述的原始来源事件';
COMMENT ON COLUMN symptom_inputs.ticket_id IS '所属工单';
COMMENT ON COLUMN symptom_inputs.source_event_id IS '来源时间线事件';
COMMENT ON COLUMN symptom_inputs.state IS '处理状态：pending 待折入，done 已处理';
COMMENT ON COLUMN symptom_inputs.retry_at IS '失败后的最早重试时间，UTC';
COMMENT ON COLUMN symptom_inputs.lease_token IS '后台任务领取这批输入时的租约';
COMMENT ON COLUMN symptom_inputs.lease_until IS '租约到期时间，UTC';

CREATE TABLE IF NOT EXISTS ticket_request_results (
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  actor TEXT NOT NULL,
  operation TEXT NOT NULL,
  client_request_id TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  status INT NOT NULL,
  result_json JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (ticket_id, actor, operation, client_request_id)
);

COMMENT ON TABLE ticket_request_results IS '工单写操作的幂等结果，相同客户端请求直接返回已保存的响应';
COMMENT ON COLUMN ticket_request_results.ticket_id IS '所属工单';
COMMENT ON COLUMN ticket_request_results.actor IS '请求方标识';
COMMENT ON COLUMN ticket_request_results.operation IS '操作名';
COMMENT ON COLUMN ticket_request_results.client_request_id IS '客户端请求 ID';
COMMENT ON COLUMN ticket_request_results.request_hash IS '请求内容哈希，用于识别同一 ID 下的不同内容';
COMMENT ON COLUMN ticket_request_results.status IS '当时返回的 HTTP 状态码';
COMMENT ON COLUMN ticket_request_results.result_json IS '当时返回的响应 JSON';
COMMENT ON COLUMN ticket_request_results.created_at IS '首次记录时间，UTC';

CREATE TABLE IF NOT EXISTS finding_publications (
  proposal_id TEXT PRIMARY KEY REFERENCES ticket_events(id) ON DELETE CASCADE,
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  state TEXT NOT NULL,
  retry_at TIMESTAMPTZ,
  lease_token TEXT,
  lease_until TIMESTAMPTZ,
  published_event_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_finding_publications_claim ON finding_publications (state, retry_at);

COMMENT ON TABLE finding_publications IS '内部技术发现改写成对外结论的发布队列';
COMMENT ON COLUMN finding_publications.proposal_id IS '提案事件 ID，对应一条时间线事件';
COMMENT ON COLUMN finding_publications.ticket_id IS '所属工单';
COMMENT ON COLUMN finding_publications.state IS '发布状态：pending 待改写，done 已发布，stopped 已停止';
COMMENT ON COLUMN finding_publications.retry_at IS '最早可再次领取的时间，UTC';
COMMENT ON COLUMN finding_publications.lease_token IS '改写任务持有的租约';
COMMENT ON COLUMN finding_publications.lease_until IS '租约到期时间，UTC';
COMMENT ON COLUMN finding_publications.published_event_id IS '发布后的 finding_published 事件 ID，未发布时为空串';

CREATE TABLE IF NOT EXISTS ticket_duplicates (
  ticket_id TEXT PRIMARY KEY REFERENCES tickets(id) ON DELETE CASCADE,
  original_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  payload JSONB NOT NULL,
  CHECK (ticket_id <> original_id)
);
CREATE INDEX IF NOT EXISTS ticket_duplicates_original ON ticket_duplicates(original_id, ticket_id);

COMMENT ON TABLE ticket_duplicates IS '重复工单指向原工单的关系，一行表示一张重复单';
COMMENT ON COLUMN ticket_duplicates.ticket_id IS '重复工单 ID，不能等于原工单';
COMMENT ON COLUMN ticket_duplicates.original_id IS '被指向的原工单 ID';
COMMENT ON COLUMN ticket_duplicates.payload IS '关系 JSON：目标修订、理由、证据、state、操作者和时间；state 为 active 或 needs_review';

CREATE TABLE IF NOT EXISTS ticket_kb_reviews (
  original_id TEXT PRIMARY KEY REFERENCES tickets(id) ON DELETE CASCADE,
  wanted_version BIGINT NOT NULL DEFAULT 1,
  applied_version BIGINT NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT 'pending',
  next_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  lease_token TEXT NOT NULL DEFAULT '',
  lease_until TIMESTAMPTZ NOT NULL DEFAULT now(),
  kb_path TEXT NOT NULL DEFAULT '',
  last_commit TEXT NOT NULL DEFAULT '',
  last_result TEXT NOT NULL DEFAULT '',
  proposal JSONB
);
CREATE INDEX IF NOT EXISTS ticket_kb_reviews_due ON ticket_kb_reviews(next_at, original_id) WHERE wanted_version > applied_version;

COMMENT ON TABLE ticket_kb_reviews IS '已关闭原工单的重复问题复盘，决定是否写入知识库';
COMMENT ON COLUMN ticket_kb_reviews.original_id IS '原工单 ID';
COMMENT ON COLUMN ticket_kb_reviews.wanted_version IS '期望完成的复盘版本，原单或关联变化时加一';
COMMENT ON COLUMN ticket_kb_reviews.applied_version IS '已经写完的复盘版本';
COMMENT ON COLUMN ticket_kb_reviews.state IS '复盘状态：pending、needs_review、rechecking、completed';
COMMENT ON COLUMN ticket_kb_reviews.next_at IS '最早可领取时间，UTC';
COMMENT ON COLUMN ticket_kb_reviews.lease_token IS '复盘任务持有的租约，空闲时为空串';
COMMENT ON COLUMN ticket_kb_reviews.lease_until IS '租约到期时间，UTC';
COMMENT ON COLUMN ticket_kb_reviews.kb_path IS '写入或核对过的知识库文档路径';
COMMENT ON COLUMN ticket_kb_reviews.last_commit IS '最近一次写入知识库的 Git 提交';
COMMENT ON COLUMN ticket_kb_reviews.last_result IS '最近一次复盘结果说明';
COMMENT ON COLUMN ticket_kb_reviews.proposal IS '待写入的知识条目提案 JSON：版本、路径、原文、新内容和来源工单';

CREATE TABLE IF NOT EXISTS assist_deliveries (
  id TEXT PRIMARY KEY,
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  request_id TEXT NOT NULL,
  round TEXT NOT NULL,
  target_id TEXT NOT NULL,
  target_version TEXT NOT NULL,
  channel TEXT NOT NULL,
  state TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  next_at TIMESTAMPTZ NOT NULL,
  lease_token TEXT NOT NULL DEFAULT '',
  lease_until TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_error TEXT NOT NULL DEFAULT '',
  updated_at TIMESTAMPTZ NOT NULL,
  UNIQUE(request_id, round, target_id)
);
CREATE INDEX IF NOT EXISTS assist_deliveries_due ON assist_deliveries(next_at, id) WHERE state IN ('pending', 'sending');
CREATE INDEX IF NOT EXISTS assist_deliveries_ticket ON assist_deliveries(ticket_id, updated_at);

COMMENT ON TABLE assist_deliveries IS '技术协助通知的投递队列，同一请求、轮次和目标只保留一条';
COMMENT ON COLUMN assist_deliveries.id IS '投递 ID，前缀 adel';
COMMENT ON COLUMN assist_deliveries.ticket_id IS '所属工单';
COMMENT ON COLUMN assist_deliveries.request_id IS '技术协助请求事件 ID';
COMMENT ON COLUMN assist_deliveries.round IS '通知轮次，如首次发送或 remind-时间窗';
COMMENT ON COLUMN assist_deliveries.target_id IS '项目通知目标 ID';
COMMENT ON COLUMN assist_deliveries.target_version IS '发送时通知目标配置的哈希，目标变更后旧回执不再重试';
COMMENT ON COLUMN assist_deliveries.channel IS '通知渠道：webhook、email、dingtalk_group、dingtalk_user';
COMMENT ON COLUMN assist_deliveries.state IS '投递状态：pending、sending、failed、unknown、cancelled';
COMMENT ON COLUMN assist_deliveries.attempts IS '已领取发送的次数';
COMMENT ON COLUMN assist_deliveries.next_at IS '最早可发送时间，UTC';
COMMENT ON COLUMN assist_deliveries.lease_token IS '发送任务持有的租约，空闲时为空串';
COMMENT ON COLUMN assist_deliveries.lease_until IS '租约到期时间，UTC';
COMMENT ON COLUMN assist_deliveries.last_error IS '最近一次失败代码，如 lease_expired';
COMMENT ON COLUMN assist_deliveries.updated_at IS '本条投递最近变更时间，UTC';

CREATE TABLE IF NOT EXISTS agent_runs (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  ticket_id TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL,
  model TEXT NOT NULL,
  trigger TEXT NOT NULL,
  status TEXT NOT NULL,
  stop_reason TEXT NOT NULL DEFAULT '',
  tokens_in INT NOT NULL DEFAULT 0,
  tokens_out INT NOT NULL DEFAULT 0,
  started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  ended_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_agent_runs_ticket ON agent_runs (ticket_id);

COMMENT ON TABLE agent_runs IS '一次 Agent 运行的摘要';
COMMENT ON COLUMN agent_runs.id IS '运行 ID，前缀 arun';
COMMENT ON COLUMN agent_runs.project_id IS '所属项目';
COMMENT ON COLUMN agent_runs.ticket_id IS '关联工单；与工单无关时为空串';
COMMENT ON COLUMN agent_runs.role IS 'Agent 角色：qa、dispatcher、ticket、curator、memory_reflect、kb_migrator';
COMMENT ON COLUMN agent_runs.model IS '本次运行使用的模型名';
COMMENT ON COLUMN agent_runs.trigger IS '触发原因';
COMMENT ON COLUMN agent_runs.status IS '运行状态：running、completed、failed、cancelled';
COMMENT ON COLUMN agent_runs.stop_reason IS '结束原因，未结束时为空串';
COMMENT ON COLUMN agent_runs.tokens_in IS '本次运行输入 token 合计';
COMMENT ON COLUMN agent_runs.tokens_out IS '本次运行输出 token 合计';
COMMENT ON COLUMN agent_runs.started_at IS '开始时间，UTC';
COMMENT ON COLUMN agent_runs.ended_at IS '结束时间，UTC；仍在运行时为空';

CREATE TABLE IF NOT EXISTS agent_events (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
  seq INT NOT NULL,
  type TEXT NOT NULL,
  payload JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE (run_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_agent_events_created_at ON agent_events(created_at);

COMMENT ON TABLE agent_events IS '一次 Agent 运行中的有序事件';
COMMENT ON COLUMN agent_events.id IS '事件 ID，前缀 aevt';
COMMENT ON COLUMN agent_events.run_id IS '所属运行';
COMMENT ON COLUMN agent_events.seq IS '运行内序号，从 0 或 1 连续递增，与 run_id 联合唯一';
COMMENT ON COLUMN agent_events.type IS '事件类型：llm_request、llm_response、tool_call、tool_result、compaction、inbox_message、error';
COMMENT ON COLUMN agent_events.payload IS '事件内容 JSON';
COMMENT ON COLUMN agent_events.created_at IS '写入时间，UTC';
COMMENT ON INDEX idx_agent_events_created_at IS '按写入时间清理过期运行明细时使用';

CREATE TABLE IF NOT EXISTS llm_calls (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL DEFAULT '',
  ticket_id TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL DEFAULT '',
  profile TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  tokens_in INT NOT NULL DEFAULT 0,
  cached_tokens_in INT NOT NULL DEFAULT 0,
  tokens_out INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_llm_calls_ticket ON llm_calls (ticket_id);
CREATE INDEX IF NOT EXISTS idx_llm_calls_project ON llm_calls (project_id);
CREATE INDEX IF NOT EXISTS idx_llm_calls_run ON llm_calls (run_id);

COMMENT ON TABLE llm_calls IS '成功的对话补全调用明细；汇总表由同一次写入维护';
COMMENT ON COLUMN llm_calls.id IS '调用 ID';
COMMENT ON COLUMN llm_calls.project_id IS '所属项目，无法归属时为空串';
COMMENT ON COLUMN llm_calls.ticket_id IS '所属工单；只有工单 Agent 会计入工单';
COMMENT ON COLUMN llm_calls.run_id IS '所属 Agent 运行，无运行时为空串';
COMMENT ON COLUMN llm_calls.role IS '调用角色，与 Agent 角色相同';
COMMENT ON COLUMN llm_calls.profile IS '系统配置中的模型档位名';
COMMENT ON COLUMN llm_calls.model IS '实际请求的模型名';
COMMENT ON COLUMN llm_calls.tokens_in IS '输入 token 数';
COMMENT ON COLUMN llm_calls.cached_tokens_in IS '输入中命中缓存的 token 数';
COMMENT ON COLUMN llm_calls.tokens_out IS '输出 token 数';
COMMENT ON COLUMN llm_calls.created_at IS '调用完成时间，UTC';

CREATE TABLE IF NOT EXISTS llm_usage_daily (
  day DATE NOT NULL,
  role TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  calls BIGINT NOT NULL DEFAULT 0,
  tokens_in BIGINT NOT NULL DEFAULT 0,
  cached_tokens_in BIGINT NOT NULL DEFAULT 0,
  tokens_out BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (day, role, model)
);

COMMENT ON TABLE llm_usage_daily IS '模型用量按北京日历日、角色和模型的增量汇总，不从明细重算';
COMMENT ON COLUMN llm_usage_daily.day IS '北京时间的日历日';
COMMENT ON COLUMN llm_usage_daily.role IS '调用角色';
COMMENT ON COLUMN llm_usage_daily.model IS '模型名';
COMMENT ON COLUMN llm_usage_daily.calls IS '调用次数';
COMMENT ON COLUMN llm_usage_daily.tokens_in IS '输入 token 合计';
COMMENT ON COLUMN llm_usage_daily.cached_tokens_in IS '缓存输入 token 合计';
COMMENT ON COLUMN llm_usage_daily.tokens_out IS '输出 token 合计';

CREATE TABLE IF NOT EXISTS llm_usage_by_ticket (
  ticket_id TEXT PRIMARY KEY,
  calls BIGINT NOT NULL DEFAULT 0,
  tokens_in BIGINT NOT NULL DEFAULT 0,
  cached_tokens_in BIGINT NOT NULL DEFAULT 0,
  tokens_out BIGINT NOT NULL DEFAULT 0
);

COMMENT ON TABLE llm_usage_by_ticket IS '每张工单的工单 Agent 用量合计，只在写入调用时增量维护';
COMMENT ON COLUMN llm_usage_by_ticket.ticket_id IS '工单 ID';
COMMENT ON COLUMN llm_usage_by_ticket.calls IS '工单 Agent 调用次数';
COMMENT ON COLUMN llm_usage_by_ticket.tokens_in IS '输入 token 合计';
COMMENT ON COLUMN llm_usage_by_ticket.cached_tokens_in IS '缓存输入 token 合计';
COMMENT ON COLUMN llm_usage_by_ticket.tokens_out IS '输出 token 合计';

CREATE TABLE IF NOT EXISTS kb_chunks (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  source_id TEXT NOT NULL,
  doc_path TEXT NOT NULL,
  doc_meta JSONB NOT NULL DEFAULT '{}'::jsonb,
  heading TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL,
  tsv tsvector NOT NULL,
  embedding vector(1024),
  content_sha TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_kb_chunks_tsv ON kb_chunks USING gin (tsv);
CREATE INDEX IF NOT EXISTS idx_kb_chunks_project ON kb_chunks (project_id, source_id);

COMMENT ON TABLE kb_chunks IS '知识库分块的全文与向量索引；当前检索尚未读写这张表';
COMMENT ON COLUMN kb_chunks.id IS '分块 ID';
COMMENT ON COLUMN kb_chunks.project_id IS '所属项目';
COMMENT ON COLUMN kb_chunks.source_id IS '来源标识';
COMMENT ON COLUMN kb_chunks.doc_path IS '知识库文档路径';
COMMENT ON COLUMN kb_chunks.doc_meta IS '文档元数据 JSON';
COMMENT ON COLUMN kb_chunks.heading IS '分块标题';
COMMENT ON COLUMN kb_chunks.content IS '分块正文';
COMMENT ON COLUMN kb_chunks.tsv IS '正文的全文检索向量';
COMMENT ON COLUMN kb_chunks.embedding IS '1024 维嵌入，未生成时为空';
COMMENT ON COLUMN kb_chunks.content_sha IS '分块内容的哈希';
COMMENT ON COLUMN kb_chunks.updated_at IS '分块最近更新时间，UTC';

CREATE TABLE IF NOT EXISTS agent_memory_changes (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  role TEXT NOT NULL,
  git_commit TEXT NOT NULL,
  source_ticket_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
  actor TEXT NOT NULL,
  summary TEXT NOT NULL,
  rolled_back BOOLEAN NOT NULL DEFAULT FALSE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE agent_memory_changes IS '角色私有记忆仓库的一次提交记录';
COMMENT ON COLUMN agent_memory_changes.id IS '变更 ID，前缀 mchg';
COMMENT ON COLUMN agent_memory_changes.project_id IS '所属项目';
COMMENT ON COLUMN agent_memory_changes.role IS '记忆所属角色';
COMMENT ON COLUMN agent_memory_changes.git_commit IS '记忆仓库提交哈希';
COMMENT ON COLUMN agent_memory_changes.source_ticket_ids IS '促成这次记忆的工单 ID JSON 数组';
COMMENT ON COLUMN agent_memory_changes.actor IS '写入者：reflection 或 human:用户名';
COMMENT ON COLUMN agent_memory_changes.summary IS '这次记忆变更的摘要';
COMMENT ON COLUMN agent_memory_changes.rolled_back IS '这次提交是否已回滚';
COMMENT ON COLUMN agent_memory_changes.created_at IS '记录时间，UTC';

CREATE TABLE IF NOT EXISTS kb_import_jobs (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  run_id TEXT NOT NULL DEFAULT '',
  filename TEXT NOT NULL,
  archive_size BIGINT NOT NULL DEFAULT 0,
  instructions TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  actor TEXT NOT NULL,
  source_files JSONB NOT NULL DEFAULT '[]'::jsonb,
  written_docs JSONB NOT NULL DEFAULT '[]'::jsonb,
  skipped_items JSONB NOT NULL DEFAULT '[]'::jsonb,
  summary TEXT NOT NULL DEFAULT '',
  warnings JSONB NOT NULL DEFAULT '[]'::jsonb,
  error TEXT NOT NULL DEFAULT '',
  steps INT NOT NULL DEFAULT 0,
  tokens_in INT NOT NULL DEFAULT 0,
  tokens_out INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  started_at TIMESTAMPTZ,
  completed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_kb_import_jobs_project ON kb_import_jobs(project_id, created_at DESC);

COMMENT ON TABLE kb_import_jobs IS '知识库迁移智能体处理压缩包的一次任务';
COMMENT ON COLUMN kb_import_jobs.id IS '任务 ID';
COMMENT ON COLUMN kb_import_jobs.project_id IS '所属项目';
COMMENT ON COLUMN kb_import_jobs.run_id IS '关联的 Agent 运行 ID，未开始时为空串';
COMMENT ON COLUMN kb_import_jobs.filename IS '上传的压缩包文件名';
COMMENT ON COLUMN kb_import_jobs.archive_size IS '压缩包字节数';
COMMENT ON COLUMN kb_import_jobs.instructions IS '用户给出的导入说明';
COMMENT ON COLUMN kb_import_jobs.model IS '执行导入的模型名';
COMMENT ON COLUMN kb_import_jobs.status IS '任务状态：queued、running、completed、failed';
COMMENT ON COLUMN kb_import_jobs.actor IS '发起导入的操作者';
COMMENT ON COLUMN kb_import_jobs.source_files IS '包内源文件 JSON 数组：路径、大小、行数和扩展名';
COMMENT ON COLUMN kb_import_jobs.written_docs IS '写出的知识库文档 JSON 数组';
COMMENT ON COLUMN kb_import_jobs.skipped_items IS '跳过项 JSON 数组：源路径和原因';
COMMENT ON COLUMN kb_import_jobs.summary IS '任务摘要';
COMMENT ON COLUMN kb_import_jobs.warnings IS '警告字符串 JSON 数组';
COMMENT ON COLUMN kb_import_jobs.error IS '失败原因，成功时为空串';
COMMENT ON COLUMN kb_import_jobs.steps IS 'Agent 步数';
COMMENT ON COLUMN kb_import_jobs.tokens_in IS '输入 token 数';
COMMENT ON COLUMN kb_import_jobs.tokens_out IS '输出 token 数';
COMMENT ON COLUMN kb_import_jobs.created_at IS '任务创建时间，UTC';
COMMENT ON COLUMN kb_import_jobs.started_at IS '开始执行时间，UTC';
COMMENT ON COLUMN kb_import_jobs.completed_at IS '结束时间，UTC';

CREATE TABLE IF NOT EXISTS qa_records (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  question TEXT NOT NULL,
  status TEXT NOT NULL,
  conclusion TEXT NOT NULL,
  transfer_failed BOOLEAN NOT NULL DEFAULT FALSE,
  tokens_in INT NOT NULL DEFAULT 0,
  cached_tokens_in INT NOT NULL DEFAULT 0,
  tokens_out INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL,
  conversation_id TEXT NOT NULL DEFAULT '',
  sender_id TEXT NOT NULL DEFAULT '',
  question_message_id TEXT NOT NULL DEFAULT '',
  answer_message_id TEXT NOT NULL DEFAULT '',
  conversation_input TEXT NOT NULL DEFAULT '',
  delivered BOOLEAN NOT NULL DEFAULT FALSE,
  source_account_id TEXT NOT NULL DEFAULT '',
  source_channel TEXT NOT NULL DEFAULT '',
  conversation_type TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_qa_records_project_created
  ON qa_records (project_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_qa_feedback_scope
  ON qa_records (project_id, conversation_id, sender_id, created_at DESC)
  WHERE delivered AND status = 'answered';

COMMENT ON TABLE qa_records IS '调度前的即时问答记录';
COMMENT ON COLUMN qa_records.id IS '问答记录 ID';
COMMENT ON COLUMN qa_records.project_id IS '所属项目';
COMMENT ON COLUMN qa_records.question IS '用户问题';
COMMENT ON COLUMN qa_records.status IS '问答状态：running、answered、clarify、no_answer、needs_ticket';
COMMENT ON COLUMN qa_records.conclusion IS '回答或无法回答时的说明';
COMMENT ON COLUMN qa_records.transfer_failed IS '需要转工单但建单或交接失败';
COMMENT ON COLUMN qa_records.tokens_in IS '输入 token 数';
COMMENT ON COLUMN qa_records.cached_tokens_in IS '缓存输入 token 数';
COMMENT ON COLUMN qa_records.tokens_out IS '输出 token 数';
COMMENT ON COLUMN qa_records.created_at IS '记录时间，UTC';
COMMENT ON COLUMN qa_records.conversation_id IS '来源会话 ID';
COMMENT ON COLUMN qa_records.sender_id IS '提问人平台 ID';
COMMENT ON COLUMN qa_records.question_message_id IS '提问消息 ID';
COMMENT ON COLUMN qa_records.answer_message_id IS '回答消息 ID';
COMMENT ON COLUMN qa_records.conversation_input IS '送入问答的会话文本';
COMMENT ON COLUMN qa_records.delivered IS '回答是否已发回会话';
COMMENT ON COLUMN qa_records.source_account_id IS '来源 IM 账号';
COMMENT ON COLUMN qa_records.source_channel IS '来源 IM 平台';
COMMENT ON COLUMN qa_records.conversation_type IS '来源会话类型：group 或 direct';

CREATE TABLE IF NOT EXISTS im_accounts (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  platform TEXT NOT NULL CHECK (platform IN ('dingtalk','feishu','wecom')),
  mode TEXT NOT NULL CHECK (mode IN ('http','stream')),
  app_key TEXT NOT NULL,
  app_secret TEXT NOT NULL,
  robot_code TEXT NOT NULL DEFAULT '',
  enabled BOOLEAN NOT NULL,
  conversation_ids TEXT[] NOT NULL DEFAULT '{}',
  revision BIGINT NOT NULL DEFAULT 1,
  shared_groups_verified BOOLEAN NOT NULL DEFAULT FALSE,
  pull_context BOOLEAN NOT NULL DEFAULT FALSE,
  callback_token TEXT NOT NULL DEFAULT '',
  callback_aes_key TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS im_accounts_platform_app_key ON im_accounts (
  platform, lower(app_key), (CASE WHEN platform='wecom' THEN robot_code ELSE '' END)
);
CREATE INDEX IF NOT EXISTS im_accounts_project ON im_accounts (project_id, id);

COMMENT ON TABLE im_accounts IS '项目拥有的独立 IM 账号及连接配置';

CREATE TABLE IF NOT EXISTS im_inbox (
  id TEXT PRIMARY KEY,
  dedupe_key TEXT NOT NULL UNIQUE,
  session_key TEXT NOT NULL,
  payload JSONB NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('context','pending','running','done','failed')),
  next_at TIMESTAMPTZ NOT NULL,
  lease_until TIMESTAMPTZ,
  lease_token TEXT NOT NULL DEFAULT '',
  attempts INT NOT NULL DEFAULT 0,
  ticket_id TEXT NOT NULL DEFAULT '',
  reply_id TEXT NOT NULL DEFAULT '',
  result TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS im_inbox_window ON im_inbox (session_key, id DESC);
CREATE INDEX IF NOT EXISTS im_inbox_pending ON im_inbox (next_at,id) WHERE state IN ('pending','running');

CREATE INDEX IF NOT EXISTS im_inbox_blocked_account ON im_inbox ((payload->>'AccountID'))
  WHERE state='pending' AND result='model_unconfigured';

COMMENT ON TABLE im_inbox IS '按 Bot 和会话去重并可重试的入站消息';

CREATE TABLE IF NOT EXISTS im_group_claims (
  project_id TEXT NOT NULL,
  conversation_id TEXT NOT NULL,
  platform_message_id TEXT NOT NULL,
  account_id TEXT NOT NULL,
  PRIMARY KEY (project_id, conversation_id, platform_message_id)
);

COMMENT ON TABLE im_group_claims IS '同项目同群的一条平台消息只由一个 Bot 处理';

CREATE TABLE IF NOT EXISTS im_outbox (
  id TEXT PRIMARY KEY,
  action_key TEXT NOT NULL UNIQUE,
  session_key TEXT NOT NULL,
  ticket_id TEXT NOT NULL DEFAULT '',
  payload JSONB NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','sending','sent','failed','unknown','cancelled')),
  next_at TIMESTAMPTZ NOT NULL,
  lease_until TIMESTAMPTZ,
  attempts INT NOT NULL DEFAULT 0,
  result TEXT NOT NULL DEFAULT '',
  receipt TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS im_outbox_pending ON im_outbox (next_at,id) WHERE state IN ('pending','sending');
CREATE INDEX IF NOT EXISTS im_outbox_session ON im_outbox (session_key,id) WHERE state IN ('pending','sending');
CREATE INDEX IF NOT EXISTS im_outbox_ticket ON im_outbox (ticket_id, id DESC) WHERE ticket_id <> '';

COMMENT ON TABLE im_outbox IS '按原 Bot 和会话投递的待发送消息及平台回执';

CREATE TABLE IF NOT EXISTS auth_sessions (
  token TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires ON auth_sessions (expires_at);

COMMENT ON TABLE auth_sessions IS 'Web 登录会话';
COMMENT ON COLUMN auth_sessions.token IS '会话令牌';
COMMENT ON COLUMN auth_sessions.user_id IS '登录用户';
COMMENT ON COLUMN auth_sessions.expires_at IS '过期时间，UTC';
COMMENT ON COLUMN auth_sessions.created_at IS '签发时间，UTC';

-- schema_migrations is created by PostgresStore.Migrate before this file runs.
COMMENT ON TABLE schema_migrations IS '已执行的迁移文件和内容校验和';
COMMENT ON COLUMN schema_migrations.version IS '迁移文件名';
COMMENT ON COLUMN schema_migrations.checksum IS '文件内容的 SHA-256 十六进制';
COMMENT ON COLUMN schema_migrations.applied_at IS '记录写入时间，UTC';
