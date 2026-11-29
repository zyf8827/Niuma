# IM 多账号接入与可靠投递实施方案

本方案展开[架构评估第 1–4 项](架构可扩展性评估.md)，以提交 `795bf87` 为代码基线。目标是在单进程部署中让一个 Project 配置多个独立钉钉 Bot，支持确定的消息归属和原账号回信，并让 PostgreSQL 部署可以在进程重启后继续处理已确认受理的消息。钉钉、飞书和企业微信分别走各自的平台适配器。

按阶段 A–D 实施。A 和 B 可以分开开发，须一起开放多 Bot 配置。C 拆出平台边界，D 替换消息受理和实际发送路径。所有阶段保留现有工单状态机、证据校验和沙箱策略。调度角色负责面向用户的 AI 内容，工单 Agent 提交业务结果，人工代发走已鉴权的独立入口。

## 1. 施工前定位

| 改造面 | 当前入口及需要覆盖的调用方 |
| --- | --- |
| 配置与连接 | [server.go](../internal/api/server.go) 的项目配置、系统配置及 HTTP 回调；[dingtalk_stream.go](../internal/api/dingtalk_stream.go) 的 Client、Runner、共享入口归属和状态；[dws_manage.go](../internal/api/dws_manage.go) 的 dws 授权与群管理 |
| 消息归属 | [dingtalk_wiring.go](../internal/api/dingtalk_wiring.go) 的窗口、去重、合并等待、候选查询、建单后拉取、附件和自发回环；[dws.go](../internal/channel/dingtalk/dws.go) 的推拉合并；[quick_answer.go](../internal/agents/dispatcher/quick_answer.go) 的问答反馈 |
| 工单与回复 | [调度工具](../internal/agents/dispatcher/agent.go) 的建单、补充、查询、关闭、升级、回复及默认回复；[工单工具](../internal/agents/ticketagent/agent.go) 的结论、追问、缺陷等状态写入；[工单 Worker](../internal/api/ticket_worker.go) 的状态后置通知；[人工代发与钉钉出站](../internal/api/dingtalk_wiring.go) 的卡片、Markdown、OpenAPI 与 dws 分支 |
| 持久化与前端 | [Store 接口](../internal/store/store.go)、内存和 PostgreSQL 实现、[启动接线](../cmd/niuma/main.go)、[前端领域类型](../web/src/types/domain.ts)、[API client](../web/src/api/client.ts)、[项目 IM 接入页](../web/src/components/ProjectIMAccounts.tsx)、工单人工代发页面与[项目运行拓扑](../internal/api/agent_runtime.go) |

实现前读[开发约定](agents/开发约定.md)、[数据库迁移](agents/数据库迁移.md)、[工单与业务 Agent](agents/工单与业务Agent.md)及[API 与 Web](agents/API与Web.md)。修改 Harness 工具或推理循环前读 [Agent Harness](agents/Agent-Harness.md)。

## 2. 阶段 A · 账号、配置与连接生命周期

### 2.1 持久化模型

| 表 | 字段与约束 |
| --- | --- |
| `im_accounts` | `id`（`ima_` ULID）、`platform`、可空 `project_id`、`name`、`enabled`、`mode`（`http`、`stream`、`pull`）、`external_key`、`robot_code`、`revision`、`created_at`、`updated_at`。`project_id` 为空表示系统共享。非空 `external_key` 按平台及规范化值唯一，包括停用账号。钉钉沿用 trim 和大小写不敏感的冲突校验。平台、项目归属和外部身份在创建后固定，换 Bot 建新账号。 |
| `im_account_credentials` | `account_id` 主键、当前 `app_secret`。凭证不放在项目 JSON 或 API 响应 DTO，按需读取，只交给宿主平台客户端。系统 dws 凭证沿用现有宿主配置目录。 |
| `im_group_bindings` | `project_id`、`account_id`、`conversation_id`、`name`、`enabled`、`trigger_mode`、`trigger_keywords`、`poll_enabled`。以项目、账号、会话联合唯一。保存时事务校验账号归属、群归属和轮询配置。钉钉同一个群只能归一个项目，可在该项目绑定多个账号。一个群最多启用一条轮询绑定。 |

支持独立钉钉企业应用 HTTP 或 Stream、飞书企业应用 HTTP 和企业微信自建应用 HTTP。每个账号固定归属一个项目。启用前填写该平台需要的凭证。停用保留账号和工单来源，停止连接、接收和发送。

项目配置变更时按账号 ID 对运行中的连接做增量对账。配置已保存但连接失败时保留配置，状态显示可读的失败类别，由现有重连机制恢复。管理 API 返回 `has_app_secret`，日志、连接状态、调试记录和 SSE 使用脱敏 DTO。回调由 URL 指定账号并用其凭证验签，Stream 使用建连账号。报文 `robotCode` 如与该账号已配置值冲突则拒绝，报文里的账号、自报项目或群标题均不能决定路由。

### 2.2 API 和前端

以下新增管理路由均沿用系统超级管理员授权。项目路由先校验账号或绑定属于路径项目。更新采用 `revision` 比较，冲突返回 409。密钥字段缺省保留，提供非空值才替换。

| API | 契约 |
| --- | --- |
| `GET/POST /api/v1/projects/{id}/im/accounts` | 查询项目账号及该项目可绑定的系统账号，创建项目账号。列表含配置摘要、连接状态和回调 URL。创建返回 201。共享账号凭证只在系统入口设置。 |
| `PATCH /api/v1/projects/{id}/im/accounts/{account_id}` | 修改显示名、连接模式、密钥和启停。请求含当前 `revision`。 |
| `GET/PUT /api/v1/projects/{id}/im/group-bindings` | 按项目查询或整体替换该项目的群绑定，响应含 `items` 和 `revision`。PUT 提交同样字段。项目表增加 `im_bindings_revision`，用项目行串行化配置事务。跨项目群归属用 `im_group_routes(platform, conversation_id, project_id)` 的平台、会话联合主键保障。同事务更新绑定和归属，修订号加一。 |
| `POST /api/v1/webhooks/dingtalk/accounts/{account_id}` | 账号专属 HTTP 回调。未知、停用或模式不符返回 404，验签失败 401，格式非法 400。阶段 D 启用后合法消息按 §6.2 确认。 |
| 原项目钉钉入口 | 平台切换到独立账号回调，状态在项目运行拓扑查看，调试由账号表单进入。 |

系统设置提供 dws 的设备授权。一个独立钉钉账号可以为绑定群启用 dws 上下文轮询。项目 IM 设置为各 Bot 提供独立表单、回调地址、连接状态和调试。

## 3. 阶段 B · 归属、会话隔离与回信

### 3.1 统一作用域

定义内部值类型 `ConversationRef{ProjectID, Platform, AccountID, Kind, ConversationID, PeerID}`。群聊 `PeerID` 为空，单聊为规范化发送人 ID 且必填。按结构化字段比较，在 SQL 中作为独立列，在字符串键场景用带版本的结构化编码或其摘要，避免平台 ID 自带分隔符导致碰撞。入站事件身份为会话作用域加 `PlatformMsgID`。适配器提供平台原始 ID 并规范化，应用层通过连接和绑定解析 Project 与 Account。

在 `tickets` 增加可空 `source_account_id`，复用 `source_channel`、`conversation_type`、`conversation_id` 和 `reporter_id` 表示完整来源。新增 IM 建单必须写全。活跃候选查询按作用域过滤并使用部分索引；群允许多人补充，私聊要求上报人精确相等。`qa_records` 补来源平台、账号及会话类型；引用反馈和发送人最近一轮查询均使用该作用域。匹配前端公开页字段时复用现有公开视图白名单，内部来源字段只供授权管理面读取。

逐个改造以下键和调用方：

- 会话窗口、合并计时器、Webhook 缓存、自发指纹、推拉去重、首次轮询水位、引用匹配、建单后 dws 同步都使用会话作用域。Webhook 有账号、会话与有效期三重校验。
- `buildConversationCandidates` 直接从 Store 获取对应范围的活跃工单。调度侧 `query_ticket`、`append_to_ticket`、`close_ticket`、`escalate_ticket` 和 `reply` 根据宿主提供的作用域再次校验，模型给出的工单 ID 无法扩大会话权限。
- `im_message` 时间线事件记录平台、账号、原始消息 ID，`SourceKey` 由会话作用域和消息 ID 组成。该键仍只防止单张工单内重复关联，跨工单重复建单由 §6.3 的事务约束负责。
- 工单自动回复、人工代发、附件下载从工单或消息来源恢复账号。单聊目的用户取工单上报人。回复中提及的人来自当前已确认会话成员或工单参与者，单聊去除提及。

### 3.2 群路由与抢占规则

| 入站场景 | 受理规则 |
| --- | --- |
| 项目专属账号私聊 | 固定归该项目，以对端隔离。 |
| 单账号群 | 群消息须绑定到接收 Bot。主动 @ 或命中当前会话的有效引用时受理，其他消息保留在上下文中。钉钉可为绑定群开启 dws 上下文轮询。 |
| 多 Bot 同群 | 只有明确 @ 本账号的机器人回调，或在本账号已归属工单的明确引用回复，能触发有副作用的处理。dws 和无 @ 普通消息只补充回溯窗口。保存绑定时，多账号群的触发模式仅允许 `mention`。 |
| 同一群消息同时 @ 两个 Bot | 对符合条件的路由，按平台、项目、群、原始消息 ID 原子抢占一个处理拥有者。首个持久化成功的账号获胜。另一账号可计入接收统计，不能派发、建单或回信。重试仍用原拥有者。 |
| 同账号 push/pull 重复 | 归入同一入站记录。允许合并附件句柄和从 bot 回调补齐 @/引用信息；已产生业务副作用后只补上下文，不再次触发。 |

阶段 A+B 先在进程内原子抢占，阶段 D 用数据库 `im_group_claims` 唯一键替换。跨 Bot 去重依赖平台对同一群消息提供可比较的原始消息 ID。上线前用同群双 Bot 的真实回调验证；若 ID 按机器人变化，先限制同群单启用账号，仍可让同一个项目多个 Bot 服务不同群。`dws` 拉取独立验证与回调 ID 是否一致。无法确认配对的记录只提供回溯上下文。该约束优先避免因观察到同一条消息而重复建单。

### 3.3 回信身份

`sessionWebhook → 企业应用 OpenAPI` 仅在同一账号与同一会话范围内尝试。发送失败按 §6.4 判定能否回退。dws 只对系统 dws 身份发送群消息，不能作为专属 Bot 的出站兜底。禁用、未确认来源或无可用传输时返回明确原因，保留工单和待处理记录。用 dws 拉取只代表读取身份，工单的发送身份由群绑定决定。

## 4. 阶段 C · 抽出渠道与工单调度边界

`internal/channel` 定义规范化的消息、作用域、出站意图和回执，不依赖 HTTP、Store 和具体平台。钉钉适配器继续放 `internal/channel/dingtalk`，负责 HTTP 报文解析与验签、Stream、dws、附件下载、格式转换与错误分类。API 层装配账号与适配器，并负责 HTTP 响应和权限。应用层先在 `internal/api` 拆独立 service 文件，接收规范化消息，以既有 `conversation.Evaluate` 和调度 Agent 完成判断。后续新平台应通过同一入口提交消息。

| 契约 | 参数与职责 |
| --- | --- |
| `AcceptInbound(ctx, envelope) → result` | 包含经过验证的账号、来源类型、消息、接收时间、临时传输元数据。应用层解析项目、校验作用域并受理。HTTP、Stream、poll 使用同一入口。 |
| `DispatchInbound(ctx, accepted)` | 只接收已确定作用域的消息，负责窗口、归属、等待合并和调度。接收窗口由宿主构造，模型不可写路由和时钟。 |
| `QueueReply(ctx, intent) → intentID` | 由调度或授权人工入口构造。意图包含 `ConversationRef`、可选工单/问答 ID、发言角色、类型、标题、内容、提及、业务幂等键。账号与目标从宿主注入，模型只提出内容及当前会话允许的工单引用。 |
| `Send(ctx, target, rendered) → receipt, disposition` | 平台适配器按能力发送，返回实际传输方式、可引用消息 ID、或仅用于查询的回执键，以及明确的失败分类。传输无法引用时回执键不得伪装成消息 ID。 |
| `FetchAttachment(ctx, ref, dest)` | 账号和附件来源必须匹配，使用现有本机文件安全约束。附件仅在安全路径落盘。失败时保留消息与可见错误，调用方不能用未下载的占位符当证据。 |

生产入口使用带会话作用域的回复契约。卡片能力不足时用 Markdown 或纯文本，并保留已审核建议与工单链接。所有实际传输复用一个发送出口，含结论卡片和人工代发。去掉把 `nil` 工单传给 Guard 以发送转人工通知的旧分支，`escalated`、`human_handling` 及任何 `handling_mode=human` 的工单均跳过面向用户的 AI 回复，内部协助和升级通知按原业务处理。人工代发只在鉴权后的宿主路径标记人工，仍须校验账号和目标。

先用现有钉钉适配器通过正常流程，再挂一个只支持纯文本的测试适配器，覆盖单聊建单、群聊补充、等待信息、原账号回信与接管后静默。保留钉钉特有提示和名词所在的渲染边界，将调度 prompt 的触发语义改用平台无关的私聊、点名、上下文及静默追补。

## 5. 阶段 D · 持久化记录与状态

下面的事务边界和状态契约适用于 PostgreSQL 与 MemoryStore。内存模式用于测试和开发，重启时内存记录会清空。使用同一二进制内的调度器，其循环调用 Store，按会话保序，跨会话有限并发。当前工单 Agent 的并发配额照旧。

| 表 | 首期必需字段与约束 |
| --- | --- |
| `im_inbox` | `id`（`imi_`）、会话作用域全部字段、`platform_message_id`、`payload`（规范化 JSON）、`source_mask`、触发信息、`first_seen_at`、`ready_at`、`state`、`attempts`、`next_attempt_at`、`lease_token`、`lease_until`、`batch_id`、`last_error_code`、`finished_at`。完整作用域和消息 ID 联合唯一。可运行状态按可见时间索引。 |
| `im_group_claims` | `project_id, platform, conversation_id, platform_message_id` 主键，`account_id` 为受理拥有者。仅有资格派发的消息抢占，和写 inbox 同事务。 |
| `im_inbox_batches` | `id`（`imb_`）、会话作用域、`trigger_inbox_id`、`state`、`next_attempt_at`、`lease_token`、`lease_until`、`effect_kind`、`effect_ticket_id`、`effect_event_id`。一次运行固定选中的消息和触发消息，续跑沿用这组成员。任一会话最多一个未完成运行。 |
| `im_poll_cursors` | `project_id, account_id, conversation_id` 主键，保存 `initialized_at` 与最近完整提交的 `sent_at, platform_message_id`。拉取有重叠，已受理身份以 inbox 唯一键为准。 |
| `im_outbox` | `id`（`imo_`）、唯一 `effect_key`、完整目的作用域、可空 `ticket_id, qa_record_id`、`actor_kind`、人工操作者 ID、`kind`、`content`、`state`、`expected_status`、`state_event_id`、`attempts`、`next_attempt_at`、`lease_token`、`lease_until`、`expires_at`、`last_error_code`、`receipt`、`created_at, finished_at`。每个未决目的会话按创建顺序认领，时间相同按 ID。 |

`state`、发送类型等用 Go 字符串枚举和 SQL CHECK。短期下载句柄单独用私有字段保存，读取时校验有效性，处理结束后清除。会话 Webhook 只保存在按账号隔离的短期内存缓存，重启后由 OpenAPI 补位，缺少可用原账号时投递记录显示失败。持久化的入站消息不含原始签名、token 或 Webhook URL。结论正文和附件元数据继续服从现有产品的数据访问范围。

Inbox 初始状态可为 `pending`、`context_only` 或 `ignored`。合并到运行批次后置为 `batched`，批次结束后置为 `done` 或 `failed`。只有未产生副作用且未加入批次的记录，才可以因可信 push 补齐明确点名或引用而从 `context_only` 提升为 `pending`。多 Bot 同群的非拥有者保留为仅上下文，历史初始化和确认属于本账号的回环消息均不得提升。数据库以非空统一占位表示群聊的空 `peer_id`，避免 PostgreSQL 唯一键把 NULL 当成不同值。

### 5.1 Store 接口的事务职责

| 操作 | 事务内必须完成 |
| --- | --- |
| `AcceptIMInbound` | 幂等写入或丰富 inbox，必要时抢占同群跨 Bot 的所有者。重复调用返回已有记录和是否可派发。 |
| `ClaimIMBatch / FinishIMBatch` | 认领或恢复相同批次，验证租约并标完成、待重试或失败；原子更新其成员的处理结果。重试保留已提交的副作用记录。 |
| `CommitIMEffect` | 校验批次租约，再复用既有 Store 的 revision、状态写入、时间线事件与请求幂等逻辑，提交工单新建或更新、批次主动作结果、可确定的回复意图。模型调用和网络 I/O 在事务外。 |
| `QueueIMOutbound / ClaimIMOutbound / FinishIMOutbound` | 按动作键插入；事务认领、根据状态检查决定可发或取消；记录回执和最终状态。若为人工代发，确认成功与 `human_relay_sent` 时间线同事务。已发问答的 `delivered`、`answer_message_id` 与发送回执同事务更新。 |

落地时将 `CreateTicket`、`UpdateTicket`、`CommitTicketWrite` 的底层事务段抽成可复用路径，关联 outbox 仅通过显式参数传入。Model 或 Store 之外的调用方仍使用既有入口。对账和续跑从 Store 读已提交的记录，避免维持另一份进程内业务事实。

启动时在现有 scheduler 注册 `im_dispatch` 和 `im_delivery`，默认每秒扫描一次。每次只认领有空余执行槽位的会话，释放槽位前完成或释放租约。消费使用独立于 HTTP 请求的进程上下文。发送默认超时 15 秒，租约至少覆盖发送超时加 15 秒。停机时停止认领并等待在途任务，剩余租约由下次启动恢复。

## 6. 阶段 D · 处理、重试与发送协议

### 6.1 迁移副作用入口

| 当前路径 | 改造后的提交点 |
| --- | --- |
| 调度建单确认、窗口初始资料、QA 转单 | 建单、时间线、批次主动作和确认意图同事务。附件下载另行处理，按工单与消息+附件标识幂等，建单确认不用等附件。 |
| 静默补单、调度补充、关闭、升级 | 批次主动作和工单/事件同事务。需要固定文案时同事务写待发意图；转人工时取消该工单排队的 AI 回复。 |
| 调度一般回复、QA 答复与默认回复 | 统一使用每批次一个 `reply` 动作键。写入回复意图和结束批次同事务。问答记录显示排队状态，实际收到平台成功回执后才标记 `delivered`。若重复调用，返回已有意图 ID。 |
| 工单 Agent 转为已答复、确认缺陷或等待补充 | 对照 `ticketagent/agent.go` 实际执行 `ticket.Transition` 的工具，在状态与时间线提交处写入语义通知。通知绑定该状态事件 ID，保存供调度发送层渲染的已审核用户建议或追问。删去 Worker 在状态提交后单独直接发 IM 的调用。 |
| 人工代发 | 原路由接收客户端生成的 `client_request_id`，重复请求复用同一发送记录，不同内容重复用相同键返回 409。排队返回 202 和 `delivery_id`，新增 `GET /api/v1/tickets/{id}/im-deliveries/{delivery_id}`，按工单鉴权。前端展示待发送、已发送、已取消、失败和结果未知，失败提示不带平台原始响应。 |

### 6.2 收到消息后何时确认

HTTP 验签、解析、归属、持久化成功后返回 200，重复提交仍返回 200，并保留原 `accepted`、`async` 和 `msg_id` 返回字段。临时存储失败返回 503。合法但按规则忽略的消息可写终态并返回成功。Stream 修改 `NewStreamClient` 的 callback 契约，由回调同步返回受理结果，在短超时内完成数据库写入后再发送成功 ACK。系统心跳及无关 topic 沿用协议分支。数据库不可用时走平台支持的失败确认；若没有可用的失败确认，关闭连接且不发成功 ACK。用 Stream 真实环境核对平台对未确认帧的重投行为；运行端的恢复承诺覆盖已持久化的消息。

dws 按群拉取后按时间和平台 ID 稳定排序。先提交消息，再推进对应水位；本批有任一提交失败时保留原水位，下次幂等重读。首次轮询仍只写回溯历史，只有首次水位本身完成持久化，后续轮询才按实时规则触发。有限回看窗口之外的历史按 dws 能力处理。

### 6.3 合并、续跑和幂等

- 按当前会话配置的静默期与最大等待设置 `ready_at`。新消息可延后未认领的同会话待处理组，最晚不超过首条触发消息加最大等待。批次一旦认领，固定成员与触发消息；随后到达的消息进入下一批。作为回溯上下文而未获得受理资格的消息永远不能单独建单或发言。
- 一个会话同一时刻只有一个批次运行。批次主动作最多一个，取值为建单、补充、关闭或转人工，另可生成一条面向用户的回复。明确需要处理的新问题留给下一条触发消息。用 `batch_id` 在提交事务中锁定并检查主动作。若崩溃发生在主动作提交后，续跑直接读取已有工单/事件，按已保存回复或按当前状态处理剩余步骤，跳过重新选择工单和主动作。崩溃发生在提交前可重新运行，重复模型调用可接受。
- 批次合并沿用现有静默窗内的同问题资料归并。若宿主无法确认某条消息已处理，只将当前触发消息标为完成，其他具备触发资格的成员重新排队。可作为上下文但未确认归属的消息保留在窗口，避免合并窗口吞掉第二个独立问题。建单后拉取统一经过 inbox，对已判定属于刚建工单的历史补充沿用静默归档语义，不触发第二次受理通知。
- 建单确认与主动作同事务，消费结束和普通答复同事务。建议动作键用版本化结构编码，例如 `batch + reply`、`ticket + transition_event + notice_kind`、`ticket + actor + client_request_id`。生命周期状态来回切换时，每个状态事件都有独立动作键。
- 复用现有调度运行时限设置。租约必须覆盖运行时限并有完成余量，令牌参与保存/结束条件。可确认的临时处理错误默认在 2 秒、10 秒、30 秒后重试，各阶段采用有界超时；耗尽后进入 `failed`，记录脱敏错误类别供运维检查。进程启动后回收过期租约。窗口读取、归属、模型调用失败不能在数据库中提前标成已处理。

### 6.4 出站状态和并发

`pending → sending → sent | pending | failed | unknown | cancelled`。`sending` 在实际网络调用前提交。下表由平台适配器给出类型化结果。

| 结果 | 行为 |
| --- | --- |
| 平台确认接收 | 标 `sent`，记录传输、可引用 ID 或查询键，更新问答投递或写人工时间线。平台确认接收与用户已读是两个状态。 |
| 明确未受理 | 例如本地发现句柄已过期，或平台明确说明请求未受理。仅在同一身份内选备用传输。临时故障按上述有界退避重试，可识别的限流采用平台提供的等待时间并受消息有效期约束。无路由、停用、不可修复参数错误为 `failed` 或人工接管导致的 `cancelled`。 |
| 无法确认 | 写出请求后的超时、连接断开，或进程崩溃时仍为 `sending`。有被平台明确支持的查询键时先对账，有可靠幂等能力才按同一键补发；钉钉首期无法确认时标 `unknown`，无需平台支持查询才能上线。此状态不自动重发或切传输，可由授权操作人员查看并在平台核实后决定是否另行人工回复。 |

所有 AI 发送前按工单 ID 重读状态、来源账号和 Guard 校验。状态通知还须核对当前状态和触发该通知的最后一次状态迁移事件，避免旧追问排在新结论之后。对每条 outbox 状态更新校验租约；失败记录不输出平台原始响应、请求 URL 或凭证。已进入实际网络调用的消息可能与人工接管同时到达平台。实现时让“进入发送”和“转人工提交”对同一工单互斥：持有工单短锁完成重读及发送许可登记，转人工提交后禁止新发送并取消排队项。许可登记后尚未发起调用应再次检查取消信号；已发起的请求按平台结果记账，测试覆盖该边界。锁仅保护许可和状态边界，网络调用通过可取消上下文和超时限制。无 `ticket_id` 的批次回复若有明确关联的候选工单，由宿主绑定该工单；关联存在歧义时禁止用裸回复绕过人工静默。

## 7. Alpha 部署

1. 使用当前表结构初始化开发库。首个发布版本的完整表结构位于 `00001_init.sql`。
2. 在项目 IM 接入页配置 Bot 和群绑定。HTTP 平台使用账号回调地址，钉钉 Stream 按独立账号启动。
3. 对照平台样本确认同群多 Bot 的消息 ID、群聊与私聊的回信身份，以及飞书无 @ 引用的事件订阅。
4. 机器人调试页查看回调和等待模型配置状态，工单详情查看投递异常。

## 8. 交给执行 Agent 的交付清单

| 任务 | 提交内容 | 验收 |
| --- | --- | --- |
| A · 账号 | 双 Store、迁移、鉴权路由、连接管理、前端账号和群绑定 | 同项目账号 A/B 各自上线；轮换 A 的密钥后 B 不重连；A 的签名不能通过 B 的 URL；旧地址返回 404；响应和日志无密钥。 |
| B · 隔离 | 作用域、索引、调度工具校验、QA/附件/人工代发 | 两个账号同群的可触发消息只建一单；不同群和不同私聊上报人无串单；跨账号输入工单 ID 无法读取或附加；问答反馈不会引用另一个 Bot 的答复；停用原账号不会用另一个账号回信。 |
| C · 适配 | 钉钉与业务拆分、统一发送出口、文本测试适配器 | 同一用例经钉钉和文本适配器都可建单、补充和回复；不支持卡片时交付文本；已转人工的工单，旧结论卡片、默认回复与异步通知都无 AI 外发；技术协助后仍可恢复 AI 排查。 |
| D · 可靠性 | Inbox、批次与 Outbox，事务副作用、后台消费和状态页 | 在 HTTP 200 或 Stream ACK 后进程退出，重启后仍只建一单；同账号 push/pull 与 ACK 重投不重复；中断发生在建单提交后，续跑只发送已有意图；平台已接收但本地未记回执时显示 `unknown`；人工代发重试返回同一记录；发送前转人工会取消队列消息。 |

按已有测试风格用 `httptest`、脚本 LLM 和 MemoryStore 覆盖正常入口。PostgreSQL 集成测试至少验证唯一约束、并发抢占、状态和 outbox 原子提交、租约回收，以及空库初始化。通过故障注入分别覆盖 ACK 后、业务事务提交后、平台接收后、本地写回执前四个边界。联调验证钉钉真实签名、Stream ACK、dws 水位、卡片渲染及跨 Bot 消息 ID。验收命令如下。

```bash
go build ./...
go vet ./...
go test -race ./...
cd web && pnpm exec tsc -b
```

有独立的 pgvector 测试库时，用 `NIUMA_TEST_DATABASE_URL` 运行 PostgreSQL 测试。提交实现时更新[API 与 Web 路由表](agents/API与Web.md)、[代码地图](agents/代码地图.md)和[项目现状与边界](agents/项目现状与边界.md)，记录当阶段真正接线的行为。

账号与回信边界参考 OpenClaw，平台职责参考 Hermes Agent，事务内入队参考 River。方案沿用仓库当前 Go、PostgreSQL 和进程内调度器。[OpenClaw 渠道路由](https://github.com/openclaw/openclaw/blob/main/docs/channels/channel-routing.md) · [Hermes 平台适配器](https://github.com/NousResearch/hermes-agent/blob/main/gateway/platforms/base.py) · [River 事务内入队](https://riverqueue.com/docs/transactional-enqueueing)
