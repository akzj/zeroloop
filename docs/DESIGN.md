# zeroloop Engine 设计

本文说明模块边界和运行协议。Go 接口以各目录下的 `api.go` 为准。

## 命名与范围

库名保留 zeroloop，公开入口叫 `Engine`。Engine 协调多个 workspace 和 agent 的运行。dispatcher 收到唤醒后为该 agent 启动独立的 goroutine，完成回答且邮箱为空时结束该次运行。一次运行中可以有多次模型调用，直至本轮自然结束、宿主停止或发生运行错误。

模型决定 agent 做什么。宿主提供 prompt、工具声明、工具协议、消息处理器、工具执行环境和存储。zeroloop 提供消息收取、会话顺序、checkpoint、状态和调度。模型提供商、业务权限和工具执行器通过宿主接入。

## 模块与依赖

```mermaid
flowchart TD
    Host[宿主] --> Engine[Engine]
    Host --> Adapter[模型适配器]
    Host --> Handler[消息处理器]
    Host --> Backend[存储实现]
    Engine --> Workspace[Workspace 与 Agent 标识]
    Engine --> Scheduler[调度器]
    Engine --> Wake[唤醒通知]
    Engine --> Mailbox[消息邮箱]
    Engine --> Runner[Agent 运行器]
    Scheduler --> Runner
    Runner --> Contracts[模型、消息与存储契约]
    Adapter --> Contracts
    Handler --> Contracts
    Backend --> Contracts
```

| 模块 | 职责 |
| --- | --- |
| Engine | 对外提供创建、投递、查询、停止、恢复和关闭。组装宿主依赖和内部模块。 |
| Workspace 与 Agent | Workspace 按 ID 隔离 agent。同一个 agent ID 可在多个 workspace 使用。Agent 持有会话引用、状态、邮箱消费进度和模型续接状态。 |
| 调度器 | 分发就绪通知、同一 agent 的执行权与唤醒去重。 |
| 消息邮箱 | 按 agent 追加事件，分配邮箱序号，按序读取消费位置之后的事件。 |
| 唤醒通知 | 在消息提交成功后，把目标 AgentRef 交给 Engine 调度器。可以合并同一 agent 的待取通知。 |
| Agent 运行器 | 按协议合并消息、执行 checkpoint、请求一次模型、校验输出、提交输出并交给 handler。 |
| `protocol/` | 定义 agent 身份、事件、消息与通用错误。 |
| `pkg/engine/checkpoint/` | 定义 Agent 运行时存储契约，涵盖 checkpoint、入站事件、历史、就绪状态和交付记录。 |
| `pkg/engine/history/` | 定义稳定的历史序号和独立的范围读取接口。 |
| `pkg/engine/modelcontext/` | 定义模型接口和固定到已提交历史尾部的只读视图。适配器按需读取，不依赖存储实现。 |
| `internal/workeragent/jsonstore/` | Worker 的本地持久化适配器。每个 Agent 独立保存 checkpoint、邮箱和历史。就绪目录只索引有工作或需要恢复的 Agent。 |
| `internal/workeragent/compact/` | Worker 通过两阶段 IGC 交接意图，再选出 `blocks_to_remove` 和可选工作记忆，校验后更新模型的历史视图。 |
| 模型适配器 | 将通用消息和控制信号映射到模型协议。模型选择、会话续接、prompt、工具 schema 和流式响应都在此层。 |
| 消息处理器 | 把面向用户的输出和工具请求交给宿主。工具的返回通过独立的邮箱事件到达。 |

`pkg/engine` 提供 Engine 和组装入口，常用契约类型通过别名重新导出。外部宿主从 `github.com/akzj/zeroloop/pkg/engine` 导入。存储和 Responses 适配器只依赖契约包，不依赖 Engine。模型和 handler 通过 AgentRef 找到对应的宿主配置。parent 与 sub-agent 的关系由宿主维护，parent 发出的停止请求由宿主转换为 `Engine.Stop(child)`。

## 公开接口

```go
// Engine 是宿主使用的公开接口。
type Engine interface {
    CreateWorkspace(ctx context.Context, id WorkspaceID) error
    CreateAgent(ctx context.Context, ref AgentRef) error
    Post(ctx context.Context, ref AgentRef, event Event) (EventSeq, error)
    Status(ctx context.Context, ref AgentRef) (Status, error)
    Stop(ctx context.Context, ref AgentRef) error
    Resume(ctx context.Context, ref AgentRef) error
    ApplyActiveContext(ctx context.Context, ref AgentRef, summary string, fromSeq history.Seq) error
    Close(ctx context.Context) error
}

type Options struct {
    Model   Model
    Handler Handler
    Store   Store
    Mailbox Mailbox
    Wakeups Wakeups
}

type WorkspaceID string
type AgentID string
type EventSeq uint64
type Revision uint64

type AgentRef struct {
    WorkspaceID WorkspaceID
    AgentID     AgentID
}

type Model interface {
    Generate(ctx context.Context, input ModelInput) (ModelOutput, error)
}

type Handler interface {
    Handle(ctx context.Context, ref AgentRef, output Delivery) error
}

type Store interface {
    history.Reader
    CreateWorkspace(ctx context.Context, id WorkspaceID) error
    CreateAgent(ctx context.Context, ref AgentRef, initial Checkpoint) error
    Load(ctx context.Context, ref AgentRef) (AgentRecord, error)
    Commit(ctx context.Context, ref AgentRef, expected Revision, next Checkpoint, appendMessages []Message) (Revision, error)
    Append(ctx context.Context, ref AgentRef, event Event) (EventSeq, error)
    ReadAfter(ctx context.Context, ref AgentRef, consumed EventSeq) ([]QueuedEvent, error)
    PendingCount(ctx context.Context, ref AgentRef, consumed EventSeq) (int, error)
    ListRunnable(ctx context.Context, limit int) ([]AgentRef, error)
    Park(ctx context.Context, ref AgentRef, expected Revision) (bool, error)
}
```

`New(ctx, options)` 在返回 Engine 前完成初始恢复并准备接收事件。创建 workspace 和 agent 使用明确的唯一性约束。新 agent 从 `idle` 开始，第一条外部事件触发运行。状态查询返回状态、最近的运行错误和当前 checkpoint 版本。错误契约区分资源不存在、重复创建、状态不允许、身份或事件冲突、模型协议错误、存储错误和 Engine 已关闭。重复 `Stop` 返回成功，对已经离开 `stopped` 的 agent 调用 `Resume` 返回状态错误。

公开调用的 context 控制该 API 调用的生命周期。一次 `Post` 成功后，消息及其后续运行拥有独立的生命周期。Engine 在关闭时停止受理新工作，取消并等待当前运行归还执行权，期间不把所有 agent 转为 `stopped`。所有运行退出后，对仍为 `running` 且没有未确认交付的 agent 再提交一次 checkpoint，把状态写成 `idle`（有未确认交付的保持 `running`，便于重启重放）。`Stop` 与 `Resume` 表达 agent 生命周期控制。

宿主通过 `Options.Store` 注入实现了 `checkpoint.Store` 的存储。该契约包含邮箱和历史读写。唤醒只在 Engine 进程内传递 AgentRef，重启时从持久化就绪索引恢复工作。

Worker 打开 `<state-dir>/runtime` 下的 JSON 存储，再与 Model 和 Handler 一起传给 Engine。Worker 重启时打开同一个目录。其他 Engine 宿主可以提供各自的 `checkpoint.Store` 实现。

## 消息协议

ModelInput 包含 AgentRef、固定到某次已提交历史尾部的 `History` 只读视图、适配器续接状态，以及可选的 `ContextSummary`。History 视图已经过滤检查点中列出的历史序号。适配器先注入工作记忆（如有），再按原顺序回放剩余历史。ModelOutput 包含按模型输出顺序排列的消息，以及替换当前续接状态的数据。运行器据此区分待交付的输出和控制指令。整个响应通过校验后才修改会话并生成交付项。

| 数据 | 字段与语义 |
| --- | --- |
| Event | 包含宿主提供的稳定事件 ID、事件种类、可选的关联调用 ID、业务载荷。Mailbox 按 agent 分配单调递增的邮箱序号。QueuedEvent 包含 Event 和该序号。 |
| Message | 会话中的有序输入或输出。外部事件进入会话时保留事件 ID 和邮箱序号。 |
| ToolRequest | 包含工具名称、调用 ID 和宿主定义的参数。调用 ID 在同一 agent 的会话中唯一。 |
| ToolResult | 包含独立事件 ID、原调用 ID 和成功或失败结果。每个调用只有一个最终结果。同一事件的重投使用原事件 ID。 |
| Delivery | 包含稳定的交付 ID 和输出内容。交付种类包括面向宿主的模型输出和工具请求。 |
| Silent | 适配器确认模型正常结束且显式输出空文本时设置。没有用户可见消息，也不生成工具回执。 |

核心只解释消息种类、身份、顺序和关联字段。载荷和模型续接状态以 JSON 值保存，内部字段由宿主与适配器约定。必需的输入种类是用户消息和工具结果，其他宿主事件可以使用同一信封。相同事件 ID 与相同内容的重投成功返回原序号，相同 ID 携带不同内容返回冲突。未知工具调用和冲突的第二个最终结果返回协议错误。结果归属依赖 `AgentRef` 和调用 ID。

Handler 返回成功表示已接受交付。工具请求由 Handler 交给外部系统执行，外部系统完成后调用 `Post` 交付结果。Handler 可以在同一个回调中投回已知结果。Engine 应在调用 Handler 前提交工具调用记录，所以立即回传与晚到回传走同一个协议。面向用户的文本也走 Handler，之后由模型决定下一步。

### 消息投递与唤醒

1. `Post` 验证消息，通过 Agent 独立的回执索引去重。邮箱事件和新索引根在同一次 Agent 文件替换中发布。就绪提示先于 Agent 记录持久化，记录是权威状态。
2. 提交成功后发一个可合并的唤醒信号。调度器在执行名额可用时分批读取就绪目录。
3. Engine 通过存储的 `Park` 操作检查邮箱和待交付输出。检查与提交在同一存储临界区中，确保并发写入的事件保留就绪状态或重新生成就绪提示。

启动和固定频率的补查只读取就绪目录。崩溃可以留下多余提示，存储在读取时核对 Agent 状态并清理。闲置 Agent 无常驻运行记录或 goroutine。

## Agent 运行协议

1. 每次运行的 goroutine 拿到执行权，将 agent 置为 `running`。恢复时，先补交此前已提交且未确认的输出。
2. 每次调用 LLM 前，读取尚未消费的 pending 事件，按邮箱序号附加到 `messages`。把追加后的会话、消费位置和模型续接状态一起 checkpoint。checkpoint 成功后请求模型。
3. 校验并提交整个响应与待交付项。工具调用交付后继续推理。以 `commentary` 结尾的进度说明交付后也继续推理，中途到达的用户消息在下一次推理前合入。
4. 无工具调用的普通回答、最终回答或静默结束会在同一事务记录空闲检查标记。完成投递后通过 `Park` 原子检查邮箱和未确认投递。有新输入则回到步骤 2，空闲时释放执行权。重启后按原 ID 补投再检查，避免重复推理。
5. 缺失响应、截断、未知工具和无效载荷都不能触发正常结束。

后台 Job 的运行与 Agent 是否空闲彼此独立。用户可在 Job 运行期间提问。完成事件抵达后，Agent 从保存的上下文继续，无需轮询。

## 状态与并发

| 当前状态 | 触发 | 结果 |
| --- | --- | --- |
| `idle` | `Post` | 事件入邮箱，安排运行。取得执行权后进入 `running`。 |
| `running` | `Post` | 事件入邮箱，由下次模型调用前的 checkpoint 带入。 |
| `running` | 本轮结束 | 邮箱为空时进入 `idle` 并结束本次运行，邮箱有 pending 消息时继续运行。 |
| `idle` 或 `running` | `Stop` | 进入 `stopped`。已有执行权会收到取消信号，归还前不得启动新运行。 |
| `stopped` | `Post` | 保留事件，保持 `stopped`。 |
| `stopped` | `Resume` | 显式安排运行，即使邮箱为空。旧运行归还后才可以重新进入 `running`。 |

同一个 agent 只有一个运行持有执行权。Engine 对同一个 agent 的邮箱追加、空闲检查和状态提交串行化。检查为空并提交 `idle` 期间，`Post` 不能从两者之间穿过。旧运行退出前收到的唤醒会在执行权释放后重新调度，避免并行运行或丢失唤醒。队列里最多有同一 agent 的一条待调度记录，已入队但未取得执行权时状态仍是 `idle`。JSON 后端协调单个文件的写入。

`Stop` 取消在途模型调用和 handler 的运行 context，并禁止旧运行提交后续模型输出。已提交的交付项归原会话所有，`Resume` 后继续交付。宿主已经接手的外部任务按自己的生命周期运行，完成后仍能向停止中的 agent 投递。宿主接口允许跨 agent 并发调用，Engine 在调用模型和 handler 时不持有调度锁。

dispatcher 不执行模型调用或工具交付，也不分配固定的 worker 席位。不同 agent 可在同一或不同 workspace 中独立运行；一个 agent 持续工作，不会阻止其他 agent 开始。`Options.MaxActive` 限制 Worker 同时运行的 goroutine 数量，超过名额的 Agent 留在持久就绪目录。

## Checkpoint 与恢复

Checkpoint 是同一 agent 的运行时记录，包含状态、恢复请求、历史尾序号、已消费的邮箱序号、最近一次成功响应所处理的历史尾序号（`LastModelInputThrough`）、**模型面向的 active context**（`SnapshotRef` 指向包含摘要、备注和保留消息 ID 的快照，边界之后的消息自动加入上下文）、模型适配器续接状态的引用、尚未消费结果的工具调用，以及已经提交但尚未确认的交付。会话历史独立按序追加，历史序号从 1 开始，不等于邮箱序号；完整 transcript 可仍由宿主侧存储保留，引擎正确性依赖 checkpoint + active context，而不是“永远完整的历史文件”。AgentRecord 返回 checkpoint 和当前版本。Commit 比较期望版本，版本相符时，原子地追加新历史、更新 checkpoint、清理已消费的邮箱项并递增版本。交付 ID 基于稳定的历史序号。邮箱追加独立分配序号，不推进 checkpoint 版本。Resume 把状态提交为 `idle` 并记录恢复请求，新运行取得执行权时提交 `running` 并清除恢复请求。即使进程在两次提交之间退出，空邮箱的显式 Resume 也能恢复。

Worker 为每个 Agent 维护独立的去重索引。事件 ID 对应原邮箱序号和内容指纹，工具调用 ID 对应结果事件的序号和 ID 摘要。两个键空间彼此隔离。重复事件只有在内容一致时才能返回原序号。工具结果入队时同时登记两类回执，结果被消费时才从 Checkpoint 清理对应的 `ToolCalls` 项。已登记结果的调用 ID 不能再次用于工具派发。分支不继承父会话的回执和未完成调用。

索引按哈希前缀组织为 16 路树，每个叶页最多 64 条回执。每个前缀有两个文件槽，单写者从叶到根写入备用槽。相同前缀的修改必须合并写入，避免同一事务重复切换槽位。主文件只保存 16 个根槽编号。中断后读取最后发布的根，后续提交复用备用槽。已引用的页缺失、格式错误或解密失败时返回错误，避免误判为首次投递。持久化的回执总量随事件增长，写入的页数取决于变动路径的深度。

Worker 将模型续接数据写入独立的备用文件槽。写入成功后，Agent 主文件将槽号和写入版本与本轮消息一起发布。只有发布成功后才清理原文件。完整 Load 在同一个 Store 锁内读取引用与对应文件。调度、状态控制和投递确认使用 `LoadRuntime`，提交时保留原续接引用。压缩沿用已有适配器的投影或清空逻辑。该文件与主文件使用相同的工作区加密策略。

Worker 对提供请求或响应的适配器单独保存最近一次调试记录。先写入当前未使用的 `exchange-<Agent 哈希>-<槽号>.json`，再通过 Agent 主文件的 `exchange_slot` 发布，提交成功后清理旧槽。中断时可能留下一个未引用的文件，后续写入复用对应槽。诊断通过 `Store.LastExchange` 显式读取，普通 Load、恢复和分支不读取调试文件。调试文件沿用所在工作区的加密策略。

宿主可通过 `ApplyActiveContext` 在 agent 空闲（`idle`、无未确认交付）时写入工作记忆并追加要从模型视图移出的历史序号，也可通过可选的 `Options.UpdateContext` 在模型调用边界更新。在执行回调时不持有 agent 锁；提交时校验 checkpoint 版本和运行状态，按适配器策略投影或清空 `ModelState`，让适配器用更新后的历史重新构建请求。触发策略由宿主决定。Responses Worker 到达用量阈值或收到手动请求时执行两阶段 IGC。第一阶段只读回放工作 Agent 的当前上下文（含新输入），只生成 `intent`，不执行工具、不提交模型轮次、不推进已处理输入游标。第二阶段基于意图、旧工作记忆和带保护标记的历史块独立生成非连续的 `blocks_to_remove` 和可选的 `summary`。任一阶段失败均不应用变更；没有可移除块则跳过两阶段。Worker 先从邮箱读取并固定本次输入，再在正常推理前压缩。尚未被成功响应处理的用户消息、其他 Agent 消息、外部事件和工具结果标为 `new_input`。工具结果与对应调用受同样保护，未返回结果的调用标为 `pending_tool_call`。提示词提供保护标记，提交时再次校验。压缩期间到达的事件进入下一批。本轮结束后，邮箱与待投递队列均为空时进入 `idle`。

仅 Worker `-dev`（Compose `--worker-dev`）在每次成功提交压缩后写入 `<state-dir>/compact/<UTC时间>-<AgentID>-<随机后缀>/`。Compose 容器内根目录为 `/runtime/workers/compact/`。`before.json` 保存旧工作记忆、活跃历史、块预览、保护原因和上次模型用量（不是当前输入精确计数）；`after.json` 保存意图、移出块 ID 与序号、新工作记忆及保留的上下文。两者为历史视图，不是供应商请求，不额外解封消息或保存模型推理状态。快照可能含敏感文本和工具输出，为明文，仅限本地调试；不自动清理，迁移加密状态前需单独移除。

- **邮箱追加** 由 Mailbox 原子分配序号。读取不移除事件。Checkpoint 提交时把会话消息和新消费位置一起保存，只有这次提交成功，已消费的事件才可从待处理队列清理。提交期间到达的新消息继续保留。
- **模型调用前** 提交本次请求将使用的完整逻辑输入。存储失败时不请求模型，已经收到的事件还可从邮箱或最后提交的 checkpoint 取回。
- **模型调用后** 在派发任何对外动作前提交已校验输出及其稳定交付 ID。Handler 接受后再提交交付确认。模型输出提交失败时，当前响应没有对外派发。
- **交付重放** 发生在 Handler 已接受消息但确认尚未提交的窗口。宿主使用 Delivery ID 去重。Engine 的交付契约是至少一次。
- **运行失败** 时写入 `Failure` 并回到 `idle`，不进入 `stopped`。新的用户事件会清掉失败标记并继续跑；也可用 `Resume` / `/start` 在空邮箱时显式再跑。只有宿主调用 `Stop` 才进入 `stopped`。如果 Store 不可用，Engine 可先报告进程内失败，重启时以最后成功的提交为准。
- **进程恢复** 时读取记录并重建调度。原 `stopped` 保持停止，带 Failure 的 Agent 等待新输入或显式恢复，其余就绪的 `idle` Agent 重新排队，最后提交为 `running` 的 agent 从 checkpoint 恢复。一次尚未提交的模型响应可能重新请求，因为它的输出还没交给宿主。
- **进程所有权** 第一版由一个 Engine 管理一组已注册 agent。Store 的版本条件用于拒绝过期提交。跨进程共享 agent 的租约与接管协议留待有需求时设计。

### JSON 存储

- Worker 的 `-state-dir` 下使用 `runtime/workspaces` 和 `runtime/ready`。Agent 文件包含自己的 checkpoint、历史和邮箱。每次修改只读取并原子替换目标 Agent 文件，按历史序号提供模型视图。
- 新就绪时先写提示并同步目录，再提交 Agent 文件。进入等待时先提交 Agent 文件，再清除提示。存储用单进程内的锁串行化文件变更。
- Engine 启动时通过索引恢复中断的运行及未消费事件。正常关闭取消 goroutine，已提交的运行状态保留在存储中以便恢复。
- 一套运行目录由一个 Engine 进程拥有。开发环境从空目录创建，旧单文件快照不迁移。

## OpenAI Responses 适配协议

`openai-go` 适配器由宿主注入。模型工具声明由宿主配置，适合后台执行的 function 或 custom 工具使用 `async: true`。原始 API `call_id` 随调用保存，最终结果通过 `function_call_output` 或 `custom_tool_call_output` 返回。模型续接状态保存最新 response ID 。使用 `previous_response_id` 续接时继续传递当前工具和 instructions。

- `remote_store_responses = false`（默认）：从本地历史组装请求，不发送 `previous_response_id`，且设置 `store: false`。请求 `reasoning.encrypted_content`，把加密 reasoning 记在 `ModelState` 里并在回放时按历史前缀插入；缺少加密内容则视为协议错误。
- `remote_store_responses = true`：显式允许远端保存 response，设置 `store: true`；已有 Response ID 时，按稳定的历史序号只读取并发送未覆盖的消息，reasoning 由服务端续链携带。只在端点支持且数据策略允许时启用。旧 ID 失效时，当前不会静默重试；可改回 `false` 用本地历史重建。
- `provider = "chat"` 使用 `chatcompletions` 适配器（OpenAI 兼容的 Chat Completions，含 DeepSeek）：始终本地回放历史，不使用 Responses 的 store / `previous_response_id`。工具通过 `tools` / `tool_calls` / `tool` 消息表达；异步工具在结果未到时回放 pending 收据。
- 压缩改变模型上下文的选取（`SnapshotRef` 指向包含摘要、备注和保留消息 ID 的快照，边界之后的消息自动加入上下文）。原始历史、历史序号和交付 ID 继续保留。

模型流式传输可以用于收集响应。第一版的适配器在响应完整并通过协议校验后向 Engine 返回模型输出，由 Engine 提交后再派发工具。流中断作为模型调用错误处理。

旧会话的 `wait` 调用仅用于历史回放，保留原调用 ID 和协议配对。新请求不声明该工具。旧检查点的 `waiting` 读作 `idle`。

只有进度消息需要在没有新输入时继续推理。适配器负责按提供方协议构造续接输入。

## 验收场景

| 场景 | 预期 |
| --- | --- |
| 两个 workspace 使用同一个 agent ID | 状态、消息和结果分别路由。 |
| 模型输出进度，随后给出最终答复 | 进度后继续推理，最终答复送达且邮箱为空时进入 idle。 |
| 外部结果在模型调用中、空闲检查前或切到 `idle` 后到达 | 结果进入下一次模型输入，且每个 agent 只有一个运行。 |
| checkpoint 写失败 | 该次模型请求未发出，显式恢复后事件可用。 |
| 写入 pending 后、发出通知前进程退出 | 重启扫描 JSON 后把目标 agent 重新排队，事件仍带原邮箱序号。 |
| 同一事件重复投递或多次唤醒同一 agent | 重投返回原序号，会话只消费一次，同一个 agent 只有一个运行。 |
| 状态已停止，旧运行未归还，随后调用 Resume | 旧运行结束后才能启动新运行，停止期间收取的消息保持顺序。 |
| 消息或工具交付后、确认前进程退出 | 使用原交付 ID 重放，宿主可去重。 |
| 新响应请求已删除的工具 | 拒绝该响应，对外无交付。 |
| 流式输出截断或模型返回失败 | 不派发未完整验证的模型响应，由宿主看到失败并控制恢复。 |

## 设计评审

设计定稿后先写 Go 契约和接口验收场景。第一版使用单文件 JSON 后端、进程内唤醒队列及脚本模型，先验证消息提交、唤醒和重启恢复，再接真实模型适配器。

## 宿主与部署面

Engine 的邮箱事件携带运行输入，依靠邮箱序号和 checkpoint 保证恢复。宿主的 [Store 业务事件](STORE-EVENTS.md) 只提示已提交的状态发生变化，允许丢失和合并。Center 收到提示后按权限补读，提示本身不能推进 Engine 的消费游标或触发模型执行。

过渡用的 `agent-cli`（本地 Bash CLI/Web UI）已拆除，不做会话或配置兼容。当前可运行入口：

| 命令 | 作用 |
|---|---|
| `zeroloop-center` | Center 开发宿主（OIDC、同域 React SPA、Executor/Worker WSS、enrollment） |
| `zeroloop-store` | 权威状态与进程内业务事件总线 |
| `zeroloop-worker` | 接入 Center Worker 口；本进程直连模型并跑 Agent |
| `zeroloop-executor` | 接入 Center Executor 口并跑预登记任务 |

信任边界与进度见 [Center 架构](CENTER-ARCHITECTURE.md)、[开发计划](CENTER-PLAN.md)；Worker 用法见 [Worker 直连模型](WORKER-INFERENCE.md)。

Worker 在 `internal/workeragent/` 下组装 `compact`、`chatcompletions` 和 `openairesponses`。这三个包属于 Worker 实现，Engine 宿主通过模型、历史和上下文契约接入自己的实现。

**产品 Web UI** 是 Center 同域托管的 React SPA（仓库 `web/`，Vite + TypeScript；构建产物 embed 进 `zeroloop-center`）。浏览器只打同源 `/auth/*` 与 `/v1/*`，沿用 OIDC Cookie 会话；不恢复 `agent-cli` WebUI，也不单独部署前端域名。对话经 Center Worker mTLS 桥接；Worker 用 `Session.Turn` 直连模型并回写 Store，Center 不跑模型。
