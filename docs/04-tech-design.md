# 04 技术方案

> 版本：v0.1 · 关联：[架构](02-architecture.md) · [Spec](03-spec.md) · [待确认与 Spike](05-review-and-open-issues.md)

## 1. 技术栈

| 层 | 选型 | 理由 |
|----|------|------|
| 后端语言 | Go 1.23+ | 已确认（D03）；单二进制部署；并发模型适合 Actor/队列 |
| HTTP | `go-chi/chi` + 标准库 `net/http` | 轻量、无魔法 |
| 数据库 | PostgreSQL 16 + `pgvector` | 业务、队列、全文、向量全在一处（D21） |
| DB 访问 | `jackc/pgx/v5` + `sqlc` 生成代码 | 类型安全、无 ORM 负担 |
| 迁移 | `pressly/goose` | |
| 队列/定时 | `riverqueue/river`（基于 PG 的任务队列，含周期任务） | 不引入 Redis；事务内入队，保证一致性 |
| 中文分词 | `go-ego/gse`（纯 Go） | 在 Go 侧分词后写入 `tsvector('simple')`，**不需要装 zhparser/pg_jieba 等 PG 扩展** |
| 向量 | `pgvector/pgvector-go` | HNSW 索引 |
| LLM | OpenAI 兼容协议客户端（`openai/openai-go` 指定 base_url，或自研薄封装） | 国产模型普遍提供 OpenAI 兼容接口 |
| MCP | `modelcontextprotocol/go-sdk`（官方 Go SDK） | 外部知识源/工具 |
| 钉钉机器人 | `open-dingtalk/dingtalk-stream-sdk-go` + 钉钉 OpenAPI | Stream 模式无需公网入口 |
| 钉钉群消息/文档 | 官方 `dws`（DingTalk Workspace CLI）子进程调用 | 用户身份拉群消息、读钉钉文档（D08） |
| 沙箱 | Docker Engine API（Go client） | 已确认（D27） |
| Git | 系统 `git` 命令 | 镜像、worktree、log/blame 最稳 |
| 前端 | React 18 + TypeScript + Vite + Ant Design + TanStack Query + React Router | 已确认（D30）；Ant Design 适合中后台 |
| Markdown 编辑 | `@uiw/react-md-editor` 或 Monaco | 知识库编辑、人工结论 |
| 可观测 | `log/slog` JSON 日志 + Prometheus 指标 + 可选 OpenTelemetry | |

## 2. 工程结构

```text
mendora/
├── cmd/mendora/                 # main：server / worker / migrate / admin 子命令
├── internal/
│   ├── app/                     # 依赖装配、生命周期
│   ├── config/
│   ├── store/                   # sqlc 生成代码、事务助手、迁移
│   ├── channel/                 # 接入层接口与统一模型
│   │   └── dingtalk/            # Stream 机器人、dws 同步、卡片、媒体下载
│   ├── conversation/            # 消息仓库、触发器、归属引擎、同步调度
│   ├── media/                   # 下载、存储、派生（解压/转写/抽帧/缩略图）
│   ├── harness/                 # Agent Harness（与业务无关）
│   │   ├── runtime/             # 推理循环与证据守卫
│   │   ├── session/             # 事件日志、重建、压缩
│   │   ├── memory/              # Agent 私有记忆（Markdown + Git + 定时反思）
│   │   ├── contextmgr/          # 上下文预算与组装
│   │   ├── tool/                # 工具接口、注册表、权限
│   │   ├── sandbox/             # Docker 沙箱与环境自检
│   │   ├── llm/                 # LLM 网关、分级默认解析、计量
│   │   ├── mailbox/             # 基于 river 的收件箱
│   │   └── supervisor/          # 实例管理、并发控制、恢复
│   ├── agents/                  # 三类业务 Agent：提示词、工具集、事件处理
│   │   ├── dispatcher/
│   │   ├── ticketagent/
│   │   └── curator/
│   ├── tools/                   # 业务工具实现（工单、知识、附件、IM 发送……）
│   ├── project/
│   ├── ticket/                  # 状态机、时间线、导出
│   ├── knowledge/
│   │   ├── builtin/             # Markdown + Git
│   │   ├── index/               # 分块、上下文增强、嵌入、全文
│   │   ├── retrieval/           # 混合检索、RRF、重排
│   │   └── sources/             # mcp / sql / dingtalkdoc / httpkb
│   ├── repo/                    # 镜像、fetch、快照、worktree
│   ├── notify/                  # 策略、渠道、认领、升级
│   ├── auth/                    # 本地账号、会话、RBAC
│   ├── api/                     # HTTP handlers、SSE
│   └── observability/
├── prompts/                     # 各 Agent 提示词模板（embed 进二进制，可被 project 配置追加）
├── web/                         # React 前端（构建产物 embed 进二进制）
├── deploy/
│   ├── docker-compose.yml
│   ├── sandbox/                 # 参考 dt-deploy-platform/docker/ai-agent-runtime
│   │   ├── Dockerfile
│   │   ├── requirements.txt
│   │   ├── build-image.sh       # 支持 amd64/arm64、代理、tar.gz 离线导出
│   │   └── README.md
│   └── mendora.example.yaml
├── eval/                        # 评测集与回放工具
└── docs/
```

`internal/harness` 不依赖任何业务包，未来可以单独抽出来复用。

## 3. Agent Harness 设计

### 3.1 核心接口

```go
// 工具
type Tool interface {
    Name() string
    Description() string
    Schema() json.RawMessage            // JSON Schema
    Permission() Permission              // ReadOnly / WriteWorkspace / External / IMSend ...
    Yields() bool                        // 调用后结束本次运行（request_info / submit_conclusion ...）
    Run(ctx context.Context, call ToolCall, env *ToolEnv) (ToolResult, error)
}

// 工具执行环境：由运行时注入，Agent 无法伪造
type ToolEnv struct {
    ProjectID  string
    TicketID   string                    // 工单 Agent 才有
    AgentID    string
    Sandbox    sandbox.Handle            // 可空
    Emit       func(Event)               // 写事件日志
}

// Agent 定义（三类业务 Agent 各实现一个）
type AgentSpec interface {
    Role() Role
    Tools() []Tool
    ModelProfile(cfg ProjectConfig) string
    BuildContext(ctx context.Context, inst *Instance, trigger Event) (*Context, error)
    Limits(cfg ProjectConfig) Limits
}
```

### 3.2 推理循环

```text
func Run(inst, trigger):
    ctx := spec.BuildContext(inst, trigger)        # 常驻前缀 + 会话历史（可能已压缩）+ 新的收件箱消息
    for step := 0; ; step++:
        if overBudget(step, tokens, elapsed): return stop(budget)
        ctx.drainInbox()                            # 运行中到达的新信息插在这里
        if ctx.tokens > compactThreshold: ctx = compact(ctx)   # §3.4
        resp := llm.Chat(ctx, tools)                # 流式；写 llm_request/llm_response 事件
        if resp.noToolCalls:
            if spec.requiresTerminalTool: ctx.add(提醒必须调用终结工具); continue
            return stop(end_turn)
        results := execute(resp.toolCalls)          # 只读工具可并行；写类工具串行；逐个做权限校验
        ctx.add(resp, results)
        if anyYield(results): return stop(yield)
```

- **可取消**：每次运行带 `context.Context`，`ticket.mode_changed(→human)` 或 Web 上"取消"会取消它。
- **可恢复**：每条事件写进 `agent_events`（同时追加到 `sessions/<agent>/<run>.jsonl` 便于导出）。进程重启后从事件日志重建 `ctx`；运行中断的会被标记为 interrupted，由收件箱重新投递一条"恢复"事件。
- **不依赖模型的原生"思考"字段**：国产模型的推理内容格式不统一，统一只保存最终内容与工具调用；推理内容如有则作为可选字段存档，不回灌。

### 3.3 提示词结构与缓存友好

上下文按"稳定 → 易变"排序，最大化供应商前缀缓存命中（DeepSeek、通义等都支持前缀/上下文缓存）：

```text
1. 系统提示词（角色、客观证据铁律 / 非技术回复铁律、输出要求） ← 几乎不变
2. Project 档案 + 代码库清单 + 知识源清单                      ← project 级稳定
3. 本角色 Agent 私有记忆（MEMORY.md：Pinned + Learned）        ← 低频更新
4. 工单首份上下文（建单时快照）                                ← 工单级稳定
5. 压缩摘要（如有）
6. 历史轮次（工具调用/结果）
7. 新收件箱消息（提问人补充 / 技术协助回复与文件）
```

### 3.4 上下文管理

| 手段 | 做法 |
|------|------|
| 工具输出截断 | 超过 16KB 落盘到 `/workspace/.out/`，回传头 4KB + 尾 4KB + 路径 + 行数，Agent 需要时再 `read`/`grep` |
| 附件不直接塞进上下文 | 只放摘要（VLM 描述、压缩包目录、日志头尾）；需要细节时调工具 |
| 压缩 | 上下文超过模型窗口 70% 时，把较早的轮次交给模型生成"排查进展摘要"（已确认事实、已排除假设、关键证据位置、待验证问题、下一步），替换原轮次；原始事件仍保留在日志里 |
| 工单记忆 | 工单 Agent 每次运行结束前把关键进展写入 `ticket_note`，休眠后恢复时以工单摘要 + 最近排查记录作为可靠起点 |

### 3.5 工单 Agent 的生命周期实现

```mermaid
stateDiagram-v2
  [*] --> idle: 建单时创建实例
  idle --> running: 收件箱有事件
  running --> hibernated: 让出（等信息/已出结论）/ 预算到
  hibernated --> running: 新事件（补充/指导/重开）
  running --> idle: 运行失败（等待重试）
  hibernated --> terminated: 工单关闭 + 保留期结束
  running --> terminated: 工单转人工（取消）后关闭
  terminated --> [*]
```

- **running** 才占用沙箱容器和并发名额；**hibernated** 时容器停止（不删除），workspace 留在磁盘。
- 全局并发上限（默认 5）+ project 上限（默认 3），超出的事件在 river 队列里排队。
- 工单关闭后保留 7 天（可能重开），之后删除容器与工作树，workspace 打包进工单归档。

### 3.6 三类 Agent 的实现要点与私有记忆反思

**调度 Agent**

- 每个"事件"一次短运行（通常 1–4 步），LLM 按 `ResolveModel("dispatcher", projectCfg, systemCfg)` 解析（默认可走 fast 或全局统一默认）。
- river 队列按 `conversation_id` 分区串行（用 river 的唯一键/分区机制，或者 `pg_advisory_xact_lock(hash(conversation_id))`）。
- 被 @ 时先立刻触发一次 dws 增量拉取（最多等 3 秒），再拼上下文。
- 发言前统一走 `OutboundGuard`：
  1. **转人工静默硬拦截**：检查目标工单的 `handling_mode`，若为 `human`（已转人工/人工接管）直接拒绝发送并返回错误；
  2. **非技术视角审查**：拦截明显的代码路径、报错堆栈、SQL 语句块，要求调度 Agent 改写为面向不懂技术用户的通俗操作建议；
  3. 频率限制、敏感词兜底、长度限制、@ 对象校验。

**工单 Agent**

- 核心工具对齐 pi 的极简思路：`read / grep / glob / ls / write / edit / bash` + 少量业务工具。复杂分析（日志统计、压缩包展开、视频抽帧、离线 RapidOCR、Excel/PDF 解析）全部在预装全能沙箱内用 Python/Bash/Node 脚本完成。
- **客观证据守卫（`EvidenceGuard`）**：拦截 `submit_conclusion` 调用并做三项硬校验——① `evidence` 必填且至少一条可核验引用；② 引用的代码路径必须真实存在于本工单快照工作树、引用的 `file_id` 必须属于本工单；③ `unverified_gaps` 非空时不得标 `confidence=high`。不通过时作为 tool error 回传，逼迫 Agent 补查证据或改走 `request_info` / `request_tech_assist` / `request_escalation`。
- **技术协助（HITL）协作**：调用 `request_tech_assist` 后工单进入 `waiting_tech_assist`（`handling_mode` 仍为 `ai`），Agent 休眠；技术人员在 Web 提交补充文字与文件后，文件写入 `/attachments/tech_assist/` 并触发 `ticket.tech_assist_replied` 唤醒 Agent 继续排查。
- 系统提示词内置"证据优先排查方法论"：明确现象 → 查公共知识库与相似工单 → 定位代码与日志验证假设 → 无证据绝不猜，缺用户侧信息走 `request_info`，缺内部技术侧信息/日志走 `request_tech_assist`，超出范围或无法闭环走 `request_escalation`。

**总结 Agent 与私有记忆自学习（Reflection）**

- **单工单公共知识提炼**（`ticket.closed` 触发）：
  1. 读工单全量（消息、附件摘要、排查证据、AI 结论、人工结论、缺陷解决版本、上报人反馈）。
  2. 判断是否值得沉淀（快速工单、无效工单、纯闲聊跳过）。
  3. 生成候选知识（0–N 条，类型：faq/runbook/known_issue/module/environment/glossary；对已修复缺陷同步更新 `known-issues/` 的解决版本）。
  4. 每条候选：`kb_search` 找相似条目 → 决定 ADD / UPDATE / DELETE / NOOP（Mem0 方法）→ 调 `kb_write` / `kb_delete`。
  5. 一次 Git 提交，提交信息包含来源工单号与操作摘要，写 `kb_changes`。
- **夜间公共知识整理**（cron）：相似条目合并、冲突检测、过期标记、重建 `index.md`。
- **Agent 私有记忆定时自学习**（`timer.memory_reflect`，默认每日 03:00，也可 Web 手动触发）：
  1. 汇总上一周期内已关闭、转人工、走过技术协助、收到"未解决"反馈或被人工修正结论的工单样本。
  2. 按角色（`dispatcher` / `ticket` / `curator`）分别提取行为教训（例如：该提早追问哪些字段、哪些问题优先走技术协助而非转人工、哪些回复术语需要规避）。
  3. 读取对应角色的 `MEMORY.md`，合并/精简 `Learned` 区块并严格控制在 `max_chars` 以内；**代码层强校验 `Pinned` 区块未被改动**，否则拒绝写入。
  4. Git 提交并写 `agent_memory_changes`，关联样本工单号，支持 Web 端查看 diff、人工编辑与一键 `git revert` 回滚。

## 4. 沙箱

### 4.1 预构建全能执行镜像（参考 `dt-deploy-platform/docker/ai-agent-runtime`）

平台**运行时不拉取镜像**（适配私有化内网），通过 `deploy/sandbox/build-image.sh` 在可联网构建机上预先构建（支持 `amd64` / `arm64` 及国内清华 TUNA PyPI 镜像），再用 `docker save | gzip` 导出并 `docker load` 到运行主机。

```text
基础镜像：python:3.12-slim（默认标签 mendora-agent-runtime:3.12，系统与 Project 可覆写）
运行身份：非 root 10001:10001（agent），工作目录 /workspace，只读根文件系统，/tmp 为 tmpfs
预装工具与依赖（全量离线可用）：
  - 压缩包与文件：zip / unzip / p7zip-full / unrar-free / gzip / bzip2 / xz-utils / zstd / file / libmagic1
  - 音视频与图像：ffmpeg / ffprobe / sox + libsox-fmt-all / mediainfo / exiftool / imagemagick / webp
  - 办公文档与 PDF：poppler-utils(pdftotext/pdfimages) / qpdf / ghostscript / pandoc
                    + Python: pypdf / pdfminer.six / pdfplumber / pymupdf / pypdfium2 / pikepdf / reportlab
                    + openpyxl / xlsxwriter / xlrd / python-calamine / odfpy / python-docx / python-pptx / Pillow
  - 离线 OCR：rapidocr + onnxruntime（构建时预下载 PP-OCRv6 中英文 .onnx 模型并内置，断网可直接 OCR 截图与扫描件）
  - 代码与数据解析：git / ripgrep(rg) / fd / tree / jq / yq / xmlstarlet / miller / sqlite3 / psql / gawk / diffutils / patch / dos2unix
                    + Python: numpy / pandas / scipy / polars / pyarrow / duckdb / orjson / PyYAML / ruamel.yaml / lxml / beautifulsoup4 / sqlparse / sqlglot / chardet / charset-normalizer / matplotlib
                    + Node.js LTS（node / npm / npx / pnpm，挂链 /node_modules）
  - 中文字体与区域：fonts-noto-cjk / fonts-dejavu-core / zh_CN.UTF-8，matplotlib 默认优先 Noto Sans CJK SC 避免中文方框
挂载（仅 /workspace 可读写，其余根目录与外部文件全部只读）：
  /workspace                     读写  ← 每个 Agent 独立工作区（可自由读写、写脚本、解压分析）
  /readonly/repos/<name>         只读  ← 工单快照 commit 的 git worktree（源码只读）
  /readonly/attachments          只读  ← 本工单附件（含解压目录、派生物与 tech_assist/ 技术协助文件）
  /readonly/kb                   只读  ← 本 project 公共知识库
  /readonly/external/<name>      只读  ← 其余所有需 Agent 读取的外部文件统一挂载于此
网络：none（默认完全断网；绝不依赖运行时联网装包）
资源：2 CPU、4GB 内存、pids 512（可按 project 配）
命名：mendora-<project>-<ticket>
```

### 4.2 运行方式与环境自检

- 容器以 `sleep infinity` 常驻，`bash` 工具通过 Docker exec 执行命令，带超时与输出上限。
- 读写文件类工具（read/grep/write/edit）同样在容器内执行，保证路径与权限边界一致；主机侧不直接访问容器里的路径。
- 需要外部数据的工具（SQL、MCP、钉钉文档、知识检索）在**主机侧**执行，凭证不进容器；结果需要落文件时写入该工单的 `/workspace` 目录。
- **环境自检（`POST /system/sandboxes/check`）**：校验配置的执行镜像已在本地存在、以 `10001:10001` 启动测试容器并检查 `python3`/`node`/`rg`/`ffmpeg`/`7z`/`rapidocr` 可用性，返回结构化自检报告供 Web 展示。

### 4.3 安全说明

- mendora 需要 Docker socket 权限，相当于主机 root 权限。缓解：mendora 用独立系统用户运行；只允许创建带固定安全参数的容器（代码里写死，不接受 Agent 参数）；后续可换成 rootless Docker 或 gVisor（`runsc`）运行时，不改上层接口。
- 压缩包解压也在沙箱容器（一次性容器）里完成，限制总大小、文件数、压缩比、路径穿越。

## 5. LLM 网关

```go
type Provider interface {
    Chat(ctx context.Context, req ChatRequest) (ChatStream, error)   // 含 tools
    Embed(ctx context.Context, model string, inputs []string) ([][]float32, error)
    Rerank(ctx context.Context, model, query string, docs []string) ([]float64, error)
    Transcribe(ctx context.Context, model string, audio io.Reader) (Transcript, error)
}

// 分级模型解析：Project 角色覆写 > Project 默认 > 系统角色默认 > 系统全局默认
func ResolveModel(role AgentRole, proj ProjectAgentConfig, sys SystemModelConfig) ModelProfile
```

- **灵活配置粒度**：既可以只配一个系统全局默认模型供所有 Agent 使用，也可以在系统级或 Project 级为每一类 Agent（调度/工单/总结/记忆反思）及多模态能力单独指定不同的模型档位。
- 供应商适配：一期 OpenAI 兼容（通义 DashScope 兼容模式、DeepSeek、Kimi、GLM 均可）；Rerank/ASR 接口不统一的，单独写薄适配。
- 能力差异处理：
  - 工具调用不稳定的模型 → 网关做 JSON 修复与参数校验，校验失败把错误作为工具结果回给模型重试（最多 2 次）。
  - 不支持并行工具调用的 → 串行降级。
  - 多模态：图片走 vision 档模型（`inspect_image` 工具），纯文本截图亦可直接在沙箱用离线 RapidOCR 提取，主排查模型可以是纯文本模型。
- 可靠性：超时、指数退避、按 profile 配置 fallback 链、供应商级限流（令牌桶）。
- 计量：每次调用记录 tokens（含缓存命中 tokens）、耗时、成本，归属到 project/agent/ticket/run。
- 脱敏钩子：预留 `Redactor` 接口（请求出站前、响应回来后），一期为空实现（D26）。

## 6. 钉钉接入

### 6.1 机器人（每 project 一个应用）

| 能力 | 实现 |
|------|------|
| 接收 @ 消息、单聊消息 | Stream 模式订阅机器人消息回调（topic `/v1.0/im/bot/messages/get`）；解析 text / richText / picture / file / audio / video；解析引用（`isReplyMsg` / `repliedMsg`，字段兼容判空） |
| 卡片按钮回调 | Stream 订阅卡片回调 topic |
| 发消息 | 优先 OpenAPI 群发接口（按 openConversationId + robotCode）；`sessionWebhook` 作为快速通道（有过期时间） |
| @ 某人 | Markdown 消息中带 @，并在 at 参数中指定 userId（不同接口支持度需 Spike 验证） |
| 卡片 | 钉钉互动卡片：在卡片平台建模板（受理/补充/结论确认/状态），通过"创建并投放卡片"接口发送，通过更新接口原地刷新状态 |
| 下载附件 | 机器人消息文件下载接口（downloadCode → 临时 URL），收到即下载 |
| 新群发现 | 机器人被拉进群后的首条 @ 消息或事件 → 记录会话为"待绑定" |

每个 project 的 Stream 连接由一个 goroutine 管理：自动重连、心跳、状态上报到 `bot_apps.status`。

### 6.2 助理账号 + dws

- 部署时在服务器上安装 `dws`，用"技术支持助理"钉钉账号完成授权（Web 上"授权"按钮触发设备码流程，展示二维码/链接给管理员扫码）。每个助理账号一个独立的 dws 配置目录。
- **增量拉取**：`dws chat message list --group <id> --format json`（结合时间游标分页），默认每 30 秒一次，被 @ 时立即一次。
- **实时监听（优先评估）**：`dws event +listen-im --kind group` 长驻子进程，消费 JSON 输出流。如果稳定，就用"监听 + 低频轮询兜底（5 分钟）"替代 30 秒轮询。
- 封装为 `DwsClient`：子进程调用、超时、JSON 解析、错误分类（授权过期/限流/网络），授权过期时发渠道告警。
- 读钉钉文档：同样通过 dws 的文档能力，封装成 `dingtalk_doc` 知识源。
- 需要 Spike 验证的点（ID 映射、附件下载、限流、消息完整性）见 05 文档。

### 6.3 统一消息模型（简化）

```go
type InboundMessage struct {
    Channel        string
    ConvPlatformID string
    ConvType       ConvType      // group / direct
    PlatformMsgID  string
    Sender         PlatformUser
    SentAt         time.Time
    Kind           MsgKind
    Text           string
    Mentions       []PlatformUser
    MentionsBot    bool
    ReplyTo        *ReplyRef      // 引用
    Attachments    []AttachmentRef // 平台下载句柄
    Source         IngestSource   // push / pull
    Raw            json.RawMessage
}

type Sender interface {
    Capabilities() Capabilities
    SendText(ctx context.Context, to ConvRef, text string, opts SendOpts) (MsgRef, error)
    SendMarkdown(ctx context.Context, to ConvRef, title, md string, opts SendOpts) (MsgRef, error)
    SendCard(ctx context.Context, to ConvRef, card Card) (CardRef, error)
    UpdateCard(ctx context.Context, ref CardRef, card Card) error
}
```

## 7. 附件处理流水线

```mermaid
flowchart LR
  A["收到附件句柄"] --> D["立即下载"] --> H["sha256 去重入库"]
  H --> T{"类型"}
  T -- 图片 --> I["缩略图 + VLM 描述"]
  T -- 压缩包 --> Z["沙箱内安全解压 + 目录树"]
  T -- 音频 --> S["ASR 转写（带时间戳）"]
  T -- 视频 --> V["ffmpeg 抽关键帧 + 音轨转写"]
  T -- 文本/日志 --> L["编码识别 + 头尾预览 + 行数/时间范围"]
  T -- 其它 --> O["file 识别类型，只记录元数据"]
  I & Z & S & V & L & O --> M["写入 derived，供 Agent 摘要/工具使用"]
```

- 派生任务走 river 队列异步执行；调度 Agent 拼上下文时，未完成的派生显示为"处理中"。
- VLM 描述在附件入库时就做（成本小），方便调度 Agent 判断归属；视频转写按需（工单 Agent 调用时）做。

## 8. 知识库方案

### 8.1 选型依据

| 来源 | 结论 | 采纳方式 |
|------|------|---------|
| Anthropic Contextual Retrieval | 给每个分块加上"所属文档/章节的上下文"后再做嵌入和 BM25，检索失败率显著下降；叠加重排效果更好 | 分块时拼接上下文头；向量 + 全文 + 重排 |
| 混合检索 + RRF | 向量擅长语义，全文擅长报错码、类名、配置项等精确词，两者互补 | RRF 融合两路召回 |
| Claude Code / Cline 等编码 Agent 的实践 | 代码定位用 grep/读文件的"智能体式检索"比向量检索更准、无需维护索引 | 代码库不做向量索引，靠 rg + 读文件；知识库也允许 grep |
| OpenClaw 记忆设计 | Markdown 文件是事实源，SQLite 做向量 + 全文混合索引，可随时从文件重建 | 文件为源 + PG 索引（D19） |
| Hermes Agent | 从任务经验中自动生成"技能"（程序性记忆），会话全文可检索 | runbooks 目录 = 排查技能；历史工单检索 |
| Mem0 | 新记忆入库前与已有记忆比对，决定 ADD/UPDATE/DELETE/NOOP，避免重复与矛盾 | 总结 Agent 更新流程 |
| Zep / Graphiti（时序知识图谱） | 知识有有效期，新事实会让旧事实失效 | 用 frontmatter 的 `applies_to/valid_from/valid_to/status` 表达，不上图数据库 |
| "LLM 维护的 Markdown Wiki"模式 | index.md 总目录 + log.md 变更日志 + 条目间交叉链接，人和 Agent 都好浏览 | 目录规范（Spec §9） |
| GraphRAG | 适合大规模语料的全局性问题；构建成本高 | 一期不采用；规模变大后再评估 |

### 8.2 索引

```text
文件变更（Git 提交后钩子 / 定时扫描）
  → 解析 frontmatter + 按标题层级分块（目标 300–800 字，保留标题路径）
  → 上下文头： "[项目:ERP][类型:faq][标题:…][章节:原因] 摘要:…"
  → 嵌入（embed 档模型）→ kb_chunks.embedding (vector, HNSW)
  → gse 分词 → kb_chunks.tsv (to_tsvector('simple', 分词结果), GIN)
```

```sql
CREATE TABLE kb_chunks (
  id          text PRIMARY KEY,
  project_id  text NOT NULL,
  source_id   text NOT NULL,          -- builtin 或某个同步型外部源
  doc_path    text NOT NULL,
  doc_meta    jsonb NOT NULL,         -- type/status/confidence/tags/modules/sources
  heading     text,
  content     text NOT NULL,
  tsv         tsvector NOT NULL,
  embedding   vector(1024),
  content_sha text NOT NULL,          -- 未变更的块不重复嵌入
  updated_at  timestamptz NOT NULL
);
CREATE INDEX ON kb_chunks USING hnsw (embedding vector_cosine_ops);
CREATE INDEX ON kb_chunks USING gin (tsv);
CREATE INDEX ON kb_chunks (project_id, source_id);
```

工单本身也建一份索引（`ticket_chunks`：标题 + 摘要 + 结论 + 人工结论），支撑 `ticket_search` 和调度 Agent 的重复问题识别。

### 8.3 检索

```text
query → [查询改写：可选，fast 模型生成 1–2 个改写 + 关键词]
      → 向量 top 30  ∪  全文 top 30（project_id + 过滤条件）
      → RRF 融合（k=60）→ top 20
      → rerank 模型 → top k（默认 5）
      → 轻微加权：confidence、status、updated_at
      → 返回 snippet + path，Agent 需要全文再 kb_read
```

更换嵌入模型时需全量重建向量（后台任务，期间仍可用全文检索）。

### 8.4 外部知识源

```go
type KnowledgeSource interface {
    ID() string
    Kind() string                 // builtin / mcp / sql / dingtalk_doc / http_kb
    Mode() SourceMode             // Live（实时查询）/ Sync（同步进索引）/ Both
    Describe() string             // 给 Agent 看的用途说明
    Tools() []tool.Tool           // Live 模式暴露给 Agent 的工具
    Sync(ctx context.Context, since time.Time) (<-chan Document, error) // Sync 模式
    Test(ctx context.Context) error
}
```

| 源 | 模式 | 实现要点 |
|----|------|---------|
| MCP | Live | 用官方 Go SDK 连接（stdio / Streamable HTTP）；把 MCP 工具按白名单映射成 Agent 工具，名称加前缀 `mcp_<source>_`；调用全部审计 |
| SQL（PG/MySQL） | Live | 只读账号；会话设置只读事务 + `statement_timeout`（默认 10s）；自动加 `LIMIT`（默认 200 行）；SQL 解析拒绝非 SELECT/WITH/EXPLAIN；可配表白名单与每表说明（给 Agent 当"数据字典"） |
| 钉钉文档 | Sync（主）+ Live | 通过 dws 拉取指定知识库/文件夹的文档，转 Markdown 后进索引；Live 工具支持按链接读取单篇 |
| HTTP 知识库（Dify/RAGFlow） | Live | 二期 |

### 8.5 知识库 Git 与回滚

- 每 project 一个本地 Git 仓库（`/data/mendora/kb/<KEY>`），总结 Agent 与 Web 编辑都通过知识服务写入，服务内串行提交。
- 回滚 = 对指定提交做 `git revert`，并写一条 `kb_changes(op=rollback)`；索引随之增量更新。
- 可选：配置远程仓库定期 push 备份。

## 9. 代码库服务

- 镜像：`git clone --mirror` 到 `/data/mendora/repos/<KEY>/<repo>.git`，river 周期任务每 10 分钟 `git fetch --prune`。
- 建单快照：读取各仓库 `prod_branch` 的当前 commit 写入 `ticket_repo_snapshots`（建单前先做一次快速 fetch，最多等 5 秒）。
- 工作树：工单 Agent 首次运行时 `git worktree add --detach /data/mendora/worktrees/<ticket>/<repo> <sha>`，只读挂载进容器；工单归档时删除。
- 仓库导览：worktree 根目录存在 `AGENTS.md`（或配置的文件）时，摘要放进工单 Agent 常驻上下文。
- 代码检索：一期纯 rg + 读文件 + git log/blame/show；规模变大后再考虑 ctags / tree-sitter 符号索引。

## 10. 通知服务

```go
type NotifyChannel interface {
    Kind() string                          // dingtalk_user / dingtalk_group / email / webhook
    Send(ctx context.Context, target Target, n Notification) (Receipt, error)
}
```

- 钉钉私聊：优先用该 project 机器人的单聊发送（或企业工作通知）；钉钉群：机器人需在目标群内（不需要绑定为 project 的服务群，标记为"通知群"即可）。
- 邮件：SMTP；Webhook：JSON POST + HMAC 签名。
- 升级计时用 river 定时任务；认领后取消。
- 去重：同一工单同一级别在 `dedupe_minutes` 内不重复发。

## 11. Web 端

### 11.1 页面

| 模块 | 页面 |
|------|------|
| 工作台 | 我的待处理（待技术协助 / 待人工 / 我认领的 / 待修复缺陷）、最近工单、渠道健康状态 |
| 工单 | 列表（支持按状态含 `waiting_tech_assist`/`confirmed_issue`、缺陷类型、处理模式筛选）· 详情（三栏：左时间线与「技术协助回复区」/ 中 Agent 执行轨迹与技术证据卡 / 右属性与操作，含「标记缺陷已解决及解决版本」）· 附件预览（图片、视频播放、日志在线查看、压缩包目录） |
| 知识库 | 目录树 + Markdown 编辑 · 变更历史与 diff · 回滚 · 检索测试台（输入问题看召回结果与分数）· 总结 Agent 运行记录 |
| Project 设置 | 基本信息与档案 · 成员 · 代码库 · 群绑定 · 机器人 · 知识源 · **Agent 设置（含各角色独立 LLM 或继承默认、以及每个角色的私有记忆 `MEMORY.md` 在线编辑 / 自学习配置 / 历史 diff / 回滚）** · 通知策略 |
| 系统 | 用户 · LLM 供应商、全局默认与角色默认模型 · **执行镜像配置与「检查执行环境」自检** · 助理账号授权 · 沙箱容器状态 · 审计日志 · 用量与成本 |

### 11.2 Agent 执行轨迹与技术协助区展示

- **执行轨迹**：按运行（run）分组；每一步显示模型、tokens、耗时、工具调用（参数折叠展示）、结果（截断 + 展开）、写入的排查记录；运行中通过 SSE 实时推送。
- **技术协助区（HITL）**：当工单处于 `waiting_tech_assist`（或技术人员主动协助 `investigating` 工单）时高亮展示 AI 列出的问题与所需文件清单；支持输入 Markdown 回复 + 拖拽上传多个文件（日志/配置/截图），提交后立即写入内部时间线、挂载至沙箱并唤醒工单 Agent 继续排查；旁置「转为人工接管」按钮。
- **缺陷修复区**：当工单处于 `confirmed_issue` 时展示完整客观证据与影响版本；技术人员修复上线后可填写 `fixed_version`、修复说明并勾选是否通知原提问人，一键标记已解决并关闭。

### 11.3 认证与权限

- 本地账号密码（argon2id 哈希），HttpOnly + SameSite Cookie 会话，登录失败限流。
- 角色：`super_admin`（全部）、`project_admin`（所在 project 的全部配置与工单）、`engineer`（所在 project 的工单处理、知识库编辑）、`viewer`（只读）。
- 用户资料中可填写钉钉 userId，用于通知目标与"群里的技术人员"识别。

## 12. 安全

| 风险 | 措施 |
|------|------|
| 提示词注入（群消息、日志、文档里夹带指令） | 工具最小权限；Agent 无法发 IM（除调度 Agent）、无法写源码、无法跨 project；外部内容在上下文中用明确分隔标记；调度 Agent 发言经 OutboundGuard |
| 沙箱逃逸 | 非 root、只读根、断网、资源限制、固定安全参数；后续 gVisor |
| 凭证泄露 | 凭证 AES-GCM 加密存储（主密钥来自环境变量/文件）；不进容器；不进 LLM 上下文；日志脱敏凭证字段 |
| 外部库误操作 | 只读账号 + 只读事务 + 超时 + 行数上限 + SQL 白名单解析 |
| 数据外发 | 一期直接发送（D26）；`Redactor` 钩子预留 |
| 越权 | 所有 API 按 project 成员校验；所有工具调用由运行时注入 project/ticket 范围 |
| 审计 | 人工操作、Agent 工具调用、知识库变更、通知发送全部入审计 |

## 13. 可观测性

- 指标：消息入站量、@ 响应时延、调度决策分布、工单各状态数量、自动解决率、转人工率、MTTA/MTTR、Agent 运行时长/步数/tokens/失败率、LLM 延迟与错误率、队列积压、沙箱数量、渠道连接状态、dws 拉取延迟。
- 告警：机器人断连 > 5 分钟、dws 授权过期、队列积压 > 阈值、LLM 错误率 > 阈值、磁盘使用 > 80%。
- 每个 Agent 运行有 trace id，贯穿日志、事件、LLM 调用。

## 14. 测试与评测

| 类型 | 内容 |
|------|------|
| 单元测试 | 状态机、归属规则打分、SQL 只读校验、分块、RRF、工具权限 |
| 集成测试 | 用"假 IM 适配器"（内存实现 ChannelAdapter）跑端到端流程；PG 用 testcontainers |
| LLM 录制回放 | LLM 网关支持 record/replay 模式：录下真实请求响应，回归测试时按请求哈希回放，保证测试稳定、不花钱 |
| 离线评测集 | 收集 ≥ 30 个真实历史问题（群聊片段 + 附件 + 正确结论），评测意图识别、消息归属、结论正确率；每次改提示词/换模型都跑一遍 |
| 线上反馈 | 上报人"已解决/未解决"、人工结论与 AI 结论的一致性，作为持续评测信号 |

## 15. 部署

### 15.1 docker-compose（一期）

```yaml
services:
  postgres:
    image: pgvector/pgvector:pg16
    volumes: [pgdata:/var/lib/postgresql/data]
    environment: {POSTGRES_DB: mendora, POSTGRES_USER: mendora, POSTGRES_PASSWORD: ${PG_PASSWORD}}
  mendora:
    image: mendora:latest
    depends_on: [postgres]
    ports: ["8080:8080"]
    volumes:
      - /data/mendora:/data/mendora
      - /var/run/docker.sock:/var/run/docker.sock   # 管理沙箱（见 §4.3 安全说明）
    environment:
      MENDORA_DATABASE_URL: postgres://mendora:${PG_PASSWORD}@postgres:5432/mendora
      MENDORA_MASTER_KEY_FILE: /run/secrets/master_key
volumes: {pgdata: {}}
```

> 注意：沙箱容器挂载的是**主机路径**，所以 mendora 容器内外的数据目录要用同一路径（`/data/mendora`）。

### 15.2 数据目录

```text
/data/mendora/
├── files/<KEY>/<sha2>/<sha256>         # 附件
├── derived/<KEY>/<sha256>/...          # 派生物
├── repos/<KEY>/<repo>.git              # 仓库镜像
├── worktrees/<ticket>/<repo>/          # 工单只读工作树
├── workspaces/<ticket>/                # 工单 Agent 工作区
├── kb/<KEY>/                           # 公共知识库 Git 仓库
├── memory/<KEY>/                       # Agent 私有记忆 Git 仓库（dispatcher/ticket/curator）
├── sessions/<agent>/<run>.jsonl        # Agent 事件日志导出
├── dws/<identity>/                     # 助理账号 dws 配置
└── exports/                            # 导出 zip 临时目录
```

### 15.3 备份

- PostgreSQL：每日 `pg_dump` + WAL 归档（可选）。
- 磁盘：`files/`、`kb/`、`memory/`、`workspaces/` 每日增量备份；`repos/`、`worktrees/` 可重建，不备份。
