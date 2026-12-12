# 工单与业务 Agent

改 `internal/ticket`、`internal/agents/**`、`internal/conversation`、`internal/notify`、`internal/scheduler` 前必读。运行机理（工具协议、推理循环、证据守卫）见 [Agent Harness](Agent-Harness.md)。Agent 目前的接线状态见[项目现状与边界](项目现状与边界.md)。

## 1. 工单状态机（`ticket/statemachine.go`）

所有状态变更必须经过 `ticket.Transition`，不要在别处直接给 `tk.Status` 赋值。

| 当前状态 | 允许迁往 |
| --- | --- |
| `investigating` | `waiting_info`、`waiting_tech_assist`、`confirmed_issue`、`answered`、`escalated`、`human_handling`、`closed` |
| `waiting_info` | `investigating`、`escalated`、`human_handling`、`closed` |
| `waiting_tech_assist` | `investigating`、`escalated`、`human_handling`、`closed` |
| `confirmed_issue` | `investigating`（协作补充）、`closed`、`escalated`、`human_handling` |
| `answered` | `closed`、`investigating`、`escalated`、`human_handling` |
| `escalated` | `human_handling`、`closed`、`investigating` |
| `human_handling` | `closed`、`investigating` |
| `closed` | `investigating`、`human_handling` |

`Transition` 的副作用：

- 进入 `escalated` 或 `human_handling`：`handling_mode` 立即置为 `human`（转人工即静默）。
- 进入 `waiting_tech_assist`：`handling_mode` 置为 `ai`（技术协助不算转人工）。
- 进入 `answered` 记录 `answered_at`；进入 `closed` 记录 `closed_at`。
- 回到 `investigating`：`handling_mode` 置回 `ai`；从 `closed` 重开时 `reopened_count+1`。

辅助函数：

| 函数 | 用途 |
| --- | --- |
| `ApplyTechAssistReply` | 技术协助回复：`waiting_tech_assist → investigating`；已经是 `investigating` 则只刷新活动时间（允许主动补充）；人工模式下拒绝 |
| `ApplyCollaboration` | Web 协作补充。人工模式保留原状态与静默，AI 模式进入排查，已关闭工单拒绝提交 |
| `MarkConfirmedIssueFixed` | 填写 `fixed_version` 后关闭已确认缺陷；`fixed_version` 必填 |
| `ShouldAutoClose` | 只对 `answered` 且超过阈值的工单返回 true；`confirmed_issue` 不会自动关闭 |

与设计意图有出入的现状，改动前先知道：

- 根 `README.md` 的状态图用的是 `open`、`waiting_user` 这类名称，与代码常量不一致，以上表为准。
- 关闭前须有人工结论或带证据的 AI 结论。标记修复以修复版本作为结果。等待补充超时以「未解决」归档。自动归档已答复工单前核对已有结论。
- 从 `closed` 重开到 `human_handling` 时同样 `reopened_count+1`。
- 人工「标记已解决」复用已有处理结论或同时填写人工结论，将工单以 `resolved` 结案。人工关闭、自动归档、未解决或等待补充超时的已关闭工单可以更正为已解决，保留原关闭时间。已确认缺陷继续走「标记已修复」流程，已解决原单可作为 Agent 复用结论的目标。人工关联只需选择同项目工单，关联不改变工单状态。
- 提问人在原单聊或群内主动 @ 机器人明确确认已解决时，调度可将唯一匹配的 `answered` / AI 工单以 `reporter_confirmed` 结案。多张候选单必须用工单号消歧。
- 等待补充可按项目配置超时关单。技术协助在项目配置为 `escalate` 时超时转人工。

## 2. 工单 Agent（`agents/ticketagent`）

`Orchestrator.RunOnce(ctx, prj, tk, profileName, trigger, userPrompt, env)` 一次运行：

1. 工单处于人工模式直接拒绝（`ticket.ErrAlreadyHumanMode`）。
2. 建 `agent_runs` 记录（`role=ticket`），把 `ProjectID / TicketID / AgentID` 写进 `tool.Env`。
3. 调 `runtime.Runner.Run`，事件经 `OnEvent` 写入 `agent_events` 并发布给 SSE。
4. 结束后回填停止原因、token 数与状态（`completed`、`failed` 或 `cancelled`）。

系统提示词依次是：角色与三条铁律 → Project 档案（`profile_md`）→ 工单 Agent 的私有记忆 `MEMORY.md` → 项目附加指令（`ticket_agent.extra_prompt`）。

使用咨询（如「扫码激活入口在哪」）和报障一样建单，由工单 Agent 处理：先用 `kb_search` / `kb_read` 查项目知识库的 FAQ 或操作说明，核对适用条件后基于原文给出操作建议并以知识库条目为证据提交结论（`issue_kind=none`，迁往 `answered`）；缺少关键信息时用 `request_info` 在单内追问（迁往 `waiting_info`）。答复与追问经 IM 投递队列（`im_outbox`）发回原会话。

工单执行器每轮在系统提示词末尾附上代码库清单，列出项目当前配置的仓库、分支、工作树实际检出的提交（生产分支最新提交，不是建单时的快照）、容器目录、仓库职责说明（`Description`）及可用的根目录 `AGENTS.md` 路径。会话检查点通过 `prompt_version` 控制系统提示词升级刷新。需要源码核验时，先选相关仓库并用 `read` 查看该仓库的导览。上下文已有相关内容时直接复用，长文档可分段。没有导览的已挂载仓库可直接查源码。导览用于定位代码与选择核验思路，工单流程、安全与证据要求由 NiuMa 定义。清单在续跑与上下文压缩后仍可用，导览正文按工具结果进入会话。

Web 建单、重开、交回 AI 和补充材料会将工单变化及相应的时间线任务同时持久化。调度器每秒按系统 `sandbox.max_global_concurrent_agents`（缺省 5）补位启动工单 Agent，同一项目同时不超过 `ticket_agent.max_concurrent`（缺省 3）。每轮工单排查固定 20 分钟。步数和 token 用于诊断及用量统计。认领后的租约为排查、交接和收尾留出时间。同工单按顺序认领，旧租约不能确认后来重领的任务。重启后通过工单会话检查点续接，首次运行载入最近 20 条历史时间线。

工单 Agent 先从原话和附件判断排查对象。指代、入口或诉求影响排查方向时，先做最小核对，再用 `request_info` 一次问清 1–3 个关键问题。用户补充后唤醒排查。

排查达到 20 分钟、连续两次未调用终结工具（`missing_outcome`）或发生非取消运行错误时，worker 统一独立运行一轮最长 2 分钟的交接并转人工（`escalated`），保留已核查事实与未验证缺口，不留下卡在 `investigating` 的僵尸单。输入覆盖原始材料和历次保留的工单 Agent 执行记录，长输出按模型窗口节选。交接不挂载工具。工单详情在答复上方展示阶段性结论、待核对事项和接手动作，时间线另可展开查看现象、排查步骤和关键证据。模型失败时，从执行记录提取检查项并保存接手提示。交接与 `escalated` 状态同事务保存，转人工后停止 AI 回复。

已入队的 Web 补充、技术协助回复、IM 补充和 DWS 关联材料统一使用 Steering。排查运行中，worker 在模型和工具批次之间读取该工单的待处理材料。发现材料后，等待 250 毫秒无新增或最多 1 秒，再按时间线顺序将等待中的材料合成一条上下文，交给现有运行。当前没有运行时按租约唤醒，并用同样的方式合并补充。补充事务产生的版本变化可以随材料一起交接，其它版本变化仍由守卫拦截。人工处理期间的补充只记到时间线。显式交回 AI 时，worker 把这期间的补充和统计送入会话。

工具集（`BuildToolset`）包含下面的内置工具（Web 工单执行器还会按条件额外装入沙箱文件工具、外部知识源与多模态工具）：

| 工具 | 权限 | 让出 | 行为 |
| --- | --- | --- | --- |
| `kb_search` | 只读 | 否 | 检索公共知识库，默认排除 `deprecated` |
| `kb_read` | 只读 | 否 | 按项目内的相对路径或 `/readonly/kb/` 下的挂载路径读完整条目 |
| `ticket_search` | 只读 | 否 | 按字面关键词检索本项目其他已关闭工单，排除当前工单。默认 5 条、最多 10 条；编号、标题、摘要、结论和解决版本按字段截断。有人工结论时返回人工结论，否则返回 AI 结论摘要。不返回上报人联系方式、完整运行和私有技术材料。结果只是排查线索，不能当作结论证据。similar_resolved 模式按现象和标题排序，仅查同项目已解决原单 |
| `ticket_note` | 改工单 | 否 | 写 `agent_note` 事件到时间线 |
| `report_finding` | 改工单 | 否 | 提交有本单证据的阶段性发现。调度角色改写后更新公开研判，接管后停止旧提案 |
| `update_summary` | 改工单 | 否 | 更新工单摘要并写 `summary_updated` 事件到时间线 |
| `request_info` | 改工单 | 是 | 迁往 `waiting_info`，写 `agent_report` 事件 |
| `request_tech_assist` | 改工单 | 是 | 迁往 `waiting_tech_assist`，把问题写进 `tech_assist_prompt`，写 `tech_assist_requested` 事件 |
| `submit_conclusion` | 改工单 | 是 | 提交标准化问题现象、提问人答复、排查结论、待确认项和可核对证据，并通过证据守卫；`issue_kind` 为 `bug` / `enhancement` 迁往 `confirmed_issue`，否则迁往 `answered`；写 `conclusion_set` 事件 |
| `request_escalation` | 改工单 | 是 | 迁往 `escalated`（随即锁定人工模式），写 `agent_report` 事件 |
| `dismiss_unrelated_supplement` | 改工单 | 条件让出 | 核验后确认新增补充材料发错工单或与本单完全无关时，写 `supplement_dismissed` 事件（公开页与后续历史隐藏该补充）；若记录了 `prev_status`（如 `waiting_info`、`answered`、`confirmed_issue`）则无副作用恢复原状态并回滚会话检查点，否则继续原排查 |

注意：

- 工单 Agent 仅返回普通文本时，Harness 提醒它用工具提交结论或明确后续动作。再次仅返回文本时记录未提交结论，工单保留待排查状态。
- 终结工具都只改状态与时间线，**不调用通知服务**，也不会让调度 Agent 发言；`dismiss_unrelated_supplement` 恢复原状态时同样不重复发送追问或结论消息，保留原计时起点。
- 终结工具直接调 `ticket.Transition`，状态机不允许的迁移会以工具错误的形式返回给模型（例如工单还在 `waiting_info` 时直接 `submit_conclusion`）。
- `submit_conclusion` 已暴露 `category`、`verified_facts`、`affected_scope`、`solution_tech` 等结构化字段，仅在模型显式传入非空 `category` 时更新工单分类。
- `profileName`（已解析的模型档位）与证据校验钩子由调用方负责传入；Web 工单 worker 从系统解析档位，并核对结论证据的引用来源及原文（`media` 证据若存在工作区受控识别原文，还会校对摘录内容）。
- `ticket_search` 的命中只作为排查线索，不能当作 `submit_conclusion` 的证据。Web 工单 worker 的结论证据白名单仍只有知识库条目和当前工单的技术协助回复。

## 3. 调度 Agent（`agents/dispatcher`）

每个项目一份配置，没有常驻长会话。`@` 或单聊进来时现拼一轮：角色约束、会话类型（单聊隔离 / 群聊多人同问题归并）、Project 档案、本角色私有记忆、本会话未关闭工单（含相关讨论人）、回溯窗口（含发送人 ID）。所有 IM 回复进入原账号的发送队列，并在发送前过 `OutboundGuard`。钉钉群回复可 @ 工单相关讨论人，单聊回复发给原会话用户。

私聊或群聊主动 `@` 机器人时，闲聊、测试和职责询问使用 `reply_duty`，系统使用独立的对话模型档位生成简短回复，留空时沿用调度模型。对话请求只带当前消息和当前项目档案（长档案最多 6000 字），不挂载工具。内容限于问候、能力介绍、当前项目的支持范围和反馈指引。对外助手身份使用项目名称加「技术支持助手」。生成失败或输出未通过检查时使用同一身份的默认说明。询问已有工单进展时调用 `query_ticket`，系统读取原单状态后回复，无需唤醒工单 Agent。显式触发只有确认关联人工工单时才允许 `ignore_message` 静默结束。

调度只判断两件事：消息是否涉及已有工单、是否为业务诉求。进度查询和补充材料走原单；与已有工单无关的业务诉求一律建单，不区分使用咨询（如「扫码激活入口在哪」）、异常上报还是需求反馈。调度没有知识库工具，不直接回答产品操作问题，也不在建单前追问，答复由工单 Agent 给出。提问原话经 `symptom_text` 写入问题描述，同一事项的前序文字与附件消息经 `context_message_ids` 一并归入工单。代价是简单咨询也会占用工单和排查额度。

项目详情「Agent 设置 → 调度 Agent」写入 `agent_config.dispatcher`，缺省由 `DispatcherConfig.Resolved` 补上：

| 字段 | 默认 | 作用 |
| --- | --- | --- |
| `lookback_minutes` / `lookback_max_messages` | 60 分钟 / 200 条 | 回溯窗口，先按时间丢掉更早的消息，再保留最新若干条 |
| `max_steps_per_run` / `max_tokens_per_run` / `max_seconds_per_run` | 16 步 / 20 万 token / 180 秒 | 单次运行预算 |

项目专属调度规则在「角色记忆 → 调度 Agent」的人工置顶规则（Pinned）中维护。

工具包括 `create_ticket`、`append_to_ticket`、`query_ticket`、`escalate_ticket`、`close_ticket`、`ignore_message`、`reply_duty`、`clarify_pending_material`、`discard_pending_material` 和 `reassign_ticket_messages`。每轮执行第一个有效处置动作。系统生成回执和进度，职责说明由独立的受限对话请求生成。调度主循环的自由文本只留在运行记录。没有有效动作时，先在本轮要求模型改用工具，仍未完成则走入站队列的重试。未配置调度模型档位或供应商凭证时，消息保留待处理，配置补齐后重试。

- 单聊或主动 `@` 触发下的纯附件消息（无文本、无引用）入队时采用 12 秒滑动防抖窗口；同发送人后续连发附件会刷新窗口，后续文字消息到达则立即唤醒并将前序纯附件合并为 `context_only` 上下文，由同一轮调度一并处理。关联打分对纯附件不硬锁 `LinkedTicketID`，对显式「新工单 / 新问题」诉求优先退回 `unattributed` 走建单。
- 防抖后仍为纯附件且无法高置信归并时，调度调用 `clarify_pending_material` 将材料记为 `pending_clarification`（不写入任何工单）并简短反问用户确认归属或现象；用户随后确认补充/建单时通过 `context_message_ids` 一并消费暂挂材料，说明发错时调用 `discard_pending_material` 清理。
- 事后澄清误归并时，调度可调用 `reassign_ticket_messages`（或在 `create_ticket` 时传入 `reclaim_from_ticket_id`）将消息与已下载附件从原工单撤回或迁往目标工单；原工单仍处于 AI 排查且无后续新进展时，自动安全恢复 `prev_status`、递增版本号中止在跑排查并恢复预备份会话。
- 建单与显式补单的确认消息和工单变更同事务写入，发送确认后记录回执。人工模式的补充保持静默。群聊无 @ 的精确引用可静默补充到原工单。补充材料进入等待补充的工单后，工单恢复为排查中（`im_message` 记录 `prev_status`）。
- 建单时一并归入的会话消息（触发消息与上下文消息）按实际发送时间写入时间线，按对话先后排在受理之前；建单之后归入的补充仍按入单时间记录，因为工单 Agent 按时间线位置读取新增材料。公开工单页把受理当秒及更早的用户材料视为提问本身，不显示为「已收到补充」。
- IM 工单的等待补充及已答复自动关单按当前追问或结论的确认发送时间计时。平台拒发或发送结果未知时工单保留，详情页显示投递异常。

优先级只有 P1–P4，标准写在 `domain.PriorityStandard`，调度提示词和 `create_ticket` 的参数都用这一份。P1 是生产不可用或错误正在扩散，P2 是核心功能受损但有临时绕过，P3 是个别功能异常且主流程还能用，P4 是体验、咨询或可排期的改进。空值、`medium` 这类自由文本和无法识别的值都记成 P3。

收件箱按独立账号和会话串行领取。钉钉账号可启用 DWS 定时拉取，每轮最多拉取群里最近 200 条消息。调度回溯条数独立配置，已有项目已保存的值继续生效。

### DWS 消息关联 Agent

DWS 拉取的消息先进入同项目、同 Bot、同群的上下文。关联任务每 10 秒检查一次收件箱。工单候选是最近 4 小时有群内互动、仍由 AI 处理且处于排查、等待补充或等待技术协助状态的工单。唯一命中的工单号或引用可以关联更早的活跃工单。

有候选时按群批量判断文本及附件。每条消息只允许匹配一个候选，高置信且有依据时才入队。候选变化时可以复查暂未归属的消息，这也覆盖先发文件后 @、或消息入库时任务仍在创建的情况。关联 Agent 使用项目或系统配置的 `dws_correlation` 模型档位，按常规规则继承。它只判断归属，统一由入站队列处理结果。

工单补充静默入单并尝试下载附件，等待技术协助的工单维持原状态。普通闲聊与无法唯一归属的消息保留在上下文。

受理线索与重复问题自动合并仍未做。

### 出站守卫（`channel.OutboundGuard`）

所有 AI 生成的 IM 回复发送前都要过 `Check(ticket, content, isHumanManualRelay)`：

1. 工单处于人工模式，或状态为 `escalated` / `human_handling`：拒绝（`ErrHumanModeSilenced`）。`isHumanManualRelay=true` 表示人工代发，豁免全部检查。
2. 内容命中技术泄露特征：拒绝（`ErrTechnicalLeakage`）。特征是三类正则：SQL 语句、堆栈与常见异常（`goroutine N`、`NullPointerException`、`Traceback`、`at Foo(Bar.java:12)`）、带行号的源码路径（`(src|internal|pkg|cmd)/.../*.go:123`）。

守卫只做正则匹配，不是语义审查。新增对外发言路径必须复用它，不要另写一套。

## 4. 总结 Agent（`agents/curator`）

- `CurateTicket`：对已关闭工单（跳过 `quick` 与 `invalid`）检索 5 条相似知识，把**全文**交给模型（单篇超过 6000 字符时截断并注明），让模型输出 `ADD / UPDATE / DELETE / NOOP` 动作数组，逐条写知识库。每个动作各产生一次 Git 提交，提交信息带来源工单号。系统提示词由三部分组成：固定规则（输出格式、合并纪律、新条目的 `id` 写法、`author` 与 `updated_at`）、`agents/kbspec` 的知识库条目规范、curator 角色的私有记忆（Pinned 与 Learned 都有内容时才注入）。项目专属的沉淀规则维护在这份记忆里，通用写法不必重复，见[知识库结构规范](知识库结构规范.md)。
- `ReflectRoleMemory`：按角色读取 `MEMORY.md`，用有证据的工单样本评估是否有可复用的新经验。新增或有依据的修正经 `memory.SaveReflection` 写入 Learned（保护 Pinned 区、校验字数上限），并写一条 `agent_memory_changes`。
- `ReviewReleaseIssues`：在 `memory.reflect_cron` 到点时先检查项目配置仓库的生产分支、提交与可达 tag 是否有变化；如有变化且存在未修复/修复中/待解决的知识条目或 `confirmed_issue` 工单，基于本地代码与 Git 提交/标签证据复核并直接更新知识库条目（Git 留痕）。对已进入发版版本的 `confirmed_issue` 工单调用 `MarkConfirmedIssueFixed` 关闭（`fixed_by: agent:curator`），对仅合入开发线未发版的记录去重 `release_review_noted` 时间线备注。
- `ReviewVersion`：项目「版本迭代」里记录了新的产品版本、且它与上一版本之间有代码变更时，由超管在页面上触发的一次多步复核（`AgentRun` 的 trigger 为 `version.review`）。开场上下文是各仓库在两个版本之间的提交（每仓库最多 150 条、3 万字符，其余用 `git_inspect` 翻页）、变更文件统计、知识库条目索引和三个角色的记忆正文。工具是 `git_inspect`（`log`、`show`、`diff`、`read_file`、`grep`、`tags_containing`，新旧两侧的提交取自版本记录，全部只读本地镜像）、`kb_search`、`kb_read`、`kb_write`、`memory_update` 与 `finish_version_review`。模型归纳本版本的变更，对照知识库与记忆，只改写已经不准确的内容：知识条目经 `kb_write` 提交（提交信息 `version-review(<版本号>): <原因>`），角色记忆经 `memory.SaveReview` 只改 Learned 区并记一条 `actor=version_review` 的 `agent_memory_changes`。证据不足、需要业务确认或过时内容在 Pinned 区的，结论记为 `needs_human`，不改动。`finish_version_review` 校验逐条结论：`updated` 只在目标确实被本次运行写过时保留，漏报的写入自动补记，`unchanged` 与 `needs_human` 的目标必须真实存在，其余丢弃；模型没有调用收尾工具时，按实际写入的内容补记。预算为 60 步、80 万 token、20 分钟。模型沿用 curator 角色档位，不受 `curator.enabled` 限制；档位或 provider 密钥未配置时复核记为失败并写明原因，配置后可重新分析。当前版本里某个仓库的默认分支被切换、且解析到另一个提交时，这个版本的复核同样从头再跑；复核进行中时不允许切换。同一项目的复核串行执行，服务重启时把进行中的复核标记为失败。接口与页面见 [API 与 Web 前端](API与Web.md)。

关闭工单后会提炼。`curator.enabled` 为 false 时跳过；`learn_from_auto_closed` 为 false 时跳过 `resolution=auto_closed` 的工单。`nightly_cron` 不生效。记忆反思在 `memory.auto_reflect_enabled` 打开时按项目自己的 `memory.reflect_cron` 定时跑：五段式，按服务器时区，留空为 `0 3 * * *`，可用 `TZ=Asia/Shanghai` 前缀指定时区。后台每分钟检查一次，到点后一分钟内执行；修改 Cron、重新开启自动反思或重启服务后都从当下排下一次，不补跑。到点后先按代码仓库生产分支变化触发未解决事项复核（无变化则跳过），再按角色读取尚未评估的工单状态版本，每轮最多 20 张。没有实际状态迁移时跳过；建单、改标题和补充消息本身不会触发。缺少证据或评估后没有可复用的新经验时，只保存评估进度。项目页「角色记忆」的手动反思使用同一批待评估工单。知识库迁移的步数、token 和时长在「Agent 设置 → 知识库迁移」，缺省 60 步 / 120 万 token / 20 分钟；模型档位在同一个页签单独选择，留空时沿用总结 Agent 的档位。沙箱可用时，知识库迁移会将 zip 解压后以只读挂载至 `/readonly/external/import/`、现有知识库挂载至 `/readonly/kb/`，在容器沙箱内使用通用 `read / write / edit / grep / bash` 工具在 `/workspace` 制定分批计划并经 `write_kb_doc` 实时落库进度与提交 Git；沙箱不可用时自动降级为内置读写工具。

## 5. 消息归属（`conversation/correlator.go`）

`Evaluate(msg, candidates, cfg)` 是纯函数，给一条入站消息对每个候选工单打分（0–1）：

| 信号 | 条件 | 分值 |
| --- | --- | --- |
| S1 显式工单号 | 文本里出现候选工单号 | 直接 1.0 |
| S2 引用 | 引用的消息已关联到候选 | +0.95 |
| S3 回答追问 | 候选在 `waiting_info`、发送人就是被追问人、在 `answer_window` 内 | +0.60 |
| S4 同人时间窗 | 发送人在该候选里最近一条消息距今不超过 `affinity_window`，分值随时间衰减 | 最高 +0.50 |
| S7 认领人 | 发送人是技术人员、候选处于 `human_handling` 且是其认领人 | +0.60 |
| N1 多候选惩罚 | 发送人近期同时活跃于多个候选 | −0.20 |

决策：最高分低于 0.40 判 `unattributed`；不低于项目的 `correlation.auto_attach_min_score`（默认 0.80）且领先第二名 0.20 以上判 `attach`（纯附件无文本无引用时降级为 `llm_judge`，显式新工单诉求无工单号与引用时直接判 `unattributed`）；其余判 `llm_judge`（交给调度 Agent 结合看板与回溯窗口裁决）。设计里的 S5 文件邻近与 S6 语义相似没有实现。

## 6. 通知服务（`notify/service.go`）

「项目设置 → 工单通知」可单独配置 SMTP 收件人与钉钉自定义群机器人，两种渠道可同时启用。Web 或 IM 建单成功、调度 Agent 或工单 Agent 申请转人工后，后台发送事件类型、工单号和处理链接。钉钉支持安全关键字和加签，Webhook 与加签密钥在页面明文回显、可直接查看和修改，清空并保存即停用。通知使用进程内异步发送，沿用系统去重窗口，发送成功记入时间线。

项目可为技术协助单独指定 SMTP 邮件、钉钉机器人私聊和群机器人。私聊使用项目唯一启用的钉钉账号。群 Webhook 可配置安全关键字及加签。项目未配置专用列表时走旧通知策略，显式空列表停用协助通知。群机器人只用配置的 Webhook，群消息没有 @ 对象。

进入等待技术协助时，工单、协助请求和各目标初次投递同事务提交。投递按请求、通知轮次和目标去重。调度器检查请求及目标版本后发送，逐个记录平台受理、失败或结果未知。确定的临时失败退避重试，结果未知可在技术页核对后重试。凭证和外部原始错误不写入回执。

转人工、缺陷确认和旧项目协助通知复用原有 `Service.Send`。工单详情的公开排查经过只显示申请协助等业务动作。

## 7. 定时任务（`scheduler`）

- 进程内 ticker 调度器，每个任务一个 goroutine，panic 与错误只打日志。
- `autoclose_answered` 每 10 分钟扫描已答复工单。按项目的 `lifecycle.answered_autoclose_days` 判断，默认 3 天。关闭时同事务写入时间线，已确认缺陷保持原状态。
- `waiting_ticket_timeouts` 每分钟检查等待补充和等待技术协助。等待补充按 `waiting_info_autoclose_hours` 关单。技术协助配置为 `escalate` 时按 `tech_assist_timeout_minutes` 转人工并写入时间线，`remind_only` 发送提醒。
- `workspace_cleanup` 每小时一次，启动时在仓库同步之后也跑一次，删除已关闭工单的沙箱工作区 `workspaces/<ticket_id>`。关闭包括人工关闭、标记已解决、标记已修复和各类自动关单；库里已不存在的工单目录一并删除，超过系统保留期（`retention.agent_events_days`）没有更新的未关闭工单也在清理之列。工作区里是工单 Agent 排查时下载或抽取的文件，对外结论和证据摘录在时间线里，工单重开后从空工作区开始。被运行占用或正在删除的工作区会跳过，重开的工单撞上删除时等下一轮再启动。发版复核和知识库迁移的工作区用完后自行删除，不受影响。
- `agent_events_cleanup` 和 `attachment_cleanup` 每 24 小时各跑一次，共用系统设置里的「历史数据保留天数」（`retention.agent_events_days`，默认 180 天）。前者删除保留期之前的运行明细（模型请求、工具调用记录），运行记录本身保留。后者删除超过保留期没有更新的工单、以及库里已不存在的工单的附件目录下除图片以外的文件，包括 `.retracted/` 里撤回的材料；`symptom_images/` 的问题图片副本、图片附件和隐藏的记录文件不动。被删的 `tech_assist/` 文件记入该工单附件目录下的 `.expired.json`，附件列表接口继续以 `preview: "expired"` 返回，工单详情页把它们以及协作补充、时间线里的同名附件标为「已过期」，不再提供预览和下载。
