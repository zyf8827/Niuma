# API 与 Web 前端

改 `internal/api`、`internal/auth`、`web/**` 前必读。所有 HTTP 入口都在 [`internal/api/server.go`](../../internal/api/server.go) 的 `Router()` 里，新增路由必须登记到本文的路由表。

## 1. 约定

- 前缀 `/api/v1`，请求与响应都是 JSON；SPA 静态资源挂在 NotFound 回退上。
- 列表接口返回 `{"items": [...]}`；单对象接口直接返回对象；创建返回 `201`。
- 失败统一返回 `{"error": "<message>"}`（`writeErr`），面向用户时 message 用中文（如"用户名或密码错误"）。
- 时间一律 UTC，序列化为 RFC 3339；字段名 snake_case。

## 2. 鉴权与会话（`internal/auth`）

- `POST /auth/login` 支持内部账号（bcrypt）以及启用后的 LDAP 账号。两种登录共享会话机制。会话令牌存 Store（`auth_sessions` 表），TTL 30 天：重启后仍有效。校验通过且剩余有效期不足一半时自动滑动续期到完整 TTL，持续使用的账号不会过期；每次鉴权通过都会重发 Cookie，浏览器侧有效期同样跟随最近一次操作。
- LDAP 先使用服务账号在 Base DN 下搜索单一匹配，再使用用户凭证绑定。默认采用 LDAPS 或 StartTLS 并校验服务端证书。管理员可为 `ldap://` 显式开启明文连接。LDAP 首次登录建普通账号，与同名内部账号分别存储。
- Cookie 名 `niuma_session`，带 `HttpOnly`、`SameSite=Lax`、`Path=/`。
- 已登录账号可访问所有项目、处理工单与编辑知识库。管理员可创建项目和内部账号、修改后台与 Project 配置，以及管理角色记忆。管理员身份只看 `role`：内部账号与 LDAP 账号都能在账号管理里设为管理员或降回普通账号，改动对已登录的会话立即生效。历史项目管理员、研发和只读角色均获得普通账号的权限。已有成员数据保留，当前授权不读取成员记录。
- handler 里用 `auth.CurrentUser(r.Context())` 取当前用户；事件里的 actor 记为 `human:<用户名>`。
- 浏览器跨源写操作由 Go 的 `CrossOriginProtection` 拒绝。开发环境使用 Vite 同源代理。

## 3. 路由表

路径均省略 `/api/v1` 前缀；除标注外都需要登录。

| 方法与路径 | 说明 |
| --- | --- |
| `GET /healthz` | 存活检查，不需要登录 |
| `GET /auth/login-options` | 无需登录，只返回 LDAP 可用标志和演示账号提示标志。LDAP 启用时，登录页将其放在首位并默认选中 |
| `GET /public/tickets/{id}/{signature}` | 凭签名链接免登录读取单张工单。返回编号、标题、状态、优先级、受理及更新时间，以及已保存的人工结论（优先）或对外处理建议，以及修复版本、待补充问题和最新已发送人工回复。另返回原始现象、通过公开文本检查的标准化现象（`problem_phenomenon`）、问题图片 URL（`symptom_images`）、最新问题研判与公开排查经过，事件仅含固定投影字段。持有链接的访问者可见 `source` 的平台、会话类型、Bot 显示名以及有记录时的单聊提问人或群聊显示名 |
| `GET /public/tickets/{id}/{signature}/symptom-images/{name}` | 凭同一工单签名免登录预览建单时从钉钉收取的问题图片。只读取单独保存的问题图片 |
| `POST /auth/login`、`POST /auth/logout` | 登录、登出。登录可传 `source=local\|ldap`，默认 `local` |
| `POST /webhooks/dingtalk/accounts/{account_id}` | 独立钉钉账号回调。用该账号密钥验签，规范化消息受理成功后返回 200，存储故障返回 503。 |
| `POST /webhooks/feishu/accounts/{account_id}` | 飞书企业自建应用事件。验证明文 Verification Token 或加密签名，处理 URL 验证和 `im.message.receive_v1` 文本消息。 |
| `GET/POST /webhooks/wecom/accounts/{account_id}` | 企业微信自建应用。校验签名与接收方身份，GET 返回解密后的挑战值，POST 受理加密 XML 中的应用单聊文本。 |
| `GET/POST /projects/{id}/im/accounts` | 仅超管。列出或创建独立机器人。选择 `platform`（`dingtalk`、`feishu`、`wecom`）。钉钉支持 HTTP 与 Stream，飞书与企业微信使用 HTTP。飞书填写机器人 Open ID 以识别群内 @。钉钉可选 `pull_context` 和 `dws_group_ids`。这两个字段控制 dws 上下文拉取及补充消息关联。平台密钥只写，响应返回是否已配置。 |
| `PATCH /projects/{id}/im/accounts/{account_id}` | 仅超管。请求带 `revision`，版本冲突返回 409。类型、App ID 或 CorpID、所属项目固定。企业微信的 AgentId 也固定。密钥字段省略时保留。 |
| `GET/DELETE /projects/{id}/im/accounts/{account_id}/debug` | 仅超管。查询或清空指定机器人近 200 条脱敏回调记录，覆盖钉钉、飞书、企业微信。各账号单独留存，进程重启后清空。GET 的 `dispatcher_model_blocked` 表示当前账号有消息在等待调度模型配置。 |
| `GET /me` | 当前用户 |
| `GET /users`、`POST /users` | 超管读取账号列表或创建本地账号，密码须 6 至 72 字节 |
| `PUT /users/{id}`、`DELETE /users/{id}` | 超管编辑账号（姓名、角色、启停、钉钉 ID）或删除账号，重置密码仅限内部账号。不能删除、停用或降级当前登录的账号；不论有几个 LDAP 管理员，都必须保留至少一个启用中的内部管理员 |
| `GET /projects`、`POST /projects` | 项目列表、创建（key 自动转大写） |
| `GET /projects/{id}` | 项目详情，附 `resolved_models` |
| `PATCH /projects/{id}` | 仅超管。用 `{name}` 修改项目显示名称，项目代号与链接保持原样 |
| `DELETE /projects/{id}` | 仅超管。请求体 `{confirmation}` 必须与当前「项目代号/项目名称」完全一致，不符返回 `409`。删除项目、工单、IM 记录、运行记录与配置。磁盘上的知识库、记忆文件和历史模型用量保留，项目代号不可复用 |
| `PUT /projects/{id}/profile` | 更新项目档案 `profile_md` |
| `PUT /projects/{id}/agent-config` | **整体替换** `agent_config`；模型字段（含 `models.kb_migrator` 和 `models.role_fallback_profiles`）必须是系统已定义且类型匹配的档位名或留空，`memory.reflect_cron` 必须是合法的五段式 Cron（可带 `TZ=` 前缀，留空按 `0 3 * * *`），否则 400。升级/技术协助/缺陷确认通知 Webhook、外部源 `dsn` / `headers` 只写不回显，省略原字段时保留已有值。工单通知使用 `notify_policy.ticket_event_emails`（逗号分隔）、`ticket_event_webhook_url`、`ticket_event_sign_secret`、`ticket_event_keyword`；其中 Webhook 与加签密钥在项目响应中明文回显，保存按提交值写入，传空字符串清除对应值，省略则保留原值 |
| `POST /projects/{id}/external-sources/test` | 仅超管。测试项目外部知识源（MCP / 只读 SQL / 钉钉文档）连通性，返回 `ok` 与耗时 |
| `GET /projects/{id}/repos` | 已登录可读。列出项目配置的代码仓库（含 `has_secret`、`last_synced_at` 与脱敏后的 `last_sync_error`，不含 `secret`）。`prod_branch` 是生效的默认分支：项目有当前版本且该版本登记了这个仓库时，就是它在当前版本里的引用，否则是仓库自己保存的默认分支 |
| `POST /projects/{id}/repos`、`PUT`、`DELETE /projects/{id}/repos/{repo_id}` | 仅管理员。新增、更新、删除项目代码仓库；更新时 `secret` 留空保留原值，传 `clear_secret=true` 清除。项目有当前版本时，新增的仓库同时记入当前版本；更新时改了默认分支的，与当前版本联动，规则同下面的 `PATCH` |
| `POST /projects/{id}/repos/branches` | 仅管理员。列出远端分支与标签供下拉筛选，用 `git ls-remote` 实时查询，不依赖本地镜像与已配置的默认分支。`items` 是分支，`head` 是远端默认分支，最近提交的排在前面，镜像里没有的提交算最新且不带 `updated_at`；`tags` 是标签，带注释的标签按它指向的提交列出。请求带 `repo_id` 时用已保存的地址与凭证，未保存的仓库传 `url` / `auth_type` / `username` / `secret`，留空字段沿用已保存的值（含 `secret`），因此查分支不需要重输凭证；远端不可达返回 522，错误文本已脱敏 |
| `PATCH /projects/{id}/repos/{repo_id}` | 仅管理员。单独切换默认分支：请求体只收 `prod_branch`，其余字段与凭证保持不变。项目有当前版本时，这个分支同时是当前版本里该仓库的引用：当前版本随之更新；分支解析到另一个提交时，这个版本的复核从头再跑一遍（没有上一版本可比的除外）。当前版本的复核进行中返回 409 |
| `GET /projects/{id}/versions` | 已登录可读。产品版本列表，最新在前。每条带 `is_current`（是否当前版本）、`repo_refs`（各仓库的引用 `ref`、解析后的提交 `commit`、上一版本的提交 `from_commit`、区间提交数 `commit_count`）、复核状态 `review_status`（`pending`、`running`、`completed`、`failed`、`skipped`）、总结 `summary` 与逐条结论 `review_items`（`kind` 为 `kb` 或 `memory`、`target`、`verdict` 为 `updated`、`unchanged`、`needs_human`、`reason`、`evidence`，以及写入产生的 Git 提交 `ref`） |
| `POST /projects/{id}/versions` | 仅超管。记录新版本并启动复核，返回 201。请求体 `{version, repos:[{repo_id, ref}], current}`，`ref` 是分支、标签或写全的提交号，项目的每个代码仓库都必须出现在 `repos` 里，缺的返回 400 并点名，不沿用上一版本的引用。版本号须是点分数字（可带前导 `v`，如 `2.5.1`、`v2.5.10`）且大于已记录的最高版本，否则 400，不支持回退；引用在仓库里找不到返回 400。首个版本自动成为当前版本，之后的版本只有传 `current: true` 才成为当前版本。首个版本和与上一版本之间没有代码变更的版本直接记为 `skipped`，不调用模型 |
| `POST /projects/{id}/versions/{version_id}/current` | 仅超管。把一个版本设为当前版本，返回 200，版本不存在返回 404。各代码仓库的默认分支一起变成它们在这个版本里的引用 |
| `POST /projects/{id}/versions/{version_id}/review` | 仅超管。重新分析，返回 202；该版本的分析进行中返回 409 |
| `DELETE /projects/{id}/versions/{version_id}` | 仅超管。只能删除最新的一条版本记录，否则 409；分析进行中不能删除。删掉的是当前版本时，剩下最新的一条接替；一条不剩时各仓库保持当时的默认分支。只删记录，这个版本的分析已经写入的知识库与角色记忆不回滚 |
| `GET`、`PUT /projects/{id}/agent-memory/{role}` | 读取、人工编辑私有记忆（写 Git 提交与变更记录） |
| `GET /projects/{id}/agent-memory/{role}/changes` | 记忆变更记录，按时间倒序分页。`limit` 默认 10、最大 100，`offset` 默认 0；返回 `items`（空页为 `[]`）与 `total` |
| `GET /projects/{id}/agent-memory/{role}/changes/{commit}/diff` | 指定提交对该角色 `MEMORY.md` 的统一 diff：`commit`、`date`、`author`、`message`、`diff`（该提交未改动文件时为空串）。`commit` 不是十六进制对象名返回 `400`，提交不存在返回 `404` |
| `POST /projects/{id}/agent-memory/{role}/reflect` | 仅超管。同步反思该角色最多 20 张待评估状态变化的工单，成功返回 `200`、`status=completed`、`git_commit` 与 `message`。无新经验时 `git_commit` 为空。同角色已有反思在运行或记忆并发修改时返回 `409` |
| `POST /projects/{id}/agent-memory/{role}/rollback` | `git revert` 指定提交 |
| `GET /projects/{id}/kb/tree` | 知识库目录（含 frontmatter） |
| `GET`、`PUT`、`DELETE /projects/{id}/kb/file` | 读、写、删知识条目；读与删用查询参数 `path`，写带 `path`、`content`、`reason` |
| `POST /projects/{id}/kb/search` | `{query, top_k, include_deprecated}` |
| `GET /projects/{id}/kb/history` | 最近 30 条提交 |
| `POST /projects/{id}/kb/rollback` | `{commit}` |
| `POST /projects/{id}/kb/import` | `multipart/form-data`（`file` 为 `.zip` 压缩包，可选 `instructions` 迁移说明）；安全解包后异步启动知识库迁移智能体，返回 `202` 与 `KBImportJob` |
| `GET /projects/{id}/kb/imports` | 项目知识库迁移任务列表 |
| `GET /projects/{id}/kb/imports/{job_id}` | 单个知识库迁移任务详情（含写入条目、跳过项、警告与关联 `run_id`） |
| `GET /tickets` | 全部工单；筛选参数 `project_id`、`status`、`mode`、`issue_kind`、`q` |
| `GET`、`POST /projects/{id}/tickets` | 项目工单列表、创建（`title` 必填；`priority` 只接受 P1–P4，空值和其他写法记为 P3；建单时同事务写入工单 Agent 事件） |
| `GET /tickets/{id}`、`GET /tickets/{id}/timeline` | 工单详情与登录时间线。详情含 revision、symptom_version、现象、问题图片 URL（`symptom_images`）、公开研判和当前协助请求 ID |
| `GET /tickets/{id}/symptom-images/{name}` | 登录后预览本单问题图片 |
| `POST /tickets/{id}/actions` | `{action, reason}`；`action` 取 `takeover`、`claim`、`mark_resolved`、`close`、`reopen`、`return_to_ai`；仅人工处理中的工单可显式交回智能体，此动作写入人工期间补充条数、文字条数和附件数并唤醒；`close` 可带 `resolution`（`resolved\|unresolved\|duplicate\|invalid`）和 `human_conclusion_md`，结果与关闭同事务保存。`mark_resolved` 可附人工结论，允许把未确认解决的已关闭工单更正为已解决。`reopen` 仅适用于已关闭工单。无既有且没有新结论时拒绝关闭 |
| `POST /tickets/{id}/tech-assist` | 工单协作补充：`multipart/form-data`（`content_md` 加多个 `files`）或 JSON（`content_md`、`files`）；上传文件以唯一文件名保存到 `<data_dir>/attachments/<工单ID>/tech_assist/`，请求上限 64 MiB。AI 处理中的工单提交后进入排查并唤醒智能体。人工处理中仅记录，交回智能体时一并传入。新页面的显式协助提交包含 assist_request_id、expected_revision、client_request_id，过期返回 409。已关闭工单的协作区只读 |
| `POST /tickets/{id}/supplements` | 普通文字或附件补充。需要 client_request_id。等待技术协助时仅记录材料，不恢复 Agent 或改变协助起算时间 |
| `PUT /tickets/{id}/symptom` | 人工更正问题描述，提交 text、expected_symptom_version 与 client_request_id。可选填更正理由和本单来源 |
| `GET /tickets/{id}/duplicates` | 双向工单关联、有效关联数、知识复盘状态。反向关系用 cursor 分页 |
| `PUT /tickets/{id}/duplicate` | 人工建立、更换或撤销工单关联。选同项目其他工单即可，提交 target_id 和 expected_revision。target_id 为 null 时撤销 |
| `GET /tickets/{id}/assist-deliveries` | 逐目标技术协助通知回执，隐藏收件人、配置指纹和凭证 |
| `POST /tickets/{id}/assist-deliveries/{delivery_id}/retry` | 重试本轮协助的指定目标，已受理的目标不可重发 |
| `POST /tickets/{id}/knowledge-review` | 提交原单复核理由和 expected_input_version，选择重新核验或继续停用 |
| `GET /tickets/{id}/tech-assist/files` | 已登录即可。列出该工单 `tech_assist/` 下的普通文件，兼容旧文件名与 `file_<唯一ID>_原名`。不含目录、符号链接和其他非普通文件；目录不存在时 `items` 为空。被保留期清理删除的附件仍会列出，`preview` 为 `expired`，只带原文件名和大小，不能再下载 |
| `GET /tickets/{id}/tech-assist/file?name=` | 已登录即可。按单个文件名读取上述目录中的一个普通文件。txt、text、log、md、markdown、json、yaml、yml、csv、toml、ini、conf、cfg 以 `text/plain` 内联。png、jpg、jpeg、jfif、gif、webp 以内联光栅图返回。HTML、SVG 及其他类型仅以 `application/octet-stream` 附件下载，并设置 `X-Content-Type-Options: nosniff` 与 `Content-Security-Policy: sandbox`，避免活动内容同源内联。拒绝目录外路径、目录和符号链接。详情页文本预览最多读取前 256 KiB |
| `POST /tickets/{id}/mark-fixed` | `{fixed_version, fix_ref, note_md, notify_reporter}`；`note_md` 会覆盖人工结论 |
| `POST /tickets/{id}/relay-reply` | 独立 Bot 工单携带 `client_request_id`，返回 202 与 `delivery_id`。平台确认后写入人工代发时间线。 |
| `GET /tickets/{id}/im-deliveries` | 返回工单最近 20 条投递的类型及状态。 |
| `GET /tickets/{id}/im-deliveries/{delivery_id}` | 查询该工单的代发状态，包括 `pending`、`sending`、`sent`、`cancelled`、`failed` 和 `unknown`。 |
| `PUT /tickets/{id}/human-conclusion` | 写入非空人工结论。处理结果卡片优先显示人工结论 |
| `GET /tickets/{id}/export` | 流式返回 zip（`ticket.json`、`README.md`、`timeline.jsonl`、`agent/`、`attachments/`） |
| `GET /agent-runtime` | 已登录。按项目返回运行拓扑，包含每个 IM 账号、Web 建单、调度 Agent，以及未关闭工单上的工单 Agent、知识库迁移、知识整理和记忆反思。状态来自工单、最近一次运行记录和迁移任务。工单卡片另带该工单工单 Agent 的输入、输出和调用次数 |
| `GET /live` | 已登录。SSE。工单、Agent 运行或知识库迁移写入提交后推送 `event: status`；模型调用写入后按运行节流推送 `kind=usage`。另推送 `event: flow` 表示实时消息交接。心跳 15 秒并复查会话 |
| `GET /tickets/{id}/agent/runs` | 工单的 Agent 运行记录 |
| `GET /tickets/{id}/model-usage` | 已登录。该工单工单 Agent 的模型用量（输入、输出、调用次数，按模型汇总）。调度 Agent 不计入。响应另含按北京时间聚合的 `days`、`weeks`、`months`，工单页不展示 |
| `GET /system/model-usage` | 仅超管。全部 Agent 的模型用量，按模型和角色汇总，并按北京时间给出 `days`（`YYYY-MM-DD`，每天另含 `models`）、`weeks`（周一 `YYYY-MM-DD`）、`months`（`YYYY-MM`）。没有调用的时段不出现 |
| `GET /agent-runs/{id}/events` | 运行事件 |
| `GET /agent-runs/{id}/stream` | SSE，回放已落库事件并订阅实时事件。知识库迁移与工单 Agent 都发布实时事件 |
| `GET`、`PUT /system/ldap` | 管理员读取或应用 LDAP 设置。绑定密码仅可写，响应只返回是否已设置。保存即时生效并写入 `system_config.yaml`，重启后优先于启动 YAML 和 `NIUMA_LDAP_BIND_PASSWORD`；要回到启动配置就删掉文件里的 `ldap` 段 |
| `POST /system/ldap/test` | 超级管理员用当前表单值测试 LDAP 连接、服务账号绑定和搜索 Base DN，无需保存或启用 LDAP |
| `GET`、`PUT /system/config`、`POST /system/config/reset` | 读写、重置系统配置；保存后写入 `system_config.yaml`，见 §4 |
| `POST /system/models/test` | 仅超管。测试指定供应商与模型档位（含自定义 `params`）的连通性，返回耗时与结果 |
| `GET`、`PUT /system/defaults` | 模型默认档位与沙箱镜像的简版读写 |
| `POST /system/sandboxes/check` | `{image}` 可选；沙箱环境自检 |
| `GET /system/dws/status` | 仅超管。查看 `dws` CLI 安装与登录态以及进行中的设备码会话。凭证有效时省略已结束的失败和取消记录 |
| `GET /system/dws/groups` | 仅超管。通过已登录的 `dws` CLI 分页查询助理账号已加入的钉钉群，供项目「dws 设置」筛选拉取群 |
| `POST /system/dws/login/device` | 仅超管。启动 `dws auth login --device` 设备流登录，返回验证 URL 与设备码 |
| `GET /system/dws/login/device` | 仅超管。轮询设备码登录状态。授权进行中返回设备码和链接，失败时返回面向管理员的状态说明及当前登录状态 |
| `POST /system/dws/login/cancel` | 仅超管。取消进行中的 `dws` 设备流登录 |
| `POST /system/dws/logout` | 仅超管。清除当前 `dws` 配置目录的钉钉登录态 |

当前版本把版本迭代和代码仓库连在一起。项目有版本记录时恰有一个当前版本，各代码仓库的默认分支就是它在当前版本里的引用，两边是同一个事实：切换当前版本，所有仓库一起切；在代码仓库页切换某个仓库的分支，当前版本里它的引用跟着变。把当前版本存成 `project_versions.is_current`，仓库读取时套用，`project_repos.prod_branch` 只在没有当前版本时生效。改动当前版本里各仓库引用的请求（切换分支、新增仓库）在同一个项目内串行执行。

## 4. 配置接口的语义

- `PUT /system/config` 里 `sandbox / channel / harness / notify / retention` 是**整段替换**；`llm` 是逐字段合并，provider 的 `api_key` 可写但不回显（留空保留原值，响应通过 `has_api_key` 表示是否已配置）。调用方必须回传完整段落。`retention.agent_events_days` 是保留窗口（管理台显示为「历史数据保留天数」，默认 180 天），同时决定运行明细、非图片工单附件的清理和超期未更新工单工作区的删除。 `channel.dingtalk_poll_interval_sec` 为所有项目共用的 dws 拉取间隔，范围 10–300 秒，默认 30 秒。`server` 只接受 `public_base_url`：空字符串清空，省略该段则保留原值。地址须是 `http` 或 `https` 根地址，不能带账号、路径、参数或锚点，末尾斜杠会被去掉。管理台在「系统设置 → 基础设置」编辑。该地址用于独立 IM 账号回调、机器人消息和结论卡片中的工单链接，以及邮件和群通知里的处理链接。响应另有 `default_public_base_url`：配置为空时链接使用这个本机地址（`http://127.0.0.1` 加监听端口）。正式部署必须填写外部地址。
- 系统设置的「模型配置」顶部管理供应商，每个预设可建立多条连接。列表展示连接名称、供应商预设、标识、端点和凭证状态，编辑弹窗维护端点和凭证。连接通过独立标识供模型档位引用。页面提供供应商和常用模型预设，也接受自定义模型 ID 和 OpenAI 兼容 Base URL。系统「模型配置 → Agent 模型」按 Agent 并排显示主模型和备用模型。场景备用配置由 `llm.role_fallback_profiles` 保存有序的系统档位引用，`llm.default_fallback_profiles` 保存未配置场景或角色时使用的通用备用档位。项目在「Agent 设置」的对应 Agent 标签页通过 `agent_config.models.role_fallback_profiles` 覆盖系统档位，清空后继承系统配置。模型档位编辑器维护该档位的 `fallback`。全局最大尝试次数在「执行与运行」设置。Coding / Token Plan 使用各自的套餐端点和凭证，按供应商的许可场景使用。
- `api_key`、`session_secret`、SMTP 密码与 LDAP 绑定密码永远不出现在响应里（`json:"-"`），`api_key_env` 可见。超级管理员可写入 `notify.smtp_password` 更新 SMTP 密码，省略时保留，空字符串清除。响应以 `notify.has_smtp_password` 表示配置状态。响应里的 `server` 只有 `public_base_url`。
- `reset` 把 `server`、`database`、`storage` 之外的段落恢复为 `config.Default()`（默认仅预置对话大模型，其余多模态与向量能力默认留空）。`public_base_url` 属于 `server`，恢复默认时保留。
- Embedding 允许在系统设置中修改或清空；若发生变更，接口返回 `embedding_changed: true` 与 `warnings` 提醒重建向量索引。
- 保存成功后整份写入 `<data_dir>/system_config.yaml`（权限 0600）。启动时 `config.ApplyRuntimeConfig` 用文件里的段落覆盖 YAML 和环境变量，优先级见[本地运行与配置](本地运行与配置.md) §2。写入失败只记一条 `persist ... failed` 警告日志，接口仍返回成功。已构造的组件（如 `sandbox.Manager`）在创建时拷贝了配置，不会感知后续修改。
- 多数 handler 把 store 返回的任意错误都当成 404，数据库故障也会表现为 not found。

## 5. SSE（`api/sse.go`）

有两条 SSE。

`GET /live` 推送状态变化，不推每一步进度。`store.SetChangeNotifier` 在工单、Agent 运行、知识库迁移写入提交后调用；模型调用不走它，`api` 对每个运行每 5 秒至多发一条 `kind=usage`，客户端收到后只刷新用量视图。事件是 `event: status`，`data` 为 `{kind, project_id, ticket_id, run_id}`。`kind` 取 `ticket`、`run`、`usage`、`kb_import`。订阅缓冲 8 条，满了丢掉一条并改发 `kind=refresh`，让客户端整页重拉。连接先发 `event: ready`。每 15 秒心跳并复查会话。

同一连接上的 `event: flow` 携带 `{kind, project_id, from, to}`，端点为角色标识、入口标识或工单 ID。钉钉消息交给调度、成功发出的自动回复、工单任务交接、结果交给调度以及调度关单后实际启动知识整理时推送。事件不含消息正文与会话标识，不落库、不补发，订阅缓冲满时可以丢弃。

`SSEBroker` 按 `run_id` 订阅运行步骤；事件格式是 `id: <事件ID>`、`event: <类型>`、`data: <JSON>`。每个订阅的缓冲是 32 条，满了直接丢弃。两类 Agent 落库后调用 `Publish`。SSE 支持 `Last-Event-ID`，缓冲缺口从 Store 补齐，并在心跳时重新检查会话。

## 6. Web 前端（`web/`）

技术栈：React 18、TypeScript（strict）、Vite 6、Ant Design 5、TanStack Query 5、React Router 7，包管理用 pnpm。

```text
web/src/
├── api/client.ts          # 唯一的 HTTP 封装：request<T>() 与 api.* 方法
├── types/domain.ts        # 与 Go 结构体一一对应的类型（snake_case）
├── App.tsx                # QueryClient、路由表、AuthGate（未登录显示 LoginPage）
├── layouts/               # AppLayout（顶栏加作用域栏的外壳）、ProjectScopeBar、TicketScopeBar、projectSections（项目分区的路径映射）、navigation（顶栏入口）、ProjectNav（顶栏的项目菜单）、recentProjects（最近选择的项目）
├── components/            # PageHead、CommandPalette（⌘K 搜索）、CodeEditor（CodeMirror 6）、AccountsPanel、ProjectReposPanel、ProjectVersionsPanel、ProjectRuntimePanel、ProjectIMAccounts、IMAccountDebug、AgentExecutionRecords、TicketTimeline、TicketToolbar（工单列表的搜索与筛选）、MobileTicketList（紧凑布局的工单卡片）、kb/ProjectKBPanel、TicketBadges、LDAPSettingsButton
├── utils/                 # useMediaQuery（紧凑布局断点）、normalizeText
└── pages/                 # Dashboard、TicketDetail、Projects、ProjectDetail、SystemSettings、Login
```

路由：`/`、`/projects`、`/tickets/:id`、`/system`（`/agents`、`/tickets`、`/knowledge` 重定向至 `/projects`），以及项目分区 `/projects/:projectId/{section}`。对象分区是 `tickets`（工单）、`runtime`（运行状态）、`knowledge`（知识库）、`repos`（代码仓库）、`versions`（版本迭代）；配置分区在 `settings/` 下，有 `im`、`profile`、`agents`、`memory`。`/projects/:projectId` 跳转到 `tickets`，旧的 `?tab=<分区键>` 链接跳转到对应路径，分区键不变。分区与路径的对应关系只在 `layouts/projectSections.ts` 定义，作用域栏、命令面板和页面都从那里取。一次只看当前项目。

工单时间线的知识沉淀记录会链接到项目知识库的具体条目，知识库通过 `doc` 查询参数定位文件。历史事件以保存的路径显示入口。「版本迭代」的分析详情也用同样的方式链接被核对的知识条目，记忆条目链到「项目设置 → 角色记忆」。

「代码仓库」分区是 `ProjectReposPanel`（仓库表格），「版本迭代」分区是 `ProjectVersionsPanel`，两个独立页面。超管以外的账号只能读，看不到「添加仓库」「新建版本」「设为当前版本」「重新分析」「删除」。项目有当前版本时，代码仓库页说明默认分支跟随当前版本，切换分支的弹窗说明当前版本会一起更新。版本表格在有分析进行时每 3 秒刷新一次，其余时间每分钟刷新；新建版本时每个仓库都必须选引用（表单预填：之后的版本带入最新一条里的引用，第一个版本带入各仓库当前的默认分支），第一个版本自动成为当前版本，之后的版本可以勾选「创建后设为当前版本」。

约定：

- 超管可在「项目设置 → 项目档案」改名，或在「危险操作」中输入「项目代号/项目名称」确认删除。删除成功后返回全部项目。
- 页面是具名导出的函数组件（`export function XxxPage`），没有默认导出，也没有状态管理库。
- 外壳没有侧边栏。`AppLayout` 是一条顶栏（工作台、项目、系统设置，以及搜索、待协助角标和账号菜单），下面按路由挂一条作用域栏：项目内是返回「全部项目」、对象分区和「项目设置」入口，工单页是返回加所属项目的面包屑（紧凑布局只留所属项目一项，与返回同排）。当前项目的名称和切换只在顶栏的「项目」入口，作用域栏不再重复。设置分区（`settings/` 下五个，含「工单通知」）在页面内用左侧菜单切换，交互对齐系统设置的左置 Tabs；作用域栏的「项目设置」只负责进入第一个设置页。顶栏、作用域栏和页面内容共用 `.niuma-frame`，左右边缘对齐；两者整体吸顶。待协助角标与工作台共用 `['tickets', 'all']` 查询，随 `/live` 刷新。
- 顶栏的「项目」是拆分按钮（`ProjectNav`）：悬停展开菜单，点文案进入默认项目；触屏设备（主指针不可悬停）不响应悬停，点文案进入默认项目、点箭头开合菜单。菜单直接列至多 5 个项目，最近打开的在前，其余按项目列表顺序补足，末尾是「全部项目」，点击进入项目列表。列表和「全部项目」之间是搜索框：输入后按项目名称或 key（不分大小写）在全部项目里筛选，不限于最近打开的，结果替换上面的列表。列表是固定高度的窗口，行数取项目数与 5 的较小值，结果再多也只在窗口内滚动，输入框不会随结果数上下移动；结果比窗口少时窗口下方留白。↑↓ 在结果间移动，回车打开指向的结果（未指向时打开第一个），Esc 先清空搜索、再按一次关闭菜单。输入框有焦点时指针移开菜单也不关闭，失焦后仍按悬停处理。打开项目的任意页面就算一次选择，从项目列表或这个菜单进入都算；列表按账号存在 `localStorage` 的 `niuma:recent-projects:<用户 ID>`，最新在前，所以项目列表返回之前和下次登录时就能显示上次的项目。文案就是点击后去的地方：项目内是当前项目，项目列表页和没选过项目时是「全部项目」，其它页面是最近一次打开的项目。项目被删除或改名后随项目列表校正。从项目内切换时保留当前分区。紧凑布局（见下一条）只显示图标，没有文案，整个入口点按即开合菜单，并且始终按点击触发：桌面浏览器模拟手机时仍然报告可悬停。
- `overflow-x` 只能设在 `html` 上。设在 `body` 或 `#root` 上会让它们变成滚动容器，吸顶随之失效。
- 页面在紧凑布局下按手机版渲染：宽度不超过 767px，或者宽度不超过 959px、高度不超过 500px 且主指针是触摸（`pointer: coarse`），也就是横过来的手机，手机转向不会换来桌面布局。判断统一用 `utils/useMediaQuery.ts` 的 `useMediaQuery(COMPACT_LAYOUT_QUERY)`，`styles/app.css` 的媒体查询与它保持一致。平板和窄的桌面窗口仍用桌面布局。
  - 项目的工单列表用 `MobileTicketList` 的卡片代替表格：每张卡片是编号、状态、优先级、人工处理标记、最近活动时间、两行以内的标题和来源，状态已是「人工处理中」或「已转人工」时不再加人工处理标记；点卡片进入工单页，不打开侧边预览，也没有勾选和批量操作；卡片右下的菜单只列该状态下可用的操作。每页 20 条，换项目或改筛选回到第一页。`TicketToolbar` 在紧凑布局让搜索独占一行、两个筛选并排，末行是「只显示打开的工单」和「新建工单」，宽度 600px 以上时搜索和两个筛选同排。从卡片进入工单后返回（工单页的「返回」或浏览器的后退），列表回到离开时的筛选、页码和滚动位置：离开时的状态按项目记在 `sessionStorage` 的 `niuma:ticket-list:<项目 ID>`，只用于下一次进入，其它方式进入列表都从默认状态开始。
  - 工单详情（`TicketDetailPage`）的头部列出编号、状态、处理模式、问题类型、优先级和来源，下面是上报人、创建时间，以及有值时的认领人和解决版本。操作收成一个按钮加「更多操作」菜单：按钮取主操作（智能体继续处理、标记已修复、标记已解决，按此先后），没有主操作时取第一个；其余只剩一项时直接显示为按钮。技术协助投递、执行记录、工单关联、工单属性和模型消耗只在宽屏显示。
- 项目页是一个组件按路由分区渲染。访问过的分区保持挂载、只隐藏，切换分区时未保存的表单和编辑器内容不会丢；「运行状态」例外，每次进入都重新挂载以重放入场动画。切换分区会回到页面顶部。
- ⌘K / Ctrl K 打开命令面板（`CommandPalette`），可以跳转页面或项目，也可以按编号、标题搜索工单。顶栏的「搜索」和账号菜单里另有入口。
- 服务端状态一律走 TanStack Query 的 `useQuery` / `useMutation`，`queryKey` 以资源名开头；全局配置 `retry: false`、`refetchOnWindowFocus: false`。
- 所有请求经 `api/client.ts`，带 `credentials: 'include'`（Cookie 会话）；`FormData` 请求不设 `Content-Type`。接口报错时抛出 `Error(data.error)`。
- **新增或修改后端字段时同步改 `types/domain.ts`**，它是手写维护的，没有代码生成。
- 样式以 antd 组件与内联 `style={{}}` 为主；跨组件复用的少量类放在 `styles/app.css`（`niuma-*`）。没有 CSS Modules 或 Tailwind，不引入新的样式方案。
- 表格用固定列宽（`tableLayout="fixed"` 加数值 `scroll.x`），让一列弹性伸缩并截断；窄屏下整表横向滚动，操作列用 `fixed: 'right'` 保持可见。不要用 `scroll={{ x: 'max-content' }}`，列宽会退化成最小宽度，小屏上把操作列挤出视口。卡片里带工具栏的表格（工单表）加 `niuma-table-card--with-toolbar`，单元格左右内边距 16px，与工具栏、分页对齐；其它表格保持 antd 小号表格的 8px。列宽要把内边距算进去。
- 工单详情的「问题描述」默认展示正文，未关闭的工单可点「编辑」更新。「问题研判」由 AI 发布，有已发布记录时只读展示。附件列表中的图片可点「预览」打开。
- 工单详情的「工单时间线」默认只显示事件类型、操作者、时间与可读摘要（`TicketTimeline`）；点击单条或「全部展开」才渲染结构化详情和原始 payload。事件按发生时间先后排列，建单时一并归入的 IM 消息显示其实际发送时间，因此排在受理之前。
- 工单因排查达到上限转人工后，登录详情在答复上方直接显示最近一次排查阶段结论、待核对事项和接手动作。完整检查过程和证据仍可从时间线展开。
- 项目详情「角色记忆」的「变更历史」（`MemoryChangeHistory`）默认显示最近 10 条，每条带提交号、摘要、操作者与时间。超过 10 条时底部出现「查看更多（还有 N 条）」，每点一次向后端取 10 条；切换角色或离开页面后回到前 10 条。点「查看变更」在抽屉里按行显示该提交对 `MEMORY.md` 的 diff，新增行绿底、删除行红底。
- 界面文案中文，全局 `ConfigProvider locale={zhCN}`。
- `web/` 没有 ESLint / Prettier 配置，质量门禁只有 `tsc -b`（`noUnusedLocals` 与 `noUnusedParameters` 开启，未使用的变量会让构建失败）。
- IM 机器人回复和钉钉结论卡片打开 `/public/tickets/{id}/{signature}`。公开页只读，使用响应式布局，优先显示答复。列表与详情使用同一套来源显示规则。内部页优先显示问题现象，随后显示同一份答复和技术结论，工单关联位于侧栏。持有链接即可查看，签名使用存储目录中的 `ticket-link.key`，部署时需持久化该目录，多实例需共用签名密钥。校验签名前会把 URL 末尾签名合法字符集（base64url 字母表）之外的尾部标点截掉，避免 IM 把 markdown 链接的右括号并进链接导致打不开。
- 已登录页面通过 `GET /live` 在状态变化时刷新运行拓扑、工单列表和工单详情。打开「运行状态」时卡片淡入。所有运行中的 Agent 卡片高亮并显示流动边缘，记忆反思采用实际运行记录。光球由 `flow` 事件触发，从源卡片飞向目标卡片。未关闭工单保留卡片，以显示结束后的结果交接。系统设置为减少动态效果时停用这些动画。工单详情在最近一次运行进入 `running` 时另订阅该运行的步骤 SSE。
- 登录页的演示账号文案只在 Vite 开发服务器渲染，并且 `GET /auth/login-options` 的 `dev_seed` 为 true。生产构建会把这段文案编译掉。

### 内嵌构建

`web/embed_dist.go`（`//go:build embedweb`）把 `dist/` 嵌进二进制并做 SPA 回退（找不到的路径返回 `index.html`）；`web/embed_stub.go`（`//go:build !embedweb`）让 `SPAHandler()` 返回 nil。开发时前端走 Vite，后端不带标签即可。
