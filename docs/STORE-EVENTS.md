# Store 业务事件协议与恢复

Store 保存权威业务状态，并在提交成功后发布变化提示。每个 Center 共用一条订阅，在进程内唤醒对应的 Executor 调度器和 WebUI 会话。调用方从 Store 重新读取数据，读取、认领和执行各自遵守原有权限检查。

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

同一任务首次提交会产生可派发和状态变化两类提示。批量过期、连接被取代和撤销按受影响的任务产生状态变化。临时事件只存在于本次操作内，提交失败、幂等重试和无变化操作不产生新事件。收到响应与收到提示的先后顺序没有保证。

事件只含类型和必要标识。禁止传入正文、指令、工具参数、输出、凭据、密钥或密钥信封。允许重复、乱序、丢失和合并。没有投递确认或历史回放，消费者不能据此推断执行成功，也不能用于审计。Worker 的运行时状态继续由原有来源提供。

## 连接生命周期

`GET /v1/events` 使用 Store 已有的私有 Unix Socket 或 mTLS 监听。远程仅限 `center` 角色。没有对外发布入口。本地 Runtime Socket 依赖文件系统和挂载隔离，持有该 Socket 即拥有本地运行接口权限。

响应为 `application/x-ndjson`。服务端完成注册后先刷新一个空行，此后每行一个 JSON 事件，每 5 秒以空行发送心跳。例如：

```json
{"type":"job.available","workspace_id":"ws","agent_id":"agent","executor_id":"edge","job_id":"job"}
```

Center 单独管理流的超时。12 秒无数据时断开并重连，重试采用指数退避和随机抖动，上限 10 秒。正常 RPC 保留原超时。每次断开或重新就绪，Center 立即触发任务补查和会话核对。流断开时普通 RPC 仍可工作。Store 整体不可用时无法完成权威校验，拒绝派发。

## 两条恢复路径

**任务派发**。连接建立、上一任务结束及收到匹配提示时，调度器调用 `PrepareDispatch`。Store 根据当前 Session、权限和任务状态决定能否认领。旧连接即使被唤醒也无法通过代次校验。派发后失联的任务按原规则进入结果未知，不能通过补查重新发放。

每个 Center 在线每 5 秒补查一次，事件流离线每秒一次。`POST /v1/list-ready-executors` 请求包含 `center_id` 与可选的 `after`，远程 Center ID 必须匹配证书身份。结果 `ids` 为当前 Center 有效连接中存在待派发任务的 Executor ID，去重、按字典序排列，每页最多 512 个。将非空 `next` 作为下一页的排他游标。分页期间的变化由下一轮重新核对。候选列表不承担授权，连接身份复查和运行中取消检查保持独立。

**会话更新**。浏览器通过原有 SSE 接口接收消息和工具快照。Center 先登记本地订阅再读首屏，按所有者、消息位置、送达水位和工具版本增量读取。在线空闲 30 秒补查，离线每秒补查。每 6 秒复核登录状态并发送心跳。消息可以补读，工具中间状态可能合并，重连恢复最新快照。详见 [Center 架构](CENTER-ARCHITECTURE.md#webui-聊天实时更新)。

## 部署和验收

本次切换不改变 JSON 数据格式，无需清库。协调更新 Store 和 Center，先部署新 Store 再启动新 Center。移除旧通知服务、挂载、出站配置和专用证书。旧 Center 配置中的 `notify_socket`、`notify_network_config` 及 Store 的两项通知启动参数均需删除。切换时原有内存会话随 Store 重启失效，用户需重新登录。回滚时一起恢复原服务版本和配套配置。

- `go test -race ./internal/...` 覆盖并发投递、提交失败、分页、重复提示、断开与恢复。单独切断订阅的测试使用真实 Unix Socket，普通 RPC 在同一监听上继续运行。
- `go test -count=1 -v ./internal/center -run TestEventHubScale` 模拟 5 个 Center、5,000 个 Executor 和 10,000 个标签页。输出本地分发速率、平均耗时、堆内存差值及模拟空闲补查次数。此测试不计入 TLS、持久化、浏览器及网络成本。
- [私网与 Compose 测试](../deploy/dev/README.md) 验证跨 Center 派发、六类事件、权限隔离、SSE 恢复和 Store 重启。替换持久化或事件实现时，应继续使用同一组协议测试。
