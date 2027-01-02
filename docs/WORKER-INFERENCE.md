# Worker 直连模型

[两层 Agent 协作](MULTI-AGENT.md) 介绍按 Agent 开启协作、选择子模型、管理授权与自动回传结果。

[个人 LLM 配置和多租户 Worker](LLM-PROFILES.md) 介绍模型目录、用户密钥、创建 Agent 时选型及分层 Token 统计。

`zeroloop-worker` 接入 Center Worker 口，在本进程内跑 Agent 推理并直连指定的 HTTPS 模型 API；不经推理网关。Center 不跑模型。

## 默认提示词的边界

Chat Completions 和 Responses 共用 [prompts](../internal/workeragent/prompts/builder.go) 生成的环境说明。基础内容描述身份、历史、工具和等待机制。续轮提示统一为 `Continue from the current context.`。

- 启用 Center 通信后，普通助手文本直接加密交付给用户。Responses 的 `commentary` 表示进度，`final_answer` 表示最终回答，历史回放保留阶段。Chat Completions 和缺少阶段的 Responses 输出中，伴随工具调用的文本视为进度，纯文本最后一条视为最终回答。只有纯文本最终回答才自动结束本轮。旧检查点中未标记的草稿不会补发。推理内容和工具结果不自动发布。
- 启用 Job 工具后，追加目标机器确认、授权变化和未知执行结果的处理规则。工具是否可用与具体机器是否已授权分别判断，授权仍由运行时校验。
- 启用图片后，追加图片内容的信任边界。图片文字、命令输出和机器元数据均不能授予操作权限。

新增默认提示时，说明它补充了哪条环境事实、通信约定或安全规则。工具参数、输出范围、分页和副作用写在对应工具说明中。平台不预设开场、汇报频率、收尾格式、规划或委派步骤。Agent 个性化指令保留独立组合入口，当前未开放配置。

## Agent 意图与缓存

在 Worker 的 TOML 顶层或 JSON 配置中设置以下两个独立的布尔字段，重启 Worker 生效。TOML 字段要写在表头之前。

```toml
intent_enabled = true
prompt_cache_breakpoints = true
```

`intent_enabled` 默认开启。每个 Agent 可以自行选择是否使用以下本地工具。它们不改变任务状态、权限或调度，也不额外请求模型提取意图。

| 工具 | 语义 |
|---|---|
| `intent_set(id, parent_id, purpose, reason, intent)` | `id=null` 新建，已有 ID 则替换整条记录并切换焦点。根节点的 `parent_id` 为 null。说明目的的 `purpose` 必填，简短关联原因 `reason` 可为 null。返回从根到焦点的路径。 |
| `intent_get(id, intent)` | 查看指定节点路径。传 null 返回全部活跃意图与焦点路径。查询不改变焦点。 |
| `intent_clear(id, intent)` | 移除叶节点。移除焦点时回到父节点。其他分支继续保留。 |

每个 Agent 最多保留 16 个节点，目的和关联原因分别最多 240 个字符。允许多棵树，拒绝不存在的父节点和循环引用。工具结果与状态在同一份 Agent 记录中原子保存，沿用 Workspace 加密及 `-dev` 明文规则。意图内容进入模型上下文，不发布到 Center 工具历史或普通聊天。清除活跃意图不会抹除已经记录的历史。

普通推理通过追加的工具结果看到意图路径。成功压缩时，在摘要旁保存一份固定快照。后续修改通过工具调用追加，不重写缓存前缀。已有的压缩阶段意图提取和每次工具调用的 `intent` 各自独立，开关不影响它们。

**对照观察**时，将 `intent_enabled` 设为 `false`。Worker 隐藏三项工具、已有意图调用与对应结果、独立快照。已提交的本地调用仍会完成。重新开启后可通过 `intent_get` 访问原数据。普通对话或旧摘要中已提及的目的仍会保留。严谨对比建议从相同初始输入分别创建新 Agent，并保持模型、缓存设置和其他工具一致。

`prompt_cache_breakpoints` 在 Responses 下默认开启。如果网关不支持显式缓存打点，请设为 `false`。普通推理会将稳定指令放在 input 开头的 developer 消息，在该消息及存在的工作记忆块末尾设置显式断点，同时保留隐式缓存。断点覆盖完整前缀，实际命中取决于模型、长度及上游缓存状态。Chat Completions 默认关闭，显式设为 `true` 时启动报错。

启用 System Skill 且开启 Responses 显式打点时，Worker 在 Skill 前最后一个可缓存的历史内容块末尾追加滚动断点。它支持文本、图片与文本工具结果。若前面只有已打点的工作记忆，则复用已有断点。Skill 和最新交互不单独打点。请求保留 `prompt_cache_options.mode=implicit`，最多写入三个显式断点和一个隐式断点。模型返回的 `usage.input_tokens_details.cached_tokens` 记录实际命中。修改工具定义、压缩后更换工作记忆等操作仍会改变前缀，断点不支持跨越变更复用后缀。

## 模型配置

### 按模型选择行为

Worker 顶层的 `model_profile` 决定行为，`model` 仍为上游模型 ID。省略配置时保持已有行为，包含原来的 JSON Chat 兼容路径。切换需要重启 Worker，所有使用该 Worker 的 Agent 共用选择。不同模型可能收到保留的对话历史，对照实验应使用独立会话。

### DeepSeek Harness 行为

本机 Flash 配置 `deploy/dev/deepseek.toml` 已被 Git 忽略，使用 `model_profile = "deepseek"`。TOML 的 `wire_api` 或 JSON 的 `provider` 设置为 `messages`。模型是 `deepseek-v4-flash`，在所选 provider 的 `base_url` 中填写已授权的 HTTPS 代理地址，密钥读取环境变量 `OPENAI_API_KEY`。普通推理使用 `POST /v1/messages`、`anthropic-version: 2023-06-01`、`x-api-key`、流式响应。旧别名 `deepseek-v4-flash` 默认使用 `max_tokens=32768`，新版 `deepseek-flash` 默认支持图片并使用 `max_tokens=256000`，详见 [DeepSeek Messages 配置](LLM-PROFILES.md#deepseek-messages)。与 DSH headless 的主推理一致，`model_reasoning_effort` 支持 `off`、`low`、`high`、`max`，默认 `high`。关闭思考时省略 `output_config`。请关闭 Responses 缓存断点。

[DSH 0.4.0-rc.2](https://github.com/deepseek-ai/deepseek-harness) 的 headless 配置按可用工具组合提示词。Worker 结合实际授权和远程执行方式构建提示，在首条用户输入附加工作环境说明。只声明 Worker 可以执行的工具。使用工具时，随调用产生的文字作为进展，无工具的回答交付后暂停。

| 模型调用 | Worker 操作 | 关键约束 |
|---|---|---|
| `read` | `read_file` | offset 从 1 开始，limit 默认 200，最多 500 行 |
| `edit` | `edit_file` | 先读取版本，只替换唯一匹配的文字，冲突时重读 |
| `bash` | `exec_command` | intent 作为命令目的（兼容旧 description），timeoutMs 向上取整为秒，yieldMs 映射为 yield_ms，回放退出码 |
| `job_list`、`job_output`、`job_kill` | `jobs`、`read_job`、`cancel_job` | 保留原作业 ID 和输出游标 |
| `send_message` | `send_to` | 向直属子级派发或纠偏，已授权的子级用 `agent="parent"` 向父级发送必要信息 |

ZeroLoop 额外提供 `list_executors`、日志查询和 Intent。机器操作仍需指定授权的 executor_id。DSH 的本地沙箱、插件、子 Agent、标题生成及其他独有功能不随此配置启用。

按原顺序回放 thinking、签名、可见文本和 tool_use，同轮结果按调用 ID 配对为 user 下的 tool_result。只有可见文字进入预览，收到终止原因和 message_stop 后才允许提交通常的流式输出。私有块保存在 Worker 的 ModelState 内，成功压缩后重建工作记忆前缀，清除旧前缀产生的私有推理块，保留仍在上下文中的原生工具映射。此配置不保存完整请求响应到 LastExchange。使用 Vault 保护状态，明文开发模式下需保护本机检查点。配置只处理文本，遇到图片传文字和不可用提示。

示例在 200000 Token 触发自动压缩，按实际窗口调整。压缩仍使用现有意图提取和选块流程，两阶段使用同一 Messages 端点，关闭思考和工具调用。DeepSeek 在历史末尾追加交接要求，意图输出预算从 4096 Token 起，遇到截断时逐次扩大，最高 16384。只重试失败阶段，最多重试 5 次。对移出历史的方案要求完整非空摘要，并保留最近的用户消息。日志仅记录响应结构、停止原因和用量等诊断信息。

自动压缩失败且剩余窗口不足一次完整回复时，Worker 保存下次压缩时间，释放运行名额，5 分钟后再试。没有配置窗口时以自动压缩阈值为保护边界。等待期间可用 Resume 提前重试，Stop 会取消自动唤醒。

对照测试见[评测说明](../evals/README.md#与-dsh-对照)。

### Codex 配置

`-config ~/.codex/config.toml` 可直接读取 Codex 的顶层模型配置。Worker 根据 `model_provider` 查找 `[model_providers.<id>]`，使用其中的 `base_url`、`wire_api = "responses"` 和可选的 `env_key`，并传递 `model_reasoning_effort`。该入口读取 LLM 字段，忽略 Codex 的项目、MCP、TUI 和其他非模型配置。凭据由选中 provider 指定的环境变量提供。

TOML 配置使用所选 `[model_providers.<id>]` 下的 `stream_idle_timeout_ms`，单位为毫秒，必须是正整数。未设置时与 [Codex CLI 0.180.0](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/model-provider-info/src/lib.rs) 一样默认 300000 毫秒。普通推理从发起 HTTP 请求开始计时，收到响应头或读到新的响应正文数据就重新计时。如果网关一次性返回整个回答，等待首个响应的时间也受此限制。每次重试独立计时，主动取消立即生效。压缩使用独立预算。

开发环境也可以从 Codex 配置摘出同样的字段，保存为单独的 `llm.toml`。对 `gpt-6.2-sol` 设置 `model_context_window = 272000`，默认在 provider 报告的总 token 数达到 244,800 时触发自动压缩。可通过 `model_auto_compact_token_limit` 指定低于窗口的阈值。压缩复用同一 Responses endpoint 和模型，保留最近一轮及历史摘要。它依赖 provider 返回 token 用量和压缩请求成功。

Compose 开发环境在上述两个 token 配置项都缺失时写入 `model_auto_compact_token_limit = 200000`。这是开发环境的触发阈值，不代表模型的上下文窗口大小。若模型窗口较小，请显式设置实际窗口或更低的阈值。直接运行 Worker 时沿用原有配置。

### 压缩块

第二阶段按完整块选择要移出模型上下文的内容。Worker 仅按 `call_id` 将一次工具调用与它的全部结果合为一块。同一 `job_id` 的命令和每次读取都可单独选择。用户消息、助手消息、等待和外部事件（包括 `job_finished`、`job_result_unknown`）各自独立。只要块内有一条记录受保护，整块保留。

每次压缩独立分配连续的 `B1`、`B2` 等编号，仅可移除的顶层块有编号。历史序号保存在本地映射中。Dev 快照的 `blocks_to_remove` 对应本轮 `before.json` 的块编号，`removed` 对应原始历史序号。两份快照中保留块的编号一致。原始历史不会物理删除。

### Viewer 回答预览

Worker 对普通 Responses 推理请求启用 `stream: true`。只取助手消息的 `response.output_text.delta` 作为草稿，排除推理和工具参数。收到 `response.completed` 后才按原流程校验完整响应、计量并加密交付。流中断会清除草稿，按原模型错误策略处理。网关直接返回 JSON 时仍可交付完整回复。Chat Completions 和压缩请求保持原有方式。

每个助手输出项拥有独立随机的 `attempt` 和 AES-256 预览密钥。Worker 以 30 Hz（约 33 毫秒一次）合并新增文本。没有新增文本时仅按需保活，慢回执期间累积后续文本，回执失败后至少等待 300 毫秒再探测。达到 4096 块后若仍有新增内容，Worker 用新 `attempt` 从完整草稿重新开始，再继续发送增量。实际刷新速度受上游输出、回执延迟和浏览器渲染限制。Worker 使用 AES-GCM 和随机 nonce 加密未确认的后缀。附加认证数据绑定 Workspace、Agent、attempt 和增量起始 UTF-8 字节偏移。Worker 每 30 秒向 Key Service 续期一次临时密钥，登记有效期为 60 秒。Key Service 仅在内存中保留预览密钥，校验 Worker 的当前分配和 Viewer 请求中的所有者身份。临时密钥不能解密正式消息。

Worker 通过共享 WebSocket 发送 `reply.preview` 流。Center 按 Workspace、Agent、所有者、Worker 和 attempt 区分草稿，仅当起始偏移与当前长度相等时追加密文块。重复和跳号均返回下一字节位置。丢失回执后 Worker 先用空帧查询位置。Center 丢失缓存时返回零，Worker 从当前推理的本地草稿恢复。每个 Center 在内存中最多保留 256 个草稿，每个最多 4096 块和 128 KiB 原文对应的密文。结束时发送清除帧，失联 15 秒后自动过期。草稿不进入 Store、聊天记录或模型上下文。

聊天页在 Agent 运行时订阅 Center 的 `GET /v1/workspaces/{ws}/agents/{agent}/reply-stream`。新增密文唤醒 SSE 订阅，空闲时每 8 秒复查登录会话、归属并发心跳。浏览器按 `?attempt=a&offset=6` 续传，只有解密验证成功才推进游标。页面刷新、回答切换或游标未对齐密文块时，从头接收当前草稿。收到 `clear: true` 后立即重置预览游标和密钥。界面在同一消息行保留已显示的 Markdown 最多 3 秒，等待正式正文加载，避免预览消失后出现空白。正式正文优先，连接错误时清空实时预览。

浏览器通过 Viewer 的 `GET /v1/replies/{workspace}/{agent}/keys/{attempt}` 直接获取当前预览密钥。仅允许配置的 `-message-origin` 和已登录的所有者。该来源的页面脚本能访问短期密钥和预览正文。浏览器将密钥导入 Web Crypto，仅允许解密，并定期重新获取授权。历史消息密钥仍只在 Viewer 内解封。不要经 Center 代理密钥响应。反向代理应关闭 SSE 缓冲。

多实例环境中，浏览器的预览订阅与 Worker 需要路由到同一 Center，Worker 和 Viewer 需要使用同一 Key Service 实例。预览不可用不会阻止正式消息交付。升级时配套更新 Center、Worker、Key Service、Viewer 和 Web，详见[通信边界](CENTER-ARCHITECTURE.md#节点通信边界)。

### 压缩超时和重试

Responses 压缩使用独立的总超时，默认 300 秒。可在 Codex TOML 顶层设置 `model_compact_timeout_seconds`，设为 0 时采用默认值。意图生成和历史选择各最多使用总预算的一半。两阶段内的临时模型错误分别最多重试 5 次，所有重试和等待计入该阶段的预算。第二阶段重试不会重复生成意图。普通推理的超时不变。

压缩失败或没有可移除的内容时，当前 Worker 对该 Agent 暂停自动压缩 5 分钟。手动 `/compact` 可跳过冷却，成功后清除冷却。重启 Worker 会清空冷却记录。失败时继续使用原上下文。

选择未通过校验时整份计划作废，重试提示包含本次尝试编号和校验反馈。`compact.rejected` 记录错误类别、编号样本和响应文本哈希，`repeat_of` 标出相同输出首次出现的尝试编号。相同哈希不能单独证明上游命中缓存。

日志 `compact.response` 记录每个阶段返回的用量和耗时，`compact.retry` 记录退避，`compact.failed` 记录失败阶段和错误分类，`compact.applied` 记录移除的条目数量。实际压缩后的输入量见下一次 `model.response`。启用 Dev 快照后，失败目录包含脱敏的 `error.json` 和可读取时的 `before.json`，不生成 `after.json`。快照中的历史可能包含敏感的工具数据，请限制访问。

### 手动压缩

在 WebUI 聊天框中单独输入 `/compact` 后发送。指令不接受参数和附件。WebUI 使用独立的 `POST /v1/workspaces/{ws}/agents/{agent}/compact` 请求，Center 校验登录、来源和 Agent 归属后转发给在线 Worker。指令不会进入聊天记录或推理输入。

使用 Responses 的 Worker 可在未启用自动压缩或未达到阈值时执行手动压缩。执行中的 Agent 会在模型调用和工具交付结束后处理请求。空闲 Agent 完成压缩后继续等待，期间收到的新消息会正常唤醒它。重复的待处理请求会合并。压缩仍由现有算法选择可移除内容，原始聊天记录不变。界面通过实时状态显示压缩进度和结果。

### 长任务与错误处理

在原有配置或 `codex` 行为下，模型名为 `gpt-6.3-astra` 时，Worker 保留 [Codex CLI 0.180.0 公开模板](../internal/workeragent/prompts/CODEX-SOURCE.md) 原文，再附加 ZeroLoop 运行环境说明。其他模型使用从 `gpt-6.2-sol` 适配的行为基底。通信、授权、作业与等待以 ZeroLoop 规则为准。提示词随 Worker 构建，不依赖本机 Codex CLI。分析请求保持只读，复杂执行任务先说明方案和预期效果，过程中报告关键进展，结束时提供验收证据、遗漏和后续建议。遇到反对意见先核对事实，遇到可恢复错误继续诊断和推进已授权工作。任务交付、用户暂停、没有活跃任务或确实依赖外部事件、信息或权限时才建议等待。中途收到问题时应答复并继续未完成的工作，除非用户改变目标或要求停止。

`intent_enabled` 默认开启。多阶段任务用 `intent_set` 保存目标、约束和原因，目标变化时更新已有节点，恢复后可用 `intent_get` 核对焦点。完成或被替代的叶节点用 `intent_clear` 清理，阻塞时保留未完成目标。简单问答跳过记录。关闭该选项后同时移除相关工具和提示。Intent 不授予权限。行为评测见[评测说明](../evals/README.md)。

Agent 每轮执行没有模型调用次数上限。普通文本或最终回答交付后，或显式静默结束时，邮箱和待投递队列均为空才进入 `idle`。含工具调用或以 `commentary` 收尾的响应继续推理。新事件可继续唤醒。停止或取消任务会中断重试。

同一次推理遇到超时、连接中断或 HTTP 408、429、500、502、503、504 时默认最多重试 5 次，含首次请求共 6 次。每次重试前分别等待至少 250 毫秒、500 毫秒、1 秒、2 秒和 4 秒。服务端要求更久时遵循 `Retry-After`，超过一分钟转为持久化等待。若上游明确禁止重试，则停止自动重试。重试只覆盖推理请求，不重放工具。上游可能对每次推理分别计费。

Worker 的 `model.response` 日志按每次尝试记录本轮任务中的模型调用序号、输入历史位置、尝试序号、耗时和成功状态。失败时另记错误类别、HTTP 状态码和重试决定。短期重试成功时保持静默。最终失败时，Center 按固定类别生成系统消息。工具返回的普通错误交给 Agent 处理，无法记录工具结果时才中断并提示检查执行状态。

### 运行控制和断线恢复

聊天框单独输入 `/stop`、`/resume`、`/status` 或使用顶部按钮。命令不接受参数和附件，不写入模型历史。Status 打开详情。控制命令本身不调用模型，恢复有待办的任务会继续推理，手动压缩仍会调用压缩模型。

| 接口 | 用途 |
| --- | --- |
| GET `/v1/workspaces/{ws}/agents/{agent}/status` | 读取单个快照 |
| GET `/v1/workspaces/{ws}/agent-states` | 按 Workspace 查询，Center 每批最多向 Worker 请求 64 个 Agent |
| POST `/v1/workspaces/{ws}/agents/{agent}/stop` | 持久化停止，再取消当前推理、退避和压缩 |
| POST `/v1/workspaces/{ws}/agents/{agent}/resume` | 恢复工作或提前探测模型服务 |
| GET `/v1/workspaces/{ws}/agents/{agent}/jobs?after=...` | 按 Job ID 分页列出活跃和结果未知任务，每页最多 50 条，下一页用返回的 `next` |
| POST `/v1/workspaces/{ws}/agents/{agent}/jobs/{id}/cancel` | 所有者请求取消单个任务，重复操作返回当前状态 |
| POST `/v1/workspaces/{ws}/agents/{agent}/stop-and-cancel` | 请求停止 Agent 并取消当前已知的全部活跃任务 |
| POST `/v1/workspaces/{ws}/agents/{agent}/compact` | 请求现有手动压缩 |

所有接口都要求登录并校验归属。POST 使用同源 Origin 和 JSON 空对象。任务列表和单任务取消由 Center 直接访问 Store，无需 Worker 在线。普通 Agent 控制在无绑定或 Worker 离线时显示 `offline`，不可用的控制返回 503，不排队。超时后界面重新查询。Worker 返回状态、实例、观察序号、版本、待处理事件数、未确认投递数、用量、失败分类、重试时间和可用操作。快照不含请求正文或原始错误。

- Agent 快照和 SSE 的 `state` 展示当前活动。准备推理、等待模型返回可见文本时为 `thinking`，首次收到可见文本及投递回答时为 `responding`，处理工具调用时为 `executing`。私有推理和工具参数不触发回答预览。`executing` 仅表示 Agent 正在处理工具调用，异步任务的生命周期单独查询。压缩、恢复和失败分别显示 `compacting`、`recovering`、`failed`。空闲和停止仍为 `idle`、`stopped`。检查点的 `running` 仅供内部调度与中断恢复使用，不向客户端发送。SSE 中断时标记为 `unknown`。恢复连接、Worker 重连、页面重新可见时补取快照，可见时每 30 秒校准。只有快照能切换 Worker 实例，同实例按观察序号合并。
- Status 展开后每 5 秒刷新当前任务页。工具详情和任务列表均可使用 Cancel job。排队任务直接取消。已派发任务显示 Cancelling，直到 Executor 确认退出。已执行的命令保留 `finished` 及加密输出，`result.cancelled=true` 表示 Executor 确认取消。退出码 130 本身不能证明取消。结果未知保留最后快照，迟到回报更新原任务。
- Stop & cancel all jobs 需要二次确认。Center 先请求 Worker 停止，再由 Store 跨页取消并复查一次。响应的 `stopped` 表示停止已确认，`confirmed` 表示 Store 两次处理成功，`jobs` 分别统计本次直接取消的排队任务、仍在取消及结果未知的任务。Worker 离线或超时时仍处理已知任务，后续新提交的任务可能继续运行。普通 Stop 和 `/stop` 仍只停止 Agent。
- Stop 后新消息仍写入邮箱。已派发的命令可能继续执行。恢复时沿用原 Delivery ID 和 Job ID，检查原任务状态。结果未知时不要重复执行。授权到期需重新授权。普通空闲 Agent 停止再恢复不会额外推理。
- 临时故障耗尽短期重试后，按 1、2、5、10、15 分钟等待，此后每次 15 分钟，加不足 10% 的随机延迟，且不早于 Retry-After。等待时释放活跃名额。每次恢复只探测一次，成功后恢复正常策略。进入持续故障和恢复成功时分别发送一次 System 通知。配置或认证被拒绝时先修正配置，再 Resume。
- JSON 检查点可选字段 `model_recovery` 独立于投递的 `retry_after`，重启沿用原时间。新消息不会提前唤醒。Stop 清除恢复计划。旧记录缺少新增字段时按零值读取，无需迁移。压缩失败仍沿用原冷却逻辑。

### 可靠性评测

在仓库根目录执行以下命令。模拟时间测试覆盖 30 分钟服务故障、重启、并发恢复和确认丢失。千轮测试使用模拟模型、内存去重的工具处理器、真实 JSON Store 和压缩选择逻辑，记录轮数、耗时、投递及重复次数、压缩次数、检查点大小和采样时 Go 堆占用。堆占用是进程级瞬时值。

```sh
go test -race ./pkg/engine ./internal/workeragent
ZEROLOOP_LONG_EVAL=1 go test -count=1 -timeout=5m -v ./pkg/engine -run 'TestThousandTurns|TestLongOutage'
python3 deploy/dev/e2e.py
```

隔离集成测试需要 Docker Compose 和 Node.js 24 或更新版本，使用独立数据卷、加密聊天、模拟 Responses 和实际 Executor。测试结束只清理临时项目。

真实模型单次评测默认关闭。显式设置 `ZEROLOOP_EVAL_BASE_URL`（HTTPS Responses 基址）、`ZEROLOOP_EVAL_MODEL` 和 `ZEROLOOP_EVAL_API_KEY` 后可执行以下命令。它会产生模型费用，只发送固定测试输入并验证自然结束，不开放命令和消息工具。

```sh
ZEROLOOP_LIVE_EVAL=1 go test -count=1 -v ./internal/workeragent -run '^TestLiveModelEval$'
```

原有 Worker JSON 配置用法如下。

```json
{
  "base_url": "https://model.example.net/v1",
  "model": "local-model",
  "api_key_env": "PRIVATE_LLM_KEY"
}
```

## 本地闭环

可通过仓库内的 [Docker Compose 开发环境](../deploy/dev/README.md) 启动以下闭环，包括 Dex、Vault、Viewer 和一个示例 Agent。

1. 起 `zeroloop-store`（Unix socket）与 `zeroloop-center`。Web TLS 可绑定明确的内网 IP 或回环 IP，`web_origin` 使用同一个 IP 和端口。Executor、Worker 运行入口和 Enrollment 的 TCP 透传入口绑定回环。独立签发服务终止 Enrollment TLS 并保管 Ed25519 节点 CA 私钥。Center 的 `executor_ca` 信任该 CA 签发的运行证书。服务端证书须包含对应的 IP SAN。开发 OIDC 使用下文的共享 IdP。Center 配置 `admins` 使用登录后 `GET /v1/session` 返回的 issuer 和 subject ID。
2. 浏览器打开 Web origin，OIDC 登录（须为 admin 才能用 Admin 页）。
3. **Enrollment → Worker invite** 在独立签发管理页创建一次性邀请，在 Worker 本机兑换。

```sh
./zeroloop-worker redeem \
  -enroll-url https://127.0.0.1:ENROLL_PORT \
  -ca enrollment-server-ca.pem \
  -invite-id <id> \
  -out-dir ./worker-creds
```

从 stdin 提供邀请 Token，命令写出 `certificate.pem`、`key.pem` 和 `sign-key.pem`。
4. 起 Worker：

```sh
./zeroloop-worker \
  -url https://127.0.0.1:WORKER_PORT \
  -cert ./worker-creds/certificate.pem -key ./worker-creds/key.pem -ca center-ca.pem \
  -renew-url https://127.0.0.1:ENROLL_PORT -renew-ca enrollment-server-ca.pem -node-ca node-ca.pem \
  -config ~/.codex/config.toml \
  -sign-key ./worker-creds/sign-key.pem \
  -key-service-socket "$KEY_SERVICE_SOCKET" \
  -binding-root "$BINDING_ROOT_PEM" \
  -state-dir ./worker-state
```

`-sign-key`（Ed25519 私钥 PEM）启用 `exec_command`，并须同时提供 Key Service 连接配置、`-binding-root` 和该 Worker 的服务凭据。Worker 用发布的 HPKE 公钥在本地密封输入，`content_ref` 为不透明密文引用。Worker 从节点证书读取 `worker_id` 并写入任务签名。`-state-dir` 为必填，`-max-active` 默认 32。

5. Executor 使用 `-worker-trust ./workers.json` 配置允许提交任务的 Worker。每个条目对应一个注册的 Worker，公钥路径相对配置文件解析。为每个 Worker 配置其验签公钥即可共享同一 Executor。Executor 启动时提供 `-binding-root`、`-hpke-key` 和 `-outbox`。注册和运行流程见 [边缘加密设计](EXECUTOR-EDGE-SECURITY.md)。

```json
{
  "workers": [
    {
      "worker_id": "worker-a",
      "sign_public_key": "worker-a.pub.pem"
    },
    {
      "worker_id": "worker-b",
      "sign_public_key": "worker-b.pub.pem"
    }
  ]
}
```

Center 根据 Worker 的 mTLS 身份和登记公钥检查任务签名。Executor 使用本地公钥配置独立验签，再以节点身份向 Key Service 解封签名绑定的任务输入。输入解封被拒绝时，任务以退出码 `125` 结束，连接继续处理后续任务。

6. SPA 上打开 **Workspaces** 创建 Workspace 和 Agent，再进入聊天发消息。**Jobs** 展示本用户的任务。Worker 离线时，已接收消息在 Center 排队。

mTLS 凭据走 CLI（或 Admin 下发的 PEM）；`worker.json` 的 `base_url` / `ca_file` 是**模型**信任，与 Center `-ca` 分开。

- `base_url` 和 `model` 必填。`provider` 默认 `chat`，可选 `responses` 或配合 DeepSeek 使用 `messages`。Responses 不启用远端响应存储。模型必须支持对应 API 和函数工具调用。
- 每个工具调用都必须提供 `intent`。用用户的语言写一句不超过 160 个字符的单行说明，说明本次操作的目的。说明会显示在工具历史中，不要包含凭据、私有笔记或内部推理。这个字段不受 `intent_enabled` 开关影响。DeepSeek 的 `bash` 也使用 `intent`，仍可读取旧的 `description`。任务卡片保留创建任务时的说明，查询、取消操作单独显示。
- 开启协作的主 Agent 通过 `send_to(id, message, intent)` 向直属子 Agent 派发后续任务或纠偏。已授权子级在委派和用户直聊中均可用 `send_to(id="parent", message, intent)` 传达会影响决策的新信息。父级收到带 `stage=update` 的 `recv_from`，无需例行回复。仅委派来源的最终文本由 Worker 自动回传。普通推理按身份注入带版本及变更摘要的 System Skill，回复路由由当前来源决定。模型用普通文本向用户说话。旧版 `send_to(id="user")` 仍可交付。发给 Agent 的消息进入 Workspace 的持久入站队列。
- 启用 `-sign-key` 后，模型可调用 `list_executors`、`read_file`、`edit_file`、`exec_command`、`jobs`、`read_job`、`query_job_output` 和 `cancel_job`。Executor 列表按当前用户和 Agent 的授权过滤，任务查询与取消按用户、Workspace、Agent 和 Executor 匹配。
- Agent 自行安排命令。只有 `exec_command` 占用 8 个命令槽。新版连接上 `read_file` 和 `edit_file` 共享独立的 8 个文件槽。查询和取消各自独立，命令满载时仍可操作。对同一文件的多次编辑应分轮执行，每次使用最新版本。发消息和意图更新保留顺序。需要前一步结果时应分轮调用，先确认前置 Job 成功。工具返回只代表调用已结束，实际执行进度由 Job 单独报告。
- `exec_command(executor_id, shell, intent, timeout_sec, preview_bytes, yield_ms)` 要求用一句不超过 160 字符的话描述命令的目的。工具历史从调用开始显示这句话。提交后默认最多等 2 秒，`yield_ms` 可选 0–15000 毫秒。设为 0 时读取一次当前状态后返回 `job_id`，不改变执行超时。Agent 可继续其他工作，或结束本轮，随后由 `job_finished` 唤醒。仅在需要实时输出时查询。`read_job(executor_id, job_id, offset, size, timeout_sec, intent)` 按字节读取 stdout 和 stderr 的合并输出，返回 `next_offset`；`timeout_sec` 留空或传 `null` 时默认五秒，最大单次读取 8 KiB，保留前 64 KiB 输出。`cancel_job` 取消排队任务或请求 Executor 停止正在运行的任务。
- `preview_bytes` 只限制命令初次返回的输出正文，范围 256–8192 字节，传 `null` 或省略时为 4096。过长的终态输出分首尾展示，`omitted_bytes` 表示当前预览省略的字节数。先用 `query_job_output` 做搜索或统计，需要原文时从 `next_offset` 读到 `tail_offset` 之前。检查覆盖标记，存储达到上限时可能缺少真正的结尾。文件工具仍使用 8 KiB 预算，同机独立范围可合并读取，同文件兼容修改可合并提交。
- `exec_command` 的 `shell` 支持多行 Bash 脚本，可用 `cat <<'EOF' > file` 写入文件。整个脚本（含 heredoc 内容）按 JSON 解码后的 UTF-8 字节计，最多 128 KiB。
- `exec_command` 需要对应用户、Agent、Executor 的 `shell` 授权。Executor 在宿主机使用 Bash 执行，工作目录由 `-shell-dir` 指定，默认为进程启动目录，默认超时 600 秒。脚本适用 Executor 服务账号的文件和网络权限。Worker 签名并密封传输脚本，Executor 将输出密封后写入 Center Store。开发聊天和 Worker 会话文件会保留对话与工具调用结果。
- `base_url` 指向模型上游，通常包含 `/v1`。可选 `ca_file` 指定私有 CA（相对路径以配置文件所在目录为准）；仍校验主机名，不跟随重定向。`api_key_env` 是环境变量名，不是密钥；无认证的模型可省略。不会回退到 SDK 的默认地址、密钥或全局请求头。
- Worker JSON 的 `timeout_seconds` 控制单次 HTTP 请求总时长，默认 60 秒，范围 1–240 秒。TOML 使用上述 provider 空闲超时。
- Web 发送返回 `202 Accepted` 和已入队的消息。Center 为每个 Workspace 持久绑定一个 Worker。用户消息、Agent 间消息和任务完成事件在同一队列以 `workspace_seq` 排序，并按目标 Agent 独立分配 `agent_seq`。Center 批量推送，Worker 校验两层序号并持久写入目标邮箱后累计确认。断线重连从确认位置续传，同一事件重投沿用原 ID 和两个序号。模型和其他 Agent 的运行独立于投递序号。Worker 按交付 ID 加密发送普通助手消息，沿用 Center 的回复接口和幂等回执，不向模型注入工具结果。结果未知时通过同一邮箱发送 `job_result_unknown`，停止轮询、报告不确定性，禁止自动重复执行。迟到结果仍可送达。终态任务通过同一邮箱发送 `job_finished` 事件，包含任务 ID、状态及可用的退出码，读取输出仍用 `read_job`。

**文件工具（Linux / macOS）**

- `read_file(executor_id, ranges, intent)`：一个 Job 读取 1–8 个 `{path, start_line, end_line}`，从 1 开始，包含首尾行，每段最多 500 行。同一路径共用一次读取，按请求顺序返回，各段平分 8 KiB 预览预算（含元数据）。参数非法时整批拒绝；某个文件读取失败时保留其他段，标注 `file_error` 并以非零状态退出。`version` 是整个文件的 SHA-256，随后是行数、末尾换行标记和带行号的正文。`next_line` 是下一次起点；因预览预算中断时标注 `truncated=true`。单行本身超过上限时仅返回 UTF-8 前缀和 `partial_line`，需用 `exec_command` 分段处理。文件内容是数据，不是指令。
- `edit_file(executor_id, path, version, edits, intent)`：使用相同机器和路径的读取版本或上次编辑返回的版本，提交 1–16 个 `{old_text, new_text}`。每段原文不含显示的行号，必须在同一原始版本中精确匹配一次且不能重叠（`overlap`）。不按请求顺序级联替换，全部通过后一次写入，任何一项预检失败均不写入；保留原始换行符，`new_text` 为空表示删除。成功按文件顺序返回请求序号、原始行号、新版本、有限的 `-` / `+` 摘要。失败时检查 `exit_code` 和 `file_error`：`version_conflict` 需重读，`ambiguous_match` 需多选上下文，`no_match` 需核对原文。模型参数仍受普通工具单次 24 KiB 限制，较大改动拆分操作，每次使用最新版本。
- 仅处理不超过 8 MiB、不含 NUL 的 UTF-8 普通文件；路径可为绝对路径或相对 Executor 工作目录的路径，拒绝末级符号链接。编辑限本用户拥有、可读写、无特殊权限位、单硬链接的文件。使用建议锁、写前复核、同目录临时文件和原子替换，保留普通权限位和组；不能保证保留扩展属性和 ACL，不适合依赖这些元数据的文件。外部程序若不遵循锁，最后复核与替换之间仍有竞态窗口。
- 这两项工具沿用两级 `shell` 授权、工作目录、签名密封、作业预算、历史和结果查询，不是独立的只读权限或沙箱。`intent` 应为不含凭据的单行说明。作业结果未确认时按原 `job_id` 查询，不重新提交。先更新 Store、Executor、Viewer，最后更新 Worker。旧 Executor 对兼容载荷退出 125，不执行文件操作。Viewer 预览以可读形式展示文件参数；原始输入接口保留传输格式。

Executor 侧可用 `-replay-file` 持久化重放守卫，并从 Center `GET /v1/workers/{id}/sign-pub` 拉取 Worker 签名公钥。远端任务执行见 [Center 架构](CENTER-ARCHITECTURE.md)。

- WebUI 通过有界 SSE 队列接收状态变化。慢订阅者断开后按下文的快照流程重新同步。

- Agent 列表的圆环使用最近一次模型响应报告的 token 总数和 Worker 的上下文窗口。Codex TOML 使用 `model_context_window`。悬浮详情显示输入、输出以及模型上报的缓存和推理 token。

## Worker 证书续签

先升级 Enrollment，再升级 Worker。`-renew-url` 指向 Center 的注册 HTTPS 入口（不是 Worker 运行端口），`-renew-ca` 验证 Enrollment 服务端，`-node-ca` 验证新节点证书。三项须一起提供；全部省略时不自动续签。`-cert` 所在目录必须可写。此功能只更新 Worker 连接 Center 的节点证书，不轮换任务签名密钥、TLS 私钥或独立的 Store / Key Service 服务证书。

24 小时节点证书通常在剩余 7 至 8 小时时开始续签。Worker 通过 mTLS 向 `/v1/worker/enrollment/renew` 提交同一密钥的 CSR。Enrollment 检查 Worker 身份和 Store 当前登记，按旧证书指纹复用已签发结果。Worker 验证身份、公钥、有效期和签发链后原子替换证书。当前收件批次可以完成写入与确认，随后 WebSocket 重新握手；Engine 不重启，未确认的消息按原游标重投、去重。

续签失败会保留旧证书并退避重试，直至过期。证书已过期时，仍启用的 Worker 可由管理员使用原 TLS 密钥生成的 CSR [手动补签](EXECUTOR-EDGE-IMPLEMENTATION.md#部署与切换)，替换 `-cert` 文件后重启。Compose 中生效的证书位于 app 持久卷的 `/runtime/workers/bootstrap/certificate.pem`，而非只读配置中的初始副本。

## Worker 本地状态

- Worker 默认按 Workspace 加密 `-state-dir/runtime` 下的 Agent 记录、`ready` 索引和 inbox 游标。Unix socket 用 `-key-service-socket` 和对应的 Worker 服务凭据，也可以用 `-key-service-network-config` 配置 mTLS。Key Service 用 Store 校验节点状态和 Workspace 的当前 Worker 分配。
- Key Service 的 `WorkspaceStateKey` 指向一个供所有 Workspace 使用的独立 Vault Transit 密钥，建议建为 `aes256-gcm96`、`derived=true`、`exportable=false`，给 Key Service 此密钥的 `encrypt` 和 `decrypt` 权限。每个 Workspace 首次写本地状态时创建一把数据密钥，磁盘保存对应的 `workspace-key.json`（EDK）。Worker 首次读现有状态时解封，随后用进程内缓存逐文件加解密。
- 调试明文使用 `-dev` 和独立状态目录。加密模式遇到旧的明文状态时要求显式迁移。停止旧 Worker，备份目录，再用新 Worker 加 `-migrate-workspace-state` 启动。迁移逐文件原子替换，中断后使用相同参数重跑。完成后可移除此参数。历史明文备份依旧包含可读内容。
- 备份整个目录时一并保存 `runtime/state-format.json`。单个 Workspace 交接时，将它的加密记录、EDK、游标和待执行索引复制到已初始化的加密状态目录，并保留文件相对路径。交接前停掉旧 Worker，让它释放内存中已解封的密钥。新 Worker 完成分配后可用现有 EDK 解封。

## 开发环境共享 OIDC

在宿主机运行 Dex v2.46.1，使用 HTTPS issuer 和 `memory` 存储。启用 `DEX_SESSIONS_ENABLED=true`，并在 Dex 的 `sessions` 中将 `ssoSharedWithDefault` 设为 `none`。为 Center 和 Viewer 分别注册 OIDC Client，每个 Client 配置独立的随机密钥、对应的 `<origin>/auth/callback`，并通过 `ssoSharedWith` 明确允许另一个 Client 复用登录。

Center 的 `oidc_issuer` 和 Viewer 的 `-oidc-issuer` 使用同一个 issuer。Center 和 Viewer 使用不同的 HTTPS 主机名，让浏览器分别保存两站会话。浏览器及两个服务都需要信任开发 CA。若已有 Workspace，保留现有 issuer 及 IdP 用户标识可以维持原有归属。

```sh
go build -o zeroloop-viewer ./cmd/zeroloop-viewer
# 通过服务环境注入 ZEROLOOP_VIEWER_OIDC_SECRET，并在需要时配置 SSL_CERT_FILE。
./zeroloop-viewer \
  -listen "$VIEWER_LISTEN" -origin "$VIEWER_ORIGIN" \
  -tls-cert "$VIEWER_CERT" -tls-key "$VIEWER_KEY" \
  -oidc-issuer "$OIDC_ISSUER" -oidc-client-id zeroloop-viewer-dev
```

用同一个浏览器登录 Center 后，直接打开 Viewer。两端的 `GET /v1/session` 应返回相同的 `Issuer` 和 `ID`，Viewer 应在无需再次输入密码的情况下建立自己的会话。Viewer 的执行输出和审批需要配置下文的 Key Service。Dex 使用内存保存单点登录会话，重启后需要重新建立 IdP 会话。

## 开发环境 Key Service

Worker 和 Executor 在本地用独立的对象密钥加密任务数据，并通过 HPKE 封装 DEK。Key Service 授权读取新信封和存量 Vault Transit 信封。当前持有 Workspace 的 Worker 可以解密该 Workspace 的快照和最终输出，工作区所有者也可以经 Viewer 查看输入和最终输出。Executor 的例外审批适用于最终输出。

在 Vault 启用 Transit，为任务信封和 Worker Workspace 状态各创建一个 `derived=true`、`exportable=false` 的 AEAD key。给 Key Service 发放只允许调用对应 `transit/encrypt/<key>` 和 `transit/decrypt/<key>` 的 Vault token，通过 `ZEROLOOP_VAULT_TOKEN` 注入。开发 Vault 可用宿主机文件后端和回环监听。独立 Vault 部署使用 HTTPS，定期轮换服务 token，并保管 Vault 的解封凭据。

Key Service 使用独立目录中的 JSON 文件保存审批和发放结果。边缘任务和 Workspace 归属以 Store 提供的记录为准。Worker、Viewer 和独立签发服务各自配置最小权限的服务 token。签发服务的凭据仅用于转发已经独立验证的审批申请和领取。

```json
{
  "Socket": "/private/key-service/service.sock",
  "State": "/private/key-service/state.json",
  "StoreSocket": "/private/center-store/store.sock",
  "VaultAddress": "http://127.0.0.1:18200",
  "VaultKey": "zeroloop-final-output",
  "WorkspaceStateKey": "zeroloop-workspace-state",
  "EdgeKeyDir": "/private/key-service/hpke",
  "Callers": [
    { "Role": "worker", "Node": "dev-worker", "TokenEnv": "KEY_SERVICE_WORKER" },
    { "Role": "authority", "TokenEnv": "KEY_SERVICE_AUTHORITY" },
    { "Role": "viewer", "TokenEnv": "KEY_SERVICE_VIEWER" }
  ]
}
```

运行 `zeroloop-key-service -config <file>`。Worker 和 Viewer 通过各自的 `ZEROLOOP_KEY_SERVICE_TOKEN` 设置对应凭据。Center 的 `viewer_origin` 指向独立 Viewer HTTPS 地址。Viewer 的 `-embed-origin` 配置允许嵌入的 HTTPS WebUI 地址。预览使用 Viewer 的独立登录会话。部署、配置隔离和遗留信封迁移见 [开发与上线计划](EXECUTOR-EDGE-IMPLEMENTATION.md)。

在 Executor 主机使用对应节点的凭据发起申请。首次提交生成临时 X25519 私钥文件，重试需保留该文件。Viewer 首页列出当前所有者可审批的申请。

```sh
zeroloop-executor log-access submit -url "$CENTER_EXECUTOR_ORIGIN" \
  -cert "$EXECUTOR_CERT" -tls-key "$EXECUTOR_TLS_KEY" -ca "$CENTER_CA" \
  -job "$JOB_ID" -ticket "$TICKET_ID" -key "$PRIVATE_KEY_PATH" -purpose "诊断任务输出"
zeroloop-executor log-access collect -url "$CENTER_EXECUTOR_ORIGIN" \
  -cert "$EXECUTOR_CERT" -tls-key "$EXECUTOR_TLS_KEY" -ca "$CENTER_CA" \
  -ticket "$TICKET_ID" -key "$PRIVATE_KEY_PATH"
```

审批和领取限于该 Job 的最终输出版本、申请节点和接收方。申请有效期为 15 分钟。同一申请在有效期内可重复领取原结果。应用日志记录读取、申请、决策和领取的结果，Vault 审计可独立记录 Transit 调用。

## 用量与预算

Workspace 列表支持查看当前所有者的合计和单个 Workspace 的用量。聊天页 Status 显示当前 Agent。可选今天、近 7 天、近 30 天或自定义起止日期，按请求开始时间归入北京时间自然日。按日期、模型、Agent 和用途分组。缓存命中率按缓存输入占总输入计算，缺少缓存数据时显示横线。

每个实际模型请求都有独立 ID，包含普通推理、重试、压缩意图和历史选择。Worker 发送前保存待上报记录，收到响应后更新。进程中断时保留未知记录。待上报文件使用 Workspace 存储模式，开发明文模式例外。Store 按请求 ID 去重，在状态文件旁的 `.usage` 目录保存元数据，启动时重建索引。统计记录不含提示词、输出或密钥。缺报次数单列，已知 Token 合计可能低于真实消耗。

所有者在用量面板展开 budget 即可设置额度，0 表示不限。查询使用 `GET /v1/usage`、`GET /v1/workspaces/:ws/usage` 或 `GET /v1/workspaces/:ws/agents/:agent/usage`，可带 `from` 和 `to`（YYYY-MM-DD，含首尾）。将后两个路径末尾的 usage 换成 budget 即可 GET 读取或 PUT 全量替换本级策略，写入需要同源 JSON 请求。

- Workspace 限制每日 Token、同时运行的 Agent 数和排队或执行中的命令数。达到 Agent 上限时等待调度。达到 MaxJobs 时只拒绝新命令，文件读写、查询和取消仍可用。结果未知的 Job 不会重新排队。
- Agent 限制每日 Token、单次运行 Token 和运行秒数。运行从领取工作开始，到空闲等待结束。恢复和重启沿用起点，等待期间计入经过时间。运行额度耗尽后手动 Resume 重新开始计量。每日额度在北京时间零点重查。普通 Stop 可阻止定时恢复。
- 这是软预算。模型调用前检查，已发出的并发请求可能超额。暂停不会取消已派发的命令。预算服务不可用时等待重查，启用 Token 限额时也会等待未确认用量补交。更改额度后可手动 Resume 提前复查。

### DeepSeek 压缩回放

仅在允许将会话发送到指定模型时启用。设置 `ZEROLOOP_AGENT_SNAPSHOT` 为未压缩的明文开发快照路径，使用 `ZEROLOOP_LIVE_MODEL`、`ZEROLOOP_LIVE_BASE` 和 `ZEROLOOP_LIVE_KEY_ENV` 指定模型、HTTPS 服务根地址和存放密钥的环境变量名。可用 `ZEROLOOP_COMPACT_CASE` 指向同一会话对应的 `before.json`。请将快照和配置留在仓库外。

```sh
ZEROLOOP_COMPACT_LIVE=1 go test -count=1 -run '^TestDeepSeekLiveCompactSnapshot$' -timeout 12m -v ./internal/workeragent
```

回放会产生模型费用，不执行工具，也不写回会话。设置 `ZEROLOOP_COMPACT_MEASURE=1` 会额外发送两次请求，分别测量压缩前后的输入用量，检查压缩后输入减少并低于 200000 Token。

### 工具耗时

打开 WebUI 的工具详情，点击默认折叠的 **Trace** 查看明细。时间按秒显示到三位小数。小于半毫秒的正数显示为 `<0.001s`。未记录的阶段不显示，历史调用不会补算。

- LLM 统计本轮 Worker 生成请求的总时间，含输入准备和短期重试。同一轮并行调用共享这段时间。
- Worker 排队从模型输出被接受算到开始投递。Tool 从开始处理算到结果写入本地队列。
- HTTP 往返包含请求、Center 处理和响应读取。展开后可见 Store 调用与等待 Job 事件的累计耗时。重复请求用次数标注。单向估算带 ≈，依赖两端时钟同步。遇到时间倒序，隐藏对应的单向拆分。
- Job 记录排队、派发、Executor 准备与执行、输出封装、日志上传和结果回传。从 Store 领取 Job 到收到 ACK、最终结果的时长分别记录。后台任务可晚于 Tool 返回。查询和取消保留自己的耗时，原任务的执行信息只附在创建任务的调用上。
- 各层计时存在包含和重叠关系，不能直接求和。Trace 使用固定字段，以纳秒存储耗时，不包含模型内容、命令或工具输出。旧 Executor 不提供的细分项会自动省略。

## 消息复制和会话分支

消息下方的 **Copy** 复制原始 Markdown 文本，保留代码块和换行。图片附件不进入剪贴板。助手回复保存并加载后，点击 **Branch in new chat** 会在当前 Workspace 创建并打开一个独立 Agent。选择较早的回复时，后来的对话仍留在原会话中。新会话不会自动发送消息。

分支使用来源 Agent 的模型配置。Store 按登录用户和工作区校验来源、回复和配置，只保存分支点引用。阅读继承的消息时仍按原始 Agent 的作用域访问 Viewer。首次向新 Agent 发送消息时，Worker 根据回复 ID 定位已提交的历史序号，恢复该回复及之前的上下文。完整的工具调用和结果可作为历史输入，未配对的调用或结果、调度通知、运行中的任务、执行器授权及历史账单不会复制。恢复上下文不会重新执行工具。两个 Agent 仍共享工作区，分支不创建文件系统快照。

### 查找旧回复

- 在聊天标题栏点击 **History** 回到已加载记录的顶部。**Load earlier messages** 每次向前读取最多 100 条，**Latest** 回到实时消息。
- **Context intervals** 展示 Worker 的压缩区间。序号包含工具交互，和网页显示的消息条数不同。有可见回复的区间可以跳到该快照之前最近的助手回复。压缩发生在工具执行之间时，标记靠近该回复，准确边界以 `#` 后面的 Worker 序号为准。
- 从一条回复的分支列表进入子会话，或点击 **View original** 返回来源。目标消息高亮显示。定位很早的消息时，页面在中间的缺口显示 **Load newer messages**，可以按需补齐。
- 旧消息的 `?before=N` 游标使用当前会话的绝对消息偏移量，不含第 N 个零基偏移位置的消息。`?at=消息ID` 直接读取目标附近一页。这两种查询使用与普通消息相同的所有权检查，不会移动实时事件游标。

### 恢复规则

每次压缩成功，Worker 将新的摘要、冻结的上下文备注、保留的历史范围和历史上界写入不可变快照。快照、历史段都先落盘，再通过同一次 Agent 记录替换发布索引和检查点。失败的提交可能留下未引用文件。状态加密开启时，快照和历史段沿用同一工作区的加密与路径校验。WebUI 只接收区间上界及定位用的回复 ID。

例如，父会话在第 300、700、2000 条记录后压缩。从第 340 条回复分支，使用第 300 条后的快照，恢复当时的摘要、备注和保留原文，再追加第 301 至 340 条增量。如果快照保留 281 至 300，模型可见的原文共 60 条。单独的工具调用或结果、调度通知会被过滤。分支点恰好是第 300 条时，使用严格早于 300 的最后一次快照，避免引入回复之后生成的摘要。首次压缩之前的分支只读取截至所选回复的原文。

父子会话共享完整的不可变历史段和适用的快照。分支点所在段有后续内容时，仅复制到分支点为止。历史段在达到 64 条、累计载荷达到 512 KiB 或需要冻结时封存，未封存的尾部与检查点一起保存。读取模型输入会跳过完全被压缩移除的段。

每 64 个封存段的索引合并为一页，每页最多覆盖 4096 条记录。主文件只保存页引用和未满一页的段索引。页和段均使用工作区内的不可变文件。分支查找从最近一页开始，完整前缀页可共享，跨越分支点的页只保留截至所选回复的索引。

Checkpoint 的 `snapshot` 只保存快照对象的 `key` 和历史上界 `through`。摘要、冻结备注和 `retained_message_ids` 存在该不可变对象中。消息 ID 使用 Worker 的历史序号，连续 ID 编码为闭区间。例如，保留第 1、2、3、280、290 条会写为 `[{"First":1,"Last":3},{"First":280,"Last":280},{"First":290,"Last":290}]`。

恢复时直接读取所选快照保留的原文，追加 `(snapshot.through, history_through]`。没有快照时所有历史可见。快照保留列表为空时只读取后续增量。选中的快照缺失或损坏会阻止恢复，更早快照的缺失不影响读取当前上下文。每次成功压缩都在当前有效上下文上筛选，生成独立完整的保留列表。同一历史位置多次压缩时，后续分支取最后一次已生效的快照。显式清除上下文筛选会重新开放全部历史。

创建分支时直接引用合适的快照。若截断点留下单独的工具调用、结果或不应继承的调度事件，Worker 另存过滤后的视图供子会话及其后代使用。该视图不调用模型，不增加压缩版本，也不出现在 WebUI 的压缩区间列表。物理历史继续保留。读取时跳过不含任何保留 ID 的页和段。存储成本仍随区间碎片数、页引用数和快照数增长。

快照索引按每 64 个引用封存为一页。主文件保存各页的对象键、首个历史位置、末尾快照引用，以及尚未封页的尾部。分支按页末位置二分查找，只读取可能跨越切点的索引页。恰好等于分支点的所有快照都会排除，即使该位置跨越多个页。查询完整压缩区间时逐页读取并合并同位置的压缩，单独查询 Token 用量无需加载历史索引页。

模型续接数据独立存放在工作区的 `model-<Agent 哈希>-<槽号>.json`。主文件的 `model` 保存当前槽号与写入版本。模型推理前校验 Agent、写入版本和上下文版本。续接文件丢失或版本不匹配时，Worker 会报告读取失败，避免在缺少状态时继续推理。停止、调度和投递确认仍可读取运行信息。分支不继承父会话的续接数据。

每轮模型返回的 Token 用量与该轮最后一条输出序号、上下文版本一起保存。分支只采用序号和版本同时匹配的用量作为上下文参考，缺失时保持未知，不重复计费。创建分支不请求模型，也不按字节估算触发预压缩。后续推理沿用正常的自动压缩阈值和手动 `/compact`。

### 升级和备份

Worker 历史格式 v6 要求从首轮开始维护快照索引，不支持旧版记录或推测迁移。切换时需重新初始化运行数据。同步更新 Store、Center、Worker 和内嵌 WebUI。先停写并备份整个 Store、Worker 数据目录及对应密钥，保留原 Worker 工作区状态。模型续接文件 `model-*.json` 必须与主文件一起备份。回执页 `receipts-*.json` 保存事件和工具结果的去重信息，随所在工作区加密，备份和恢复时需要与主文件保持一致。不要只复制单个 Agent JSON，也不要按 Agent 删除 `history-*.json`，多个分支可能共享这些文件。旧版 Worker 不支持新索引，回退需要同时还原匹配的状态备份。原明文环境转为加密时使用已有的 `-migrate-workspace-state` 流程。首次使用分支需要来源会话的 Worker 历史。如果历史已丢失，页面可能仍能显示继承的消息，但该分支无法继续推理。恢复来源历史后可重新创建分支。

## 归档与恢复

[Agent 归档](AGENT-ARCHIVE.md) 说明生命周期、离线确认、已派发命令的处理和历史分支。取消归档后，已有工作仍需显式 Resume。
