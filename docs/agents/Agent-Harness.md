# Agent Harness

改 `internal/harness/**` 前必读。本文维护运行机理：工具协议、推理循环、上下文压缩、证据守卫、沙箱与文件工具、LLM 网关。哪些部分已接线见[项目现状与边界](项目现状与边界.md)。

## 1. 工具协议（`harness/tool`）

```go
type Tool interface {
    Name() string
    Description() string
    Schema() json.RawMessage   // JSON Schema，原样作为 function parameters 发给模型
    Permission() Permission
    Yields() bool              // 调用成功后是否结束本次运行
    Run(ctx context.Context, args json.RawMessage, env *Env) (Result, error)
}
```

| 权限 | 含义 | 对运行时的影响 |
| --- | --- | --- |
| `read_only` | 只读 | 一批调用全是只读且不让出时并行执行 |
| `write_workspace` | 写 `/workspace` 或执行命令 | 串行 |
| `external` | 访问外部系统（SQL、MCP） | 串行 |
| `ticket_mutate` | 改工单状态或时间线 | 串行 |
| `im_send` | 向 IM 发消息 | 串行 |

- `Result{Output, IsError, Yields}`：`Run` 返回的 `error` 会被 `Registry.Execute` 转成 `IsError=true` 的结果回给模型，**不会中断运行**；调用未注册的工具同样返回错误结果。
- `Yields` 只在结果不是错误时生效。被守卫拒绝的终结工具（比如证据不足的 `submit_conclusion`）不会让出，模型必须继续。
- 工具参数解析失败一律返回 `IsError`，不要 panic。
- `Env` 由运行时注入：`ProjectID / TicketID / AgentID`，以及可选的两个校验钩子 `CodeSnapshotExists(repo, path)`、`AttachmentExists(fileID)`。没有人设置钩子时，证据守卫会跳过对应校验（见 §4）。
- `Description()` 是模型判断"何时调用"的唯一依据，写清用途、路径范围与限制。

## 2. 推理循环（`harness/runtime.Runner`）

每一步的顺序：

1. 检查取消与预算（步数、累计 token、运行时长），超出即以 `budget_*` 结束。
2. 排空收件箱里的 `steer` 消息并读取补充批次（`follow_up` 先暂存）。
3. 需要时做上下文压缩。
4. 调 LLM，累计 token，记下最近一次真实用量。
5. 检查模型调用期间是否有新的补充批次。收到时跳过基于旧上下文生成的工具调用，为它们记录结果，将材料并入下一步。没有工具调用和补充批次时，暂存的 `follow_up` 能排空就继续，否则以 `end_turn` 结束。
6. `finish_reason == "length"`：**不执行**任何工具调用，逐个回"参数可能被截断，请重发"。
7. 执行工具批次，结果写回消息；任一结果让出就以 `yield` 结束。

默认预算（调用方传 0 时）：60 步、150 万 token、20 分钟。步数或 token 传负值时只计用量，不作为停止条件。工单 Agent 使用 20 分钟硬截止，正常让出、取消或异常仍可提前结束。

停止原因：`yield`、`end_turn`、`budget_steps`、`budget_tokens`、`budget_time`、`cancelled`、`error`。

每次运行通过 `OnEvent` 回调产出事件（`domain.AgentEvent`，`seq` 递增）：

| 事件类型 | 何时 | payload 字段 |
| --- | --- | --- |
| `llm_request` | 调模型前 | `step`、`profile`、`message_count` |
| `llm_response` | 模型返回 | `model`、`finish_reason`、`tokens_in`、`tokens_out`、`content`、`tool_calls`（数量） |
| `tool_call` | 执行工具前 | `id`、`name`、`arguments` |
| `tool_result` | 工具返回 | `id`、`name`、`is_error`、`output` |
| `inbox_message` | 收件箱消息进入上下文 | `mode`、`content` |
| `compaction` | 完成一次压缩 | `before_messages`、`after_messages` |
| `error` | 模型调用失败 | `step`、`error` |

收件箱和工具守卫：

- **收件箱双模式**（借鉴 pi）：`steer` 在下一步 LLM 调用前插入；`follow_up` 只在 Agent 本要停下时触发新一轮。工单 Agent 从持久队列读取 `steer` 批次。正在执行的工具批次完成后，在下一步读取新材料。
- **停滞守卫**（`EnableStallGuard`）：工单 Agent 运行时启用轻量停滞检测，对连续重复或无命中检索、同一工具连续 3 次出错、`bash` 多次 `sleep` 轮询以及耗时过半未收束等情况通过 `steer` 注入一次去重提醒。
- **`BeforeToolCall` 钩子**：返回非空原因即拒绝执行，结果为 `blocked by hook: ...`。

工单 Agent 按工单持久化会话。每次唤醒恢复已完成的对话、工具调用及结果，再追加新增时间线和资料位置。检查点放在沙箱外的 `<data_dir>/agent_sessions/<工单 ID>.json`，保存对话和已并入对话的补充事件 ID。模型成功处理上下文且运行正常结束后，worker 随主任务确认收到的补充事件。运行中断时，持久队列和检查点用于续接。运行预算和工单状态仍决定何时暂停及唤醒。

## 3. 上下文压缩（`runtime/compaction.go`）

- 触发条件：估算上下文超过 `MaxContextTokens` 的 70%。估算优先用最近一次真实用量，加上其后消息的估算值（约 3 字节折 1 token）。此外，当模型因上下文超长返回 `ErrContextLengthExceeded`（HTTP 400）时，`Runner` 会调用 `ForceCompact` 强制压缩旧前缀并重试当前步一次。
- 保留尾部 `KeepRecentTokens`（默认 20000）的消息原文，且不让保留段以工具结果开头；其余前缀交给模型生成结构化检查点（`Goal / Verified Facts / Progress / Next Steps`），并附上 `<read-files>`、`<modified-files>` 两份文件清单。
- 压缩结果是一条 `user` 消息，包在 `<summary>` 里，替换掉原前缀；系统提示词始终保留。
- 迁移和工单 Agent 已按模型档位的 `max_context` 传入 `CompactionConfig`（`ticketagent.RunOnce` 经 `opts.MaxContext`、`kbmigrator` 经 `req.MaxContextTokens`）；未传 `MaxContextTokens` 的调用方不会触发压缩。

## 4. 证据守卫（`runtime.ValidateConclusion`）

对 `domain.Conclusion` 逐条校验，任何一条不过即拒绝：

1. `evidence` 不能为空。
2. `summary` 和 `user_advice` 必填（排查结果和面向提问人的非技术建议）。仅填「口径核对中」「排查中」等已知进度占位语时拒绝提交。
3. `confidence=high` 时 `unverified_gaps` 必须为空。
4. `confidence=low` 直接拒绝——低置信结论不能作为答复发出。
5. 每条证据按类型校验：

| 证据类型 | 必填 | 额外校验 |
| --- | --- | --- |
| `code` | `repo`、`path` | 设置了 `CodeSnapshotExists` 时，路径必须存在于挂载的仓库工作树 |
| `log`、`media` | `file_id` | 设置了 `AttachmentExists` 时，附件必须属于本工单 |
| `kb`、`sql`、`ticket`、`tech_assist` | `path`、`source`、`ticket_number`、`excerpt` 至少一项 | 无 |
| 其它 | 无 | 拒绝 |

调用方不注入钩子时，`code` 与 `log` / `media` 的"真实性"校验不生效，只剩字段完整性检查。

## 5. 沙箱（`harness/sandbox`）

工单 Agent 每轮按工单创建独立容器，运行结束后清理。每轮挂载同一个工单工作区 `<data_dir>/workspaces/<工单 ID>`，主机文件工具与沙箱通过工作区所属组共享写权限。文件可跨轮使用。附件目录在运行开始时挂载，运行中新增附件可直接读取。补充批次列出附件的只读路径与相对 file_id。ZIP 内日志可用 `文件相对路径!条目名` 核验摘录，支持 ZIP 内的 Gzip 日志。

容器内的固定布局：

```text
/workspace                 读写   ← 工单级持久目录
/readonly/repos            只读   ← 本 project 各仓库的共享工作树（生产分支最新提交）
/readonly/attachments      只读   ← 本工单附件（含 tech_assist/）
/readonly/kb               只读   ← 本 project 公共知识库
/readonly/external/<name>  只读   ← 其它外部只读目录
```

工单沙箱用无凭证的只读 Git 元数据覆盖共享工作树的宿主机 `.git` 指针，仅挂载相关仓库的对象、引用及本轮检出的提交。沙箱内 `git log` 和 `git show` 可读取历史，镜像远程配置不挂载。

- `BuildRunArgs` 生成的 `docker run` 参数是**唯一**的容器创建入口：`--network=none --read-only --tmpfs /tmp --user <run_as> --cpus --memory --pids-limit 512 -w /workspace`。安全参数不接受来自模型或调用方的输入，新增参数时保持这个原则。
- 容器名是 `niuma-<PROJECT_KEY>-<AgentID>`。`StartContainer` 发现同名容器已存在就直接 `docker start`，不会应用新的挂载或资源配置。
- `ValidateWorkspaceWritePath` 是写路径的唯一校验：绝对路径必须在 `/workspace` 下，相对路径按 `/workspace` 解析。
- `Manager.Exec` 即 `docker exec <容器> bash -lc <命令>`，超时默认 120 秒、上限 600 秒。
- `TruncateOrSpill`：输出超过 16KB 或 400 行时，把完整输出写到 `<workspace>/.out/out_<id>.txt`，只回传头 4KB、尾 4KB 和落盘路径。截断按完整行与 UTF-8 边界对齐，不会切断中文字符。
- `ocr_parse` 的离线回退也走 `Manager.Exec`：未配置远端 OCR 模型时，`internal/media` 把内嵌的 `ocr_offline.py` 经带引号的 heredoc 交给容器里的 `python3 -I -`，附件在 `/readonly/attachments/` 下的路径作为参数传入。脚本自行输出错误并屏蔽 stderr（onnxruntime 会往那里打警告），onnxruntime 线程数取 cgroup 的 CPU 配额——默认按宿主机核数开线程，在 2 核配额下会慢一个数量级。因为是在容器里执行命令，这条路线下 `ocr_parse` 的权限是 `write_workspace`（串行）；配置了远端模型时仍是 `read_only`。

## 6. 文件工具（`harness/tools`）

| 工具 | 权限 | 路径范围 | 限制 |
| --- | --- | --- | --- |
| `read` | 只读 | `/workspace`、`/readonly/**` | 最多 2000 行 / 50KB；支持 `offset`、`limit`，超出给续读提示 |
| `grep` | 只读 | 同上，默认 `/readonly/repos` | 主机侧 `rg`；每个文件最多 50 处匹配；20 秒超时 |
| `write` | 写工作区 | 仅 `/workspace` | 整文件覆盖，自动创建父目录 |
| `edit` | 写工作区 | 仅 `/workspace` | `edits: [{oldText, newText}]`，要求唯一匹配；保留 BOM 与换行风格；能修复模型把 `edits` 传成字符串或单个对象的常见错误 |
| `bash` | 写工作区 | 工作目录 `/workspace` | 默认超时 120 秒，上限 600 秒 |

**`FSBridge` 有两种执行模式**，只影响 `bash`：

- 容器模式（`Sandbox` 与 `ContainerName` 都设置）：`bash` 通过 `docker exec` 在容器内运行，输出走 `TruncateOrSpill`（头尾各 4KB 加落盘路径）。
- 主机回退模式：`bash` 直接在**宿主机**上执行 `bash -lc`，工作目录是工作区目录——没有断网、只读根、资源限制；输出保留尾部 2000 行 / 50KB，完整输出落到 `.out/bash_<时间戳>.txt`。单测依赖这个模式；生产装配必须走容器模式。

无论哪种模式，`read / write / edit / grep` 都由 niuma 进程在**主机侧**直接读写——`FSBridge` 把容器路径映射成主机路径，不进入容器。因此：

- `grep` 依赖宿主机装有 `rg`。
- 容器路径与主机路径的对应关系只存在于 `FSBridge.ResolveReadPath`，新增挂载点要同步改它。

## 7. LLM 网关（`harness/llm`）

`OpenAICompatGateway` 只支持 OpenAI 兼容协议，全部是手写 HTTP：

| 方法 | 端点（相对 provider 的 `base_url`） | 用途 |
| --- | --- | --- |
| `Chat` | `POST /chat/completions` | 对话与工具调用，默认 SSE 流式（兼容非流式 JSON 返回） |
| `EmbedMultimodal` | `POST /embeddings` | 文本或图文输入，模型与维度只取系统 Embedding 档位 |
| `Rerank` | `POST /rerank` | 重排，兼容 `relevance_score` 与 `score` 两种返回字段 |
| `TranscribeAudio` | `POST /audio/transcriptions` | multipart 上传，请求 `verbose_json` |
| `OCRImage` | `POST /chat/completions` | 带 `image_url` 的视觉识别 |

- `Chat` 默认开启流式输出和用量回传，也兼容普通 JSON。网络错误、空闲超时、响应中断、临时 429 和 5xx 按 `harness.llm_retry_max` 指数退避，默认共尝试 3 次（含首次）。余额或周期额度耗尽、鉴权失败等需要外部变更的错误直接尝试下一档。父上下文结束即停止调用；有备用档位时可缩短单次空闲等待，为后续档位预留时间。成功调用记录实际模型用量，向量、语音转写、OCR 和连通性测试不记对话用量。
- 备用档位按项目场景、项目角色、系统场景、系统角色、全局通用备用档位、主档位的 `fallback` 依次查找，采用第一组可用档位。项目留空时继承全局配置。一个运行内切换至备用档位后，后续调用（含上下文压缩、并入本轮的补充材料和工单超时交接）从该备用档位继续，失败时可使用列表中的下一档，下一次唤醒重新尝试主档位。档位保留各自的参数、输入模态和供应商凭证。
- 百炼按 `Arrearage` 和额度提示区分欠费与临时限流。方舟区分欠费 `403 AccountOverdueError` 与请求频率或突发流量触发的 429。DeepSeek 用 402 表示余额不足，用 429 和 503 表示限流与过载。 [百炼错误码](https://www.alibabacloud.com/help/en/model-studio/error-code) · [方舟错误码](https://docs.volcengine.com/docs/ark/error-codes?lang=zh) · [DeepSeek 错误码](https://api-docs.deepseek.com/zh-cn/quick_start/error_codes/)
- MiMo 的 429 既可能是限流也可能是 Token Plan 已耗尽。GLM 的 429 以业务码区分，如 `1302` 和 `1305` 可重试，`1113`、`1308` 和 `1310` 切换档位。Kimi Code 的 429 根据消息区分周期额度和临时过载。无法从响应确认额度耗尽时按临时限流处理。 [MiMo 错误码](https://mimo.mi.com/docs/zh-CN/api/guidance/error-codes) · [智谱错误码](https://docs.bigmodel.cn/cn/faq/api-code) · [Kimi Code 错误参考](https://www.kimi.com/code/docs/en/kimi-code/error-reference)
- `Chat` 按档位的 `thinking_replay` 从 SSE 或 JSON 保留 `reasoning_content`，也接收 vLLM 的 `reasoning`，与正文分开保存。历史消息只向原供应商、端点和模型回传，工单检查点也保存这些字段。工具消息始终发送 `content`，包括空输出。上下文压缩保留尾部消息中的思考内容，摘要只使用正文和工具记录。百炼摘要模式下保存并原样回传 `encrypted_content`。非思考请求收到 HTTP 错误时在错误中保留脱敏后的 `code`/`param`/`message` 摘要；带思考内容的请求收到 HTTP 错误时不回显错误响应 `message` 正文（仍保留结构化 `code`/`type`/`param` 并识别超长错误）。配置与自动策略见[本地运行与配置](本地运行与配置.md#模型思考内容回传)。
- 带工具的工单对话按主档位和每个降级档位的输入模态独立组装请求。图片使用 `image_url`（JPEG、PNG、WebP、GIF），音频使用 `input_audio`（WAV、MP3），视频使用 `video_url`（MP4、MOV、WebM）。从当前工单的普通附件和技术协助附件中优先选最近更新的文件，每次最多 8 个、合计 16 MiB 原始数据。配置了专用 OCR 档位时，不再在每轮对话预塞原始图片，改由 `ocr_parse` 按需识别。附件字节仅进入对话请求，工单检查点保存文本和工具记录。
- 支持音频或视频的档位分别省去 `audio_transcribe` 或 `video_extract_frames`。`ocr_parse` 始终暴露给模型，并支持 `mode=ocr`（专用 OCR → 当前激活对话模型视觉 → 沙箱离线 RapidOCR 自动降级，扫描件 PDF 自动跳过纯图像远端分支）与 `mode=vision`（优先当前对话模型视觉理解界面布局）；`video_extract_frames` 默认按场景变化抽取关键帧并登记带时间戳的受控 `frame_id` 到 `<workspace>/.media/manifest.json`，结果在工作区内缓存并记录识别原文供证据核验。语音转写工具需要配置 ASR 档位，单个音频上限为 24 MiB。`visual_similar_search` 始终提供。
- `Redactor` 是预留的出站脱敏钩子，目前只有空实现。
- 模型档位解析 `ResolveModel(role, projectModels, systemLLM)` 是四级继承：**Project 角色 > Project 默认 > 系统角色默认 > 系统全局默认**。档位名不存在或一路为空都返回错误。支持 `dispatcher / ticket / curator / memory_reflect / dws_correlation / kb_migrator`；其中 `kb_migrator` 优先使用项目知识库迁移档位，其次使用系统知识库迁移档位，均留空时沿用 `curator` 的解析结果。
- 档位与 provider 只在系统配置里定义；Project 的 `models` 只能填已有档位名或留空。

系统设置「执行与运行」的 `harness.simulate_pi` 默认关闭。开启后，所有 Agent 的对话请求由共享网关使用 PI 默认编程助手开场、实际工具的简短描述和按工具启用的通用规则。原业务系统提示词完整放入 `<addendum>`。任务和材料按 PI 的普通对话方式原样发送为 `user` 消息，助手消息、工具调用和结果也按原顺序发送。此模式会增加输入 Token。

系统设置「执行与运行」的 `harness.log_llm_call_details` 默认关闭。开启后，对话模型的每次 HTTP 请求尝试（含重试和降级）会向 `<data_dir>/llm_history/YYYY-MM-DD.jsonl.gz` 追加一条记录，按 UTC 日期分文件。每条记录是一个独立的 gzip 成员，进程中途退出最多影响最后一条；流式响应体重复度很高，体积约为不压缩时的四十分之一。记录请求体、响应体（流式响应保留 SSE 格式）、耗时、HTTP 状态和关联工单与运行 ID。HTTP 错误响应最多保留 64 KiB。目录及新文件权限分别为 0700 和 0600，落盘前脱敏，HTTP 认证头不入文件。关闭后停止新增记录，已有文件由运维管理。

请求脱敏后，将请求结构、消息和多模态内容块按 SHA-256 存入 `llm_history/blocks/`。每条新记录保留一份独立的有序引用，可单独还原。旧记录以及无法拆分的请求保留内联格式。移动或归档历史时同时保留所引用的块文件。

从仓库根目录运行 `python3 scripts/llm-history.py` 可在服务器上筛选历史，gzip 文件与压缩上线前的 `YYYY-MM-DD.jsonl` 都能读。默认仅输出元数据，`--full` 还原完整脱敏请求并输出响应原文。同一逻辑调用的重试与降级共享 `call_id`。工单记录有编号和内部 ID，旧记录需按内部 ID 筛选。调度 Agent 在工单归属确认前的调用通常只有角色或运行 ID。

```bash
python3 scripts/llm-history.py --ticket TJ-3 --role ticket
python3 scripts/llm-history.py --ticket TJ-3 --run arun_... --full
python3 scripts/llm-history.py --call lchat_... --full
```
