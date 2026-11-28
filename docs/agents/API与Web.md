# API 与 Web 前端

改 `internal/api`、`internal/auth`、`web/**` 前必读。所有 HTTP 入口都在 [`internal/api/server.go`](../../internal/api/server.go) 的 `Router()` 里，新增路由必须登记到本文的路由表。

## 1. 约定

- 前缀 `/api/v1`，请求与响应都是 JSON；SPA 静态资源挂在 NotFound 回退上。
- 列表接口返回 `{"items": [...]}`；单对象接口直接返回对象；创建返回 `201`。
- 失败统一返回 `{"error": "<message>"}`（`writeErr`），面向用户时 message 用中文（如"用户名或密码错误"）。
- 时间一律 UTC，序列化为 RFC 3339；字段名 snake_case。

## 2. 鉴权与会话（`internal/auth`）

- `POST /auth/login` 支持内部账号（bcrypt）以及启用后的 LDAP 账号。两种登录共享会话机制。会话令牌存 Store（`auth_sessions` 表），TTL 7 天：用 PostgreSQL 时重启后仍有效，内存存储下重启即失效。
- LDAP 先使用服务账号在 Base DN 下搜索单一匹配，再使用用户凭证绑定。采用 LDAPS 或 StartTLS 并校验服务端证书。LDAP 首次登录建普通账号，与同名内部账号分别存储。
- Cookie 名 `niuma_session`，带 `HttpOnly`、`SameSite=Lax`、`Path=/`。
- 已登录账号可访问所有项目、处理工单与编辑知识库。管理员可创建项目和内部账号、修改后台与 Project 配置，以及管理角色记忆。历史项目管理员、研发和只读角色均获得普通账号的权限。已有成员数据保留，当前授权不读取成员记录。
- handler 里用 `auth.CurrentUser(r.Context())` 取当前用户；事件里的 actor 记为 `human:<用户名>`。
- 浏览器跨源写操作由 Go 的 `CrossOriginProtection` 拒绝。开发环境使用 Vite 同源代理。

## 3. 路由表

路径均省略 `/api/v1` 前缀；除标注外都需要登录。

| 方法与路径 | 说明 |
| --- | --- |
| `GET /healthz` | 存活检查，不需要登录 |
| `GET /auth/login-options` | 无需登录，只返回 LDAP 可用标志和演示账号提示标志 |
| `GET /public/tickets/{id}/{signature}` | 凭签名链接免登录读取单张工单。返回编号、标题、状态、优先级、受理及更新时间，以及已保存的人工结论（优先）或对外处理建议，以及修复版本、待补充问题和最新已发送人工回复。另返回现象、最新问题研判与公开排查经过，事件仅含固定投影字段 |
| `POST /auth/login`、`POST /auth/logout` | 登录、登出。登录可传 `source=local\|ldap`，默认 `local` |
| `POST /webhooks/dingtalk/{project_id}` | 钉钉企业内部应用机器人 HTTP 回调（不需登录）；配置 `dingtalk_app_secret` 时校验 `timestamp`/`sign`，验签与解析后立即返回 200 并后台异步分发到调度 Agent 或静默归入工单 |
| `GET /me` | 当前用户 |
| `GET /users`、`POST /users` | 超管读取账号列表或创建本地账号，密码须 6 至 72 字节 |
| `PUT /users/{id}`、`DELETE /users/{id}` | 超管编辑账号（姓名、角色、启停、钉钉 ID、重置密码）或删除账号；禁止自删/停用自己或最后一个管理员 |
| `GET /projects`、`POST /projects` | 项目列表、创建（key 自动转大写） |
| `GET /projects/{id}` | 项目详情，附 `resolved_models` |
| `GET /projects/{id}/dingtalk/status` | 已登录。查看项目专属钉钉机器人（`dingtalk_bot`）或系统继承模式的运行态与 Stream 连接状态 |
| `GET /projects/{id}/dingtalk/debug` | 已登录。本进程最近收到的该项目机器人 HTTP / Stream 消息，最多 200 条，含脱敏后的原始报文。`sessionWebhook`、token、secret 不回显。未启用项目专属机器人时，一并返回系统 Stream 上未能路由到任何项目的报文。重启后清空。不含 dws 轮询 |
| `DELETE /projects/{id}/dingtalk/debug` | 已登录。清空该项目的调试记录；未启用专属机器人时同时清空未路由记录 |
| `PUT /projects/{id}/profile` | 更新项目档案 `profile_md` |
| `PUT /projects/{id}/agent-config` | **整体替换** `agent_config`；模型字段必须是系统已定义且类型匹配的档位名或留空，否则 400。`dingtalk_bot.app_secret`、通知 Webhook、外部源 `dsn` / `headers` 只写不回显，省略原字段时保留已有值；保存后即时热更新项目机器人与 Stream 连接 |
| `POST /projects/{id}/external-sources/test` | 仅超管。测试项目外部知识源（MCP / 只读 SQL / 钉钉文档）连通性，返回 `ok` 与耗时 |
| `GET /projects/{id}/repos` | 已登录可读。列出项目配置的代码仓库（含 `has_secret`、`last_synced_at` 与脱敏后的 `last_sync_error`，不含 `secret`） |
| `POST /projects/{id}/repos`、`PUT`、`DELETE /projects/{id}/repos/{repo_id}` | 仅管理员。新增、更新、删除项目代码仓库；更新时 `secret` 留空保留原值，传 `clear_secret=true` 清除 |
| `GET`、`PUT /projects/{id}/agent-memory/{role}` | 读取、人工编辑私有记忆（写 Git 提交与变更记录） |
| `GET /projects/{id}/agent-memory/{role}/changes` | 记忆变更记录 |
| `POST /projects/{id}/agent-memory/{role}/reflect` | 仅超管。同步反思当前项目最近 20 张工单，成功返回 `200`、`status=completed`、`git_commit` 与 `message`。无样本或记忆并发修改返回 `409` |
| `POST /projects/{id}/agent-memory/{role}/rollback` | `git revert` 指定提交 |
| `GET /projects/{id}/kb/tree` | 知识库目录（含 frontmatter） |
| `GET`、`PUT`、`DELETE /projects/{id}/kb/file` | 读、写、删知识条目；读与删用查询参数 `path`，写带 `path`、`content`、`reason` |
| `POST /projects/{id}/kb/search` | `{query, top_k, include_deprecated}` |
| `GET /projects/{id}/kb/history` | 最近 30 条提交 |
| `POST /projects/{id}/kb/rollback` | `{commit}` |
| `POST /projects/{id}/kb/import` | `multipart/form-data`（`file` 为 `.zip` 压缩包，可选 `instructions` 迁移说明）；安全解包后异步启动知识库迁移智能体，返回 `202` 与 `KBImportJob` |
| `GET /projects/{id}/kb/imports` | 项目知识库迁移任务列表 |
| `GET /projects/{id}/kb/imports/{job_id}` | 单个知识库迁移任务详情（含写入条目、跳过项、警告与关联 `run_id`） |
| `GET /projects/{id}/qa-records?page=1` | 已登录。项目问答记录按时间倒序分页，每页 20 条。返回 `items` 与 `has_more`，记录包含脱敏问题、结论、转单结果与问答模型用量。 |
| `GET /tickets` | 全部工单；筛选参数 `project_id`、`status`、`mode`、`issue_kind`、`q` |
| `GET`、`POST /projects/{id}/tickets` | 项目工单列表、创建（`title` 必填；`priority` 只接受 P1–P4，空值和其他写法记为 P3；建单时同事务写入工单 Agent 事件） |
| `GET /tickets/{id}`、`GET /tickets/{id}/timeline` | 工单详情与登录时间线。详情含 revision、symptom_version、现象、公开研判和当前协助请求 ID |
| `POST /tickets/{id}/actions` | `{action, reason}`；`action` 取 `takeover`、`claim`、`close`、`reopen`、`return_to_ai`；仅人工处理中的工单可显式交回智能体，此动作写入人工期间补充条数、文字条数和附件数并唤醒；`close` 可带 `resolution`（`resolved\|unresolved\|duplicate\|invalid`）和 `human_conclusion_md`，结果与关闭同事务保存。无既有且没有新结论时拒绝关闭 |
| `POST /tickets/{id}/tech-assist` | 工单协作补充：`multipart/form-data`（`content_md` 加多个 `files`）或 JSON（`content_md`、`files`）；上传文件以唯一文件名保存到 `<data_dir>/attachments/<工单ID>/tech_assist/`，请求上限 64 MiB。AI 处理中的工单提交后进入排查并唤醒智能体。人工处理中仅记录，交回智能体时一并传入。新页面的显式协助提交包含 assist_request_id、expected_revision、client_request_id，过期返回 409。已关闭工单的协作区只读 |
| `POST /tickets/{id}/supplements` | 普通文字或附件补充。需要 client_request_id。等待技术协助时仅记录材料，不恢复 Agent 或改变协助起算时间 |
| `PUT /tickets/{id}/symptom` | 人工更正现象，提交同单来源、理由、expected_symptom_version 与 client_request_id |
| `POST /tickets/{id}/findings` | 人工发布公开研判，提交本单依据、expected_revision 和 client_request_id。可引用同单旧研判作更正 |
| `GET /tickets/{id}/duplicates` | 双向重复工单关系、有效重复数、知识复盘状态。反向关系用 cursor 分页 |
| `PUT /tickets/{id}/duplicate` | 更正、建立或撤销重复关联。关联目标限定同项目已解决工单，target_id 为 null 时撤销 |
| `GET /tickets/{id}/assist-deliveries` | 逐目标技术协助通知回执，隐藏收件人、配置指纹和凭证 |
| `POST /tickets/{id}/assist-deliveries/{delivery_id}/retry` | 重试本轮协助的指定目标，已受理的目标不可重发 |
| `POST /tickets/{id}/knowledge-review` | 提交原单复核理由和 expected_input_version，选择重新核验或继续停用 |
| `GET /tickets/{id}/tech-assist/files` | 已登录即可。列出该工单 `tech_assist/` 下的普通文件，兼容旧文件名与 `file_<唯一ID>_原名`。不含目录、符号链接和其他非普通文件；目录不存在时 `items` 为空 |
| `GET /tickets/{id}/tech-assist/file?name=` | 已登录即可。按单个文件名读取上述目录中的一个普通文件。txt、text、log、md、markdown、json、yaml、yml、csv、toml、ini、conf、cfg 以 `text/plain` 内联；png、jpeg、gif、webp 以内联光栅图返回。HTML、SVG 及其他类型仅以 `application/octet-stream` 附件下载，并设置 `X-Content-Type-Options: nosniff` 与 `Content-Security-Policy: sandbox`，避免活动内容同源内联。拒绝目录外路径、目录和符号链接。详情页文本预览最多读取前 256 KiB |
| `POST /tickets/{id}/mark-fixed` | `{fixed_version, fix_ref, note_md, notify_reporter}`；`note_md` 会覆盖人工结论 |
| `POST /tickets/{id}/relay-reply` | `{content}`；人工代发回复到原钉钉群会话（豁免 `OutboundGuard`）并写时间线 |
| `PUT /tickets/{id}/human-conclusion` | 写入非空人工结论。处理结果卡片优先显示人工结论 |
| `GET /tickets/{id}/export` | 流式返回 zip（`ticket.json`、`README.md`、`timeline.jsonl`、`agent/`、`attachments/`） |
| `GET /agent-runtime` | 已登录。按项目返回运行拓扑：钉钉 IM、Web 建单、调度 Agent、问答 Agent，以及未关闭工单上的工单 Agent、知识库迁移、知识整理和记忆反思。状态来自工单、最近一次运行记录和迁移任务。工单卡片另带该工单工单 Agent 的输入、输出和调用次数 |
| `GET /live` | 已登录。SSE。工单、Agent 运行或知识库迁移写入提交后推送 `event: status`；模型调用写入后按运行节流推送 `kind=usage`。另推送 `event: flow` 表示实时消息交接。心跳 15 秒并复查会话 |
| `GET /tickets/{id}/agent/runs` | 工单的 Agent 运行记录 |
| `GET /tickets/{id}/model-usage` | 已登录。该工单工单 Agent 的模型用量（输入、输出、调用次数，按模型汇总）。调度 Agent 不计入。响应另含按北京时间聚合的 `days`、`weeks`、`months`，工单页不展示 |
| `GET /system/model-usage` | 仅超管。全部 Agent 的模型用量，按模型和角色汇总，并按北京时间给出 `days`（`YYYY-MM-DD`，每天另含 `models`）、`weeks`（周一 `YYYY-MM-DD`）、`months`（`YYYY-MM`）。没有调用的时段不出现 |
| `GET /agent-runs/{id}/events` | 运行事件 |
| `GET /agent-runs/{id}/stream` | SSE，回放已落库事件并订阅实时事件。知识库迁移与工单 Agent 都发布实时事件 |
| `GET`、`PUT /system/ldap` | 管理员读取或应用 LDAP 设置。绑定密码仅可写，响应只返回是否已设置。保存即时生效并写入 `system_config.yaml`，重启后优先于启动 YAML 和 `NIUMA_LDAP_BIND_PASSWORD`；要回到启动配置就删掉文件里的 `ldap` 段 |
| `GET`、`PUT /system/config`、`POST /system/config/reset` | 读写、重置系统配置；保存后写入 `system_config.yaml`，见 §4 |
| `POST /system/models/test` | 仅超管。测试指定供应商与模型档位（含自定义 `params`）的连通性，返回耗时与结果 |
| `GET`、`PUT /system/defaults` | 模型默认档位与沙箱镜像的简版读写 |
| `POST /system/sandboxes/check` | `{image}` 可选；沙箱环境自检 |
| `GET /system/dingtalk/status` | 仅超管。查看企业内部应用机器人接入模式（`http`/`stream`）、OpenAPI 兜底配置及 Stream 长连接实时状态 |
| `GET /system/dws/status` | 仅超管。查看 `dws` CLI 安装与登录态以及进行中的设备流登录会话 |
| `GET /system/dws/groups` | 仅超管。通过已登录的 `dws` CLI 读取助理账号已加入的钉钉群列表，供项目绑定 |
| `POST /system/dws/login/device` | 仅超管。启动 `dws auth login --device` 设备流登录，返回验证 URL 与设备码 |
| `GET /system/dws/login/device` | 仅超管。轮询设备流登录状态与实时输出 |
| `POST /system/dws/login/cancel` | 仅超管。取消进行中的 `dws` 设备流登录 |
| `POST /system/dws/logout` | 仅超管。清除当前 `dws` 配置目录的钉钉登录态 |

## 4. 配置接口的语义

- `PUT /system/config` 里 `sandbox / channel / harness / notify / retention` 是**整段替换**；`channel.dingtalk_app_secret` 只写不回显（留空保留原值，响应通过 `has_dingtalk_app_secret` 标识）；`llm` 是逐字段合并，provider 的 `api_key` 可写但不回显（留空保留原值，响应通过 `has_api_key` 表示是否已配置）。调用方必须回传完整段落。`server` 只接受 `public_base_url`：空字符串清空，省略该段则保留原值。地址须是 `http` 或 `https` 根地址，不能带账号、路径、参数或锚点，末尾斜杠会被去掉。管理台在「系统设置 → 基础设置」编辑。该地址用于钉钉回调、机器人消息和结论卡片中的工单链接，以及邮件和群通知里的处理链接。响应另有 `default_public_base_url`：配置为空时链接使用这个本机地址（`http://127.0.0.1` 加监听端口）。正式部署必须填写外部地址。
- `api_key`、`session_secret`、SMTP 密码与 LDAP 绑定密码永远不出现在响应里（`json:"-"`），`api_key_env` 可见。响应里的 `server` 只有 `public_base_url`。
- `reset` 把 `server`、`database`、`storage` 之外的段落恢复为 `config.Default()`（默认仅预置对话大模型，其余多模态与向量能力默认留空）。`public_base_url` 属于 `server`，恢复默认时保留。
- Embedding 允许在系统设置中修改或清空；若发生变更，接口返回 `embedding_changed: true` 与 `warnings` 提醒重建向量索引。
- 保存成功后整份写入 `<data_dir>/system_config.yaml`（权限 0600）。启动时 `config.ApplyRuntimeConfig` 用文件里的段落覆盖 YAML 和环境变量，优先级见[本地运行与配置](本地运行与配置.md) §2。写入失败只记一条 `persist ... failed` 警告日志，接口仍返回成功。已构造的组件（如 `sandbox.Manager`）在创建时拷贝了配置，不会感知后续修改。
- 多数 handler 把 store 返回的任意错误都当成 404，数据库故障也会表现为 not found。

## 5. SSE（`api/sse.go`）

有两条 SSE。

`GET /live` 推送状态变化，不推每一步进度。`store.SetChangeNotifier` 在工单、Agent 运行、知识库迁移写入提交后调用；模型调用不走它，`api` 对每个运行每 5 秒至多发一条 `kind=usage`，客户端收到后只刷新用量视图。事件是 `event: status`，`data` 为 `{kind, project_id, ticket_id, run_id}`。`kind` 取 `ticket`、`run`、`usage`、`kb_import`。订阅缓冲 8 条，满了丢掉一条并改发 `kind=refresh`，让客户端整页重拉。连接先发 `event: ready`。每 15 秒心跳并复查会话。

同一连接上的 `event: flow` 携带 `{kind, project_id, from, to}`，端点为角色标识、入口标识或工单 ID。钉钉消息交给调度、成功发出的自动回复、问答往返、工单任务交接、结果交给调度以及调度关单后实际启动知识整理时推送。事件不含消息正文与会话标识，不落库、不补发，订阅缓冲满时可以丢弃。

`SSEBroker` 按 `run_id` 订阅运行步骤；事件格式是 `id: <事件ID>`、`event: <类型>`、`data: <JSON>`。每个订阅的缓冲是 32 条，满了直接丢弃。两类 Agent 落库后调用 `Publish`。SSE 支持 `Last-Event-ID`，缓冲缺口从 Store 补齐，并在心跳时重新检查会话。

## 6. Web 前端（`web/`）

技术栈：React 18、TypeScript（strict）、Vite 6、Ant Design 5、TanStack Query 5、React Router 7，包管理用 pnpm。

```text
web/src/
├── api/client.ts          # 唯一的 HTTP 封装：request<T>() 与 api.* 方法
├── types/domain.ts        # 与 Go 结构体一一对应的类型（snake_case）
├── App.tsx                # QueryClient、路由表、AuthGate（未登录显示 LoginPage）
├── layouts/               # AppLayout（顶栏加作用域栏的外壳）、ProjectScopeBar、TicketScopeBar、projectSections（项目分区的路径映射）、navigation（顶栏入口）、ProjectNav（顶栏的项目菜单）、recentProjects（最近选择的项目）
├── components/            # PageHead、CommandPalette（⌘K 搜索）、CodeEditor（CodeMirror 6）、AccountsPanel、ProjectReposPanel、ProjectRuntimePanel、ProjectDingTalkGroupsCard、DingTalkMessageDebug、AgentExecutionRecords、TicketTimeline、kb/ProjectKBPanel、TicketBadges、LDAPSettingsButton
└── pages/                 # Dashboard、TicketDetail、Projects、ProjectDetail、SystemSettings、Login
```

路由：`/`、`/projects`、`/tickets/:id`、`/system`（`/agents`、`/tickets`、`/knowledge` 重定向至 `/projects`），以及项目分区 `/projects/:projectId/{section}`。对象分区是 `tickets`（工单）、`qa`（问答记录）、`runtime`（运行状态）、`knowledge`（知识库）、`repos`（代码仓库）；配置分区在 `settings/` 下，有 `dingtalk`、`profile`、`agents`、`memory`。`/projects/:projectId` 跳转到 `tickets`，旧的 `?tab=<分区键>` 链接跳转到对应路径，分区键不变。分区与路径的对应关系只在 `layouts/projectSections.ts` 定义，作用域栏、命令面板和页面都从那里取。一次只看当前项目。

约定：

- 页面是具名导出的函数组件（`export function XxxPage`），没有默认导出，也没有状态管理库。
- 外壳没有侧边栏。`AppLayout` 是一条顶栏（工作台、项目、系统设置，以及搜索、待协助角标和账号菜单），下面按路由挂一条作用域栏：项目内是返回、项目切换器、对象分区和「项目设置」入口，工单页是返回加所属项目的面包屑。设置分区（`settings/` 下四个）在页面内用左侧菜单切换，交互对齐系统设置的左置 Tabs；作用域栏的「项目设置」只负责进入第一个设置页。顶栏、作用域栏和页面内容共用 `.niuma-frame`，左右边缘对齐；两者整体吸顶。待协助角标与工作台共用 `['tickets', 'all']` 查询，随 `/live` 刷新。
- 顶栏的「项目」是拆分按钮（`ProjectNav`）：悬停展开菜单，点文案进入默认项目；触屏设备（主指针不可悬停）不响应悬停，点文案进入默认项目、点箭头开合菜单。菜单直接列至多 5 个项目，最近打开的在前，其余按项目列表顺序补足，末尾是「全部项目」，点击进入项目列表。打开项目的任意页面就算一次选择，从项目列表、作用域栏切换器或这个菜单进入都算；列表按账号存在 `localStorage` 的 `niuma:recent-projects:<用户 ID>`，最新在前，所以项目列表返回之前和下次登录时就能显示上次的项目。文案就是点击后去的地方：项目内是当前项目，项目列表页和没选过项目时是「全部项目」，其它页面是最近一次打开的项目。项目被删除或改名后随项目列表校正。从项目内切换时保留当前分区。
- `overflow-x` 只能设在 `html` 上。设在 `body` 或 `#root` 上会让它们变成滚动容器，吸顶随之失效。
- 项目页是一个组件按路由分区渲染。访问过的分区保持挂载、只隐藏，切换分区时未保存的表单和编辑器内容不会丢；「运行状态」例外，每次进入都重新挂载以重放入场动画。切换分区会回到页面顶部。
- ⌘K / Ctrl K 打开命令面板（`CommandPalette`），可以跳转页面或项目，也可以按编号、标题搜索工单。顶栏的「搜索」和账号菜单里另有入口。
- 服务端状态一律走 TanStack Query 的 `useQuery` / `useMutation`，`queryKey` 以资源名开头；全局配置 `retry: false`、`refetchOnWindowFocus: false`。
- 所有请求经 `api/client.ts`，带 `credentials: 'include'`（Cookie 会话）；`FormData` 请求不设 `Content-Type`。接口报错时抛出 `Error(data.error)`。
- **新增或修改后端字段时同步改 `types/domain.ts`**，它是手写维护的，没有代码生成。
- 样式以 antd 组件与内联 `style={{}}` 为主；跨组件复用的少量类放在 `styles/app.css`（`niuma-*`）。没有 CSS Modules 或 Tailwind，不引入新的样式方案。
- 表格用固定列宽（`tableLayout="fixed"` 加数值 `scroll.x`），让一列弹性伸缩并截断；窄屏下整表横向滚动，操作列用 `fixed: 'right'` 保持可见。不要用 `scroll={{ x: 'max-content' }}`，列宽会退化成最小宽度，小屏上把操作列挤出视口。卡片里带工具栏的表格（工单表）加 `niuma-table-card--with-toolbar`，单元格左右内边距 16px，与工具栏、分页对齐；其它表格保持 antd 小号表格的 8px。列宽要把内边距算进去。
- 工单详情的「工单时间线」默认只显示事件类型、操作者、时间与可读摘要（`TicketTimeline`）；点击单条或「全部展开」才渲染结构化详情和原始 payload。
- 界面文案中文，全局 `ConfigProvider locale={zhCN}`。
- `web/` 没有 ESLint / Prettier 配置，质量门禁只有 `tsc -b`（`noUnusedLocals` 与 `noUnusedParameters` 开启，未使用的变量会让构建失败）。
- 钉钉机器人回复和结论卡片打开 `/public/tickets/{id}/{signature}`。公开页只读，使用独立的响应式布局。持有链接即可查看，签名使用存储目录中的 `ticket-link.key`，部署时需持久化该目录，多实例需共用签名密钥。
- 已登录页面通过 `GET /live` 在状态变化时刷新运行拓扑、工单列表和工单详情。打开「运行状态」时卡片淡入。所有运行中的 Agent 卡片高亮并显示流动边缘，记忆反思采用实际运行记录。光球由 `flow` 事件触发，从源卡片飞向目标卡片。未关闭工单保留卡片，以显示结束后的结果交接。系统设置为减少动态效果时停用这些动画。工单详情在最近一次运行进入 `running` 时另订阅该运行的步骤 SSE。
- 登录页的演示账号文案只在 Vite 开发服务器渲染，并且 `GET /auth/login-options` 的 `dev_seed` 为 true。生产构建会把这段文案编译掉。

### 内嵌构建

`web/embed_dist.go`（`//go:build embedweb`）把 `dist/` 嵌进二进制并做 SPA 回退（找不到的路径返回 `index.html`）；`web/embed_stub.go`（`//go:build !embedweb`）让 `SPAHandler()` 返回 nil。开发时前端走 Vite，后端不带标签即可。
