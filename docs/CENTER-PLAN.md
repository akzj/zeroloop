# Center 重构：开发计划与验收记录

分支：`design/center-protocol`。基线：`5191b3f` 的旧三角色原型。目标和信任边界见 [Center 架构](CENTER-ARCHITECTURE.md)。本文件只把通过验收的步骤记为完成；每个阶段更新范围、结果和下一个可验证目标。不要把提议写成已实现。

| 阶段 | 可交付内容 | 通过条件 | 状态 |
|---|---|---|---|
| 0. 定界 | 设计、计划、独立分支，保留旧入口 | 工作区/索引已核对，旧说明仍适用 | 完成 |
| 1. 离线契约 | 有界 Channel；Executor 注册身份、唯一名字与撤销的 Store 接口及单进程 JSON 实现 | 入队不等对端；取消/关闭；并发同名只成功一次；重启保留状态；注销后同名新身份；变更与审计同批落盘 | 完成 |
| 统一事件与调度补查 | Store 内置事件总线，每个 Center 共享订阅，按 Center 分页补查 | 跨 Center 派发、断流恢复、权限隔离、重启和本地规模模拟 | 完成，见[事件协议](STORE-EVENTS.md) |
| 事件消费与运行观测 | Worker 收件箱、任务取消、节点事件、批量复查、JSON 日志、管理员状态与 CI 配置 | 重复请求、批次顺序、失效连接、跨进程日志、管理权限和集成测试 | 本地验收，见[运行与排障](OPERATIONS.md) |
| 管理员运行状态页 | WebUI 展示当前 Center、事件总线和 RPC 统计 | 管理入口按角色显示、断流提示、失败清除旧数据、恢复重新取样 | 本地验收，见[运行与排障](OPERATIONS.md) |
| 8. 故障恢复与调度成本 | Store 故障重试、节点分批复核、Worker 自动重连、任务等待与未知结果通知、健康探针和活跃索引 | 双 Center 中断恢复、未知与迟到结果分别送达、撤销与交接、历史规模基准 | 本地验收，见[运行与排障](OPERATIONS.md) |
| 2a. 调度契约 | 任务状态机、持久派发权、连接代次、同主机独立 Store、进程内事件提示 | 两个 Center 夹具用独立 Store 客户端；漏通知补查、换副本和重启不重派、撤销拒绝旧连接 | 完成 |
| 2b. 同主机持续运行 | Store 事件流、周期性补查、连接失联／回报期限 | 隔离事件流后普通 RPC 可补查、断连拒绝旧连接、期限重启后保留 | 完成 |
| 2c. 跨主机服务边界 | 独立服务 mTLS；按服务权限接入 Store，不开放本机管理协议 | 真实 mTLS 接线，无证书或错误角色不得接入；网络客户端不能修改管理态 | 完成 |
| 3a. 节点证书验证 | Worker / Executor 分角色身份、不可复用节点 ID 与公钥绑定、状态复查 | 有效 CA 证书也不能冒用其他节点/角色；撤销或登记不可用时拒绝 | 完成（组件） |
| 3b. 接入与授权 | 内外监听、WSS/JSON、OIDC、注册邀请/CSR、用户与 Agent 授权和撤销 | 并发兑换；用户/节点撤销拦截排队操作；有效 Executor 无法向 Agent 投递 | 完成（开发宿主） |
| 4. Worker 与受控执行 | Worker Agent 循环、模型夹具、签名与宿主机执行；CLI/Web UI 接线 | Center 不能伪造或篡改任务；目标不符或重放拒绝；使用固定本地任务验收 | 完成（开发宿主）；产品对话、落盘会话、`zeroloop-worker redeem` 邀请兑换 |
| 5. 密文、审批与预警 | 异步日志和任务内容保护、独立密钥审批、IP 策略、审计与告警 UI | 磁盘镜像没有可读历史；Center 无法代批；换公钥请求失败；预警误判不导致未认证外部人封禁合法节点 | 开发环境已接入独立 Key Service、Viewer 审批和 Vault Transit；生产拓扑未部署 |
| 5b. Agent 所有者查看执行详情 | 在 Tool calls 按需查看真实指令、输入及捕获的输出；所有者不需要逐任务人工审批 | 准确校验用户、Workspace、Agent 和任务归属；其他用户及错误范围不可读取；受信端解密，不把明文写入 Center 历史；缺失或未完成的输出有明确提示 | 支持运行中快照与最终输出。结果未知时显示最后一次有效快照 |
| 5c. 所有者控制任务 | 工具详情单独取消、Status 活跃和未知任务、停止并批量取消 | 排队任务不执行，执行中等待取消确认，保留加密输出，断线不重派，Worker 不可用时可操作已有任务 | 本地验收，见[运行控制](WORKER-INFERENCE.md#运行控制和断线恢复) |

升级任务控制功能时先发布 Store，再发布 Center、Worker 及 Executor。Center 内嵌的 WebUI 随 Center 发布。旧 Executor 缺少取消标记时按实际退出结果展示。新增字段为可选项，已有状态无需转换。写入新格式后回滚前需检查旧组件对新增字段的支持。

### 阶段 8 验收范围

- 私网 mTLS 测试停止 Store 至少 5 秒，两台 Center 继续响应存活检查，就绪检查在恢复后转为成功。保留 Worker 进程验证重连，再验证新任务、历史读取、撤销和交接。独立 Compose 测试通过。
- 虚拟时钟覆盖最长 120 秒的扫描故障和每批最长 200 毫秒的正常响应。5,000 个节点分 10 批、最多 4 批并发。模拟 5 个 Center 和 10,000 个浏览器订阅时，每轮共 5 次空闲待派发列表查询。
- 100 万条已完成任务下，开发机上一次空闲过期检查与一次待派发列表查询合计从约 86 毫秒降到约 0.1 微秒。该结果只反映无活跃任务的内存路径。下一步在混合读写负载下测量重建时间、快照提交延迟和锁等待，在 JSON + File 内优化读写与恢复，保持[业务接口和共享测试](strategy/README.md)独立。

每阶段使用隔离临时目录、端口与假身份；禁止接触生产、部署、重启或写入 `.zeroloop`。先针对变更跑契约、竞态/故障测试，再做全量回归；未验证的能力不得对外开放。安全验收以已失陷身份为测试前提，采用固定防御性断言，不创建自主入侵流程。

## 阶段 5b：所有者查看执行详情

- **授权**：使用登录身份和任务记录中的所有者、Workspace、Agent 做服务端判定，不信任前端提交的所有者或内容引用。所有者可直接查看自己的任务；非所有者例外访问与普通读取分离，本阶段不扩大现有人工审批能查看的对象范围。
- **交付**：先接入限定范围的执行详情接口及越权回归测试；随后接入受信内容查看端和独立 Key Service。内容授权必须绑定任务、具体对象（输入或日志）、接收端和有效期。Center 不获得主密钥或执行明文，也不使用开发版原样返还 `wrapped_key` 作为完成依据。
- **界面验收**：显式展开才加载；分别显示实际 Shell 脚本、任务参数和已捕获输出。对未运行、输出尚未到达、没有日志及内容不可用分开提示；现有捕获机制合并 stdout/stderr，不能误标为两个独立流。使用固定的无敏感信息任务验证端到端读取、不越权、不回显到聊天记录。

## 推进约定

- 在用户已批准的计划和分支内连续推进。阶段或切片通过验收后，更新本文件、发送进度与实际结果，然后进入下一项；**不把进度通知当作请求用户确认，不因发送通知而暂停。**
- 阶段失败先检查并修复，记录失败、修复与复测；只有遇到实际阻塞、需求互相冲突、或下一步超出授权时才停下说明，不以扩大权限、跳过安全验收或接触生产来解决阻塞。
- 每次续接先用实际分支、索引、工作区和测试证据核对下一个切片。保留用户改动；除非另有授权，不部署、不重启已有服务、不暂存、提交或推送。

## 开发记录

- 已核对 `main`、索引、未跟踪文件和当前基线；创建独立分支。现有 `zeroloop-worker connect` 仍是旧原型的执行器，不是本文新 Worker。
- 阶段 1 已实现 `internal/centerprotocol` 的有界出站队列、节点登记接口及 JSON 适配器（现分别位于 `internal/storeprotocol` 和 `internal/store`），尚未接入运行时或提供网络服务。该接口只保存节点身份状态，不做证书认证；审计记录随状态同批落盘，但还没有独立审计留存。
- 阶段 1 验收通过：`go test -race -count=5 ./internal/centerprotocol ./internal/store`、`go build ./...`、`go test ./...`、Web UI Node 回归（33/33）；检查了 Go 格式和新增文件的行尾空白。JSON 验收覆盖重开恢复、坏快照拒绝、写入失败不发布新状态。同一个 JSON 文件只能有一个拥有者，不能让多个 Center 直接打开它。

- 阶段 2a：`internal/store` 增加单次派发、幂等提交/结果、连接代次和结果未知；`internal/center/centerschedule` 增加写前核验、主动补查入口与有界进程内事件提示；`cmd/zeroloop-store` 通过私有 Unix socket 提供同主机开发服务。两套 Center 调度夹具用独立客户端经真实 socket 读写同一 Store，没有公网监听或执行器进程。
- 阶段 2a 定向验收通过：状态机和本地调度 5 轮竞态测试；加入 socket 服务后，相关 4 个包又通过 3 轮竞态测试。覆盖漏通知、并发争抢、排队后撤销、换连接、重开 Store、写入结果未知、跨节点回报拒绝及迟到结果幂等。
- 阶段 2b 的通知传输已由统一事件流取代。Center 保留派发期限清扫和连接围栏，超时任务进入结果未知。补查只唤醒可能有待派发任务的连接。
- 阶段 2c 首切片：`internal/centerservicetls` 用独立 CA、已登记的对端 URI 身份和服务端名称校验保护连接；已测试缺证书、错 CA、错身份、错服务名及拒绝明文客户端。它尚未接到 TCP 命令，也不替代应用授权。下一步把服务端身份和路由权限接到独立受限网络适配器，仍保留只走 Unix socket 的默认行为；之后进入阶段 3。

- 阶段 2c 验收通过。Store 使用可选的私网 mTLS 监听，网络调用方按角色授权。Center 批量补查时的身份须与证书匹配。

- 阶段 3a：节点证书验证要求独立登记的公钥、角色和域，已验签的同 CA 证书不能冒名；连接业务收发可检查当前状态，未知、撤销和过期拒绝。Executor 邀请独占名字，随机短时凭据只存摘要；CSR 使用标准库验证持钥。原子绑定首个公钥，外部签发候选通过独立 CA 和身份验证后，只返回同一份持久证书。竞态测试覆盖并发兑换／签发、重开重取、角色／公钥不符及撤销。签发仍是接口与本地 CA 夹具，没有绑定公网入口或真实签发服务。
- 阶段 3b 先落 Executor 的限型 WSS 路由：身份由 mTLS + 登记产生，消息只能是本节点任务的确认和结果，收发必须复查；只传不透明内容引用。随后处理 OIDC、管理入口与用户／Agent 权限，前述能力未验收前不开放生产调度。

- 阶段 3b WSS 切片：`internal/center/centerexecutor` 的受限 Executor 处理器通过本地真实 mTLS/WSS 夹具验证：只接已验证节点的任务确认和结果，返回显式应用 ACK；拒绝 `send_to`，撤销后断线。尚未接到 Center 进程，只传不透明内容引用，不分发脚本。
- 阶段 3b 授权切片：`internal/centerpolicy` 定义一次权威版本下的用户、Agent、Executor 权限交集；拒绝混用目标身份、任一方拒绝或登记不可用。之后接入 OIDC／显式委托、权威策略实现与派发和启动检查；没有把节点证书当作用户授权。

- 阶段 3b 派发授权：开发 JSON Store 按版本保存明确的三方策略，派发提交和实际写出前均复查。已用排队后撤销夹具验证无写出，且过期策略不能覆盖撤销；重开后恢复策略。相关包 3 轮竞态、全量构建／测试与 Web UI 33/33 均通过。策略写入未对外开放；下一切片为标准库以外的成熟 OIDC 客户端、隔离身份源夹具与独立的用户会话契约。

- 阶段 3b OIDC 与会话：固定 `go-oidc` v3.22.0，HTTPS 本地 IdP 验证 PKCE、nonce、受众、浏览器绑定与一次性 state。浏览器适配使用 Secure / HttpOnly / SameSite Cookie；重新登录替换旧会话，同源退出即时撤销。开发 Store 的私有 Unix socket 提供共享短时状态，两套客户端验证并发只消费一次并跨副本撤销；凭据不进磁盘快照，整个 Store 重启后需重新登录。该状态路由不开放在跨主机 dispatch 监听上。
- 截至该切片：`go test -race -count=3 -timeout=45s ./internal/center...`、全量 Go 构建和测试、Web UI Node 33/33 通过。阶段 3b 尚未完成：需把登录、邀请和已验证的 Executor WSS 接到新的 Center 宿主，统一配置与信任边界，用真实本地夹具验收；跨主机 Web 会话和启动前授权未接入。阶段 4–5 未实现。

- 阶段 3b 开发宿主：`zeroloop-center` 仅绑定两个独立的数值回环 TLS 地址。浏览器入口提供 OIDC 登录、退出与只读会话，Executor 入口要求 mTLS，只提供受限 WSS。通过真实回环 TLS 和独立 HTTP 客户端连接私有 Store socket 的宿主夹具；`go test -race -count=3 -timeout=30s ./cmd/zeroloop-center ./internal/center/centerexecutor ./internal/store/rpc` 通过。验证入口不混用、拒绝无证节点、已登记节点按策略领取不透明引用以及撤销后关闭连接。宿主夹具只验登录跳转；完整登录回调与双副本会话由 OIDC 组件夹具覆盖。没有部署或接入真实 IdP、Worker、脚本执行或公网。
- 下一切片：先以独立 HTTPS 夹具验收邀请兑换的传输契约，兑换和创建邀请分权，签发由独立适配器承担。兑换接口不挂到上述两个入口；后续接线须另行满足专用入口的权限和运维约束。

- 阶段 3b 注册兑换传输切片：独立 `centerenroll.Issuer.RedemptionHandler` 仅接受专用路径的 HTTPS `POST`，限制 JSON 请求体且不接受查询参数；不提供创建邀请、节点管理或直接签发。凭据仅在请求体，响应禁缓存；兑换拒绝统一返回，不泄露邀请、绑定或签发细节。真实回环 HTTPS 夹具验证转发头不能代替 TLS、无关路由和畸形/超限请求拒绝、CSR 持钥和登记身份匹配、签发故障不能换钥、同钥重试取回同一证书、撤销后拒绝。现有发行组件测试另覆盖并发签发和 Store 重开。注册、身份、Store 三包 3 轮竞态，全量 Go 构建/测试及 Web UI 33/33 通过。处理器未挂到 Center 的任何端口，未接真实签发服务；HTTPS 监听和管理员邀请入口仍未开放。

- 阶段 4 直连推理组件（先行）：`zeroloop-worker infer` 内置共享 Agent 引擎、Chat Completions/Responses 模型适配器及进程内 JSON 检查点，不启动 `zeroloop-inference`。真实回环 HTTPS 夹具验证两种协议直连、显式上游证书与凭据、拒绝 SDK 全局路由或请求头回退、同名 Agent 的跨工作区隔离和同工作区的跨 Agent 隔离、同一身份继续历史；另验证意外工具、超大响应、重定向、明文和未停驻都失败退出。定向 3 轮竞态、全量 Go 构建和测试、Web UI 33/33 通过。用法见 [Worker 直连模型](WORKER-INFERENCE.md)。旧入口保留，本地文本流未接 Center、真实模型、Web UI/CLI 产品路由、签名执行或远程 Shell；阶段 4 未完成。

- 命令职责拆分：`zeroloop-worker -config worker.json` 仅运行直连推理；移除 `infer` 子命令和模型 CLI flags，密钥仍仅按环境变量引用。旧 Hub `connect` 与 SSH `serve` 移至 `zeroloop-executor`，旧 `run` 移至 `zeroloop-task`，需要调整已有启动脚本和 SSH forced-command 入口，配置信息与线上任务协议不改。已验收 Worker 两种直连 TLS、配置与旧参数拒绝、拆出的 SSH forced-command/客户端入口、旧 Hub 回归；定向 3 轮竞态及三套依赖边界、全量 Go 构建/测试和 Web UI 通过。没有为旧 Worker 留执行兼容分支，不涉及现有部署改动；Executor 两个旧模式仍用其原有的参数，新 Center WSS 客户端未接入。

- 阶段 3b 专用 enroll 监听：`zeroloop-center` 增加第三个数值回环 TLS 地址，仅挂 `centerenroll.Issuer.RedemptionHandler`；开发用 `LocalCA` 签发适配器。宿主夹具验证 Web / Executor / Enrollment 三口不串路由；兑换只在 enroll 口成功。
- 阶段 3b 管理员邀请与策略：策略使用 `GET /v1/admin/policy` 按范围和游标 `after` 查询。单条规则通过 `POST /v1/admin/policy/grant` 或 `POST /v1/admin/policy/delegation` 创建或删除。Grant 支持原键更新。更新和删除提交当前规则版本 `expected`。Store 管理 RPC 只对可信 Unix 客户端和配置为 Center 角色的服务开放。
- Executor 派发授权由 Store 的 `PrepareDispatch` 在领取任务时校验。Center 通过 `zeroloop.executor` 推送完整任务，Executor 在启动截止时间内验签和执行。跨主机会话使用 `statewire.NetworkClient` 专用 HTTPS 共享短时会话。
- 阶段 3b 开发宿主验收：`go test ./cmd/zeroloop-center ./internal/center...` 通过。阶段 3b 表项标为完成（开发宿主）；生产 IdP、公网入口与完整管理 UI 仍不开放。
- Executor WebSocket 的执行顺序为补报已有结果、发送 `ready`、接收 `offer`、发送 `received`、执行、发送 `result` 并接收 `result_ack`。任务签名与防重放由 `internal/centertask` 提供。
- 阶段 5 组件夹具：`internal/centersecret` 落盘信封加密（换接收公钥失败）；`internal/keyservice` 独立审批与同钥重试（Center 无代批路径）；`centerpolicy.IPPolicy` 未知地址默认告警而非撤销。告警/审批 UI 与生产 Key Service 部署未做。
- 产品化推进（开发宿主范围）已完成：密封内容引用、会话落盘、审批 UI、Worker `redeem` CLI、告警 UI。Admin 一次性签发仍保留为开发路径。生产 IdP、公网拓扑、多副本 HA、独立 Key Service/Vault 未做；仍禁止接触生产。
- 旧部署拆除：删除 `docs/REMOTE-WORKER.md`、`docs/DISTRIBUTED.md`、`zeroloop-inference`、`zeroloop-task`、`internal/workerhub`、`internal/inference`；`zeroloop-executor` 通过 Center 接收 Shell Job，不再加载本地任务注册表。
- 拆除过渡宿主 `cmd/agent-cli`（含 apphost/webui/bashrunner/cliconfig）；不做会话或配置兼容。
- 单一接入模式：`zeroloop-worker` / `zeroloop-executor` 直接连 Center（无 `center` 子命令、无 stdin 本地推理旁路）。
- 产品 Web UI：仓库 `web/`（Vite + React + TypeScript），构建产物 embed 为 `internal/center/ui/dist`，由 Web TLS 口同域托管。未登录 `GET /` 与深链接回退到 `/auth/login`；登录后壳调用 `GET /v1/session`、`POST /auth/logout`；路由 `/app`、`/app/workspaces`、`/app/workspaces/:ws/agents/:agent`、`/app/status`、`/app/alerts`、`/app/admin`。开发可用 `-web-dir` 覆盖嵌入资源。agent-cli WebUI 不恢复。
- 对话竖切：Store 持久化 workspace/agent/message（owner 鉴权）；Web chat API；Unix chat/worker ops 不进跨主机 NetworkHandler。
- Worker 对话桥接：Center 第四口 Worker mTLS WSS；`ReplyHook` 转发 `user_turn` 并回写 assistant。`zeroloop-worker` 必填 `-url/-cert/-key/-ca/-config`，可选 `-state-dir` 落盘会话、`-sign-key` 签名任务；`TurnHandler` → `workeragent.Session.Turn`；Hub 回合超时 60s。
- Admin RBAC：配置 `admins`（issuer/id）闸门所有 `/v1/admin/*`；非管理员 403。开发登记 `POST /v1/admin/workers` 签发叶并 `RegisterWorker` + `BindWorkerSignKey`，返回 `certificate_pem` / `key_pem` / `sign_key_pem`；`POST /v1/admin/worker/invites` 走 `InviteWorker`；Executor 邀请与 `replace-policy`、in-process `keysvc` submit/approve 同属 admin。节点口可配 `ip_rules`（reject 返回 403；默认空规则不拒绝）。
- Jobs 只读 Web：`GET /v1/jobs` 支持 Workspace、Agent、Executor 筛选及 `after` 分页，`GET /v1/jobs/{id}`（owner 会话匹配）；SPA Jobs 页。Executor mTLS `GET /v1/workers/{id}/sign-pub` 取 Worker 签名公钥 PEM。Executor 可选 `-replay-file` 持久重放守卫。
- Worker 通过 Center `POST /v1/jobs` 提交签名信封和加密输入。Store 原子写入任务，Center 沿 Executor WebSocket 推送信封和密文。
- `content_ref` 为加密输入的引用，Worker 的任务签名绑定此引用与密文。Executor 验签、解封后执行，通过 `PUT /v1/jobs/{id}/logs` 上传密封日志，并在 WebSocket 上回报退出码和日志引用。
- 旧版审批 UI（现已移除）：`centerkeysvc` 持久化到 Store 同目录 `keysvc.json`；`Pending`/`RetryRelease`；Web `GET /v1/admin/keysvc/pending`、`POST …/approve`、`POST …/retry`（admin 闸门）。Submit 要求对应密封日志对象存在；Approve 发放 Store 中密封信封的 `wrapped_key`（不 `Open` 明文）。Admin SPA 队列展示 ticket/job/node/recipient 指纹与 Approve；响应无明文日志。仍为进程内 stand-in，非独立 Key Service / Vault。
- Worker 邀请兑换 CLI：`zeroloop-worker redeem -enroll-url -ca -invite-id -token -out-dir` 生成 TLS 密钥/CSR 与 Ed25519 签名密钥，`POST` Enrollment `WorkerRedemptionPath`，落盘 `certificate.pem`/`key.pem`/`sign-key.pem`；同邀请换钥拒绝。Admin 一次性签发仍可用。
- 告警 UI：`internal/center/centeralert` 持久化 `alerts.json`；IP 中间件对 reject/suspend 记账，有规则时对 unknown 记 alert，绝不因 IP 自动撤销；`GET /v1/admin/alerts` + SPA `/app/alerts`。suspend 仅记录，派发围栏仍走显式撤销。

- 事件化开发版本已替换同步对话桥接。Web 持久接收后返回 202，Center 和 Worker 使用消息 ID 关联邮箱写入 ACK。Center 的聊天和待投递目录以及 Worker 每个 Agent 的运行状态都使用 JSON。Worker 按 Agent 独立调度并释放等待中的 goroutine 和运行记录。开发环境从空数据目录启动，旧回合协议和单文件 Agent 数据不迁移。

- Shell 在 Executor 宿主机以服务账号运行，工作目录由 `-shell-dir` 决定。任务保留启动授权、进程组取消和输出回报。

- 开发版任务加密已统一到 Key Service 和 Vault Transit。脚本、任务名、运行中快照与最终输出按对象封装。Worker 的签名和 Executor 的本地验签继续独立运行，Viewer 查看与审批限于最终输出。

## 用量、长任务与用户服务的验证范围

1. [用量统计](WORKER-INFERENCE.md#用量与预算) 已通过模拟响应、重复上报和加密记录重启测试。
2. [执行超时和租约](OPERATIONS.md#执行超时租约与升级) 已验证签名绑定、过期围栏、取消标志和结果未知状态。
3. Workspace 与 Agent 预算已验证跨日、重启、手动恢复、并发和任务上限。
4. 快速回归与显式启用的长回归已分离。本轮未执行真实模型、千轮、长任务或压力测试。
5. [用户服务](EXECUTOR-JOIN.md#可选的用户服务) 已验证模拟命令、文件锁、退出宽限期和 Linux、macOS 双架构编译。实际主机安装及登录启动仍待验收。
