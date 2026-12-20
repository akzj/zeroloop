# zeroloop Engine 设计

本文说明模块边界和运行协议。Go 接口以各目录下的 `api.go` 为准。

## 命名与范围

库名保留 zeroloop，公开入口叫 `Engine`。Engine 协调多个 workspace 和 agent 的运行。dispatcher 收到唤醒后为该 agent 启动独立的 goroutine，调用 `wait` 且邮箱为空时结束该次运行。一次运行中可以有多次模型调用，直至模型主动等待、宿主停止或发生运行错误。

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
| `checkpoint/` | 定义运行时记录和事务写入：状态、历史尾序号、邮箱消费位置、模型续接状态和交付记录。 |
| `history/` | 定义稳定的历史序号和独立的范围读取接口。 |
| `mailbox/` | 定义入站事件的持久化与有序读取。 |
| `modelcontext/` | 定义模型接口和固定到已提交历史尾部的只读视图。适配器按需读取，不依赖存储实现。 |
| `jsonstore/` | 实现事务存储、历史读取和邮箱；当前用一个文件保证原子性。 |
| `compact/` | **可选**压缩方案包（`Compactor` 回调、message blocks、IGC 二阶段、调试 dump）。Engine 不依赖此包；宿主调用后再 `ApplyActiveContext`。 |
| 模型适配器 | 将通用消息和控制信号映射到模型协议。模型选择、会话续接、prompt、工具 schema 和流式响应都在此层。 |
| 消息处理器 | 把面向用户的输出和工具请求交给宿主。工具的返回通过独立的邮箱事件到达。 |

根包提供 Engine 和组装入口，常用契约类型通过别名重新导出。存储和 Responses 适配器只依赖契约包，不依赖 Engine。模型和 handler 通过 AgentRef 找到对应的宿主配置。parent 与 sub-agent 的关系由宿主维护，parent 发出的停止请求由宿主转换为 `Engine.Stop(child)`。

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
    ListAgents(ctx context.Context) ([]AgentRef, error)
}

type Mailbox interface {
    Append(ctx context.Context, ref AgentRef, event Event) (EventSeq, error)
    ReadAfter(ctx context.Context, ref AgentRef, consumed EventSeq) ([]QueuedEvent, error)
}

type Wakeups interface {
    Notify(ref AgentRef)
    Next(ctx context.Context) (AgentRef, error)
}
```

`New(ctx, options)` 在返回 Engine 前完成初始恢复并准备接收事件。创建 workspace 和 agent 使用明确的唯一性约束。新 agent 从 `waiting` 开始，第一条外部事件触发运行。状态查询返回状态、最近的运行错误和当前 checkpoint 版本。错误契约区分资源不存在、重复创建、状态不允许、身份或事件冲突、模型协议错误、存储错误和 Engine 已关闭。重复 `Stop` 返回成功，对已经离开 `stopped` 的 agent 调用 `Resume` 返回状态错误。

公开调用的 context 控制该 API 调用的生命周期。一次 `Post` 成功后，消息及其后续运行拥有独立的生命周期。Engine 在关闭时停止受理新工作，取消并等待当前运行归还执行权，期间不把所有 agent 转为 `stopped`。所有运行退出后，对仍为 `running` 且没有未确认交付的 agent 再提交一次 checkpoint，把状态写成 `waiting`（有未确认交付的保持 `running`，便于重启重放）。`Stop` 与 `Resume` 表达 agent 生命周期控制。

Engine 只依赖这些接口。Mailbox 保存事件正文，Wakeups 只传 AgentRef。首版 Wakeups 可以用进程内的就绪队列实现，重启时从 JSON 中的 pending 消息重建通知。JSON 后端对 Engine 暴露 Store 和 Mailbox，文件路径、序列化和写入协调由宿主组装时配置。

首版可以把同一个 `jsonstore.Open(path)` 返回值注入 `Options.Store` 和 `Options.Mailbox`，用 `wakequeue.New()` 构造 `Options.Wakeups`。宿主再提供 Model 和 Handler 后调用 `zeroloop.New(ctx, options)`。重启用同一个路径打开数据文件，创建新的 Engine 和唤醒队列。契约的所有权和并发约定见上表中相应目录。

## 消息协议

ModelInput 包含 AgentRef、固定到某次已提交历史尾部的 `History` 只读视图、适配器续接状态，以及可选的 **active context** 字段（`ContextSummary` / `ContextFrom`）。有 summary 时适配器应先注入工作记忆，再只回放 `ContextFrom` 起的历史；未压缩时 `ContextFrom` 为零，行为与从序号零完整回放一致。ModelOutput 包含按模型输出顺序排列的消息，以及替换当前续接状态的数据。运行器据此区分待交付的输出和控制指令。整个响应通过校验后才修改会话并生成交付项。

| 数据 | 字段与语义 |
| --- | --- |
| Event | 包含宿主提供的稳定事件 ID、事件种类、可选的关联调用 ID、业务载荷。Mailbox 按 agent 分配单调递增的邮箱序号。QueuedEvent 包含 Event 和该序号。 |
| Message | 会话中的有序输入或输出。外部事件进入会话时保留事件 ID 和邮箱序号。 |
| ToolRequest | 包含工具名称、调用 ID 和宿主定义的参数。调用 ID 在同一 agent 的会话中唯一。 |
| ToolResult | 包含独立事件 ID、原调用 ID 和成功或失败结果。每个调用只有一个最终结果。同一事件的重投使用原事件 ID。 |
| Delivery | 包含稳定的交付 ID 和输出内容。交付种类包括面向宿主的模型输出和工具请求。 |
| Wait | 模型控制指令，包含模型适配器续接所需的关联信息。同一次响应里 `wait` 若出现则必须是最后一项：可先回复文本和/或发起工具，再 `wait`；禁止先 `wait` 再调工具。 |

核心只解释消息种类、身份、顺序和关联字段。载荷和模型续接状态以 JSON 值保存，内部字段由宿主与适配器约定。必需的输入种类是用户消息和工具结果，其他宿主事件可以使用同一信封。相同事件 ID 与相同内容的重投成功返回原序号，相同 ID 携带不同内容返回冲突。未知工具调用和冲突的第二个最终结果返回协议错误。结果归属依赖 `AgentRef` 和调用 ID。

Handler 返回成功表示已接受交付。工具请求由 Handler 交给外部系统执行，外部系统完成后调用 `Post` 交付结果。Handler 可以在同一个回调中投回已知结果。Engine 应在调用 Handler 前提交工具调用记录，所以立即回传与晚到回传走同一个协议。面向用户的文本也走 Handler，之后由模型决定下一步。

### 消息投递与唤醒

1. Engine 验证目标和消息，在目标 agent 的邮箱追加事件。JSON 后端持久化成功后返回邮箱序号。
2. Engine 调用 `Wakeups.Notify(ref)`，再让 `Post` 返回成功。Notify 由 Engine 自身的生命周期管理，已提交的消息即使遇到调用方取消，也会完成通知这一步。
3. 调度器通过 `Next` 接收通知，为尚未调度的 agent 启动 goroutine，由该 goroutine 检查状态与邮箱。运行中的 agent 在下次调用模型前读到消息，停止中的 agent 等待显式恢复。

通知可以重复或合并。待处理消息的内容和顺序始终由邮箱决定。写入明确失败时不发通知。如果进程在写入成功后、通知前退出，启动时扫描邮箱并补发通知。写入结果不确定时，宿主可以用原事件 ID 重投。

## Agent 运行协议

1. 每次运行的 goroutine 拿到执行权，将 agent 置为 `running`。恢复时，先补交此前已提交且未确认的输出。
2. 每次调用 LLM 前，读取尚未消费的 pending 事件，按邮箱序号附加到 `messages`。把追加后的会话、消费位置和模型续接状态一起 checkpoint。checkpoint 成功后请求模型。
3. 响应正常完成后校验其输出。对普通输出提交会话增量、模型续接状态、`last_exchange` 调试快照及待交付项，交给对应 Handler。即使响应只有文本，处理后仍进入下一次模型调用。连续调用期间收到的事件在下一次 checkpoint 前合入会话。模型请求已构建但调用失败时，仍尽量把已有请求/响应写入 `last_exchange`。
4. 对以 `wait` 收尾的响应：先提交并交付其前面的文本/工具调用，再检查邮箱。邮箱有 pending 事件时留在本次运行，从步骤 2 继续。邮箱为空时切换成 `waiting`，本次运行的 goroutine 退出。下一条外部事件会重新调度 agent。
5. `wait` 不是最后一项（例如先 `wait` 再工具）属于模型协议错误。Engine 对该响应报告错误，响应中的动作不予交付。

正常运行没有响应次数或空响应次数触发的隐式等待。单次模型请求完成只标记本次调用的边界。`wait` 等待下一条可处理的外部事件，用户消息与工具结果都能满足等待。

## 状态与并发

| 当前状态 | 触发 | 结果 |
| --- | --- | --- |
| `waiting` | `Post` | 事件入邮箱，安排运行。取得执行权后进入 `running`。 |
| `running` | `Post` | 事件入邮箱，由下次模型调用前的 checkpoint 带入。 |
| `running` | `wait` | 邮箱为空时进入 `waiting` 并结束本次运行，邮箱有 pending 消息时继续运行。 |
| `waiting` 或 `running` | `Stop` | 进入 `stopped`。已有执行权会收到取消信号，归还前不得启动新运行。 |
| `stopped` | `Post` | 保留事件，保持 `stopped`。 |
| `stopped` | `Resume` | 显式安排运行，即使邮箱为空。旧运行归还后才可以重新进入 `running`。 |

同一个 agent 只有一个运行持有执行权。Engine 对同一个 agent 的邮箱追加、`wait` 的空邮箱检查和状态提交串行化。检查为空并提交 `waiting` 期间，`Post` 不能从两者之间穿过。旧运行退出前收到的唤醒会在执行权释放后重新调度，避免并行运行或丢失唤醒。队列里最多有同一 agent 的一条待调度记录，已入队但未取得执行权时状态仍是 `waiting`。JSON 后端协调单个文件的写入。

`Stop` 取消在途模型调用和 handler 的运行 context，并禁止旧运行提交后续模型输出。已提交的交付项归原会话所有，`Resume` 后继续交付。宿主已经接手的外部任务按自己的生命周期运行，完成后仍能向停止中的 agent 投递。宿主接口允许跨 agent 并发调用，Engine 在调用模型和 handler 时不持有调度锁。

dispatcher 不执行模型调用或工具交付，也不分配固定的 worker 席位。不同 agent 可在同一或不同 workspace 中独立运行；一个 agent 长时间不调用 `wait`，不会阻止其他 agent 开始。旧的 `Options.Workers` 字段仅为源码兼容保留，不再限制并发。

## Checkpoint 与恢复

Checkpoint 是同一 agent 的运行时记录，包含状态、恢复请求、历史尾序号、已消费的邮箱序号、**模型面向的 active context**（`ContextSummary` + `ContextFrom`）、模型适配器续接状态、最近一次模型请求/响应调试快照（`last_exchange`）、工具调用与结果的关联索引，以及已经提交但尚未确认的交付。会话历史独立按序追加，历史序号从 1 开始，不等于邮箱序号；完整 transcript 可仍由宿主侧存储保留，引擎正确性依赖 checkpoint + active context，而不是“永远完整的历史文件”。AgentRecord 返回 checkpoint 和当前版本。Commit 比较期望版本，版本相符时，原子地追加新历史、更新 checkpoint、清理已消费的邮箱项并递增版本。交付 ID 基于稳定的历史序号。邮箱追加独立分配序号，不推进 checkpoint 版本。Resume 把状态提交为 `waiting` 并记录恢复请求，新运行取得执行权时提交 `running` 并清除恢复请求。即使进程在两次提交之间退出，空邮箱的显式 Resume 也能恢复。`last_exchange` 在每次模型调用后覆盖写入（请求失败时仍尽量保留已发出的请求体），仅供调试，不参与恢复。

宿主可通过 `ApplyActiveContext` 在 agent 空闲（`waiting`、无未确认交付）时写入 summary 与 keep-from 游标，也可通过可选的 `Options.UpdateContext` 在模型调用边界更新。在执行回调时不持有 agent 锁；提交时校验 checkpoint 版本和运行状态，再清空 `ModelState`，避免适配器续接到已压缩掉的前缀。**触发策略和压缩算法不在 Engine 内**：`compact/` 提供可选 `Compactor` 接口与 IGC 二阶段方案，宿主自行选择并调用。

- **邮箱追加** 由 Mailbox 原子分配序号。读取不移除事件。Checkpoint 提交时把会话消息和新消费位置一起保存，只有这次提交成功，已消费的事件才可从待处理队列清理。提交期间到达的新消息继续保留。
- **模型调用前** 提交本次请求将使用的完整逻辑输入。存储失败时不请求模型，已经收到的事件还可从邮箱或最后提交的 checkpoint 取回。
- **模型调用后** 在派发任何对外动作前提交已校验输出及其稳定交付 ID。Handler 接受后再提交交付确认。模型输出提交失败时，当前响应没有对外派发。
- **交付重放** 发生在 Handler 已接受消息但确认尚未提交的窗口。宿主使用 Delivery ID 去重。Engine 的交付契约是至少一次。
- **运行失败** 时写入 `Failure` 并回到 `waiting`，不进入 `stopped`。新的用户事件会清掉失败标记并继续跑；也可用 `Resume` / `/start` 在空邮箱时显式再跑。只有宿主调用 `Stop` 才进入 `stopped`。如果 Store 不可用，Engine 可先报告进程内失败，重启时以最后成功的提交为准。
- **进程恢复** 时读取记录并重建调度。原 `stopped` 保持停止，`waiting`（含带 Failure 的）在有 pending 事件或恢复请求时重新排队，最后提交为 `running` 的 agent 从 checkpoint 恢复。一次尚未提交的模型响应可能重新请求，因为它的输出还没交给宿主。
- **进程所有权** 第一版由一个 Engine 管理一组已注册 agent。Store 的版本条件用于拒绝过期提交。跨进程共享 agent 的租约与接管协议留待有需求时设计。

### 首版 JSON 后端

- 一个数据文件保存所有 workspace 和 agent。每个 agent 分别记录 checkpoint、history、pending 消息、最近的邮箱序号和重投去重所需的信息。文件包含格式版本。打开 v1 文件时会将旧 `checkpoint.messages` 迁移到独立的 `history` 字段并原子写为 v2，保留原先的交付 ID 和续接游标。虽然逻辑上已拆分，JSON 后端仍会读写整个文件。
- 后端串行化每次读改写。更新时在同目录生成临时文件，写入并同步，原子重命名替换正式文件，再同步目录后确认成功。重启读取正式文件。已有文件损坏或版本不支持时返回启动错误，保留原文件。
- WebUI 和 CLI 的状态轮询读取轻量元数据索引，不反复解析完整历史或模型请求快照。成功持久化后刷新索引；检测到文件被替换或改写时重新加载。完整记录的读写仍以 JSON 文件为准。
- 邮箱和 checkpoint 使用同一个后端实例。后端可以在 checkpoint 的同一次提交中清除已消费的 pending 项，并保留重投去重信息。持久化的会话、消费位置和邮箱状态一致。
- 启动依次枚举 agent、加载状态、按消费位置检查 pending，并重建唤醒通知。停止中的 agent 保留消息，保持停止。已经持久化但尚未发出通知的消息可以重新调度。
- 首版一个数据文件由一个 Engine 进程独占写入。全文件写入适合首版规模，后续可以替换存储实现。

## OpenAI Responses 适配协议

`openai-go` 适配器由宿主注入。模型工具声明由宿主配置，适合后台执行的 function 或 custom 工具使用 `async: true`。`wait` 是应用定义的普通工具。原始 API `call_id` 随调用保存，最终结果通过 `function_call_output` 或 `custom_tool_call_output` 返回。模型续接状态保存最新 response ID 和未回复的 `wait` 调用。使用 `previous_response_id` 续接时继续传递当前工具和 instructions。

- `remote_store_responses = false`（默认）：从本地历史组装请求，不发送 `previous_response_id`，且设置 `store: false`。请求 `reasoning.encrypted_content`，把加密 reasoning 记在 `ModelState` 里并在回放时按历史前缀插入；缺少加密内容则视为协议错误。
- `remote_store_responses = true`：显式允许远端保存 response，设置 `store: true`；已有 Response ID 时，按稳定的历史序号只读取并发送未覆盖的消息，reasoning 由服务端续链携带。只在端点支持且数据策略允许时启用。旧 ID 失效时，当前不会静默重试；可改回 `false` 用本地历史重建。
- `provider = "chat"` 使用 `chatcompletions` 适配器（OpenAI 兼容的 Chat Completions，含 DeepSeek）：始终本地回放历史，不使用 Responses 的 store / `previous_response_id`。工具通过 `tools` / `tool_calls` / `tool` 消息表达；异步工具在结果未到时回放 pending 收据。
- 压缩改变模型上下文的选取（`ContextSummary` / `ContextFrom`），不改写历史序号或交付 ID。方案见可选包 `compact/`（IGC 等），不内置于 Engine。

模型流式传输可以用于收集响应。第一版的适配器在响应完整并通过协议校验后向 Engine 返回模型输出，由 Engine 提交后再派发工具。这使得混合了 `wait` 的无效响应不会提前触发对外动作。流中断作为模型调用错误处理。

模型输出 `wait` 后，适配器在下一次请求中回复该调用。如有异步工具结果满足本次等待，先附上异步工具结果，再附上 `wait` 的状态输出。普通用户事件仍然按入队顺序进入会话，具体编码由适配器处理。

适配器还需要验证一种真实 API 续接场景。模型只返回面向用户的文本，且没有新事件时，下一次请求仍须推进会话。如何编码这次续接属于适配器协议，并需要真实模型联调验证。

## 验收场景

| 场景 | 预期 |
| --- | --- |
| 两个 workspace 使用同一个 agent ID | 状态、消息和结果分别路由。 |
| 模型先发文本和/或工具，最后再 `wait` | 文本与工具正常交付；邮箱空时进入 waiting。 |
| 外部结果在模型调用中、`wait` 前或切到 `waiting` 后到达 | 结果进入下一次模型输入，且每个 agent 只有一个运行。 |
| checkpoint 写失败 | 该次模型请求未发出，显式恢复后事件可用。 |
| 写入 pending 后、发出通知前进程退出 | 重启扫描 JSON 后把目标 agent 重新排队，事件仍带原邮箱序号。 |
| 同一事件重复投递或多次唤醒同一 agent | 重投返回原序号，会话只消费一次，同一个 agent 只有一个运行。 |
| 状态已停止，旧运行未归还，随后调用 Resume | 旧运行结束后才能启动新运行，停止期间收取的消息保持顺序。 |
| 消息或工具交付后、确认前进程退出 | 使用原交付 ID 重放，宿主可去重。 |
| 返回先 `wait` 再工具调用 | 整次模型输出作为协议错误报告，对外无交付。 |
| 流式输出截断或模型返回失败 | 不派发未完整验证的模型响应，由宿主看到失败并控制恢复。 |

## 设计评审

设计定稿后先写 Go 契约和接口验收场景。第一版使用单文件 JSON 后端、进程内唤醒队列及脚本模型，先验证消息提交、唤醒和重启恢复，再接真实模型适配器。

## Bash agent CLI

`agent-cli` 是宿主应用。启动入口在 `cmd/agent-cli`；共享运行时在 `cmd/agent-cli/internal/apphost`（Engine 组装、多 agent/LLM 路由、事件 Bus、session meta），宿主工具与会话在 `internal/{agentcli,bashrunner,cliconfig}`，观察面在 `internal/webui`（HTML + WebSocket）。CLI 与 WebUI 共用同一 `apphost.App`；模型适配器由 `provider` 选择：`openairesponses` 或 `chatcompletions`。

- 宿主声明异步 `run_bash`，参数为 JSON 对象 `{"name":"...","command":"..."}`。`name` 是给用户看的短标签（例如 `read-config`、`start-server`）。命令立即启动；在 `-bash-sync-wait`（默认 3s）内结束则直接以 ToolResult 返回 stdout/stderr/exit（`sync=true`），否则先回传 `job_id`（`async=true`，状态 `running`），结束后再投递 `job_finished` 外部事件。完整输出仍可用 `read_job` 按 offset/size 读取。
- 同步工具 `list_jobs` / `read_job` 查询内存中的任务表。交互命令 `/jobs`、`/job <id> [stdout_offset] [stdout_size]` 供用户直接查看。
- 消息协议（对称）：出站唯一通道是工具 `send_to(to, text)`，入站是 `recv_from(from, text)`。`user` 与 `<agent_id>` 共用同一 id 空间。人类输入以 `UserMessage` + `recv_from{from:"user"}` 入邮箱；`send_to(to=<agent_id>)` 向对方投递 `ExternalEvent` + `recv_from{from:<sender>}`。`send_to(to="user")` 写 CLI stdout / WebUI 人机面。裸 `AssistantMessage` / 模型自由文本**不会**发给用户或其它 agent。History 是工具/事件 stream；WebUI 过滤 `recv_from(from=user)` 与 `send_to(to=user)` 做人机列，其它工具走 activity。
- `wait` 是普通工具。Responses 适配器可保存 response ID、已发送的会话位置和未回复的 wait ID；Chat 适配器始终从本地历史回放。只发文本或发出异步请求且没有新事件时，用宿主定义的续接指令发起下一次请求。
- CLI 使用一个工作目录。退出后，已有 JSON 会话可以恢复。恢复时对仍没有结果的旧工具调用返回中断结果，避免自动重跑可能已有副作用的命令。Engine 的重放仍使用原交付 ID。进程内的 job 表不跨重启保留。

### 运行 CLI

Responses（默认）先设置 `OPENAI_API_KEY`。默认模型是 `gpt-6-astra`，可用 `OPENAI_MODEL` 或 `-model` 覆盖。

Chat / DeepSeek 示例：设置 `provider = "chat"`，并配置 `[chat]` 段与 `DEEPSEEK_API_KEY`。

```sh
go run ./cmd/agent-cli -dir /path/to/workspace
go run ./cmd/agent-cli cli -dir /path/to/workspace -prompt '运行 pwd 并报告结果'
go run ./cmd/agent-cli webui -dir /path/to/workspace -addr 127.0.0.1:8787
```

子命令：默认/`cli` 为终端；`webui` 提供嵌入式 HTML 页面与 `/ws`。WebSocket 为消息驱动（`event` 推送 agent/tool/status/jobs）；浏览器侧用 `{id,type:"req",method,params}` / `{id,type:"res",ok,result|error}` 做 req-resp。输入框以 `/` 打开命令列表（与 CLI 的 `/status`、`/jobs`、`/use` 等对齐），便于开发交互。主栏从已提交 `history` 做 stream 投影（`snapshot`/`history`，切换 agent 时重载）；实时以 `recv_from(from=user)` + `send_to(to=user)` 进气泡，其它工具走 activity 行。开发时若能发现仓库内 `index.html`（或 `-ui` 指定），则从磁盘实时读取并监视变更，通过 `ui.reload` 事件热刷新页面；`-no-hot` 关闭监视。

zeroloop 的配置文件位于 `$XDG_CONFIG_HOME/zeroloop/config.yaml`。未设置 `XDG_CONFIG_HOME` 时使用 `~/.config/zeroloop/config.yaml`。也可以用 `-config` 指定文件。`-model` 覆盖默认 LLM 的模型名，凭据只通过 `api_key_env` 指向的环境变量读取（不会写入或打印密钥）。

推荐用命名 LLM 配置区分 GPT / DeepSeek 等：

```yaml
default_llm: gpt
llms:
  - id: gpt
    provider: responses
    model: gpt-6-astra
    # reasoning_effort: high   # 不填则使用模型默认值
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
    remote_store_responses: false
    # context_window_tokens: 128000 # 示例：换成所用端点的实际窗口上限
  - id: deepseek
    provider: chat
    model: deepseek-chat
    base_url: https://api.deepseek.com
    api_key_env: DEEPSEEK_API_KEY
```

仍兼容旧写法：`provider` + `responses` / `chat`；未配置 `llms` 时分别暴露为 id `responses` 与 `chat`。

`reasoning_effort` 是实际使用的档位，`reasoning_efforts` 是该模型和端点声明支持的档位，例如 `[low, medium, high, xhigh, max]`。两者可写在每个 `llms` 项中，也可写在旧式 `responses` / `chat` 段。填了列表时，所选档位必须在列表中；空列表表示不提供显式档位，省略列表则不额外限制。可识别的值为 `none`、`minimal`、`low`、`medium`、`high`、`xhigh`（Extra High）及 `max`，但并非每个端点都支持全部值。请求只发送所选档位，未选择则使用供应商默认值。两阶段 IGC 压缩仍使用自己的请求参数。

部分 Responses 网关会把异步 Bash 调用返回为普通工具调用。配置 `background_receipts = true` 时，CLI 会在需要时先发送任务接收回执，再把实际结果作为关联事件送回模型。原生异步调用继续使用原始 call ID 回传。Chat 适配器对声明为 async 的工具在结果未到时同样回放 pending 收据。

交互模式一行一条消息。每条消息处理到当前 agent 进入等待且它的后台 job 已结束，再读取下一条；其他 agent 的 job 不阻塞当前会话。不同 agent 独立运行，同一个 agent 仍串行。消息已入邮箱但还未开始执行时，WebUI 显示 `queued`。提示符为 `<agent_id>`。控制指令以 `/` 开头（未知 `/…` 报错，不会当作用户消息）；常用命令：

- `/llms` 列出 LLM 配置（id / provider / model / base_url / api_key_env / key=set|missing，不含密钥）
- `/new-agent <agent_id> [llm_id]` 创建 agent、绑定 LLM，并切换过去
- `/agents` / `/use <agent_id>` 查看或切换 agent
- `/status`、`/jobs` / `/job`、`/stop`、`/start` / `/resume`、`/quit`、`/help`

收到需要执行操作的请求时，agent 先用 `send_to(to="user")` 简述第一步，再调用工作工具。长任务在阶段完成、遇到阻塞或调整方向时简洁更新；结束时说明结果和验证情况。只需直接回答的问题不用先发进度。

agent 与 LLM 绑定保存在工作目录 `.zeroloop/session.json`。Ctrl+C 结束 CLI，取消等待中的模型请求和 Bash 命令。使用同一 `-state` 文件重启可继续会话。

Bash 以当前用户权限运行，`-dir` 设置工作目录。命令默认限时 30 秒，stdout、stderr 分别截取到 64 KiB。`run_bash` 默认最多同步等待 3 秒（`-bash-sync-wait`）：快命令直接出结果，慢命令才走 job_id。CLI 只把常用运行环境变量传给 Bash，API key 不会作为环境变量继承。 Unix 上的 Bash 命令在独立会话中启动，不继承宿主的控制终端；取消仍按命令进程组处理。这不改变 Bash 的文件访问权限。

### Web UI Workspace

左栏顶部的 **Workspace** 用于创建和切换 Agent 分组，下方只显示当前 Workspace 的 Agents。点击 Workspace 标题可单独折叠列表，折叠后仍显示当前组名。已有会话保留在 `local`；新组默认为空，通过 **Agents → + new** 创建第一个 Agent。不同组可以有同名 Agent，但模型绑定、会话历史、消息及任务查询按 Workspace 隔离；`send_to` 只在发送者所在组找同伴。右栏保留 Tools / Jobs。顶部按钮收起左栏后，鼠标贴近左边缘可临时展开；窄屏可点击按钮打开。

这是应用层归属，不是操作系统沙箱：Workspace 仍共用当前进程、启动时的 `-dir` 和操作系统权限。

### Web UI 上下文用量

在所用的 `llms` 项（或旧式 `responses` / `chat` 配置段）中设置 `context_window_tokens` 为模型实际窗口大小。Web UI 的 Agents 列表为每个 agent 显示状态色和上下文环形指示器，指示器显示最近一次成功提交的模型调用用量除以有效上下文上限。开启自动压缩时，上限就是选定的压缩档位；关闭时才使用已配置的 `context_window_tokens`。Context 详情只列一个上限，并显示输入、输出、缓存及推理 token，以及最近一次调用的缓存命中率。没有可用的上限时只显示用量。缓存和推理用量分别属于输入和输出，不叠加到总量。用量不是实时 tokenizer 估算，不包含尚未提交的新输入；压缩成功后，Context 显示原始历史从哪条开始保留，此前的内容在模型上下文中由摘要替代。旧用量不再显示，等下一次模型调用返回用量后恢复占用率。

### 自动压缩

在同一 LLM 配置项中，可以单独配置软档位，例如：

```yaml
    compact_window_tokens: 1000000
    compact_windows: [200000, 350000, 512000, 1000000]
```

`compact_window_tokens` 是默认档位，省略或设为 `0` 则默认关闭；`compact_windows` 是 Web UI 上下文详情中可选的档位。Web UI 的选择按 agent 保存在 `.zeroloop/session.json`，对同一会话的 CLI 同样生效。用量达到或超过所选档位即触发，没有额外百分比阈值。例如模型支持 1M、Agent 选 200K 时，100K 用量显示为 50%，达到 200K 即自动压缩。档位只约束宿主的压缩策略，不改变供应商的实际窗口、不限制保存消息，也不会截断历史。

agent-cli 通过可选的模型边界回调检查已提交的供应商用量，达到阈值就复用 `/compact` 的两阶段 IGC。第一阶段由 LLM 提出整理意图和原样保留的后缀起点，不固定保留条数或轮数。模型可以保留全部（不压缩）、保留一段连续后缀，或不保留任何原文（`ContextFrom` 指向历史尾序号加一，直到有新记录）。程序校验模型给出的块 ID，并在必要时把切点往前移，避免拆开工具调用及其结果，或把尚未返回的工具调用移出上下文。第二阶段只整理切点前的块和上一次摘要。调试 JSON 的 `requested_keep_from` 是模型提出的切点，`kept_from_seq` 是实际应用的历史序号。

成功后只更新活动上下文并重置模型续接状态，完整 transcript 和压缩调试 JSON 仍保留；模型选择不压缩、计划无效或请求失败时沿用原上下文。Web UI 压缩期间显示 `compacting` 并锁定对应 agent 的输入框。供应商未报告用量时不触发自动压缩，仍可使用 `/compact`。这是对成功提交的用量做检查，不预估下一次请求；如果新输入直接撞上供应商硬上限，当前没有压缩后自动重试。

### 图片输入

对确认支持视觉输入的 LLM 配置 `supports_images: true`（可写在对应 `llms` 项或旧式 `responses` / `chat` 段）。重启后，绑定该模型的 Agent 会显示图片标记，聊天区可从文件选择或向输入框粘贴一张 PNG/JPEG（最多 2 MiB），可单独发送或附在文字里。图片作为多模态输入发送给配置的模型，并保存在本地会话历史中；历史 UI 只显示附件标记。此开关声明端点能力，不会让仅支持文本的端点获得视觉能力。

### 独立远端执行 Worker

执行器主动接入和内网推理见 [三角色部署](DISTRIBUTED.md)；旧的 SSH 主动拨入方式见 [远端执行 Worker](REMOTE-WORKER.md)。
