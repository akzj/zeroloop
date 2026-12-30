# 运行与排障

## 存活与就绪

在 Center Web 监听上使用 GET 或 HEAD。两个探针无需登录，响应无正文，禁止缓存。

| 路径 | 判定 | 用途 |
| --- | --- | --- |
| `/livez` | Web 监听可处理请求时返回 200 | 判断 Center 进程是否能响应 |
| `/readyz` | 1 秒内 Store 通过当前状态检查返回 200，否则返回 503 | 判断当前副本能否访问权威状态 |

单独断开事件流时，普通 RPC 仍能完成补查，就绪探针可以继续返回 200。就绪检查不写盘，也不测试 IdP、Viewer 或模型服务。不要因 Store 故障循环重启 Center。

遇到 `sweep.unavailable`，先查 Store 监听、证书配置和磁盘错误。过期扫描会退避重试，恢复后记录 `sweep.recovered`。若 Store 在文件替换后无法确认落盘，先核实存储状态并重新打开 Store。Store 重启会清除内存登录会话，浏览器需重新登录。Worker 保留本地 Engine，连接断开会自动重连，明确拒绝准入时退出。

## 从状态接口判断影响范围

管理员登录后，从顶部 **Status** 打开 `/app/status`。页面默认每次请求结束 10 秒后再刷新。取消勾选 **Every 10s** 可暂停定时刷新，点击 **Refresh** 可立即取样。页面隐藏时停止请求，返回时重新读取。读取失败会清除旧快照，避免把历史数据当成当前状态。

先看 Center 标识和事件流连接，再看 Store 的丢弃次数。RPC 表按错误数、调用次数降序排列，平均耗时取累计微秒数除以调用次数，再换算为毫秒。若负载均衡将两次请求发送到不同副本，Center 与 RPC 统计不能直接相减。

使用 Center 管理员的 OIDC 会话访问 `GET /v1/admin/status`。响应为禁止缓存的 JSON。未登录返回 401，普通用户返回 403，管理员会话通过后若总线统计不可读，仍返回 200 和本地指标，`event_bus` 为 `null`。无法验证管理员会话时拒绝访问，页面清除旧数据。

| 字段 | 范围与读法 |
| --- | --- |
| `center_id` | 响应请求的 Center 配置标识。 |
| `center` | 当前副本的 `stream_online`、累计建流次数 `stream_connections` 和接收提示数 `events_received`。当前订阅数分为 `executor_connections`、`worker_relays`、`chat_streams`、`active_dispatches`。同一节点的新旧连接可能短暂重叠。 |
| `node_checks` | 当前副本完成的批次 `batches`、含重试的最慢批次微秒数 `max_us`，以及因身份无效或查证失败关闭的连接数 `invalid_disconnects` 和 `unavailable_disconnects`。 |
| `store_rpc` | 当前 Center 的 Store 客户端按操作累计 `calls`、`errors`、`not_found`、`total_us`、`max_us`。空收件箱等未找到结果单独计数。查询本接口也会增加 `event-stats` 调用次数。 |
| `event_bus` | Store 进程的发布次数 `published`、按订阅计的丢弃次数 `dropped`、当前订阅数 `subscribers`。多个 Center 看到同一组 Store 计数。 |

计数随对应进程重启清零。排查时固定访问同一副本，对比两次采样。若建流次数持续上升，先查 Center 的 `store.stream` 日志。若丢弃增多，检查消费速度和 RPC 耗时。若多个节点同时掉线，检查 `node-bindings` 的错误数、耗时与 Store 版本。详见[补查周期和升级顺序](STORE-EVENTS.md)。

## 追踪一条任务

Center、Store、Worker 和 Executor 使用标准库 slog 向标准错误输出 JSON，按 `service` 和 `msg` 检索。保留各副本日志，避免只看到提交或执行的一端。

1. 从 `chat.accepted` 取得 `message_id`。用工作区和 `inbox.acknowledged` 的批首 ID、水位核对投递。批次可以包含多条消息。
2. 查看 Worker 的 `tool.executed` 和 Center 的 `job.submitted`，用 `source_event_id` 及 `job_id` 关联。模型调用 `model.response` 记录工作区、Agent、耗时和可用的 token 用量。
3. 按 `job_id` 找到 `job.dispatched`，用同一个 `dispatch_id` 核对 `job.started`、`job.executed` 和 `job.result_saved`。Store 持久化取消请求后记录 `job.cancel_requested`，排队任务直接记录 `job.cancelled`。已派发任务查看 Center 的 `job.cancel_sent`，随后检查 `job.result_saved` 或断线补报 `job.result_recovered` 中的 `cancelled`。失联或超期时查看 `job.result_unknown` 的 `deadline_passed` 字段，保留原任务等候核实，禁止自动重跑。组合操作查看 `agent.stop_and_cancel` 的停止和批量取消确认字段。最终状态以 Store 为准。

关联日志仅记录标识和运行信息。不要添加对话正文、命令、执行输出、凭据或密钥。日志访问权限由部署方控制。

## 持续集成

[CI 工作流](../.github/workflows/ci.yml) 在 main 推送、拉取请求或手动运行时分别检查 Go、前端与集成环境。前端从锁文件安装并比对内嵌构建产物。集成任务运行[私网 mTLS 与独立 Compose 测试](../deploy/dev/README.md)。

本地运行 `go test -count=1 -v ./internal/center ./internal/centeridentity -run 'TestEventHubScale|TestMonitorScale'`。身份复查测试模拟单个 Center 的 5,000 个不同节点，每轮 10 次批量调用。事件分发测试另行模拟多副本和浏览器订阅。两者都不包含真实公网、TLS 握手与 Store 持久化成本。

`go test ./internal/store -run '^$' -bench BenchmarkIdleHistory -benchmem` 分别生成 1 万、10 万和 100 万条已完成任务。每次计时执行一次过期扫描和一次待派发列表查询。该测试只衡量无活跃任务的内存查询，排除建表、索引重建、RPC 和磁盘写入。全量 JSON 提交的成本仍随历史增长。

`TestSweepRecovery` 使用 Go 虚拟时钟模拟 5、30、120 秒不可用。`TestMonitorScaleLatency` 模拟 20、100、200 毫秒单批延迟。私网端到端测试另行停止真实 Store 至少 5 秒，检查两个 Center 的探针、Worker 重连与恢复后的新任务。

## 执行超时、租约与升级

先升级 Store、Center，再升级 Executor，最后升级 Worker。旧 Center 可能拒绝新增帧，旧 Executor 无法验证带超时字段的签名。备份 Store 时保留状态文件、Workspace 聊天目录和对应的 `.usage` 目录。用量明细按请求追加，目前没有自动清理，需关注磁盘空间和文件数。

`exec_command.timeout_sec` 默认 600 秒，范围 1–7200 秒。该值由 Worker 签名。Executor 的 `-max-job-timeout` 默认 2 小时，超出本地限制的命令拒绝执行。旧版未指定超时的签名保留原先的 120 秒执行限制和 5 分钟回报期限。

Center 与 Executor 协商 `zeroloop.executor.parallel.v3` 时，单连接支持 8 个命令和独立的 8 个文件操作。只有命令计入 Workspace 的 MaxJobs。文件类型由 Worker 签名，Executor 解密后校验文件请求，禁止普通命令借用文件槽。旧协议仍共享容量，`parallel.v2` 为 8 个，`parallel.v1` 为 4 个，串行协议为 1 个。每个任务按 Job ID 与 Dispatch ID 独立处理取消、心跳和结果确认。连接轮换前等待所有在途结果确认。

新版 Worker 请求即时投递。Store 在提交时原子检查可用容量，满载时返回 HTTP 429 和 `X-Zeroloop-Dispatch: busy`，离线时返回 HTTP 424。两种情况均未接收新命令，由 Agent 决定后续安排。已接收的任务继续按原 ID 核对。断线期间仍未派发且签名过期的任务由 Store 扫描取消，禁止续签重放。

新任务派发后租约为 60 秒。执行期间每 15 秒发送心跳，只有当前连接和当前派发可续租，最晚到允许启动的最后时间加执行超时再加 60 秒。进程超时和正常退出码 124 分开记录。无法确认的任务显示结果未知，保留最后有效快照，不自动重跑。安装用户服务见 [Executor 接入](EXECUTOR-JOIN.md#可选的用户服务)。

本地短回归使用 `scripts/reliability.sh`，覆盖模拟计费、虚拟时钟恢复、任务租约和结果补交。长回归要求显式传入 long 且设置 ZEROLOOP_LONG_EVAL=1，默认不执行。
