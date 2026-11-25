# 02 架构文档

> 版本：v0.1 · 关联：[需求](01-requirements.md) · [Spec](03-spec.md) · [技术方案](04-tech-design.md)

## 1. 设计原则

1. **对外只有一个声音，且是非技术视角**：只有调度 Agent 能往 IM 发消息。面向不懂技术的提问人，只给清晰可操作的建议，不透出代码、日志、堆栈等技术细节；**工单一旦转人工，AI 立即彻底停止回复**。
2. **无证据不下结论**：工单 Agent 严禁猜测，结论必须附可核验的客观证据；证据不足时只能走追问提问人、请求技术协助（HITL）或转人工三条路径。
3. **Agent 是事件驱动的 Actor，不是常驻长对话**：每个 Agent 都有自己的收件箱（mailbox），被事件唤醒，处理完就休眠，状态全部持久化。所以"工单 Agent 与工单同生命周期"指的是**逻辑上**同生命周期，物理上不一直占资源。
4. **公共知识与 Agent 私有记忆分离**：公共知识库存客观业务/技术事实；每类 Agent 另有自己的私有行为记忆（何时追问、何时求助、回复规范等），支持定时自学习与人工修改。
5. **一切皆可回放**：外部输入（消息、文件）、Agent 的每一步（LLM 调用、工具调用）都写进只追加的事件日志，进程重启后能恢复，也能拿来评测和回放。
6. **平台无关的核心**：IM、知识源、通知渠道、LLM 供应商都通过接口接入。核心领域逻辑不知道"钉钉"的存在。
7. **最小依赖与最小权限**：单个 Go 二进制 + PostgreSQL（含 pgvector）+ Docker（预构建全能离线沙箱）+ 本地磁盘；源码只读、沙箱断网、外部数据源只读、按 project 隔离。

## 2. 总体架构

```mermaid
flowchart TB
  subgraph EXT["外部"]
    DT["钉钉：群聊/单聊"]
    DWS["钉钉 dws CLI（助理账号）"]
    LLM["国产大模型 API"]
    GIT["Git 仓库"]
    XKS["外部知识源：MCP / PG / MySQL / 钉钉文档"]
    NCH["通知渠道：钉钉 / 邮件 / Webhook"]
  end

  subgraph CH["① 接入层 Channel Layer"]
    ADP["Channel Adapter 接口"]
    DTA["钉钉适配器：Stream 机器人 + dws 消息同步"]
    OUT["Outbound 发送器（文本/Markdown/卡片）"]
  end

  subgraph CONV["② 会话层 Conversation Layer"]
    MS["消息仓库（统一消息模型、去重）"]
    MEDIA["附件处理（下载/转存/解压/转写/抽帧）"]
    COR["归属引擎（消息 → 工单/线索）"]
    TRG["触发器（@事件 / 轮询批次 / 卡片回调）"]
  end

  subgraph HAR["③ Agent Harness 层"]
    SUP["Agent 监管器（创建/唤醒/休眠/终止/并发控制）"]
    RT["Agent 运行时（推理循环、上下文管理、压缩、证据守卫）"]
    AMEM["Agent 私有记忆（按角色隔离、定时反思自学习、Git管理）"]
    TOOLS["工具注册表 + 权限"]
    SBX["沙箱管理器（预构建全能离线 Docker 容器）"]
    GW["LLM 网关（多供应商、全局默认/按角色独立配置、计量）"]
    MB["Mailbox / 事件总线"]
    DISP["调度 Agent x1/project"]
    TKA["工单 Agent x1/工单"]
    CUR["总结 Agent x1/project"]
  end

  subgraph DOM["④ 领域服务层"]
    PRJ["Project 服务"]
    TKT["工单服务"]
    KB["知识服务（内置库 + 外部源 + 检索）"]
    REPO["代码库服务（镜像/快照/工作树）"]
    NTF["通知服务"]
    FILE["文件服务"]
    AUD["审计与计量"]
  end

  subgraph WEB["⑤ Web 层"]
    API["REST API + SSE"]
    SPA["React 管理端"]
  end

  subgraph ST["⑥ 存储"]
    PG[("PostgreSQL + pgvector：业务数据 / 队列 / 索引 / 事件日志")]
    FS[("本地磁盘：文件 / 仓库镜像 / 工作树 / workspace / 知识库 Git")]
  end

  DT <--> DTA
  DWS <--> DTA
  DTA --- ADP
  ADP --> MS
  OUT --> DTA
  MS --> MEDIA
  MS --> TRG
  TRG --> COR
  COR --> MB
  MB --> SUP
  SUP --> DISP & TKA & CUR
  DISP & TKA & CUR --> RT
  RT --> GW --> LLM
  RT --> TOOLS
  TOOLS --> SBX
  TOOLS --> TKT & KB & REPO & NTF & FILE
  DISP --> OUT
  KB --> XKS
  REPO --> GIT
  NTF --> NCH
  SPA --> API --> PRJ & TKT & KB & REPO & NTF & SUP
  DOM --> PG
  DOM --> FS
  HAR --> PG
```

## 3. 组件抽象

### 3.1 接入层（Channel Layer）

把各种 IM 的差异挡在这一层，向上只暴露统一模型。

| 抽象 | 职责 |
|------|------|
| `ChannelAdapter` | 一种 IM 的实现。生命周期：Start/Stop；能力声明 `Capabilities()`；入站事件流；出站发送 |
| `Ingestor`（入站） | 两种模式：**Push**（平台回调/长连接，如钉钉 Stream 机器人）和 **Pull**（按游标增量拉取，如 dws `chat message list`）。一个适配器可以同时有两种，结果统一写入消息仓库 |
| `Sender`（出站） | 发文本、Markdown、卡片，更新卡片，@ 某人。不支持的能力由适配器降级（例如没有卡片就转成 Markdown） |
| `MediaFetcher` | 按平台凭证下载附件（钉钉的 downloadCode 有时效，必须收到就下载） |
| `IdentityResolver` | 平台用户 ID ↔ 系统用户/成员的映射（判断"这是技术人员还是上报人"） |

**钉钉适配器 = 机器人（Stream）+ 助理账号（dws）**：

```mermaid
flowchart LR
  subgraph DING["钉钉"]
    G["群"]
  end
  BOT["机器人（每个 project 一个应用）"]
  AST["助理账号（dws 授权，系统级共用）"]
  G -- "@机器人 消息 / 卡片按钮回调（Push）" --> BOT
  G -- "全量群消息（Pull，每30秒；@时立即拉）" --> AST
  BOT --> MS["消息仓库（按平台消息ID去重）"]
  AST --> MS
  OUTB["Sender"] -- "回复 / 卡片" --> BOT --> G
```

- 机器人负责：实时感知 @、按钮回调、对外发言。
- 助理账号负责：拿到不 @ 的消息（文件、补充说明、技术人员的人工回复），给回溯和归属提供完整上下文。
- 同一条 @ 消息会从两路进来，按平台消息 ID 去重（ID 映射是技术验证项，见 05）。

### 3.2 会话层（Conversation Layer）

| 组件 | 职责 |
|------|------|
| 消息仓库 `MessageStore` | 统一消息模型落库；去重；按会话 + 时间查询；记录每个会话的同步游标 |
| 附件处理 `MediaPipeline` | 下载 → 内容哈希去重 → 存盘 → 异步派生（缩略图、压缩包目录、音频转写、视频抽帧 + 转写）|
| 触发器 `Trigger` | 把入站变成事件：`mention`（被 @，需要调度 Agent 处理）、`passive_batch`（轮询批次，只做归属）、`card_action`（按钮）、`direct_message`（单聊）|
| 归属引擎 `Correlator` | 判断一条/一批消息属于哪个工单或受理线索：先用规则打分（引用、工单号、发送人、时间窗、文件邻近），再对模糊情况调用 LLM。算法见 [Spec §6](03-spec.md#6-消息归属算法) |

### 3.3 Agent Harness 层

自研运行时，参考 pi（极简核心工具 + 会话树）和 opencode（Agent 角色/权限、上下文压缩、子任务）的思路。

| 组件 | 职责 |
|------|------|
| `Supervisor` 监管器 | 管理所有 Agent 实例：创建、唤醒、休眠、终止；全局与 project 级并发控制；崩溃恢复 |
| `Runtime` 运行时 | 推理循环：拼上下文 → 调 LLM → 解析工具调用 → 权限与客观证据校验 → 执行 → 写回结果 → 直到"让出"（yield）或预算耗尽 |
| `Session` 会话 | 只追加的事件日志（消息、工具调用、结果、压缩快照），可完整重建 Agent 状态 |
| `AgentMemory` 私有记忆 | 独立于公共知识库，按 `Project × Role` 管理 Markdown 行为记忆（区分人工置顶区与自动学习区），常驻注入上下文，支持定时反思自学习与 Web 人工编辑/Git 回滚 |
| `ContextManager` | 上下文预算管理：常驻上下文（Project 档案、Agent 私有记忆、工单摘要）+ 滑动窗口 + 压缩；大工具输出落盘，只回传摘要和路径 |
| `ToolRegistry` | 工具定义（名称、JSON Schema、执行器、权限级别、是否让出）；每种 Agent 角色有自己的工具集 |
| `Sandbox` | 每个工单一个预构建离线 Docker 容器（参考 `dt-deploy-platform/docker/ai-agent-runtime` 预装音视频/压缩包/办公/PDF/离线 OCR/Python/Node）：代码、附件（含技术协助文件）与知识库只读挂载，workspace 可写，默认断网，非 root `10001:10001` |
| `LLMGateway` | OpenAI 兼容协议接入多个国产模型；支持**全局统一默认**或**按 Agent 角色/Project 单独指定模型**；重试、降级、限流、token 计量 |
| `Mailbox` | 基于 PostgreSQL 的持久队列；同一个收件箱的消息串行处理（保证同一群、同一工单不并发） |

### 3.4 三类 Agent

| | 调度 Agent | 工单 Agent | 总结 Agent |
|---|---|---|---|
| 数量 | 每 project 1 个 | 每工单 1 个 | 每 project 1 个 |
| 收件箱分区 | 按会话（群）分区串行 | 按工单串行 | 单队列串行 |
| 唤醒事件 | 被 @、单聊、卡片按钮、工单 Agent 上报、超时提醒 | 建单、补充信息、技术协助回复、重开 | 工单关闭、夜间知识整理、夜间记忆反思 |
| 上下文 | 每次事件重新拼装（含角色私有记忆），见 §4.2 | 连续会话（含角色私有记忆），可压缩 | 每个任务独立会话（含角色私有记忆） |
| 能发 IM | ✅ 唯一（非技术视角；转人工工单静默） | ❌ | ❌ |
| 读代码 | ❌（只看工单摘要） | ✅ 只读 | ✅ 只读（核对知识） |
| 写公共知识库 | ❌ | ❌ | ✅ |
| 私有记忆 | 追问/升级/归属/非技术回复经验 | 排查路径/技术协助时机/易错点 | 知识筛选与分类偏好 |
| 沙箱 | 无 | 有（全能离线容器） | 有（只读 + 工作区） |
| LLM 配置 | 独立可配（未配则用全局/Project 默认） | 独立可配（未配则用全局/Project 默认） | 独立可配（未配则用全局/Project 默认） |

### 3.5 领域服务层

| 服务 | 职责 |
|------|------|
| Project 服务 | Project、成员、档案、Agent 配置、群绑定、机器人凭证 |
| 工单服务 | 工单 CRUD、状态机、时间线、参与人、结论、自动关闭、导出 |
| 知识服务 | 内置 Markdown 库（Git）、索引（分块/嵌入/全文）、混合检索、外部知识源接口、历史工单检索 |
| 代码库服务 | 仓库镜像、定时 fetch、建单快照、按工单生成只读工作树、清理 |
| 通知服务 | 通知策略、渠道发送、认领、升级、去重 |
| 文件服务 | 内容寻址存储、元数据、派生物、导出打包 |
| 审计与计量 | 人工操作审计、Agent 工具调用审计、token/成本统计 |

## 4. 关键流程

### 4.1 新问题：@ → 建单 → 排查 → 结论

```mermaid
sequenceDiagram
  autonumber
  participant U as 上报人
  participant G as 钉钉群
  participant AD as 钉钉适配器
  participant MS as 消息仓库
  participant D as 调度Agent
  participant TS as 工单服务
  participant T as 工单Agent
  participant SB as 沙箱
  U->>G: 发截图 + "@机器人 X页面报500"
  G->>AD: Stream 推送 @消息
  AD->>MS: 写入（去重）
  AD->>AD: 立即 dws 增量拉取该群
  AD->>MS: 补齐 @ 前的消息（截图）
  MS->>D: mention 事件（群分区串行）
  D->>MS: 读取回溯窗口
  D->>TS: 查询该群进行中工单/线索
  D->>D: 判定：新问题
  D->>TS: 创建工单（消息、截图、代码快照）
  D->>G: 卡片：已受理 ERP-102，排查中，@上报人
  TS->>T: ticket.created 事件
  T->>SB: 启动容器（只读挂载代码/附件）
  loop 推理循环
    T->>T: 读图 / 搜知识库 / 查相似工单 / 读代码 / 跑脚本
    T->>TS: 写排查记录
  end
  T->>D: submit_conclusion（结构化结论 + 证据）
  T-->>T: 休眠
  D->>G: Markdown 结论 + 确认卡片（已解决/未解决/转人工）
  U->>G: 点"已解决"
  G->>AD: 卡片回调
  AD->>D: card_action
  D->>TS: 关闭工单
  TS->>TS: 发出 ticket.closed → 总结Agent
```

### 4.2 调度 Agent 每次处理事件的上下文拼装

调度 Agent 不维护一条无限增长的对话。每次事件都现拼一份"工作台"：

```text
[系统提示词]      角色、非技术回复铁律、转人工静默规则、可用工具
[Project 档案]    项目简介、术语、模块、值班说明（精简版）
[私有记忆]        本 project 调度 Agent 的 MEMORY.md（人工置顶规则 + 自学习经验）
[看板]            本群进行中的工单列表（编号/标题/状态/处理模式/上报人/最后活动）
                  本群未完成的受理线索
                  本群待回复的工单 Agent 上报
[消息窗口]        回溯窗口内的消息（含附件摘要、引用关系、已归属标记）
[触发事件]        本次 @ 的消息 / 卡片按钮 / 工单 Agent 上报
```

好处：上下文大小可控、不会被历史闲聊污染、进程重启不影响、不同群互不干扰。

### 4.3 补充信息（被动归属）

```mermaid
sequenceDiagram
  autonumber
  participant U as 上报人
  participant AD as 钉钉适配器
  participant COR as 归属引擎
  participant TS as 工单服务
  participant T as 工单Agent
  participant D as 调度Agent
  U->>AD: （不@）发送 log.zip
  Note over AD: 30秒轮询拉到
  AD->>COR: passive_batch
  COR->>COR: 规则打分：同一上报人 + 时间窗内 + 工单在等日志
  alt 高置信
    COR->>TS: 归入 ERP-102（附件+消息）
    TS->>T: ticket.info_added（唤醒）
    T->>T: 继续排查
  else 中置信
    COR->>COR: 调 LLM 判断
  else 低置信
    COR->>COR: 留在未归属池（被@时由调度Agent反问）
  end
  Note over D: 不发言；后续关键节点由调度Agent统一回复
```

### 4.4 工单 Agent 请求补充信息

```mermaid
sequenceDiagram
  participant T as 工单Agent
  participant D as 调度Agent
  participant G as 钉钉群
  participant U as 上报人
  T->>D: request_info（问题列表），工单进入"待补充"，Agent 休眠
  D->>G: @上报人 请提供：1.版本号 2.10:00-10:30 的日志
  U->>G: 回复 + 上传日志
  G->>D: （@ 或轮询）归入工单
  D->>T: ticket.info_added，唤醒，从上次状态继续
```

### 4.4b 技术协助（Human-in-the-Loop，不转人工）

```mermaid
sequenceDiagram
  participant T as 工单Agent
  participant TS as 工单服务
  participant N as 通知服务
  participant E as 技术人员
  participant W as Web
  participant D as 调度Agent
  T->>TS: request_tech_assist（已查证事实 + 需补充问题/文件）
  Note over TS: 状态 = waiting_tech_assist，handling_mode 保持 ai；Agent 休眠
  TS->>N: notify.tech_assist
  N->>E: 技术协助请求（附 Web 协助区直达链接）
  E->>W: 填写补充说明 + 上传文件（日志/配置等）并提交
  W->>TS: 记录 tech_assist_replied（仅内部可见），文件挂载至 /attachments/tech_assist
  TS->>T: ticket.tech_assist_replied（状态恢复 investigating，唤醒 Agent）
  T->>T: 结合内部补充信息继续排查并产出客观证据结论
  T->>D: submit_conclusion（含非技术视角 user_advice）
```

### 4.5 转人工（AI 彻底停止回复）

```mermaid
sequenceDiagram
  participant T as 工单Agent
  participant D as 调度Agent
  participant TS as 工单服务
  participant N as 通知服务
  participant E as 技术人员
  participant W as Web
  participant G as 钉钉群
  T->>D: request_escalation（原因 + 已查证事实，不含猜测）
  D->>TS: 状态 = escalated，立即锁定 handling_mode = human
  TS-->>T: 取消运行并终止活跃排查
  D->>G: 最后一条提示："该问题已转交技术人员跟进处理"
  Note over D,G: 此后 AI 对该工单彻底静默，不再发任何回复消息
  D->>N: notify.escalate(ticket, severity)
  N->>E: 按策略发送（钉钉私聊/群/邮件/Webhook）
  alt 超时未认领
    N->>E: 升级到下一级
  end
  E->>W: 认领工单（status = human_handling）
  E->>G: 直接在群里回复（后台静默收录进工单存档）
  E->>W: 或在 Web 填写人工结论（及解决版本）并关闭 → 触发知识沉淀
```

### 4.5b 排查确认为 BUG / 待优化（版本修复闭环）

```mermaid
sequenceDiagram
  participant T as 工单Agent
  participant TS as 工单服务
  participant D as 调度Agent
  participant N as 通知服务
  participant E as 技术人员
  participant G as 钉钉群
  T->>TS: submit_conclusion（issue_kind=bug/enhancement + 客观证据 + 非技术规避建议）
  TS->>TS: 状态 = confirmed_issue，记录影响版本（快照 commit）
  TS->>N: notify.issue_confirmed（完整技术证据与代码位置）
  N->>E: 通知研发跟进修复
  T->>D: 通知对外答复
  D->>G: 非技术语言回复："已核实为系统问题并通知技术团队修复，当前可先……"
  Note over E: 后续版本修复上线
  E->>TS: Web 标记「已解决」+ 填写解决版本（如 v2.4.1）与修复说明
  TS->>TS: 状态 = closed → 触发知识沉淀（更新 known-issues 修复版本）
```

### 4.6 公共知识沉淀与 Agent 私有记忆自学习

```mermaid
flowchart LR
  C["ticket.closed"] --> L["总结Agent 读取完整工单"]
  L --> X["提取客观业务/技术知识"]
  X --> S["检索公共知识库：ADD / UPDATE / DELETE / NOOP"]
  S --> GC["公共知识库 Git 提交 + 增量索引"]
  NIGHT["夜间定时"] --> DD["公共知识库去重/合并/过期清理"] --> GC
  NIGHT --> REF["私有记忆反思任务（回顾近期工单/转人工/纠偏/未解决）"]
  REF --> MR["按角色更新 MEMORY.md（仅改 Learned 区，保护 Pinned 区）"]
  MR --> MGC["私有记忆 Git 提交（Web 可编辑/diff/回滚）"]
```

## 5. 数据隔离与安全边界

```mermaid
flowchart TB
  subgraph P1["Project A"]
    A1["调度Agent"] --- A2["工单Agent"]
    A2 --- C1[("容器：仅挂载 A 的代码/附件/知识库")]
  end
  subgraph P2["Project B"]
    B1["调度Agent"] --- B2["工单Agent"]
    B2 --- C2[("容器：仅挂载 B 的代码/附件/知识库")]
  end
  HT["主机侧工具（外部 DB / MCP / 知识检索）：按 project 凭证与白名单执行，全部审计"]
  A2 -.-> HT
  B2 -.-> HT
```

- 所有查询都带 `project_id` 过滤；工具执行时由运行时注入 project 上下文，Agent 无法指定其它 project。
- 沙箱里只有本工单需要的东西；访问外部数据库、MCP 的工具在主机侧执行（凭证不进容器），沙箱本身断网。
- LLM 看到的外部内容（群消息、日志、文档）都可能含提示词注入，所以工具设计为最小权限，所有"写"类操作都只针对本工单/本 project。

## 6. 部署形态

```mermaid
flowchart LR
  subgraph HOST["一台服务器（一期）"]
    M["mendora 单二进制：API + Web静态资源 + Agent运行时 + 定时任务"]
    DK["Docker Engine：工单沙箱容器"]
    DW["dws CLI"]
    DISK[("/data/mendora")]
  end
  PG[("PostgreSQL 16 + pgvector")]
  M --> PG
  M --> DK
  M --> DW
  M --> DISK
  M --> I["外网：钉钉开放平台 / LLM API"]
```

- 一期：单机，`docker-compose` 一键起（mendora + postgres）。mendora 通过挂载的 Docker socket 管理沙箱容器（安全说明见技术方案）。
- 后续扩展：mendora 可拆成 `api` 和 `worker` 两种角色水平扩展，队列本身在 PostgreSQL 中，不需要改架构。

## 7. 与参考项目的对应关系

| 参考 | 借鉴点 | 在 Mendora 中的体现 |
|------|--------|------|
| OpenClaw | 多渠道网关 + 统一会话；Markdown 记忆文件（`MEMORY.md`）为事实源 + 混合检索索引 | 接入层抽象；公共知识库与每类 Agent 的私有 `MEMORY.md`（均以 Markdown + Git 为源） |
| Hermes Agent | 自我改进：从经验中生成技能/行为记忆；会话全文检索 | 总结 Agent 产出排查手册（程序性知识）；各角色私有记忆定时自学习反思；历史工单检索 |
| Grok 等群聊机器人 | 群聊中被 @ 才响应、结合上下文作答 | @ 触发 + 回溯窗口 |
| pi（pi-mono） | 极简核心工具（read/write/edit/bash）、小系统提示词、会话可分支 | 工单 Agent 核心工具集精简，靠 bash + 预装全能容器脚本扩展 |
| opencode | Agent 角色 + 工具权限、上下文自动压缩、子任务 | 角色化工具集、ContextManager 压缩 |
| Mem0 | 记忆更新的 ADD/UPDATE/DELETE/NOOP 决策 | 总结 Agent 的知识更新流程 |
| Anthropic Contextual Retrieval | 分块加上下文 + BM25 + 向量 + 重排 | 知识索引方案 |
