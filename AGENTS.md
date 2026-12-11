# NiuMa 开发指南

面向 AI 编程智能体的核心上下文：只放**必须遵守**的准则与关键事实。专题入口统一见[文档阅读地图](docs/agents/README.md)，修改对应区域前按需阅读。

## 1. 项目概况

- NiuMa（牛马）是基于多 Agent 架构的智能技术支持机器人系统：接入钉钉群受理现场问题、建工单，由工单 Agent 在沙箱里结合代码库与知识库排查，经验沉淀回知识库，处理不了时转人工。
- 后端是 Go 1.26 单二进制（module 名 `niuma`）：`go-chi/chi` 路由、`jackc/pgx/v5` 直连 PostgreSQL（需 pgvector）、`log/slog` JSON 日志。前端是 React 18 + TypeScript + Vite + Ant Design + TanStack Query，构建产物用 `-tags embedweb` 内嵌进二进制。Docker、Git、`dws`、ripgrep、ffmpeg 一律通过 `os/exec` 调命令行，没有对应的 SDK 依赖。
- **设计文档是目标，不是现状**：`docs/01`–`06` 描述完整规划，代码只落地了一部分，而且不少包有实现却**尚未在 `cmd/niuma/main.go` 接线**。动手前先查[项目现状与边界](docs/agents/项目现状与边界.md)：不要假设设计里写的组件已存在，也不要重复实现已有的库。
- 三条产品铁律，代码里各有守卫，改动时不得削弱：
  1. **只有调度 Agent 能对外发言**，且必须是非技术视角——出站内容过 `channel.OutboundGuard`。
  2. **无证据不下结论**——`runtime.ValidateConclusion` 拒绝无证据、带未验证缺口却标高置信、低置信直接答复的结论。
  3. **转人工即彻底静默**：进入 `escalated` 或 `human_handling` 就锁定 `handling_mode=human`；`waiting_tech_assist` 是技术协助（HITL），保持 `ai`。

### 1.1 常用命令（仓库根目录执行）

```bash
go build ./... && go vet ./...      # 编译与静态检查
go test -race ./...                 # 全量测试（自包含，不需要 Docker / PostgreSQL / 外网）
go test -race -run TestRunner_ ./internal/harness/runtime   # 只跑匹配的测试
make dev                            # 前后端一起启动，均支持热加载
make dev-backend                    # 后端 :28487，源码变化自动重建重启，需要 PostgreSQL，默认启用演示数据（admin/admin123、dev1/dev123）
make dev-web                        # 前端 :28488，Vite HMR，/api 代理到 :28487
cd web && pnpm exec tsc -b          # 前端类型检查
make build                          # 先 pnpm build，再产出内嵌 SPA 的 bin/niuma
make sandbox-image                  # 构建沙箱镜像 niuma-agent-runtime:3.12
```

仓库没有 lint：`make lint` 只会输出 `Nothing to be done` 并以成功退出（Makefile 只在 `.PHONY` 里列了名字，没有规则），`web/` 也没有 ESLint / Prettier。静态检查靠 `go vet`，前端靠 `tsc`。

## 2. 必须遵守

- 写任何代码前先读[开发约定](docs/agents/开发约定.md)：语言规范、ID 与时间、双 Store、迁移写法、测试方式、提交格式都在那里。
- **`store.Store` 有两个实现**（`MemoryStore` / `PostgresStore`），测试只跑内存实现。改接口或加字段要同时改接口、两个实现并在 `internal/store/migrations/` 新增编号迁移 SQL（禁止改动已发布的迁移文件）。写法见[数据库迁移](docs/agents/数据库迁移.md)。
- 把"仅库"的包接进 `main.go`，或把桩接口做成真实实现之后，同步更新[项目现状与边界](docs/agents/项目现状与边界.md)。
- `internal/harness/**` 不 import `agents`、`api`、`store`、`channel`、`knowledge`；完整的依赖方向见[代码地图](docs/agents/代码地图.md)。
- 模型档位只在系统配置里集中定义，Project 只能选用已有档位或留空，不要开"Project 自定义模型"的口子。
- 沙箱的网络、只读根、运行身份、资源上限只来自 `sandbox.BuildRunArgs` 的固定逻辑，不接受模型输出或工具参数；写路径必须过 `sandbox.ValidateWorkspaceWritePath`。改沙箱、文件工具、推理循环前读 [Agent Harness](docs/agents/Agent-Harness.md)。
- 凭证（provider `api_key`、数据库 DSN、Webhook secret、SMTP 密码）不进容器、不进提示词、不进日志，也不出现在任何 API 响应里。唯一例外：项目工单通知的钉钉群机器人 Webhook 与加签密钥按产品要求在项目设置明文回显。
- 新增路由登记到 [API 与 Web 前端](docs/agents/API与Web.md)的路由表；改后端字段时同步 `web/src/types/domain.ts`（手写维护，没有代码生成）。
- 工单状态只能经 `ticket.Transition` 变更，规则见[工单与业务 Agent](docs/agents/工单与业务Agent.md)。
- 文档只描述现状：不追加带日期的"更新记录"章节，行为变了就改写对应正文。`docs/01`–`06` 是设计文档，不因为与代码不一致去改它们。

## 3. 专题阅读入口

[文档阅读地图](docs/agents/README.md)是唯一完整索引，按任务列出每个专题的归属与阅读时机。不在本文件重复模块清单或专题全文。
