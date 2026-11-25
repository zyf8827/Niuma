# Mendora

基于多 Agent 架构的智能技术支持机器人系统：接入 IM 群聊与单聊，自动受理现场问题、创建工单，结合代码库与知识库在沙箱中排查问题，沉淀知识库，并在超出 AI 能力时按策略转交技术人员。

## 设计文档

完整需求、架构、规格与技术方案位于 [docs/README.md](docs/README.md)：

1. [01-requirements.md](docs/01-requirements.md) — 需求文档（PRD）：目标、角色、核心场景 S1–S10、功能与非功能需求、一期验收标准
2. [02-architecture.md](docs/02-architecture.md) — 架构文档：分层架构、组件抽象、核心交互时序（含技术协助 HITL 与缺陷闭环）、安全隔离与部署形态
3. [03-spec.md](docs/03-spec.md) — 规格说明（Spec）：领域模型、工单状态机、事件总线、客观证据守卫、非技术回复规范、Agent 私有记忆、API 与配置规格
4. [04-tech-design.md](docs/04-tech-design.md) — 技术方案：Go 工程结构、自研 Agent Harness、全能离线 Docker 沙箱、分级 LLM 网关、混合检索知识库、钉钉 `Stream + dws` 接入、React 管理端
5. [05-review-and-open-issues.md](docs/05-review-and-open-issues.md) — 方案评审：21 项补充与优化点、16 项默认假设待确认项、11 项 M0 技术验证（Spike）与风险应对
6. [06-roadmap.md](docs/06-roadmap.md) — 里程碑与迭代计划（M0–M4 及二期规划）
