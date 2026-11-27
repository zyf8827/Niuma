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
- 等待补充可按项目配置超时关单。技术协助在项目配置为 `escalate` 时超时转人工。

## 2. 工单 Agent（`agents/ticketagent`）

`Orchestrator.RunOnce(ctx, prj, tk, profileName, trigger, userPrompt, env)` 一次运行：

1. 工单处于人工模式直接拒绝（`ticket.ErrAlreadyHumanMode`）。
2. 建 `agent_runs` 记录（`role=ticket`），把 `ProjectID / TicketID / AgentID` 写进 `tool.Env`。
3. 调 `runtime.Runner.Run`，事件经 `OnEvent` 写入 `agent_events` 并发布给 SSE。
4. 结束后回填停止原因、token 数与状态（`completed`、`failed` 或 `cancelled`）。

系统提示词依次是：角色与三条铁律 → Project 档案（`profile_md`）→ 工单 Agent 的私有记忆 `MEMORY.md` → 项目附加指令（`ticket_agent.extra_prompt`）。

Web 建单、重开、交回 AI 和技术协助回复会将工单变化及时间线任务同时持久化。调度器每秒按系统 `sandbox.max_global_concurrent_agents`（缺省 5）补位启动工单 Agent，同一项目同时不超过 `ticket_agent.max_concurrent`（缺省 3）。单轮时长、步数和 token 用 `TicketAgentConfig.Resolved`：缺省 15 分钟、40 步、80 万 token；单工单累计缺省 300 万 token，达到后写 `agent_budget_exhausted` 并不再自动排查。认领后的租约比这一轮时长多 1 分钟。同工单按顺序认领，旧租约不能确认后来重领的任务。重启后通过工单会话检查点续接，首次运行载入最近 20 条时间线。人工处理期间的协作补充只记到时间线，显式交回智能体时同事务写入新任务，并把这期间的全部补充和统计送入会话。人工接管或工单版本变化会取消旧运行，旧版本无权提交状态变更。

工具集（`BuildToolset`）包含下面 9 个内置工具（Web 工单执行器还会按条件额外装入沙箱文件工具、外部知识源与多模态工具）：

| 工具 | 权限 | 让出 | 行为 |
| --- | --- | --- | --- |
| `kb_search` | 只读 | 否 | 检索公共知识库，默认排除 `deprecated` |
| `kb_read` | 只读 | 否 | 按路径读完整条目 |
| `ticket_search` | 只读 | 否 | 按字面关键词检索本项目其他已关闭工单，排除当前工单。默认 5 条、最多 10 条；编号、标题、摘要、结论和解决版本按字段截断。有人工结论时返回人工结论，否则返回 AI 结论摘要。不返回上报人联系方式、完整运行和私有技术材料。结果只是排查线索，不能当作结论证据 |
| `ticket_note` | 改工单 | 否 | 写 `agent_note` 事件到时间线 |
| `update_summary` | 改工单 | 否 | 更新工单摘要并写 `summary_updated` 事件到时间线 |
| `request_info` | 改工单 | 是 | 迁往 `waiting_info`，写 `agent_report` 事件 |
| `request_tech_assist` | 改工单 | 是 | 迁往 `waiting_tech_assist`，把问题写进 `tech_assist_prompt`，写 `tech_assist_requested` 事件 |
| `submit_conclusion` | 改工单 | 是 | 须提交结果摘要与可核对证据并通过证据守卫；`issue_kind` 为 `bug` / `enhancement` 迁往 `confirmed_issue`，否则迁往 `answered`；写 `conclusion_set` 事件 |
| `request_escalation` | 改工单 | 是 | 迁往 `escalated`（随即锁定人工模式），写 `agent_report` 事件 |

注意：

- 工单 Agent 仅返回普通文本时，Harness 提醒它用工具提交结论或明确后续动作。再次仅返回文本时记录未提交结论，工单保留待排查状态。
- 四个终结工具都只改状态与时间线，**不调用通知服务**，也不会让调度 Agent 发言。
- 终结工具直接调 `ticket.Transition`，状态机不允许的迁移会以工具错误的形式返回给模型（例如工单还在 `waiting_info` 时直接 `submit_conclusion`）。
- `submit_conclusion` 会用结论里的 `category` 覆盖工单的 `category`，模型漏填时会被置空。
- `profileName`（已解析的模型档位）与证据校验钩子由调用方负责传入；Web 工单 worker 从系统解析档位，并核对结论证据的引用来源及原文。
- `ticket_search` 的命中只作为排查线索，不能当作 `submit_conclusion` 的证据。Web 工单 worker 的结论证据白名单仍只有知识库条目和当前工单的技术协助回复。

## 3. 调度 Agent（`agents/dispatcher`）

每个项目一份配置，没有常驻长会话。`@` 或单聊进来时现拼一轮：角色约束、会话类型（单聊隔离 / 群聊多人同问题归并）、Project 档案、本角色私有记忆、本会话未关闭工单（含相关讨论人）、回溯窗口（含发送人 ID）。钉钉出站走 `dingtalkOutboundSender`，`reply` 发送前过 `OutboundGuard`；群聊回复关联工单时自动 `@` 工单所有相关讨论人（及本次主动 `@` 提问人），单聊则直接回复当前用户。

私聊或群聊主动 `@` 机器人时（除关联 `handling_mode=human` 工单需保持静默外），禁用 `ignore_message` 静默忽略：遇到闲聊/打招呼/测试消息不建单、不接话茬，礼貌回复本职工作；遇到已有 AI 处理中工单的相关人员未提供新线索仅催问进展时，不新建工单也不调用 `append_to_ticket` 打断排查，通过 `query_ticket`（返回非技术进展摘要、进行中排查状态、待补充问题与处理建议）结合 `reply` 直接同步当前进展。

项目详情「Agent 设置 → 调度 Agent」写入 `agent_config.dispatcher`，缺省由 `DispatcherConfig.Resolved` 补上：

| 字段 | 默认 | 作用 |
| --- | --- | --- |
| `lookback_minutes` / `lookback_max_messages` | 60 分钟 / 200 条 | 回溯窗口，先按时间丢掉更早的消息，再保留最新若干条 |
| `max_steps_per_run` / `max_tokens_per_run` / `max_seconds_per_run` | 16 步 / 20 万 token / 180 秒 | 单次运行预算 |
| `debounce_seconds` / `debounce_max_seconds` | 8 秒 / 45 秒 | 同一会话连续发言合并成一轮。安静达到静默秒数，或从第一句起超过最长等待，才调用模型。0 表示立即跑 |

工具：`create_ticket`、`append_to_ticket`、`query_ticket`、`escalate_ticket`、`close_ticket`、`ignore_message`、`reply`、`ask_qa`。未配置模型档位或供应商 API Key 时静默跳过，不建单也不对外回复。其中：

- 调度先判断工单归属，再把独立的使用咨询和可能已有解法的问题交给问答 Agent。本轮已有工单动作、高置信关联工单或处于静默核对时，拒绝问答调用。明显故障和明确建单要求直接走建单流程。
- 独立的问答 Agent（`internal/agents/qa`）使用调度已解析的模型档位，读取本项目问答角色记忆并通过 Runner 执行，最多 5 步、15 秒。输入是当前提问、相关消息文本和附件类型。工具只读本项目有效的知识条目。可答复结果从本轮已读、仍有效的正文校验原文后，由调度经出站守卫回复。知识缺口可追问或说明暂无可靠答案。
- 问答确认需要排查后，调度复核消息归属，复用建单工具。工单创建时同事务写入 `qa_handoff` 时间线事件，供工单 Agent 参考，工单结论仍要独立核验证据。项目详情「问答记录」显示输入、结论、转单结果与问答 Token，包括未转单的普通问答。
- 提问人明确反馈首答不正确或操作仍失败时，调度按同项目、同会话、同提问人关联原问答。优先匹配引用，无引用时仅匹配最近 30 分钟内唯一已送达的答案。匹配成功即建单，交接含原问题、相关文本、先前答复和反馈。已转单的反馈归入原工单。
- 调用 `create_ticket` 建单成功后会立即发送受理确认回复（并附上工单链接与 `@` 相关人）同时直接结束本轮，避免多余的二次模型推理拖慢回复；随后若该会话支持 `dws` 拉取或存在并发入站消息，`dingtalk_wiring` 会在 `channel.mention_immediate_pull_timeout_sec`（默认 3 秒）超时内循环拉取最新群聊消息，将同轮补充信息/附件静默归并入该工单而不重复回复。
- 非显式触发（`dingtalk.context`）下调用 `append_to_ticket` 会静默归并并直接结束本轮，不会将模型摘要文本误发到群内。

优先级只有 P1–P4，标准写在 `domain.PriorityStandard`，调度提示词和 `create_ticket` 的参数都用这一份。P1 是生产不可用或错误正在扩散，P2 是核心功能受损但有临时绕过，P3 是个别功能异常且主流程还能用，P4 是体验、咨询或可排期的改进。空值、`medium` 这类自由文本和无法识别的值都记成 P3。

钉钉群绑定（`dingtalk_groups`）支持按群设置 `trigger_mode`：`context`（智能上下文判断，未 `@` 机器人的非规则高置信归并消息也会在防抖合并后交给调度 Agent 结合回溯窗口中的图片/视频/文件占位、引用关系与多人对话自主判断是否建单、归并或 `ignore_message` 静默忽略；未配置调度模型时安全降级为仅记录）和 `mention`（缺省兼容值，仅 `@` 助理/机器人或命中 `trigger_keywords` 时触发调度 Agent）。

同一会话用 `convMu` 串行更新窗口，模型调用不占这把锁。运行中又收到新触发时不取消本轮（取消可能把同一件事建成两张工单），本轮结束后再按静默时间合并一轮。未 `@` 的群消息仍立即做规则归属；若此时已在等待调度，这些插话会把静默计时往后推，但不超过最长等待。

受理线索与重复问题自动合并仍未做。

### 出站守卫（`channel.OutboundGuard`）

所有 AI 生成的 IM 回复发送前都要过 `Check(ticket, content, isHumanManualRelay)`：

1. 工单处于人工模式，或状态为 `escalated` / `human_handling`：拒绝（`ErrHumanModeSilenced`）。`isHumanManualRelay=true` 表示人工代发，豁免全部检查。
2. 内容命中技术泄露特征：拒绝（`ErrTechnicalLeakage`）。特征是三类正则：SQL 语句、堆栈与常见异常（`goroutine N`、`NullPointerException`、`Traceback`、`at Foo(Bar.java:12)`）、带行号的源码路径（`(src|internal|pkg|cmd)/.../*.go:123`）。

守卫只做正则匹配，不是语义审查。新增对外发言路径必须复用它，不要另写一套。

## 4. 总结 Agent（`agents/curator`）

- `CurateTicket`：对已关闭工单（跳过 `quick` 与 `invalid`）检索 5 条相似知识，让模型输出 `ADD / UPDATE / DELETE / NOOP` 动作数组，逐条写知识库。每个动作各产生一次 Git 提交，提交信息带来源工单号。
- `ReflectRoleMemory`：按角色读取 `MEMORY.md`，让模型只重写 Learned 区块，再经 `memory.SaveReflection` 落盘（保护 Pinned 区、校验字数上限），并写一条 `agent_memory_changes`。

关闭工单后会提炼。`curator.enabled` 为 false 时跳过；`learn_from_auto_closed` 为 false 时跳过 `resolution=auto_closed` 的工单。`nightly_cron` 不生效。记忆反思在 `memory.auto_reflect_enabled` 打开时每 24 小时跑一次，不读 `reflect_cron`。手动反思在项目页「角色记忆」里。知识库迁移的步数、token 和时长在「Agent 设置 → 知识库迁移」，缺省 60 步 / 120 万 token / 20 分钟，模型档位用总结 Agent。沙箱可用时，知识库迁移会将 zip 解压后以只读挂载至 `/readonly/external/import/`、现有知识库挂载至 `/readonly/kb/`，在容器沙箱内使用通用 `read / write / edit / grep / bash` 工具在 `/workspace` 制定分批计划并经 `write_kb_doc` 实时落库进度与提交 Git；沙箱不可用时自动降级为内置读写工具。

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

决策：最高分低于 0.40 判 `unattributed`；不低于项目的 `correlation.auto_attach_min_score`（默认 0.80）且领先第二名 0.20 以上判 `attach`；其余判 `llm_judge`（留给后续的 LLM 裁决，这部分未实现）。设计里的 S5 文件邻近与 S6 语义相似没有实现。

## 6. 通知服务（`notify/service.go`）

`Service.Send(ctx, level, targets, msg)`：

| 目标类型 | 行为 |
| --- | --- |
| `webhook` | POST `{title, message}` JSON；配了 `secret` 时加请求头 `X-Mendora-Signature: sha256=<HMAC-SHA256(body)>` |
| `dingtalk_group` | 向群机器人 webhook 发 Markdown |
| `email` | SMTP 明文邮件；没配 SMTP 或收件人则报错 |
| `dingtalk_user` | 需要企业 access token 的私聊未实现；只有填了 `URL` 才降级为普通 webhook，否则静默跳过 |

- 去重键是 `工单ID::通知类型::级别`，窗口默认 10 分钟，记录在进程内存里。
- 三类通知：`escalation`、`tech_assist`、`issue_confirmed`，标题格式见 `FormatTitle`。
- 服务未接线，Project 的 `notify_policy` 也没有代码读取。

## 7. 定时任务（`scheduler`）

- 进程内 ticker 调度器，每个任务一个 goroutine，panic 与错误只打日志。
- `autoclose_answered` 每 10 分钟扫描已答复工单。按项目的 `lifecycle.answered_autoclose_days` 判断，默认 3 天。关闭时同事务写入时间线，已确认缺陷保持原状态。
- `waiting_ticket_timeouts` 每分钟检查等待补充和等待技术协助。等待补充按 `waiting_info_autoclose_hours` 关单。技术协助配置为 `escalate` 时按 `tech_assist_timeout_minutes` 转人工并写入时间线，`remind_only` 的通知尚未接线。
