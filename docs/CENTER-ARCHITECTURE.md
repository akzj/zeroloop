# Center 架构与信任边界

状态：目标设计；落地情况以 [开发计划](CENTER-PLAN.md) 为准。旧 Hub / SSH / inference 网关入口已拆除，不得再按旧部署文档操作。当前验收覆盖本地开发环境。

## 角色与接入

| 角色 | 负责 | 不负责 |
|---|---|---|
| `zeroloop-center` | 用户、Workspace、会话操作、路由与调度 | 不运行 Agent，不调用 LLM，不持有任务签名或日志解密密钥 |
| `zeroloop-worker` | 内网主动连接 Center；运行 Agent、直接调用内网 LLM、执行 `/compact` | 不直连 Executor，不接受 Center 发来的脚本代签 |
| `zeroloop-executor` | 出站连接 Center 的公网节点入口；执行分配到本机的任务并回报 | 不是 Agent，不接受 `send_to`，不能向会话发布消息 |

Agent 是 `(workspace_id, agent_id)` 标识的逻辑实体。一个 Worker 承载多个 Agent，同一 Worker 的 Agent 共用进程的签发密钥，不同 Worker 使用独立密钥。高权限 Workspace 可以使用独立 Worker 和信任范围。公网只开放 Executor 所需的注册与连接入口；Worker、Web UI 和基础服务走内网。所有链路用 TLS，代理终止 TLS 时也保护代理到后端的链路。TLS 不是端到端来源认证，也不等于落盘加密。

[`zeroloop-worker`](WORKER-INFERENCE.md) 接入 Center Worker 口，本进程跑共享 Agent 引擎并直连模型 HTTPS API。Executor 入口为 `zeroloop-executor`（受限 WSS + 宿主机 Bash）。无 stdin / Hub / SSH 旁路模式。

## 应用协议优先

- 消息、角色、确认、错误、状态机和恢复规则与传输无关。第一版适配器为 WSS + JSON；未来 gRPC 可以承载同一应用载荷。第一阶段只实现接口和可离线验证的契约，不开放网络入口。
- `Send(ctx, msg)` 仅入有界本地 Channel；队满时等待空位，取消或关闭时返回错误。成功不表示网络写出、对端已收、状态已保存或已执行；这些由显式应用 ACK 表达。
- 连接方向不等于业务调用方向。Executor 必须先建立连接，但业务链路只能对自己已收到的派发进行协议规定的确认和结果回报。应答与稳定任务 ID、派发 ID、连接身份和当前状态关联；拒绝无对应派发、身份不合、类型或大小不合规的消息。心跳不携带业务内容。日志解密申请是单独受限接口，不走 Agent 消息路由。
- `send_to` 不允许 Executor 收件人，工具与路由两处都拒绝；调度使用独立任务协议。任务结果是数据，不是聊天消息；原始输出不自动进入有执行权限的 Agent。日志分析环节只读，后续越权动作必须重新授权。Executor 认证或结果签名不保证结果真实。

## Store、事件总线与密钥服务

Center 的 EventHub 复用一条 Store 订阅。任务调度按 Executor 路由，取消和 Worker 等待按任务分别路由，收件箱按 Worker 路由，SSE 按工作区和 Agent 路由。节点状态提示唤醒共享身份监控器。周期复查分批执行，单次任务收发继续执行原有鉴权。事件流断开时，普通 RPC 仍能独立补查。Store 临时不可用时，Center 保持监听，过期扫描独立重试，依赖权威校验的操作拒绝执行。Web 监听提供独立的 `/livez` 与 `/readyz` 探针。管理员可在[运行状态页](OPERATIONS.md)查看当前副本的连接、事件及 RPC 计数。

Center 在登录成功的 `GET /v1/session` 响应头中返回 `X-Zeroloop-Admin`，保留原有身份 JSON。WebUI 只在该值为 `true` 时显示 Status、Alerts 和 Admin。此标记只影响导航，服务端仍对每个管理请求校验当前 OIDC 会话和管理员名单。

| 边界 | 权威保证 |
|---|---|
| Store | 同一存储域内的状态、版本、条件修改和幂等。业务接口表达动作及其不变量，不暴露 SQL、表、通用事务。开发以单进程 JSON 文件开始；一台 Store 可服务多个 Center，但不是 Store 高可用。未来后端跑同一套契约测试。 |
| Store 事件总线 | 提交后发布只含类型和必要 ID 的提示，允许丢失、重复与乱序。每个 Center 共享一条订阅，按权限读取权威状态。详见[事件协议与恢复](STORE-EVENTS.md)。 |
| Key Service | 独立部署和信任配置；Viewer 提供独立的 OIDC 会话和审批 UI，Key Service 负责授权和审计并持有任务输入和输出的 Vault Transit 权限。共享后端不等于共享写权限，Center 不能改审批记录。 |

示例：Worker 在 Center A，Executor 在 Center B。A 向 Store 提交任务，Store 提交成功后唤醒 B；没有通知 B 也能补查。B 经条件更新取得派发权；连接属于 B，并不属于 Store。旧连接被取代后不能领取新任务。已可能投递但没有确认或执行结果的任务进入「结果未知」，不自动重派；只有已经明确未投递时才可考虑再次调度。重复结果须幂等，迟到结果只可在协议定义的原派发上对账，不能清出一个新的可执行任务。重放保护在 Executor 启动前登记，需覆盖签名的有效期和重启。副本状态读不到时不继续派发。

Executor 通过 WSS 使用单一子协议 `zeroloop.executor`。Store 按一次原子提交授权并领取任务，Center 推送 Worker 签名信封、加密输入和 3 秒启动截止时间。Executor 验证和防重放后直接启动，启动前无需等待公网响应。Store 时钟与 Executor 时钟需同步。取消在领取前由 Store 拦截，领取后 Center 定期从 Store 查询活跃派发并通过 WSS 推送取消。已发出的派发仍可能在启动截止时间前执行。连接中断后保留不可重复派发的任务状态，由 Executor 恢复上报。

### 开发版 Store 与任务转换

`zeroloop-store -dir <私有目录>` 使用该目录下的 `store.sock` 和 `store.json`。用同一受信 OS 账号连接，目录仅该账号可访问，绝不挂在 TCP 上；账号内的调用者拥有开发 Store 支持的全部操作权限。它不是跨主机或高可用部署方案，也不提供 OIDC、节点证书或生产授权。一个快照只能由一个进程拥有；异常退出留下的 socket，须确认旧进程已退出后才可移除。

| 当前状态 | 动作 | 结果 |
|---|---|---|
| 无 | 首次提交；重复提交只接受同一任务 ID 对应的原始元数据 | 待派发；重试不重置状态 |
| 待派发 | 当前连接按任务 ID 取得独占派发权 | 已取得派发权；同一任务无第二次派发 |
| 已取得派发权 | 原派发 ACK；写入错误、换连接或节点撤销 | 已确认，或结果未知 |
| 已确认 | 换连接、撤销或传输故障 | 结果未知 |
| 已取得派发权／已确认／结果未知 | 同节点当前连接提交原派发结果 | 已完成；同结果可重试，冲突结果拒绝 |

连接代次由 Store 裁决，排队后由实际写出方再检查；写前检查不能收回已写出的数据，不替代真实 Executor 启动前的授权。Store 保存任务元数据和密文。Center 收到 `job.available` 后按 Executor ID 唤醒本地调度器，调用 `PrepareDispatch` 认领。每个 Center 通过 `list-ready-executors` 分页补查，在线每 5 秒一轮，断流时每秒一轮。连接关闭会围栏旧连接，失去结果的派发超时进入「结果未知」。

### 可选私网服务适配器

Store 默认只开 Unix socket。显式提供 `-network-config` 才另外开 TLS 1.3 监听，配置字段为 `address`（明确的环回或私有 IP 和端口）、`certificate`、`key`、`client_ca`、`peers`（证书 URI SAN → 唯一服务 ID）。身份来自 TLS 对端证书。Store 的 `dispatch` 角色仅开放调度，带 `Session` 的操作绑定 TLS 对端对应的 Center ID。其他业务操作由下文的服务角色启用。已登记 Center 仍可为本机持有的 Executor 连接发起 `Attach`，所以该边界不替代 Executor 证书验证或 Worker 签名。本地与网络入口共用事件总线，远程事件订阅仅对 `center` 角色开放。

## 登录、注册与授权

1. 产品 Web UI 为 Center 同域 React SPA（`web/`），内网 OIDC Cookie 会话；对话经独立 Worker mTLS WSS 回写 Store（Center 不跑模型）。GitHub 普通用户登录通过 OAuth 或由 OIDC 身份代理桥接。用户按 `issuer + subject` 绑定，登录不自动获得 Workspace 权限。节点与用户使用不同凭据。
2. 管理员创建一次性注册邀请，绑定节点名字、环境和有效期。Executor 在本机生成私钥和 CSR，通过 HTTPS 兑换；原子绑定首次公钥，失败重试只能找回原证书，不能换公钥。运行时凭每节点独立的客户端证书用 mTLS。安装器走受信发布渠道，不运行 Center 随请求生成的脚本；注册凭据不进 URL、历史或日志。
3. Agent 只看到获准使用的 Executor 名字和管理员配置的用途描述。名字集群内唯一，注册原子占用；离线不释放，注销才允许复用。证书和权限绑定的是不可复用的内部注册身份；同名新节点不会继承旧身份、旧证书或旧任务。
4. 分开信任公网 Executor、内网 Worker 和 Worker 任务签名；按环境划分节点签发域。CA 验证不能代替具体节点认证；单节点凭据不具备签发权限。撤销先写权威状态，再通知副本断开连接；丢通知也不能让后续业务收发绕过状态检查。连接已下线不等于正在运行的进程已停止。
5. Executor 核验、连接状态与执行权限独立。管理员向 OIDC 用户（issuer + subject）授予 Executor 使用资格，可指定截止时间。用户可以对自己拥有的任意 Workspace 下的 Agent 单独启用或撤销，不需要按 Workspace 重复申请。用户授权本身不启用任何 Agent。Agent 的期限不得晚于用户期限。撤销用户授权时同时移除该授权下的 Agent 设置、取消待派发作业；重新授权不恢复旧设置，已派发作业不会被强制终止。
6. 升级时旧的直接 Agent 授权和 Workspace 委派作为非生效记录保留。请在管理页核对后重新授予用户资格，再由用户启用 Agent。不得自动提升旧规则到跨 Workspace 范围。


## 任务来源与执行边界

- Worker 仅从自身受控推理循环的结构化 LLM 工具调用生成任务，从其运行上下文填入用户、Workspace、Agent、轮次；不代签 Center 提交的脚本。用户输入及结果的来源也要独立验证，不能只信 Center 自报身份。独立用户意图验证不依赖由 Center 自行托管且可修改的页面。
- Center 可提议目标，Worker 签名绑定 Worker ID、用途/版本、任务内容、参数、执行权限配置、目标注册身份、稳定任务 ID 和有效期。应用协议定义签名载荷原始字节，不签外层 JSON 包装。Center 校验签名与提交连接的 Worker 身份，再转发信封。Executor 用本地 Worker 配置独立验签，并检查目标、范围、时效、授权与重放。
- 获得 `shell` 授权的 Agent 可以提交完整 Bash 脚本。Executor 使用自己的宿主机账号在 `-shell-dir` 指定的目录执行，脚本使用该账号的文件和网络权限。启动验签、授权、取消和结果回报沿用任务协议。

## 敏感数据与审计

- 脚本、参数、异步 stdout/stderr 和产物在落盘前加密；主机日志、临时文件、交换文件和崩溃转储不能留下旁路。使用成熟库和每任务数据密钥，边缘只保留密文与封装后的密钥，断网缓存、补传不需要解密。加密/落盘失败不降级到明文；审计强制的工作无法正常记录则不启动。若要求 Center 也看不到内容，采用面向目标的端到端加密，Center 仅看到调度元数据；查看明文必须使用独立可信端。
- **所有者查看（开发版已支持原始输入和最终输出）**：所有者按需查看自己 Agent 任务的指令、输入和输出，不需要逐任务人工审批。服务端必须基于认证身份和持久化任务记录校验 Workspace、Agent 与任务归属。受信查看端获取限定对象的授权并解密；Center 仍不持有主密钥，不转发执行明文到普通历史。此所有者路径不同于下述面向 Executor 的例外放钥。
- 本机查看为例外：Executor 提交指定任务日志的受限申请，绑定临时公钥；用户在独立审批页确认接收方和范围。Key Service 独立验证节点状态、日志归属和用户权限，原子记录发放，将日志密钥封装给原申请公钥。重试只返回同一封装，不能换接收方。只读和向边缘放权是不同操作，疑似失陷节点不发密钥。批准范围不得小于密钥能解的范围；过期不能收回已交出的密钥或明文。
- 审计记录注册、登录、来源变化、授权变化、派发拒绝、审批和发钥：操作者、对象、结果、原因、策略版本；不记录凭据、脚本或输出。关键状态变更与审计记录一起持久化，审计只能追加，攻击面需要时独立留存。审计持久化独立于事件提示。
- 来源 IP 取实际对端或受信代理；默认记录变化，生产可配置允许出口。动作分「仅告警」「拒绝本次连接」「暂停派发」；确认泄露再撤销身份。无效外部认证不能触发自动撤销，防止恶意误封。暂停与撤销都以权威状态为准，不依赖通知到达。

## 节点通信边界

`pkg/transport.Channel` 只提供 Send、Receive 和 Close。WebSocket 适配器处理握手、子协议协商、文本帧和大小限制。每条通道允许一个读取者和多个发送者。底层不保存任务、邮箱进度或草稿，也不自动重放。节点身份验证和撤销复核仍由接入层负责。

Worker 与 Center 共用一条双向 `zeroloop.worker` 连接。协议层使用 `kind`、`method`、`id` 和 `payload` 分派。请求 ID 的有效范围为当前连接、方向和方法。`pkg/rpc.Pending` 只匹配本轮连接上尚未结束的调用。断线清理等待者，旧连接的迟到响应不能完成新调用。

| 方法 | 帧类型 | 事实和恢复依据 |
| --- | --- | --- |
| `inbox` | request / response | Worker 确认已持久化的连续前缀，Center 依 Store 水位继续投递 |
| `context` | request / response | 状态、控制和压缩请求由 Agent 引擎处理。超时后查询状态，连接层不重试操作 |
| `agent.state` | event | 临时观察通知，允许丢失。页面重连后重新获取快照 |
| `reply.preview` | stream / response | Worker 持有草稿和已确认偏移，Center 持有短期密文块。[预览协议](WORKER-INFERENCE.md#viewer-回答预览)负责续传 |

Worker 读帧与 Inbox 持久化分开执行。Center 等待上一批回执再发下一批，Worker 串行写入，只确认成功的连续前缀。证书轮换允许正在写入的批次先回执，连接中断时取消写入并等待旧处理退出，再进行重连。慢写入期间仍可接收控制帧与预览回执。

控制队列满时 Worker 返回 `busy: true`，表示请求未入队。Center 对单个 Agent 的状态、停止、恢复和压缩请求返回 HTTP 429。批量状态保留不可确认项为 `unknown`。组合停止和取消操作仍尝试取消已知作业，分别报告停止和取消结果。收到超时需要重新查询状态，不能根据超时推断操作未执行。

### Executor 调度通道

Worker 与 Executor 共用 `transport.Channel` 的收发、消息边界和关闭语义。一次 Send 对应一次 Receive，单个读取者按顺序接收完整消息，多个发送者可以并发写入。Close 需要唤醒阻塞中的收发。写入成功只说明消息交给了传输层。

- Executor 通过 `WebSocketDialer` 建立连接并协商平滑轮换能力，随后由 `Client.RunChannel` 接管。Center 在 HTTPS 入口验证客户端证书，`Handler.ServeChannel` 在建立调度会话前再次校验 Principal，收发时复核节点资格。替换传输实现需要提供同等的身份验证和保密性。
- `centerprotocol/executor_wire.go` 定义派发帧和回执。Worker 的 RPC 使用连接内请求 ID，Executor 的结果确认使用跨连接稳定的 `job_id` 和 `dispatch_id`。Executor 保留现有消息格式。协议层在任何通道上都检查大小限制，任务派发上限为 2 MiB，回执上限为 2 KiB。
- 只有匹配当前派发的 cancel 帧能触发该任务的远程取消信号。通道断开时，Center 将无法确认的派发标为结果未知。Executor 在下次连接上先补交已保存的结果，收到匹配的确认后再清理 outbox。重连本身不会触发重新执行。
- 续证时支持 drain 的对端会停止领取后续任务，在当前结果确认后完成轮换。通道关闭时读写协程退出，调度会话由 Center 释放。

此次 Worker 帧格式替换了 `zeroloop.worker.v4`，旧版 Center 与新版 Worker 无法互连。升级时在维护窗口成组切换 Center 和 Worker，同步更新 Viewer、Key Service 和 Web。回滚时恢复整组匹配版本。Executor 的线协议未变。

升级前运行 `sh scripts/reliability.sh upgrade` 检查本地协议协商、控制、回执、轮换、预览和交付恢复。旧版握手由旧子协议名模拟。该检查不启动旧版二进制。部署演练中还需在隔离环境成组切换与回滚，确认节点重新连接、收件水位恢复、浏览器刷新后正式消息只出现一次。

## WebUI 聊天实时更新

聊天区和工具侧栏共用一条 `GET /v1/workspaces/{ws}/agents/{agent}/events` SSE 连接。浏览器接收完整消息、送达水位和工具进度。重连使用 `Last-Event-ID` 或 `after` 恢复消息位置与送达水位，并重新获取工具快照。工具明文仍由 Viewer 提供。

Store 提交后通过 `GET /v1/events` 发送提示。每个 Center 共享一条 NDJSON 事件流，在本机按工作区和 Agent 唤醒 SSE 连接。送达水位属于整个工作区。每条 SSE 连接先登记本地订阅再读取首屏，使用消息游标、送达水位和工具快照版本合并重复提示。

Center 通过 `AgentEventSource.ReadAgentEvents` 读取当前会话。每次读取校验工作区归属，推送前复核登录会话。每 6 秒发送心跳并检查会话。事件流在线时空闲 30 秒补查一次，断开和重连时立即核对，离线每秒补查。丢失提示后可以恢复消息和最新状态，短暂的工具中间状态可能被合并。升级步骤见[部署和验收](STORE-EVENTS.md#部署和验收)。

用 Nginx 代理时，让 SSE 路径持续转发响应，关闭缓冲（`proxy_buffering off`），并将读取超时设为大于心跳间隔，例如 `proxy_read_timeout 60s`。

## 内部服务跨主机部署

同机部署使用私有 Unix socket。跨主机部署使用显式配置的私网 HTTPS 双向 TLS。两种传输共享版本化的业务请求和响应。服务用自己的证书标识调用者，接收端用接口权限表约束该身份。Worker、Executor 的节点凭据和浏览器的 OIDC 会话各自独立。节点运行入口可通过现有 TCP 层转发给 Center，TLS 会话由 Center 终止。

Store 的状态转换和 JSON 持久化位于 `internal/store`，RPC 服务端位于 `internal/store/rpc`。Center、Enrollment 和 Key Service 通过 Store RPC 读取或更新相应状态。Worker 可使用受限的 Store mTLS 查询 Executor。

| 接收服务 | 网络调用者 | 授权接口 | 所有的状态 |
| --- | --- | --- | --- |
| Enrollment | `center` | 读取公开 HPKE 声明和转发节点的签名请求 | 邀请、证书签发记录和 HPKE 声明 |
| Store | `center` | 节点状态读取、调度、批量补查、事件订阅、策略、聊天、任务密文和 OIDC 短时状态 | 节点身份、状态审计、调度、工作区和任务 JSON，短时登录会话驻留内存 |
| Store | `key-service` | 只读 `/v1/job`、`/v1/get-sealed`、`/v1/workspace-access`、`/v1/node-binding` | 同上 |
| Store | `enrollment` | 登记、吊销和读取节点绑定 | 同上 |
| Store | `worker` | 读取该 Worker 所属工作区的可用 Executor | 同上 |
| Key Service | `worker:<worker-id>` | 按当前 Workspace 归属读取已提交任务的快照与输出 | 审批、发放结果和本地解密密钥 |
| Key Service | `viewer` | 代表已登录的工作区用户查看任务输入输出及处理审批 | 同上 |
| Key Service | `authority` | Enrollment 验证节点签名后的审批申请和领取 | 同上 |

Store 网络对端须显式配置表中的角色，或使用仅支持派发的 `dispatch`。邀请签发从 Enrollment 的 OIDC 管理入口发起。同机部署用独立的 Enrollment 写入 socket，并通过文件系统或挂载隔离限制调用者。

服务器使用现有 `-network-config` 文件（Store），或配置中的 `NetworkConfig` 文件路径（Enrollment、Key Service）。文件字段为 `address`、`certificate`、`key`、`client_ca`、`peers` 和可选的 `roles`。`peers` 和 `roles` 的键是客户端证书 URI SAN。`peers` 的值是唯一服务 ID，Center 连接 Store 时须与 `center_id` 一致。Store 的 `worker` 角色将对应的 `peers` 值绑定到已登记的 Worker 节点 ID。`roles` 的值使用上表角色。

每个调用方使用自己的出站配置文件。配置字段为 `origin`、`server_name`、`server_ca`、`certificate` 和 `key`。服务端名称必须匹配证书 SAN，实际拨号目标由 `origin` 指定。每条链路选择一个 socket 或一个网络配置：

| 调用方 | 私网网络配置路径 |
| --- | --- |
| Center | `store_network_config`、`enrollment_network_config`。使用远程 Store 时提供自己的绝对 `state_directory`。 |
| Enrollment | `KeyServiceNetworkConfig`、`StoreNetworkConfig` |
| Key Service | `StoreNetworkConfig` |
| Worker、Viewer | `-key-service-network-config FILE`。Worker 可附加 `-store-network-config FILE` 用于 Executor 发现。 |

每个服务进程可独立重启。Store 不可用时，依赖当前节点状态的授权拒绝请求。Enrollment 不可用时，已有节点仍可由 Store 校验，签发和 HPKE 声明查询受影响。事件流单独中断时调度和会话推送继续周期补查。Store 重启后从本地 JSON 恢复任务和消息，Center 用户重新建立 OIDC 会话。每份 JSON 由一个服务实例写入。

运行宿主机端到端测试：

```sh
python3 deploy/dev/network_e2e.py --dex /path/to/dex
```

测试需要 Go、Python 3、Bash、OpenSSL 和支持本地密码登录的 Dex v2.46，使用临时目录、独立进程及多个回环地址上的真实 mTLS。测试使用确定性模型和新生成的节点、服务证书，覆盖越权接口拒绝、节点注册、任务派发、Viewer 解密、审批领取、跨 Center 事件分发、Store 重启、Enrollment 停机、Worker 直查、节点撤销和双 Worker 交接。测试不连接真实模型或 Vault。可用 `--keep-state` 保存测试日志和状态。验收实际网络路由、防火墙及跨机器时钟需在目标主机环境运行。

### Workspace 和任务归属

Store 是 Workspace 所有者与当前 Worker 绑定的唯一来源。Key Service 通过受限的 `workspace-access` 查询授权。边缘任务由 Store 一次提交已授权的任务元数据、签名信封和输入密文。Key Service 读取已提交任务，并单独保有审批状态。Worker 使用稳定的 Job ID 查询提交结果。Viewer 是用户身份代理，Key Service 信任其服务身份传递的 OIDC `issuer + subject`，并独立用 Store 的 Workspace 归属授权。Viewer 持有的服务凭据应只交给 Viewer。

Worker 交接由运维发起。先撤销并停止旧 Worker，确认 Store 已提交撤销。将旧 Worker 对应 Workspace 的 Agent 文件、就绪索引、收件游标和待提交输入恢复到替换 Worker 的状态目录，再发起 `POST /v1/admin/workspace-handoff`。提交 `workspace_id`、`previous_worker`、`worker` 和从恢复后收件游标读取的 `through_seq`。旧 Worker 必须已撤销，新 Worker 必须已登记且启用。Store 原子检查旧路由和已确认序号。替换节点启动后，未确认的消息会从 Store 重发，Worker 按 Workspace 和 Agent 序号去重。交接只改变路由，checkpoint 的复制由运维负责。

针对当前文件实现，Worker 状态目录的 `runtime/inbox/<workspace_id>.json` 保存 Workspace 收件游标。Agent 文件位于 `runtime/workspaces/<workspace_id 的 SHA-256 十六进制>/`，对应的 `runtime/ready/` 文件使用同一 Workspace 前缀。待提交输入保存在 `pending-jobs/`，条目包含 Workspace。测试中的替换 Worker 使用专用目录并复制单 Workspace 的完整状态。


交接请求使用 Center 管理员 OIDC 会话，并通过同源请求提交 JSON。成功返回 HTTP 204。旧路由、节点状态或收件序号前置条件未满足时返回 HTTP 409。提交前保留旧状态副本，修正交接条件后可以重试。旧 Worker 已持久化但 Store 尚未确认的消息会由替换 Worker 核对后确认。
