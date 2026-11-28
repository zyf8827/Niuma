<div align="center">

<h1>Mendora</h1>

<p><strong>Mend</strong>（修复）+ <strong>Ora</strong>（诊断）· 智能诊断与修复</p>

<p><strong>基于多 Agent 架构的私有化智能技术支持系统</strong></p>

<p>自动受理 IM 现场问题 · 隔离沙箱查代码与日志 · 客观证据驱动排障 · 人机协同技术协助 · 知识与经验持续沉淀</p>

<p>
  <a href="go.mod"><img alt="Go Version" src="https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&amp;logoColor=white"></a>
  <a href="web/package.json"><img alt="Frontend" src="https://img.shields.io/badge/React-18%20%7C%20TypeScript%20%7C%20AntD%205-61DAFB?logo=react&amp;logoColor=black"></a>
  <a href="deploy/docker-compose.yml"><img alt="Database" src="https://img.shields.io/badge/PostgreSQL-16%20%2B%20pgvector-336791?logo=postgresql&amp;logoColor=white"></a>
  <a href="deploy/sandbox/Dockerfile"><img alt="Sandbox" src="https://img.shields.io/badge/Sandbox-Docker%20Offline%20Isolated-2496ED?logo=docker&amp;logoColor=white"></a>
</p>

<p>
  <a href="#核心特性">核心特性</a> •
  <a href="#系统架构">系统架构</a> •
  <a href="#快速开始">快速开始</a> •
  <a href="#配置说明">配置说明</a> •
  <a href="#项目结构">项目结构</a> •
  <a href="#设计文档">设计文档</a>
</p>

</div>

---

## 项目简介

**Mendora** 由 **Mend** 与 **Ora** 合成，意思是「智能诊断与修复」。**Mend** 来自英语 *mend*，指修补、修复：找到原因之后，把问题修回去。**Ora** 取自 *oracle*（神谕），指作出判断、指出症结，在这里就是诊断：先看清现场到底发生了什么。两段合在一起，就是这套系统要做的事——依据证据完成诊断，再推动修复。

**Mendora** 面向需要**私有化部署**的研发与技术支持团队，解决一线 IM 群聊/单聊中海量重复咨询、现场日志/截图/视频排障耗时、人工转接上下文丢失以及排查经验难以沉淀的痛点。

与传统的单轮问答机器人不同，Mendora 采用**多 Agent 职责分离 + 离线隔离沙箱 + 强守卫约束**的工程化设计：

- **不瞎猜（Evidence-First）**：所有结论必须绑定客观证据（日志片段、代码行号、知识库文档、工具输出），禁止编造路径或低置信度直接答复。
- **不泄密（Non-Technical Outbound）**：面向用户的 IM 回复由调度 Agent 统一出口并经 `OutboundGuard` 校验，不暴露源码路径、SQL 或内部堆栈。
- **不越权（Strict Silence & Isolation）**：工单转交人工后 AI 严格静默；每个 Agent 在无网只读容器内运行，仅独立 `/workspace` 可写，源码与附件统一只读挂载。
- **极简运维（Minimal Dependencies）**：单 Go 二进制内嵌 React 管理台，仅依赖 PostgreSQL (`pgvector`) + Docker + 本地磁盘，无需 Redis 或 MinIO。

---

## 核心特性

### 1. 多 Agent 协同与守卫体系
- **Dispatcher Agent（调度员，每项目 1 个）**：唯一面向 IM 发言的出口；负责多并发会话归因、工单路由与非技术语言转译，受 `OutboundGuard` 约束。
- **Ticket Agent（排障专员，每工单 1 个）**：生命周期与工单绑定，等待用户或技术人员回复时自动休眠；在隔离沙箱内检索代码、解析日志/附件、查知识库并输出结构化证据包，受 `EvidenceGuard` 约束。
- **Curator & Reflection Agent（知识策展与记忆反思，每项目 1 个）**：工单关闭后自动提炼公共知识库变更（`ADD / UPDATE / DELETE / NOOP`，Git 可一键回滚），并定期反思更新各角色私有记忆 `MEMORY.md`（区分 `Pinned` 人工置顶与 `Learned` 自动沉淀，互不覆盖）。

### 2. 完整工单状态机与 HITL 人机协同
- **技术协助模式（`waiting_tech_assist`）**：AI 遇到缺权限、缺现场环境信息时可向技术人员发起协作请求（保持 `handling_mode = ai`）；技术人员在 Web 台回复或补充文件后，自动唤醒 AI 继续排障。
- **转人工静默机制（`human_handling`）**：一旦升级或人工接管（`handling_mode = human`），AI 立即停止该工单的一切对外发言。
- **确认缺陷闭环（`confirmed_issue`）**：确认属于产品 Bug 或需求缺陷的工单不自动关闭，支持研发填写修复版本后手动闭环。
- **完整上下文导出**：一键导出包含工单详情、对话记录、Agent 轨迹、证据清单与原始附件的 `.zip` 归档包，方便跨团队移交。

### 3. 生产级 Agent Harness 与离线 Docker 沙箱
- **对标成熟 Coding Agent 的 Harness**：支持 `steer` / `follow_up` 双收件箱中断与追加、只读工具并行批执行、`BeforeToolCall` 钩子、基于真实 Token 用量的结构化上下文压缩（自动追踪 `<read-files>` / `<modified-files>`）、超长工具输出按行/UTF-8 边界自动溢写落盘、带 BOM/CRLF 保护与文件级互斥锁的精准编辑工具集。
- **纵深隔离的离线沙箱**：基于 `python:3.12-slim`（非 root `10001:10001`，`--network=none`，`--read-only` rootfs，CPU/内存/PIDs 配额限制），预装 `ffmpeg`、`sox`、`7z/unrar`、`poppler`、`pandoc`、`RapidOCR`、Node.js 与 Noto CJK 字体。
- **严格读写边界**：每个 Agent 拥有独立的 `/workspace:rw` 目录；代码仓、工单附件、知识库与外部文件全部挂载于 `/readonly/{repos,attachments,kb,external}:ro`。

### 4. 多模态附件处理与混合检索知识库
- **内置 Git Markdown 知识库**：以 Git 仓库为单一事实来源，支持混合检索（词法 + 向量 RRF 融合）、版本历史与 `git revert` 秒级回滚。
- **外部只读数据源**：内置只读 SQL（仅允许 `SELECT/WITH/EXPLAIN`、表白名单、自动补 `LIMIT`、只读事务）、Streamable HTTP MCP 工具源与钉钉文档源。
- **手机拍照 / 录屏 / 语音全链路支持**：
  - 入库轻预处理：离线 RapidOCR + VLM 描述 + `ffmpeg` 场景突变与定时保底抽帧 + 长音频防打爆截断与分段切片 ASR。
  - 排障按需深挖：Agent 可主动调用 `ocr_parse`、`video_extract_frames`、`visual_similar_search` 等多模态工具定位报错细节与历史相似视觉工单。

### 5. 统一模型配置中心与钉钉接入
- **集中式模型管理**：所有 LLM Provider 与 Model Profile（对话、视觉、OCR、ASR、Embedding、Rerank）统一在「系统设置」维护，支持 OpenAI / vLLM 标准接口协议；项目级**仅允许选择**系统已定义的模型配置，按 `项目角色 > 项目默认 > 系统角色默认 > 系统全局默认` 四级继承。
- **钉钉双通道同步**：结合钉钉机器人回调/Stream（实时接收 `@bot`）与 `dws` 定时/即时拉取，补全群聊非 `@` 上下文并按 `(conv, msgId)` 幂等去重；支持多渠道通知（钉钉 / 邮件 / Webhook / 站内信）与告警去重。

---

## 系统架构

### 总体架构

![Mendora 多 Agent 协作架构。调度 Agent 受理钉钉消息并统一回复，工单 Agent 在隔离沙箱内排障，策展 Agent 将结案经验沉淀到知识库，技术人员通过工作台协助或接管。](docs/assets/mendora-architecture.png)

图中展示的是产品目标架构。技术人员可在工作台补充证据，交由工单 Agent 继续排查，也可以直接接管工单，接管后 AI 保持静默。各能力的接线情况见[项目现状与边界](docs/agents/项目现状与边界.md)。

```mermaid
flowchart TB
    subgraph Channels["IM 与通知渠道"]
        DT["钉钉群聊 / 单聊<br/>(Bot Callback / Stream + dws 拉取)"]
        Notify["多渠道通知<br/>(钉钉 / SMTP / Webhook / 站内信)"]
    end

    subgraph Core["Mendora Core (Go 单二进制 + 内嵌 React SPA)"]
        API["HTTP API / SSE 实时流 / RBAC 鉴权"]
        Corr["会话归因器 (Correlator)"]
        Disp["Dispatcher Agent<br/>(唯一 IM 出口 · OutboundGuard)"]
        TA["Ticket Agent 池<br/>(每工单独立 · EvidenceGuard)"]
        Cur["Curator & Reflection Agent<br/>(KB 策展 · 私有记忆反思)"]
        Harness["Agent Harness<br/>(双收件箱 · 并行工具 · 结构化压缩)"]
        Media["多模态管道<br/>(RapidOCR / 抽帧 / 长音频切片 ASR / 视觉向量)"]
        LLM["分级 LLM 网关<br/>(Chat / Vision / OCR / ASR / Embed / Rerank)"]
    end

    subgraph Runtime["执行与存储底座"]
        SBX["离线 Docker 沙箱<br/>(/workspace:rw · /readonly/*:ro · --network=none)"]
        PG["PostgreSQL 16 + pgvector<br/>(工单 / 事件 / 向量 / 审计)"]
        FS["本地磁盘 + Git<br/>(内置 KB / 角色记忆 / 代码 Worktree / 附件)"]
        Ext["外部只读源<br/>(只读 SQL / MCP / 钉钉文档)"]
    end

    DT <--> API
    API --> Corr --> Disp
    Disp <--> TA
    TA --> Notify
    TA --> Cur
    Disp & TA & Cur --> Harness
    Harness --> LLM
    Harness --> Media --> LLM
    Harness --> SBX
    SBX -.只读挂载.-> FS
    Core --> PG
    Core --> FS
    Harness --> Ext
```

### 工单状态机

```mermaid
stateDiagram-v2
    [*] --> open : 受理建单
    open --> investigating : 派发 Ticket Agent
    investigating --> waiting_user : 需用户补充信息
    waiting_user --> investigating : 用户回复唤醒
    investigating --> waiting_tech_assist : 发起技术协助 (HITL, AI不静默)
    waiting_tech_assist --> investigating : 技术人员回复/传文件唤醒
    investigating --> answered : 证据充分，回复方案
    answered --> investigating : 用户追问 / 未解决
    answered --> closed : 用户确认 / 超时自动关闭
    investigating --> confirmed_issue : 确认为产品缺陷/需求 (不自动关闭)
    confirmed_issue --> closed : 研发填写修复版本并关闭
    investigating --> human_handling : 升级/人工接管 (AI严格静默)
    waiting_tech_assist --> human_handling : 人工接管
    human_handling --> closed : 人工处理完成
    closed --> [*] : 触发 Curator 沉淀知识
```

---

## 快速开始

### 环境要求

| 组件 | 版本要求 | 说明 |
| --- | --- | --- |
| **Go** | `1.26+` | 编译后端与单二进制 |
| **Node.js & pnpm** | `Node 22+` / `pnpm 10+` | 构建 React 前端管理台 |
| **Docker** | `24+` | 运行离线 Agent 沙箱（以及可选的 Compose 部署） |
| **PostgreSQL** | `16+`（含 `pgvector`） | 生产环境存储；本地开发模式可省略（自动降级为内存存储） |

### 方式一：本地开发快速试跑（零外部依赖）

默认配置开启了内存存储与开发种子数据（`dev_seed: true`），无需先启动 PostgreSQL 即可体验完整管理台与演示工单：

```bash
# 1. 首次安装前端依赖
cd web && pnpm install && cd ..

# 2. 一条命令同时启动后端（:18487）与前端（:18488，代理 /api），保存代码自动热加载
make dev

# 或分开在两个终端启动：make dev-backend（后端热加载）、make dev-web（Vite HMR）
```

启动后访问前端地址，可使用内置演示账号登录：
- 超级管理员：`admin` / `admin123`
- 研发工程师：`dev1` / `dev123`

> 演示环境会自动初始化示例项目 `ERP`、示例 Git 知识库、角色记忆以及 3 个典型状态工单（`waiting_tech_assist`、`confirmed_issue`、`human_handling`）。

### 方式二：构建单二进制（内嵌前端 SPA）

```bash
# 安装前端依赖（首次）
cd web && pnpm install && cd ..

# 构建前端并将 dist 嵌入 Go 二进制 -> bin/mendora
make build

# 使用配置文件运行
cp deploy/mendora.example.yaml mendora.yaml
./bin/mendora -config mendora.yaml
```

打开浏览器访问 `http://localhost:18487` 即可进入管理台，健康检查端点为 `GET /healthz`。库里还没有超级管理员时，首次启动会创建 `admin` / `admin123`；已经有超级管理员则不会覆盖密码。生产环境请把配置里的 `server.dev_seed` 改为 `false`，否则还会写入演示项目和工单。

### 方式三：Docker Compose 私有化部署

```bash
# 1. 构建全能离线沙箱镜像（默认标签 mendora-agent-runtime:3.12）
make sandbox-image

# 2. 启动 PostgreSQL (pgvector) 与 Mendora 服务
cd deploy
PG_PASSWORD=your_strong_password docker compose up -d --build
```

部署完成后用 `admin` / `admin123` 登录（仅当数据库里之前没有超级管理员；已有管理员不会被改密码）。可在管理台「系统设置 → 沙箱配置」点击连通性检测，验证容器引擎与离线镜像是否就绪。示例配置开着 `dev_seed`，生产请关掉，避免写入演示项目和工单。

---

## 配置说明

Mendora 支持通过 YAML 配置文件（`-config /path/to/mendora.yaml`）、环境变量以及 Web「系统设置」页面进行配置。完整配置模板见 [deploy/mendora.example.yaml](deploy/mendora.example.yaml)。

### 常用环境变量

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `MENDORA_ADDR` | `:18487` | HTTP 监听地址 |
| `MENDORA_DATABASE_URL` | `""`（空则用内存存储） | PostgreSQL 连接串，例如 `postgres://mendora:pass@localhost:15487/mendora?sslmode=disable` |
| `MENDORA_DATA_DIR` | `./data` | 本地数据根目录（KB 仓库、角色记忆、附件、沙箱工作区、代码 Worktree） |
| `MENDORA_SANDBOX_IMAGE` | `mendora-agent-runtime:3.12` | 离线 Docker 沙箱镜像名 |
| `MENDORA_SESSION_SECRET` | `change-me-in-production` | 会话签名密钥（生产环境务必修改） |
| `DASHSCOPE_API_KEY` / `DEEPSEEK_API_KEY` | - | 在模型 Provider 中通过 `api_key_env` 引用的 API Key |

### 统一模型与多模态接入

所有模型均在「系统设置 → 模型与网关」集中配置，兼容 OpenAI 与自建 vLLM 标准协议：

| 能力 | 接口协议 | 典型模型示例 |
| --- | --- | --- |
| 对话 / 推理 / 视觉 | `POST /v1/chat/completions` | `deepseek-chat`, `qwen-max`, `qwen-plus`, `qwen-vl-max` |
| 专业 OCR | `POST /v1/chat/completions`（VLM OCR） | `qwen-vl-ocr`, `DeepSeek-OCR`, `PaddleOCR-VL` |
| 语音转写（ASR） | `POST /v1/audio/transcriptions` | `qwen3-asr`, `whisper`（内置超长音频截断与 180s 分段切片） |
| 多模态向量（MRL） | `POST /v1/embeddings`（支持 `dimensions`） | `qwen3-vl-embedding`, `google/embeddinggemma-2` |
| 重排（Rerank） | `POST /v1/rerank` | `qwen3-vl-reranker`, `bge-reranker` |

### 沙箱目录与权限约定

| 容器内路径 | 挂载权限 | 用途 |
| --- | --- | --- |
| `/workspace` | `rw`（每 Agent 独立） | Agent 唯一可写工作目录，用于临时脚本、解包、分析产物与大输出溢写 |
| `/readonly/repos` | `ro` | 关联代码仓库的 Git Worktree（只读，禁止修改源码） |
| `/readonly/attachments` | `ro` | 工单附件、图片、视频抽帧与预处理产物 |
| `/readonly/kb` | `ro` | 项目内置 Markdown 知识库 |
| `/readonly/external/<name>` | `ro` | 外部挂载的只读参考文件 |

---

## 项目结构

```text
Mendora/
├── cmd/mendora/                # 主程序入口（CLI 参数解析、Store/Scheduler/HTTP 生命周期）
├── internal/
│   ├── agents/                 # 三类核心 Agent 编排
│   │   ├── dispatcher/         # 调度 Agent + OutboundGuard（非技术回复校验）
│   │   ├── ticketagent/        # 工单排障 Agent + EvidenceGuard（客观证据校验）
│   │   └── curator/            # 知识库策展 + Pinned 安全记忆反思
│   ├── api/                    # chi HTTP 路由、Webhook、SSE 实时事件流
│   ├── auth/                   # 登录会话与 RBAC 权限控制
│   ├── channel/                # IM 渠道抽象与钉钉实现（Bot 卡片 / Callback / dws 拉取去重）
│   ├── config/                 # 分层配置加载、默认值审计与系统/项目模型校验
│   ├── conversation/           # 多并发群聊会话归因器（Correlator）
│   ├── domain/                 # 核心领域模型（Project / Ticket / Memory / Config）
│   ├── harness/                # 自研 Agent Harness
│   │   ├── llm/                # 分级多模态 LLM 网关（Chat / Embed / Rerank / OCR / ASR）
│   │   ├── memory/             # 角色私有记忆（Pinned/Learned、Git 历史回滚、Episode 记录）
│   │   ├── runtime/            # Agent 主循环、双收件箱、并行工具批执行、结构化上下文压缩
│   │   ├── sandbox/            # Docker 容器生命周期与统一只读/独立可写挂载管理
│   │   ├── tool/               # 工具注册表、BeforeToolCall 钩子与 UTF-8 安全溢写截断
│   │   └── tools/              # 标准沙箱工具集（read / write / edit / grep / bash）
│   ├── knowledge/
│   │   ├── builtin/            # Git Markdown 知识库与混合检索/回滚
│   │   └── sources/            # 外部只读源（SQL / MCP / 钉钉文档）
│   ├── media/                  # 音视频/图片预处理管道、视觉相似检索与多模态 Agent 工具
│   ├── notify/                 # 4 渠道 3 模板通知服务（带去重与超时策略）
│   ├── repo/                   # Git 代码仓镜像与只读 Worktree 管理
│   ├── scheduler/              # 后台定时任务调度（超时自动关单等）
│   ├── store/                  # Store 接口、内存实现与 PostgreSQL pgxpool + 内嵌迁移
│   └── ticket/                 # 工单状态机与完整上下文 Zip 导出
├── web/                        # React 18 + TypeScript + Vite + Ant Design 5 管理台（支持 embed）
├── deploy/
│   ├── docker-compose.yml      # PostgreSQL (pgvector) + Mendora 一键编排
│   ├── mendora.example.yaml    # 完整配置示例
│   └── sandbox/                # 离线全能沙箱 Dockerfile 与 Python 依赖
├── docs/                       # 完整需求、架构、规格、技术方案与评审文档
├── Dockerfile                  # 多阶段生产镜像构建文件
└── Makefile                    # 开发、测试、构建与沙箱镜像常用命令
```

---

## 开发与测试

```bash
# 运行全部后端单元测试（含竞态检测）
make test

# 仅构建前端（含 TypeScript 类型检查）
make build-web

# 构建内嵌前端的单二进制文件
make build

# 构建离线沙箱镜像
make sandbox-image
```

---

## 设计文档

完整的需求分析、架构决策、接口规格与迭代路线沉淀在 [`docs/`](docs/README.md)：

| 文档 | 内容说明 |
| --- | --- |
| [docs/01-requirements.md](docs/01-requirements.md) | 需求文档（PRD）：目标、角色、核心场景 S1–S10、功能与非功能需求、验收标准 |
| [docs/02-architecture.md](docs/02-architecture.md) | 架构文档：分层架构、组件抽象、核心交互时序（含 HITL 与缺陷闭环）、安全隔离与部署形态 |
| [docs/03-spec.md](docs/03-spec.md) | 规格说明（Spec）：领域模型、工单状态机、事件总线、证据守卫、非技术回复规范、API 与配置规格 |
| [docs/04-tech-design.md](docs/04-tech-design.md) | 技术方案：Go 工程结构、自研 Agent Harness、全能离线沙箱、分级 LLM 网关、混合检索与钉钉接入 |
| [docs/05-review-and-open-issues.md](docs/05-review-and-open-issues.md) | 方案评审：补充优化项、默认假设确认项、M0 技术验证（Spike）与风险应对 |
| [docs/06-roadmap.md](docs/06-roadmap.md) | 里程碑与迭代计划（M0–M4 及后续演进） |

---

## 当前进展与后续计划

- [x] **核心后端与存储**：工单状态机、RBAC 鉴权、PostgreSQL `pgxpool` 迁移、SSE 实时流、Zip 上下文导出、多渠道通知
- [x] **Agent Harness 与离线沙箱**：双收件箱、只读工具并行、结构化文件追踪压缩、标准文件/Shell 工具、单 Agent `/workspace:rw` + `/readonly/*:ro` 隔离
- [x] **知识库与多模态管道**：Git Markdown KB、只读 SQL/MCP/钉钉文档源、Curator & 记忆反思、多模态 LLM 网关与音视频/图片预处理
- [x] **全量配置中心与单二进制管理台**：统一系统模型定义、项目级模型选择、全量系统与项目配置 UI、React SPA 内嵌
- [ ] **实时运行时串联与 E2E 联调**：接入真实钉钉 Stream SDK + `dws` 定时轮询闭环、`pgvector` 向量索引实测与离线沙箱端到端压测
- [ ] **管理台扩展页面**：代码仓管理、外部数据源可视化 CRUD 与连接测试、IM 机器人/`dws` 授权状态面板与用户权限管理
