# Store 业务事件协议与恢复

Store 保存权威业务状态，并在提交成功后发布变化提示。每个 Center 共用一条订阅，在进程内唤醒对应的 Executor 调度器、Worker 投递循环、运行中任务和 WebUI 会话。调用方从 Store 重新读取数据，读取、认领和执行各自遵守原有权限检查。

## 事件契约

`internal/event` 定义 `Publisher.Publish(Event)` 和 `Subscriber.Subscribe(context.Context)`。内存总线为每个订阅提供 256 个缓冲位置。发布路径只做本地非阻塞投递，不执行网络 I/O。缓冲区满时丢弃该订阅的本次投递，`Bus.Dropped()` 统计进程生命周期内的丢弃次数。取消订阅上下文会注销并关闭通道。

| type | 作用域字段 | 提交条件与消费行为 |
| --- | --- | --- |
| `chat.message.created` | workspace_id、agent_id | 消息追加成功，按游标读取新消息 |
| `chat.receipt.updated` | workspace_id | 收件水位推进，唤醒工作区内的会话 |
| `tool.call.updated` | workspace_id、agent_id | 工具调用开始或结束，读取工具快照 |
| `job.available` | workspace_id、agent_id、executor_id、job_id | 首次提交 Pending 任务，唤醒本地目标连接 |
| `job.state.changed` | 同上 | 创建、认领、确认、取消请求、结果未知或完成，刷新会话 |
| `job.output.updated` | 同上 | 可见输出字节数增加，刷新工具进度 |
| `inbox.available` | workspace_id、可选 worker_id | 用户消息、Agent 间消息、带来源的任务结果未知、完成或取消、工作区交接，唤醒收件箱读取 |
| `job.cancel.requested` | workspace_id、agent_id、executor_id、job_id | 首次提交取消请求，按任务 ID 唤醒执行连接 |
| `node.state.changed` | executor_id 或 worker_id | Enrollment 完成注册或撤销，按角色与节点 ID 复查连接 |

同一任务首次提交会产生可派发和状态变化两类提示。批量过期、连接被取代和撤销按受影响的任务产生状态变化。临时事件只存在于本次操作内，提交失败、幂等重试和无变化操作不产生新事件。收到响应与收到提示的先后顺序没有保证。

事件只含类型和必要标识。禁止传入正文、指令、工具参数、输出、凭据、密钥或密钥信封。允许重复、乱序、丢失和合并。没有投递确认或历史回放，消费者不能据此推断执行成功，也不能用于审计。Worker 的运行时状态继续由原有来源提供。

## 连接生命周期

`GET /v1/events` 使用 Store 已有的私有 Unix Socket 或 mTLS 监听。远程仅限 `center` 角色。没有对外发布入口。本地 Runtime Socket 依赖文件系统和挂载隔离，持有该 Socket 即拥有本地运行接口权限。

响应为 `application/x-ndjson`。服务端完成注册后先刷新一个空行，此后每行一个 JSON 事件，每 5 秒以空行发送心跳。例如：

```json
{"type":"job.available","workspace_id":"ws","agent_id":"agent","executor_id":"edge","job_id":"job"}
```

Center 单独管理流的超时。12 秒无数据时断开并重连，重试采用指数退避和随机抖动，上限 10 秒。正常 RPC 保留原超时。每次断开或重新就绪，Center 立即触发任务补查和会话核对。流断开时普通 RPC 仍可工作。Store 整体不可用时无法完成权威校验，拒绝派发。

## 消费与恢复

**任务派发**。连接建立、上一任务结束及收到匹配提示时，调度器调用 `PrepareDispatch`。Store 根据当前 Session、权限和任务状态决定能否认领。旧连接即使被唤醒也无法通过代次校验。派发后失联的任务按原规则进入结果未知，不能通过补查重新发放。

每个 Center 在线每 5 秒补查一次，事件流离线每秒一次。`POST /v1/list-ready-executors` 请求包含 `center_id` 与可选的 `after`，远程 Center ID 必须匹配证书身份。结果 `ids` 为当前 Center 有效连接中存在待派发任务的 Executor ID，去重、按字典序排列，每页最多 512 个。将非空 `next` 作为下一页的排他游标。分页期间的变化由下一轮重新核对。候选列表不承担授权，连接身份复查和运行中取消检查保持独立。

JSON Store 在启动时从快照重建按 Executor 分组的活跃任务索引，包含 pending、claimed 和 accepted。每次持久化成功后在同一把锁内更新索引。补查、认领、过期扫描和旧连接清理只考虑活跃任务，最终判断仍读取当前任务与会话。索引不依赖事件投递。

**Worker 等待任务**。Worker 首次调用 `read_job` 立即读取，后续请求带上已见状态、输出字节数和取消标记，单次等待最多 1500 毫秒。Center 先注册本地任务订阅再读取。未变化的活跃任务等待状态或输出提示、事件流切换或超时。等待后重新核验节点身份、来源事件和工作区权限，再读取当前任务。请求结束释放订阅。该机制复用已有 Worker HTTPS 接口。

**会话更新**。浏览器通过原有 SSE 接口接收消息和工具快照。Center 先登记本地订阅再读首屏，按所有者、消息位置、送达水位和工具版本增量读取。在线空闲 30 秒补查，离线每秒补查。每 6 秒复核登录状态并发送心跳。消息可以补读，工具中间状态可能合并，重连恢复最新快照。详见 [Center 架构](CENTER-ARCHITECTURE.md#webui-聊天实时更新)。

**Worker 收件箱**。连接建立后先订阅再调用 `NextInbox`，连续处理到收件箱为空。已分配的工作区定向唤醒，未分配的工作区唤醒各 Center 上的在线 Worker，由 Store 原子确定归属。收到 Worker 确认后再推进水位。空闲在线每 5 秒、断流时每秒补查，断流及恢复立即核对。交接期间旧任务的提示可能发往原 Worker，新 Worker 通过交接提示或补查发现结果。提示不改变归属。

**结果未知**。有来源事件的任务因断连、连接代次变化、撤销或超时进入 `result_unknown` 时，Store 为 Worker 持久收件箱准备 `job_result_unknown`，ID 为 `job_unknown:<id>`，不含退出码。标记在任务提交前写入，读取时核对已提交状态。迟到的原派发结果覆盖未知状态之前，先将待投递的未知通知写入工作区。最终 `job_finished` 使用独立 ID `job:<id>`，两个阶段分别去重，确认水位控制重投。丢失唤醒只会推迟补查。未知任务不得自动再次执行。

**取消任务**。派发后先监听任务 ID，再立即检查一次 Store，覆盖派发与订阅之间的取消请求。提示到达、断流、恢复及每 2 秒触发复查。仅在当前派发确认取消后写出一次取消帧，随后等待结果。未派发任务由 Store 直接取消。

**连接身份**。每个 Center 每秒对当前 Worker 和 Executor 去重，分批调用 `POST /v1/node-bindings`。每批 1 至 512 项，按输入顺序返回。节点变化触发额外定向复查。最多同时检查 4 批，每批发出请求时独立计时，单次最多 1 秒。查询出错时等待 100 毫秒重试一次，明确拒绝或返回不完整时直接关闭对应连接。重试后仍无法核实也关闭连接。核对角色、节点 ID、启用状态、证书公钥哈希及有效期。任务收发仍单独实时校验。远程批查和 `POST /v1/event-stats` 仅向 Center 服务开放。

## 部署和验收

已有数据无需清库。工作区 JSON 新增可选的 `unknown_job_events` 去重记录。先升级 Store，再更新所有 Center，最后更新 Worker，以免旧 Center 拒绝新增的等待字段。回滚前保留一致的数据备份并验证旧版能读取工作区。旧 Store 缺少批查接口，新 Center 无法保持节点连接。运行时检查见[运行与排障](OPERATIONS.md)。移除旧通知服务、挂载、出站配置和专用证书。旧 Center 配置中的 `notify_socket`、`notify_network_config` 及 Store 的两项通知启动参数均需删除。切换时原有内存会话随 Store 重启失效，用户需重新登录。

- `go test -race ./internal/...` 覆盖并发投递、提交失败、分页、重复提示、断开与恢复。单独切断订阅的测试使用真实 Unix Socket，普通 RPC 在同一监听上继续运行。
- `go test -count=1 -v ./internal/center -run TestEventHubScale` 模拟 5 个 Center、5,000 个 Executor 和 10,000 个标签页。输出本地分发速率、平均耗时、堆内存差值及模拟空闲补查次数。此测试不计入 TLS、持久化、浏览器及网络成本。
- [私网与 Compose 测试](../deploy/dev/README.md) 验证跨 Center 派发、九类事件、权限隔离、SSE 恢复和 Store 重启。替换持久化或事件实现时，应继续使用同一组协议测试。
