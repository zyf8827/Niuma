# 03 规格说明（Spec）

> 版本：v0.1 · 关联：[架构](02-architecture.md) · [技术方案](04-tech-design.md)
> 本文定义"做成什么样"：数据模型、状态机、事件、Agent 协议、算法、接口、配置格式。实现细节见技术方案。

## 1. 领域模型

```mermaid
erDiagram
  PROJECT ||--o{ PROJECT_MEMBER : has
  USER ||--o{ PROJECT_MEMBER : joins
  PROJECT ||--|| BOT_APP : owns
  PROJECT ||--o{ CONVERSATION : binds
  IM_IDENTITY ||--o{ CONVERSATION : syncs
  CONVERSATION ||--o{ MESSAGE : contains
  MESSAGE ||--o{ MESSAGE_ATTACHMENT : has
  FILE ||--o{ MESSAGE_ATTACHMENT : referenced
  PROJECT ||--o{ REPO : has
  PROJECT ||--o{ KB_SOURCE : has
  PROJECT ||--o{ TICKET : has
  PROJECT ||--o{ INTAKE : has
  INTAKE |o--o| TICKET : converts
  TICKET ||--o{ TICKET_MESSAGE : links
  MESSAGE ||--o{ TICKET_MESSAGE : linked
  TICKET ||--o{ TICKET_EVENT : timeline
  TICKET ||--o{ TICKET_REPO_SNAPSHOT : pins
  REPO ||--o{ TICKET_REPO_SNAPSHOT : pinned
  TICKET ||--o{ TICKET_PARTICIPANT : involves
  TICKET ||--o| AGENT_INSTANCE : handled_by
  AGENT_INSTANCE ||--o{ AGENT_RUN : runs
  AGENT_RUN ||--o{ AGENT_EVENT : logs
  PROJECT ||--o{ NOTIFY_POLICY : has
  TICKET ||--o{ NOTIFICATION : triggers
  PROJECT ||--o{ KB_CHANGE : records
```

### 1.1 核心实体字段

> 所有表都有 `id`（ULID）、`created_at`、`updated_at`；业务表都有 `project_id`（除系统级表）。

**Project**

| 字段 | 类型 | 说明 |
|------|------|------|
| key | string | 短标识，用作工单前缀，如 `ERP`，唯一，大写字母/数字 |
| name / description | string | |
| profile_md | text | Project 档案（项目介绍、术语、模块、部署拓扑、排查思路），所有 Agent 常驻上下文 |
| agent_config | jsonb | 见 §8.1 |
| status | enum | active / archived |

**BotApp**（每 project 一个）

| 字段 | 说明 |
|------|------|
| channel | `dingtalk` |
| app_key / app_secret(加密) / robot_code | 钉钉应用凭证 |
| card_templates | jsonb：受理卡片、补充卡片、结论确认卡片的模板 ID |
| status | connected / disconnected / error，最近心跳 |

**IMIdentity**（系统级，助理账号）

| 字段 | 说明 |
|------|------|
| channel | `dingtalk` |
| display_name / platform_user_id | |
| auth_state | ok / expired / error；token 加密存储（由 dws 管理时记录其配置目录） |

**Conversation**

| 字段 | 说明 |
|------|------|
| channel / platform_conv_id | 平台会话 ID（机器人侧 openConversationId；dws 侧 ID，映射见 05 Spike） |
| type | group / direct |
| project_id | 绑定的 project（群必须绑定才处理；未绑定只记录"发现"） |
| sync_identity_id | 用于拉消息的助理账号 |
| sync_cursor | 增量拉取游标（时间戳 + 最后消息 ID） |
| sync_interval_sec | 默认 30 |
| settings | jsonb：回溯窗口、是否允许快速答复等群级覆盖 |

**Message**

| 字段 | 说明 |
|------|------|
| conversation_id | |
| platform_msg_id | 平台消息 ID，`(conversation_id, platform_msg_id)` 唯一 |
| sender_platform_id / sender_name / sender_user_id | sender_user_id 为映射到的系统用户（技术人员）可空 |
| sender_role | reporter_like / staff / bot / assistant（助理账号本身）|
| sent_at | 平台时间 |
| kind | text / rich_text / image / file / audio / video / card / system |
| text | 纯文本（富文本已展开；@ 已解析） |
| mentions_bot | bool |
| mentions | 被 @ 的人 |
| reply_to_platform_msg_id | 引用的消息 |
| ingest_sources | 位图：push / pull |
| raw | jsonb 原始报文 |
| attribution | none / intake:{id} / ticket:{id} / ignored；`attribution_by`：rule / llm / dispatcher / human；`attribution_score` |

**File**（内容寻址）

| 字段 | 说明 |
|------|------|
| sha256 / size / mime / original_name | |
| storage_path | `files/<project>/<sha[0:2]>/<sha>` |
| derived | jsonb：thumbnail、archive_tree、transcript、keyframes、text_preview、vlm_caption 的路径与状态 |
| scan_state | pending / done / failed / rejected（超限/炸弹） |

**Intake**（受理线索）

| 字段 | 说明 |
|------|------|
| conversation_id / initiator | |
| state | open / converted / expired / dismissed |
| message_ids | 关联消息 |
| asked | 已追问内容 |
| expires_at | 默认创建后 2 小时，有新补充则顺延 |
| ticket_id | 转成工单后填写 |

**Ticket**

| 字段 | 说明 |
|------|------|
| number | `{PROJECT_KEY}-{seq}`，如 `ERP-102`，project 内自增 |
| title / summary | 调度 Agent 生成，工单 Agent 可更新 summary |
| status | 见 §2 |
| handling_mode | `ai` / `human`（一旦转人工或人工标记介入即锁定为 `human`，AI 彻底停止回复） |
| kind | normal / quick（快速答复）|
| priority | P1/P2/P3/P4，调度 Agent 初判，人可改 |
| category | bug / enhancement / config / usage / data / env / unknown |
| issue_kind | `none` / `bug` / `enhancement`（经客观证据确认属于系统缺陷或待优化时赋值） |
| affected_version | 受影响版本（默认取建单代码快照 commit / 版本号） |
| fixed_version / fix_ref / fixed_at / fixed_by | 研发修复后在 Web 填写的解决版本、修复说明或 commit、修复时间与处理人 |
| reporter_id | 上报人（平台身份） |
| conversation_id | 来源群 |
| assignee_user_id | 认领的技术人员 |
| ai_conclusion | jsonb，见 §5.4（区分面向研发的技术证据与面向提问人的非技术建议） |
| human_conclusion_md | 人工结论 |
| resolution | confirmed / fixed / auto_closed / manual / duplicate / invalid |
| merged_into | 合并到的工单 |
| answered_at / closed_at / reopened_count | |
| last_activity_at | 用于超时规则 |
| budget_used | jsonb：tokens、steps、wall_time |

**TicketEvent**（时间线，只追加）

| type | payload |
|------|---------|
| message_linked | message_id, by(rule/llm/dispatcher/human) |
| attachment_added | file_id, message_id |
| agent_note | markdown，排查记录 |
| agent_report | progress / need_info / tech_assist / conclusion / confirmed_issue / escalation |
| tech_assist_requested | questions[], needed_files[], verified_facts[], urgency |
| tech_assist_replied | user_id, content_md, file_ids[]（仅内部可见，不发群；唤醒工单 Agent） |
| issue_confirmed | issue_kind(bug/enhancement), affected_version, workaround, evidence_summary |
| issue_fixed | fixed_version, fix_ref, note_md, user_id, notify_reporter(bool) |
| status_changed | from, to, reason, actor |
| mode_changed | ai→human, actor |
| human_note | markdown（内部备注，不发群） |
| human_reply | markdown（代发到群），send_result |
| conclusion_set | ai/human |
| notification_sent | kind(escalation/tech_assist/issue_confirmed), channel, target, result |
| merged / linked | 其它工单 |

**TicketRepoSnapshot**：`ticket_id, repo_id, branch, commit_sha, taken_at`

**AgentInstance / AgentRun / AgentEvent**

| 实体 | 关键字段 |
|------|---------|
| AgentInstance | role(dispatcher/ticket/curator)、project_id、ticket_id(工单Agent)、state(idle/running/hibernated/terminated)、model_profile、session_summary |
| AgentRun | instance_id、trigger_event、started/ended、stop_reason(yield/budget/error/cancelled)、tokens_in/out、cost |
| AgentEvent | run_id、seq、type(llm_request/llm_response/tool_call/tool_result/compaction/inbox_message/error)、payload(jsonb，大内容存文件引用) |

**Repo**：`name, description, url, auth(ssh_key/token 加密), prod_branch, mirror_path, last_fetched_at, guide_path(默认 AGENTS.md)`

**KBSource**：`type(builtin/mcp/sql/dingtalk_doc/http_kb), name, mode(live/sync), config(加密字段), enabled, description(给 Agent 看的用途说明)`

**KBChange**：`op(add/update/delete), path, git_commit, source_ticket_ids, actor(curator/human), reason, rolled_back`

**AgentMemoryChange**：`project_id, role(dispatcher/ticket/curator), git_commit, source_ticket_ids, actor(reflection/human), summary, rolled_back`

**NotifyPolicy / Notification**：见 §7。

## 2. 工单状态机

```mermaid
stateDiagram-v2
  [*] --> investigating: 调度Agent建单
  investigating --> waiting_info: 工单Agent向提问人请求补充
  waiting_info --> investigating: 收到提问人补充信息
  investigating --> waiting_tech_assist: 工单Agent请求技术协助(HITL, 未转人工)
  waiting_tech_assist --> investigating: 技术人员Web提交补充信息/文件
  waiting_tech_assist --> escalated: 协助超时或技术人员一键转人工
  investigating --> confirmed_issue: 客观证据确认为BUG/待优化(通知研发)
  confirmed_issue --> closed: 研发标记已解决并填写解决版本
  confirmed_issue --> escalated: 需人工直接接管群内沟通
  investigating --> answered: 非技术建议已回复群里
  answered --> closed: 上报人确认已解决
  answered --> investigating: 上报人反馈未解决 / 新补充
  answered --> closed: N天无回应自动关闭
  investigating --> escalated: 转人工(AI即刻彻底静默)
  waiting_info --> escalated: 超时/用户要求转人工
  answered --> escalated: 上报人点转人工
  escalated --> human_handling: 技术人员认领
  human_handling --> closed: 人工关闭(填写人工结论/解决版本)
  waiting_info --> closed: 超时自动关闭(按配置)
  closed --> investigating: 重开(AI模式)
  closed --> human_handling: 重开(人工模式)
  closed --> [*]
```

规则：

1. **转人工即刻彻底静默**：工单一旦进入 `escalated` 或 `human_handling`（或被人工在 Web 标记人工介入），**立即锁定 `handling_mode = human`**，取消正在运行的工单 Agent；此后系统对该工单**不再在 IM 中发送任何 AI 回复消息**（包括进度回复、卡片更新、指令回复、自动追问），后台仅静默收录群里后续消息与附件归档，完全由人工接管回复。
2. **技术协助（HITL）不转人工**：`waiting_tech_assist` 保持 `handling_mode = ai`。技术人员在 Web 填写补充信息/上传文件提交后，状态自动切回 `investigating` 并唤醒工单 Agent 继续排查；若技术人员判断应由人接手，可一键转为 `human_handling`。
3. **已确认缺陷（`confirmed_issue`）**：排查经客观证据确认为 BUG 或待优化时进入此状态，自动通知研发并向群里给出非技术语言答复（含临时规避建议，如有）。该状态**不自动超时关闭**，等研发修复并在 Web 标记解决 + 填写 `fixed_version` 后关闭。
4. `quick` 类型工单：创建即 `answered`，到期自动关闭。
5. 重开时 `reopened_count+1`，按选择进入 AI 模式或人工模式；AI 模式下唤醒工单 Agent 并注入"重开原因"。

**受理线索状态**：`open → converted | expired | dismissed`。

## 3. 事件与收件箱

### 3.1 事件类型

| 事件 | 产生方 | 投递给 | 分区键 |
|------|--------|--------|--------|
| `im.mention` | 触发器 | 调度 Agent | conversation_id |
| `im.direct` | 触发器 | 调度 Agent | conversation_id |
| `im.card_action` | 触发器 | 调度 Agent | conversation_id |
| `im.passive_batch` | 同步器 | 归属引擎（非 Agent，必要时调 LLM） | conversation_id |
| `ticket.created` | 工单服务 | 工单 Agent | ticket_id |
| `ticket.info_added` | 工单服务 | 工单 Agent | ticket_id |
| `ticket.tech_assist_replied` | Web（技术人员协助回复/上传文件） | 工单 Agent | ticket_id |
| `ticket.reopened` | 工单服务 | 工单 Agent | ticket_id |
| `ticket.mode_changed` | 工单服务 | 工单 Agent（取消运行中任务） | ticket_id |
| `agent.report` | 工单 Agent | 调度 Agent | conversation_id（工单所属群） |
| `ticket.closed` | 工单服务 | 总结 Agent | project_id |
| `timer.followup` | 定时器 | 调度 Agent | conversation_id |
| `timer.tech_assist_timeout` | 定时器 | 通知服务 / 调度 Agent | ticket_id |
| `timer.autoclose` | 定时器 | 工单服务 | — |
| `timer.curator_nightly` | 定时器 | 总结 Agent | project_id |
| `timer.memory_reflect` | 定时器 | 记忆反思任务（按 Project × Role） | project_id |
| `timer.repo_fetch` / `timer.conv_sync` | 定时器 | 代码库服务 / 同步器 | — |
| `notify.escalate` | 调度 Agent | 通知服务 | ticket_id |
| `notify.tech_assist` | 工单服务 | 通知服务 | ticket_id |
| `notify.issue_confirmed` | 工单服务 | 通知服务 | ticket_id |

### 3.2 投递语义

- 至少一次投递 + 幂等消费（事件 ID 去重）。
- 同一分区键严格串行；不同分区并行（受并发上限约束）。
- 工单 Agent 正在运行时收到 `ticket.info_added`：不打断当前步骤，在下一次 LLM 调用前把新信息作为一条"收件箱消息"插入上下文。
- `ticket.mode_changed(→human)`：立即取消该工单 Agent 正在进行的运行。

## 4. 调度 Agent 规格

### 4.1 输入（每次事件拼装）

见架构 §4.2。消息窗口规则：

- `im.mention`：取被 @ 消息之前 `lookback_minutes`（默认 30）内、最多 `lookback_max_messages`（默认 50）条，加上之后已到达的消息；已归属到已关闭工单的消息标灰。
- 附件以摘要出现：`[图片 f_01 截图：登录页 500 错误（VLM 摘要）]`、`[文件 f_02 app.log.zip 3.2MB，含 12 个文件]`。

### 4.2 工具

| 工具 | 参数 | 说明 |
|------|------|------|
| `get_messages` | before/after/limit | 扩大回溯窗口 |
| `search_tickets` | query, status, days | 本 project 工单检索 |
| `get_ticket` | number | 工单详情（摘要、状态、最近排查记录） |
| `kb_search` | query, top_k | 快速答复用 |
| `create_intake` | message_ids, question | 建受理线索并追问（会发消息） |
| `create_ticket` | title, summary, priority, category, message_ids, reporter, intake_id? | 建单并启动工单 Agent |
| `append_to_ticket` | number, message_ids, note | 补充到工单并推送给工单 Agent |
| `ticket_command` | number, action(confirm_resolved/reopen/request_human/close_invalid), reason | 执行工单指令 |
| `escalate` | number, reason, severity | 转人工 |
| `reply` | text/markdown, mention_ids, reply_to | 发普通消息 |
| `send_card` | template(accepted/appended/conclusion/status), number | 发/更新卡片 |
| `mark_ignored` | message_ids, reason | 判为无关 |

约束：

- 每次事件处理结束必须至少调用一个"终结类"工具（`reply` / `send_card` / `create_*` / `append_to_ticket` / `ticket_command` / `escalate` / `mark_ignored`）。
- **转人工静默硬约束**：凡关联工单的 `handling_mode=human`（含 `escalated` 与 `human_handling`），禁止调用 `reply` / `send_card` 对外发消息，运行时 `OutboundGuard` 代码层硬拦截；此时调度 Agent 仅可静默归入消息或 `mark_ignored`。
- **非技术视角硬约束**：所有发往 IM 的回复（追问、答复、确认缺陷说明）必须面向不懂技术的业务/现场人员——**禁止出现代码文件路径、函数/类名、SQL、表名/字段名、报错堆栈、内部服务名或排查步骤**，只用清晰通俗语言给出操作建议或明确需要提供的截图/信息。
- 没有被 @ 的触发（如 `agent.report`）可以发言；`im.passive_batch` 不经过调度 Agent。
- 发言频率限制：同一工单 1 分钟内不超过 2 条（卡片更新不计）。

### 4.3 回复规范

| 节点 | 形式 | 内容要素（严格非技术视角） |
|------|------|---------|
| 已受理 | 卡片 | 工单号、通俗标题摘要、状态"排查中"、@上报人 |
| 已补充 | 卡片（更新原卡片或新卡片） | 工单号、"已补充 N 条信息/文件" |
| 需要补充 | 文本/Markdown | @上报人、用业务语言编号列出需要确认的现象/操作时间/截图（需文件时附简单获取方式） |
| 普通结论 | Markdown + 确认卡片 | 直接给出解决或操作建议（分步骤、通俗易懂，不讲技术原理）；按钮：已解决 / 未解决 / 转人工 |
| 已确认缺陷 | Markdown（无确认解决按钮） | 告知"已核实属于系统问题并已通知技术团队安排修复"，如有临时规避操作则分步给出 |
| 转人工 | 文本（最后一条） | "该问题已转交技术人员跟进处理"（发出后 AI 对该工单彻底静默） |
| 追问（线索） | 文本 | 请用通俗话描述现象、在哪个功能/页面、什么时候开始的，可附截图 |

## 5. 工单 Agent 规格

### 5.1 输入

- 常驻：系统提示词（含客观证据铁律）+ Project 档案 + **工单 Agent 私有记忆（`MEMORY.md`）** + 代码库清单（名称/说明/快照 commit/导览文件摘要）+ 知识源清单（名称/用途）+ 工单摘要。
- 首次运行：工单完整上下文（消息、附件清单与摘要）。
- 后续运行：收件箱消息（提问人新补充、**技术人员协助回复与文件**、重开原因）。

### 5.2 工具

| 分类 | 工具 | 说明 | 让出 |
|------|------|------|------|
| 文件系统（沙箱内） | `read`(path, offset, limit) | 读文件（代码/附件/技术协助附件/workspace/知识库） | |
| | `grep`(pattern, path, glob) | ripgrep | |
| | `glob`(pattern) / `ls`(path) | | |
| | `write` / `edit`(path, ...) | **只允许 `/workspace`** | |
| | `bash`(cmd, timeout) | 沙箱内执行（预装 Python/音视频/压缩包/办公/PDF/离线 RapidOCR/Node），默认 120s 超时，输出截断落盘 | |
| 附件 | `inspect_image`(file_id, question) | 视觉模型看图（纯文字截图亦可直接在沙箱内用离线 RapidOCR 提取） | |
| | `transcribe`(file_id) | 音频/视频转写（带时间戳） | |
| | `video_frames`(file_id, interval/at) | 抽帧后可用 inspect_image / RapidOCR | |
| 知识 | `kb_search`(query, source?, filters) | 混合检索（内置 + 同步型外部源） | |
| | `kb_read`(path) | 读完整条目 | |
| | `ticket_search`(query) | 相似历史工单（含结论与解决版本） | |
| | `source_query`(source, query) | 实时型外部源：MCP 工具调用 / 只读 SQL / 钉钉文档读取 | |
| 工单 | `ticket_note`(markdown) | 写技术排查记录（仅 Web 研发可见） | |
| | `update_summary`(summary, category?, priority?) | 更新工单摘要 | |
| | `report_progress`(text) | 进度（调度 Agent 默认不发群，仅更新内部状态） | |
| 终结 | `request_info`(questions[], why) | 证据不足，需提问人补充信息（问题需通俗） | ✅ |
| | `request_tech_assist`(questions[], needed_files[], verified_facts[], urgency) | **不转人工**，请求技术人员在 Web 补充内部信息/文件（HITL） | ✅ |
| | `submit_conclusion`(Conclusion) | 提交有客观证据支撑的结论（运行时强制校验 `evidence`） | ✅ |
| | `request_escalation`(reason, verified_facts[], unverified_gaps[]) | 客观证据不足且无法闭环，申请转人工（不猜测） | ✅ |

### 5.3 运行约束（默认值，project 可配）

| 项 | 默认 |
|----|------|
| 单次运行最大步数（LLM 调用次数） | 60 |
| 单次运行最大 token | 1.5M（输入+输出累计） |
| 单次运行最长时间 | 20 分钟 |
| 单工单累计 token 上限 | 5M |
| bash 单条超时 | 120 秒，最长 600 秒 |
| 工具输出回传上限 | 16KB，超出落盘 `/workspace/.out/<id>.txt` 并返回路径与头尾 |

超出单次限制 → 运行结束，自动发 `agent.report(type=budget_exceeded)`，调度 Agent 依规则决定继续/转人工。

### 5.4 结论结构（Conclusion）与客观证据硬校验

```json
{
  "summary": "一句话结论（技术侧可读）",
  "category": "bug|enhancement|config|usage|data|env|unknown",
  "issue_kind": "none|bug|enhancement",
  "verified_facts": [
    "已通过订单代码与现场日志核实：提交订单时库存校验接口超时阈值为 3 秒且未重试"
  ],
  "evidence": [
    {"type": "code", "repo": "backend", "path": "src/order/service.go", "lines": "120-145", "commit": "a1b2c3d", "quote": "..."},
    {"type": "log", "file_id": "f_02", "path": "app/2026-11-25.log", "lines": "8812-8820", "excerpt": "..."},
    {"type": "kb", "path": "faq/order-500.md"},
    {"type": "sql", "source": "prod_ro_pg", "query_summary": "...", "result_excerpt": "..."},
    {"type": "ticket", "number": "ERP-77"},
    {"type": "tech_assist", "event_id": "evt_01J...", "excerpt": "..."}
  ],
  "unverified_gaps": [],
  "root_cause": "详细技术根因分析（Markdown，仅 Web 与技术人员通知可见）",
  "solution_tech": "面向技术人员的修复或处理方案（Markdown，仅内部可见）",
  "user_advice": "面向不懂技术的提问人的解决或临时操作建议（Markdown，严禁技术术语/代码/日志/堆栈）",
  "confidence": "high|medium|low",
  "affected_scope": "影响范围"
}
```

**客观证据硬校验（`EvidenceGuard`）**：

1. **禁止无证据结论**：`evidence` 不能为空；每条 `code` 证据的路径必须在工单代码快照中真实存在，每条 `log`/`file` 证据的 `file_id` 必须属于本工单。校验不通过时，工具直接返回错误要求 Agent 补查证据或改走 `request_info` / `request_tech_assist` / `request_escalation`。
2. **禁止带猜测标高置信**：`unverified_gaps` 非空时禁止标 `confidence=high`。
3. **低置信绝不猜测答复**：`confidence=low` 时不允许直接作为解决建议发给提问人，必须触发 `request_tech_assist`（如缺内部信息）或直接转人工（群里不发猜测性内容，仅把已验证事实留给技术人员）。
4. **确认缺陷分支**：当 `issue_kind` 为 `bug` 或 `enhancement` 且证据充分时，工单状态自动置为 `confirmed_issue` 并触发 `notify.issue_confirmed` 通知研发；调度 Agent 基于 `user_advice` 用非技术语言答复群里。

## 6. 消息归属算法

目标：把消息归到 **工单 / 受理线索 / 未归属**。所有归属结果都记录来源和分数，允许 Web 上人工改。

### 6.1 候选集合

同一会话内：状态非 `closed` 的工单（含 `answered`）+ `open` 的受理线索 + 最近 `reopen_window`（默认 3 天）内关闭的工单（只用于"又出现了"的识别，不自动归入）。

### 6.2 规则信号与打分

对每条消息 m 和每个候选 c 计算分数（0–1，取加权后截断）：

| 信号 | 条件 | 分值 |
|------|------|------|
| S1 显式工单号 | 文本包含 `ERP-102` | 直接 1.0 |
| S2 引用 | m 引用的消息已归属于 c | 0.95 |
| S3 回答追问 | c 正在等信息（`waiting_info` 或线索已追问），且 m 的发送人是被追问人，且在追问后 `answer_window`（默认 2h）内 | 0.6 |
| S4 同人时间窗 | m 的发送人是 c 的上报人/参与人，且距其在 c 中最后一条消息 ≤ `affinity_window`（默认 30 分钟） | 0.5，随时间线性衰减 |
| S5 文件邻近 | m 是附件，同一发送人在 m 之后 `file_lead_window`（默认 10 分钟）内发出的问题描述归属于 c | 0.5 |
| S6 语义相似 | m 文本与 c 摘要的向量相似度 | 0–0.3 |
| S7 技术人员 | m 发送人是本 project 技术人员，且 c 为 `human_handling` 且该人是认领人 | 0.6 |
| N1 唯一性惩罚 | 同一发送人在时间窗内同时关联多个候选 | 各候选 -0.2 |

> 用户给出的经验规则"同一时间段内同一个人的消息基本属于同一个问题"对应 S4/S5；"别人也可能补充"对应 S2/S3/S6；多问题并发时靠 N1 + LLM 区分。

### 6.3 决策

| 场景 | 最高分 ≥ 0.8 且领先第二名 ≥ 0.2 | 0.4–0.8 或领先不足 | < 0.4 |
|------|------|------|------|
| 被动消息（未 @） | 自动归入，推送工单 Agent | 调 LLM 批量裁决（输入：候选摘要 + 消息窗口），LLM 置信高则归入，否则未归属 | 未归属 |
| @ 消息 | 交给调度 Agent，规则结果作为提示 | 调度 Agent 判断，拿不准就反问 | 调度 Agent 判断是否新问题 |

附加规则：

- 纯寒暄/表情/"收到""好的"类消息不归入（规则 + 小模型过滤）。
- 一个附件被归入工单时，它前后 `file_lead_window` 内同一发送人的纯文本说明一起归入。
- 未归属消息池保留 30 天，可在 Web 上手动归入。
- 被动归入成本控制：只有当会话里存在候选时才计算；LLM 裁决按批次（每次轮询批次一次调用）。

## 7. 通知与人机协作规格（转人工 / 技术协助 / 缺陷通知）

### 7.1 三类通知场景

| 通知类型 | 触发条件 | 通知内容要素 | 后续行为 |
|---------|---------|-------------|---------|
| `escalation`（转人工） | 工单 Agent 申请转人工 / 排查超时 / 预算耗尽 / 连续失败 2 次 / 上报人要求或 2 次点"未解决" / P1 严重问题 | 工单摘要、已查证事实与未明项（无猜测）、转人工原因、Web 认领链接 | **AI 立即彻底停止回复**；未认领按策略升级下一级 |
| `tech_assist`（技术协助 HITL） | 工单 Agent 调用 `request_tech_assist` | 已查证事实、需要技术人员回答的问题与上传文件清单、Web 协助回复区直达链接 | **未转人工，AI 休眠等待**；技术人员提交后唤醒 AI；超时按配置提醒或转人工 |
| `issue_confirmed`（已确认缺陷） | 工单 Agent 客观证据确认 `bug` / `enhancement` | 缺陷类型、影响版本/commit、技术根因与客观证据、临时规避措施、Web 链接 | 研发排期修复，完成后在 Web 标记「已解决」及解决版本 |

### 7.2 通知策略结构

```yaml
notify_policy:
  levels:
    - name: L1
      targets:
        - {type: dingtalk_user, user_ids: ["zhangsan", "lisi"]}   # 工作通知/机器人单聊
        - {type: dingtalk_group, conversation_id: "cidXXXX"}       # 另一个钉钉群
      ack_timeout_minutes: 15
    - name: L2
      targets:
        - {type: email, to: ["dev-lead@corp.com"]}
        - {type: webhook, url: "https://oncall.corp/api/alert", secret_ref: "oncall_secret"}
      ack_timeout_minutes: 30
  tech_assist_timeout_minutes: 60            # 技术协助超时未响应：提醒升级或按 on_timeout 转为转人工
  tech_assist_on_timeout: escalate           # remind_only | escalate
  issue_confirmed_targets:                   # 可单独指定缺陷接收人/群，不填则沿用 L1
    - {type: dingtalk_group, conversation_id: "cidDEV"}
  dedupe_minutes: 10
```

### 7.3 认领与转人工边界

- 一旦触发 `escalation`，工单立即锁定 `handling_mode=human` 且停止所有 AI IM 回复；技术人员在 Web 点「认领」后，状态由 `escalated` 进入 `human_handling`，停止升级计时。
- 若技术人员在 Web 显式点击「交还 AI」，才可将 `handling_mode` 切回 `ai` 并附交还说明唤醒工单 Agent。

## 8. 配置格式

### 8.1 Project 的 Agent 配置（`agent_config`）

```yaml
models:                      # 每项均可留空（inherit），按：Project 角色 → Project 默认 → 系统角色默认 → 系统全局默认
  default: null              # 可选：Project 级默认模型档位
  dispatcher: null           # 留空继承；或单独指定如 "fast"
  ticket: strong             # 单独指定如 "strong"
  curator: null              # 留空继承
  memory_reflect: null       # 留空继承（默认同 curator）
  vision: null               # 留空继承系统默认
  asr: null
  rerank: null
sandbox:
  image: null                # 留空继承系统默认镜像（mendora-agent-runtime:3.12）
  run_as: "10001:10001"
  cpu: 2
  memory_mb: 4096
dispatcher:
  lookback_minutes: 30
  lookback_max_messages: 50
  allow_quick_answer: true
  quick_answer_min_score: 0.85
  extra_prompt: ""           # project 级提示词补充
ticket_agent:
  max_steps_per_run: 60
  max_tokens_per_run: 1500000
  max_minutes_per_run: 20
  max_tokens_per_ticket: 5000000
  max_concurrent: 3          # 本 project 同时运行上限（全局另有上限）
  extra_prompt: ""
correlation:
  affinity_window_minutes: 30
  answer_window_minutes: 120
  file_lead_window_minutes: 10
lifecycle:
  intake_ttl_minutes: 120
  followup_after_hours: 24
  waiting_info_autoclose_hours: 72
  answered_autoclose_days: 3
  max_investigation_minutes: 60
curator:
  nightly_cron: "0 2 * * *"
  learn_from: [confirmed, fixed, human_concluded, auto_closed]
memory:                      # Agent 私有记忆自学习配置（可按角色覆盖）
  auto_reflect_enabled: true
  reflect_cron: "0 3 * * *"
  max_chars_per_role: 4000   # MEMORY.md 体积上限，防常驻上下文膨胀
```

### 8.2 Model Profile（系统级）

所有 Project 共用一个系统级 Embedding 档位。更换模型、维度或供应商地址前，必须通过全量重建切换所有向量索引。

```yaml
default_model_profile: strong     # 系统全局统一默认 LLM（各角色未单独指定时生效）
role_default_profiles:            # 系统级按角色可选默认（留空则继承 default_model_profile）
  dispatcher: fast
  ticket: null                    # 继承全局默认 strong
  curator: null                   # 继承全局默认 strong
  memory_reflect: null
  vision: vision
  asr: asr
  embedding: embed
  rerank: rerank
default_sandbox_image: "mendora-agent-runtime:3.12"
model_profiles:
  fast:   {provider: dashscope, model: "<快速模型>", max_context: 128000}
  strong: {provider: deepseek,  model: "<强推理模型>", max_context: 128000, fallback: [moonshot/<模型>]}
  vision: {provider: dashscope, model: "<视觉模型>"}
  asr:    {provider: dashscope, model: "<语音识别模型>"}
  embed:  {provider: dashscope, model: "<嵌入模型>", dims: 1024}
  rerank: {provider: dashscope, model: "<重排模型>"}
providers:
  dashscope: {base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1", api_key_ref: "dashscope_key"}
  deepseek:  {base_url: "https://api.deepseek.com/v1", api_key_ref: "deepseek_key"}
```

> 具体模型在 M0 阶段用评测集选型后填写（见 05 文档）。解析优先级：`Project 角色配置 > Project 默认 > 系统角色默认 > 系统全局默认`。

## 9. 知识库规格

### 9.1 目录结构（每 project 一个 Git 仓库）

```text
kb/<PROJECT_KEY>/
├── index.md                 # 自动生成：目录 + 每条一句话摘要
├── log.md                   # 自动追加：变更日志
├── faq/                     # 问答型：现象 → 原因 → 解决
├── runbooks/                # 排查手册（程序性知识）：某类问题怎么一步步查
├── known-issues/            # 已知缺陷：影响版本、状态、规避方法、修复版本
├── modules/                 # 模块/业务知识：功能说明、配置项、数据流
├── environment/             # 部署/环境/现场相关知识
└── glossary.md              # 术语
```

### 9.2 条目格式

```markdown
---
id: kb_01J...               # 稳定 ID
type: faq                   # faq | runbook | known_issue | module | environment | glossary
title: 订单提交报 500：库存服务超时
tags: [订单, 库存, 超时]
modules: [order, inventory]
symptoms: ["提交订单 500", "inventory timeout"]
applies_to:                 # 时效性（借鉴时序知识图谱的有效期思想）
  repos: {backend: ">= a1b2c3d"}
  valid_from: 2026-10-01
  valid_to: null
status: active              # active | deprecated
confidence: high            # high（人工确认/人工结论）| medium（上报人确认）| low（自动关闭推断）
sources: [ERP-77, ERP-102]
author: curator             # curator | human:<user>
updated_at: 2026-11-25
---

## 现象
...
## 原因
...
## 解决 / 规避
...
## 排查要点
...
## 相关
- [[runbooks/inventory-timeout]]
```

### 9.3 检索接口语义

- `kb_search` 返回：`path, title, type, snippet, score, confidence, status, sources`；默认过滤 `deprecated`。
- 排序：混合检索（向量 + 全文，RRF 融合）→ 重排 → `confidence` 与时效性轻微加权。

### 9.4 Agent 私有记忆规格（Role Memory）

参考 OpenClaw（`MEMORY.md`）与 Hermes Agent 自我改进机制，与公共知识库严格分离，按 `Project × Agent 角色` 维护：

```text
memory/<PROJECT_KEY>/
├── dispatcher/
│   ├── MEMORY.md            # 调度 Agent 行为记忆（常驻注入上下文）
│   └── episodes.md          # 近期反思明细（按需压缩合并入 MEMORY.md）
├── ticket/
│   ├── MEMORY.md            # 工单 Agent 排查与求助经验（常驻注入）
│   └── episodes.md
└── curator/
    ├── MEMORY.md            # 总结 Agent 沉淀偏好（常驻注入）
    └── episodes.md
```

**`MEMORY.md` 双区块规范**：

```markdown
---
role: dispatcher
updated_at: 2026-11-26
max_chars: 4000
---

## 人工置顶规则（Pinned，自学习不可修改或删除）
- 涉及财务对账差异或批量数据丢失，建单后立即升级转人工。
- 询问订单问题时，务必请对方提供订单编号与操作时间。

## 自动沉淀经验（Learned，定时自学习可更新，人工亦可编辑）
- [来自 ERP-102, ERP-115] 提问人只说"页面打不开"且未附图时，先追问页面名称、截图及是否多人同时出现，通常 1 轮可补全。
- [来自 ERP-120] 涉及第三方支付回调状态查询，内部无只读库权限，优先走技术协助（HITL）而非直接转人工。
```

规则：
- 仅 `Learned` 区块允许定时自学习任务增删改；运行时合并提交前强制校验 `Pinned` 区块字节一致。
- 超出 `max_chars` 时，反思任务须先合并同类项、淘汰长期未触发或过时条目，保持常驻上下文精炼。
- 每次自学习更新或 Web 人工编辑均产生独立 Git 提交并写入 `agent_memory_changes`，支持 diff 查看与 `git revert` 一键回滚。

## 10. Web API（摘要）

前缀 `/api/v1`，JSON；认证：登录后 HttpOnly Cookie 会话；登录支持内部账号与可选 LDAP。普通账号可访问全部项目，后台与项目配置由管理员修改。

| 资源 | 接口 |
|------|------|
| 认证 | `POST /auth/login` `POST /auth/logout` `GET /me` |
| 用户 | `GET/POST /users` `PATCH/DELETE /users/{id}` |
| Project | `GET/POST /projects` `GET/PATCH /projects/{id}` `GET/PUT /projects/{id}/members` `PUT /projects/{id}/profile` `PUT /projects/{id}/agent-config` |
| Agent 私有记忆 | `GET/PUT /projects/{id}/agent-memory/{role}` `GET /projects/{id}/agent-memory/{role}/changes` `POST /agent-memory-changes/{id}/rollback` `POST /projects/{id}/agent-memory/{role}/reflect` |
| 机器人/渠道 | `GET/PUT /projects/{id}/bot` `GET /conversations?unbound=true` `PUT /conversations/{id}/binding` `GET /im-identities` `POST /im-identities/{id}/auth` |
| 代码库 | `GET/POST /projects/{id}/repos` `PATCH/DELETE /repos/{id}` `POST /repos/{id}/fetch` |
| 知识源 | `GET/POST /projects/{id}/kb-sources` `PATCH/DELETE /kb-sources/{id}` `POST /kb-sources/{id}/test` |
| 知识库 | `GET /projects/{id}/kb/tree` `GET/PUT/DELETE /projects/{id}/kb/file?path=` `POST /projects/{id}/kb/search` `GET /projects/{id}/kb/changes` `POST /kb-changes/{id}/rollback` `POST /projects/{id}/curator/run` |
| 工单 | `GET /projects/{id}/tickets?status=&mode=&issue_kind=&q=&from=&to=` `GET /tickets/{id}` `GET /tickets/{id}/timeline` `POST /tickets/{id}/actions`（close/reopen/takeover/claim/return_to_ai/merge）`POST /tickets/{id}/tech-assist`（multipart：文字+文件上传，唤醒 AI）`POST /tickets/{id}/mark-fixed`（标记缺陷解决与解决版本）`POST /tickets/{id}/reply` `PUT /tickets/{id}/human-conclusion` `GET /tickets/{id}/export`（zip）|
| 消息 | `GET /conversations/{id}/messages?unattributed=true` `POST /messages/{id}/attribute` |
| 文件 | `GET /files/{id}` `GET /files/{id}/derived/{kind}` |
| Agent | `GET /tickets/{id}/agent/runs` `GET /agent-runs/{id}/events` `GET /agent-runs/{id}/stream`（SSE）`POST /agent-runs/{id}/cancel` |
| 通知 | `GET/PUT /projects/{id}/notify-policy` `GET /tickets/{id}/notifications` |
| 系统 | `GET/PUT /system/providers` `GET/PUT /system/model-profiles` `GET/PUT /system/defaults` `GET /system/sandboxes` `POST /system/sandboxes/check` `GET /audit-logs` `GET /usage?project=&from=&to=` `GET /healthz` `GET /metrics` |

## 11. 导出格式（工单 zip）

```text
ERP-102_20261125/
├── ticket.json              # 工单全部字段
├── README.md                # 人可读汇总：摘要、状态、结论（AI+人工）、时间线
├── timeline.jsonl           # 全部 TicketEvent
├── messages.jsonl           # 关联消息（含原始报文）
├── attachments/
│   ├── f_01_截图.png
│   ├── f_02_app.log.zip
│   ├── tech_assist/         # 技术人员通过 Web 技术协助上传的文件
│   └── derived/             # 转写、抽帧、VLM 描述、OCR 文本
├── agent/
│   ├── runs.json
│   └── run_<id>.jsonl       # 每次运行的完整事件（LLM 请求/响应、工具调用/结果）
├── workspace/               # 工单 Agent 写的脚本与产物
└── repos.json               # 代码快照 commit
```

## 12. 错误与边界处理

| 情况 | 处理 |
|------|------|
| LLM 调用失败 | 指数退避重试 3 次 → 切换 fallback 模型 → 仍失败则运行失败，计入失败次数 |
| 调度 Agent 处理失败 | 被 @ 时发兜底回复"收到，稍后处理"，事件重试；连续失败告警 |
| 附件下载失败 | 重试 3 次；失败则在工单中记录"附件获取失败"，并由调度 Agent 请上报人重发或用上传链接 |
| 压缩包超限（解压后 > 2GB / 文件数 > 10000 / 压缩比 > 100） | 拒绝展开，标记 rejected |
| dws 授权过期 | 渠道告警；降级为仅 @ 模式（只处理机器人收到的消息） |
| 机器人断连 | 自动重连；超过 5 分钟告警 |
| 沙箱启动失败 | 重试；失败则工单 Agent 以"无沙箱模式"运行（只用主机侧只读工具）并记录 |
| 进程重启 | 未完成的运行标记为 interrupted，按收件箱重新投递恢复 |
