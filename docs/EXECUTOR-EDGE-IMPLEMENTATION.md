# Executor 边缘加密开发与上线计划

## 组件改动

1. 独立签发服务管理节点邀请、TLS 证书、节点吊销和 HPKE 声明。Center 移除 Enrollment CA 私钥配置及内建节点邀请接口。Center 管理页转到独立签发服务，注册入口保持地址并改为 TCP 透传。
2. Center 支持历史 Transit 信封和新 HPKE 信封。Worker 签署完整的新输入信封摘要。Executor 和 Worker 保留加密待发记录以应对重试，Worker 重用已登记过的信封，Executor 重用同一份最终输出密文。
3. Executor WebSocket v2 在接收新任务前补报已执行的 Dispatch。保留会话隔离、确认和 Store 的幂等完成规则。已经确认的报告可安全重试。不可调和的冲突保留为 `.conflict`，供运维检查。
4. Key Service 接受来自独立签发服务的审批中继身份，仅开放申请与领取。Viewer 和 Worker 保持单独的服务凭据。新密钥配置使用 Key Service 私有目录中的版本化 X25519 私钥。历史读取继续使用 Vault Transit。

## 部署和轮换

- 签发服务配置独立的 `Directory`、`Socket`、`Admin`、`Redemption`、CA 和绑定签名私钥。为管理主机设置独立 DNS、TLS 和 OIDC 回调。Center 只配置 `enrollment_socket`、`enrollment_upstream` 和 `enrollment_admin_origin`，并保留节点 CA 公钥。Center 可访问签发服务的转发和只读注册接口。CA 与管理私钥和状态目录仅挂载给签发服务信任域。
- Executor 首次启动前将邀请 Token 通过 stdin 交给 `zeroloop-executor redeem -enroll-url URL -ca ENROLLMENT_SERVER_CA -invite-id ID -out-dir DIR`。部署 `-binding-root`、`-hpke-key`、`-outbox` 和独立的 Worker 验签配置。运行使用 Center 的服务端 CA。首次注册使用能独立验证签发服务的 TLS 信任配置。
- Worker 启用任务工具时提供 `-binding-root`，沿用 `-key-service-socket` 和 Worker 服务凭据。Key Service 配置 `EdgeKeyDir` 和 `EnrollmentSocket`，并为签发服务提供 role 为 `authority` 的凭据。
- 轮换 Executor 输入密钥时，停旧进程，把当前 `.key` 移到同一私有目录中的保留文件，再启动进程自动生成和登记新公钥。Key Service 输出密钥可以用 `zeroloop-executor hpke-keygen PRIVATE_KEY_FILE` 在受信机器生成，先为 Key Service 加载新旧密钥，再在独立管理页发布新公钥。用版本和任务保留期限决定旧密钥何时归档或销毁。
- 密钥、TLS 证书和状态保留策略独立制定。开发签发器保持 24 小时节点证书期限，当前版本没有自动续签。运维可通过下述离线命令为同一已登记 TLS 公钥重签证书。

## 撤销生效与路由同步

Enrollment 的 JSON 节点注册表是撤销依据。Center 在接入和使用节点连接时校验节点，空闲连接也定期复查。边缘模式下 Key Service 在 Worker 读取和 Executor 审批操作中核验相关节点状态。目录不可用时拒绝这些节点操作。Workspace 所有者仍可读取任务历史。

Enrollment 在独立的 `registry.json` 中提交注册与撤销。Center 通过 Enrollment 的 Unix socket 或私网 mTLS 查询 `GET /internal/v1/node-routes`，在启动时和运行期间同步到自己的 Store。Enrollment 配置无需 Center Store socket。

路由接口 `GET /internal/v1/node-routes?after=<sequence>` 按序号返回最多 64 个节点的最新路由。撤销记录保留在目录中，节点再次变化时使用新序号。Center 每五秒拉取变更，逐条调用 Store 的 `apply-node-route`。Store 按节点持久化已应用序号并检查重复内容。冲突节点单独重试，其他节点继续同步。Center 重启后从零分页重放，已有记录幂等处理。实时身份校验继续使用 Enrollment 的节点绑定接口。

## 升级已有部署

开发环境中的 Store 和 Enrollment JSON 格式已升级为版本 2。请使用新的状态目录并一同启动新版 Enrollment、Store、Center 和 Worker。需要保留旧状态时先备份，并在切换前用旧版工具离线导出所需数据。

从仍使用 `nodes.json` 的版本升级时，安排一次停机切换。路由快照格式、Store 写入接口和边缘任务提交协议需要各组件一起升级。

1. 暂停新任务，排空已派发任务。停止 Center、Worker、Executor、Viewer、Enrollment、Key Service 和 Store，再备份 Enrollment 各状态文件、Store、Key Service 和 Worker 状态目录。保留 OIDC 和 Vault 配置以及现有密钥。
2. 在 Enrollment 停止期间导入节点注册表。目的目录使用当前 Enrollment 配置中的 `Directory`，导入命令创建独立的 `registry.json`。保留原 `nodes.json` 作为备份。现有节点 CA、信任域和节点私钥继续可信时，现有节点证书可以继续使用。

   ```sh
   zeroloop-enrollment -config "$ENROLLMENT_CONFIG" -import-registry "$BACKUP_NODES_JSON"
   ```

3. 从 Key Service 配置删除 `Workspaces`。确认 Store 已保存需保留的 Workspace 与所有者。跨主机部署中，为 Store 的 mTLS 对端显式配置 `center`、`key-service` 或 `dispatch` 角色。 [配置与角色表](CENTER-ARCHITECTURE.md#内部服务跨主机部署)
4. 启动 Store、Notify、Enrollment、Key Service、Viewer 和 Center。确认 Center 已同步节点路由，再恢复 Worker、Executor 和新任务。验证现有任务历史、节点重连、新任务及审批。
5. 如需回滚，在恢复业务写入前停服务并恢复切换前的状态备份与配置，再启动旧版。切换后已有新任务时，先排空并保留新状态，避免旧版无法读取仅由新版 Store 记录的任务。

## 切换和回滚

暂停派发并排空任务，备份原 Store、Key Service 状态、Vault 和证书材料。为独立签发域建立新节点 CA，重新签发运行凭据并更新可信根。使用 `zeroloop-enrollment -config FILE -import-registry BACKUP_STORE_JSON` 从经过核验的离线 Store 备份导入节点绑定。导入目标 `registry.json` 必须不存在。离线导入保留已绑定的节点 ID、吊销状态和公钥绑定，旧邀请失效。已有 `nodes.json` 的部署也可用同一命令离线导入该文件。用 `zeroloop-enrollment -config FILE -issue-csr CSR.pem -role executor -node NODE_ID` 重签现有节点证书。Worker 使用 `-role worker`。重签要求 CSR 与导入的节点 TLS 公钥一致，并将 PEM 写到 stdout。签发私钥和迁移命令在独立签发环境内操作。离线重签只用于已有私钥仍受信的节点。如果旧 Center 曾生成或能读取节点私钥，使用新身份重新注册，并更新相应的工作区配置与执行授权。保留归档中的 Vault Transit 密钥和 Key Service Job 绑定。新服务启用前验证输出公钥已发布且匹配 Key Service 私钥。

开发环境使用全新 Compose 项目和状态目录。生产切换后若要回滚调度，先排空新格式在途任务，并保留可读取 HPKE 信封的 Key Service。新旧信封可以在同一 Store 中长期共存。

## 验收

- `go test ./...`，为签发、Center、Executor、Key Service、Worker 路径运行 `go test -race`，用 `npm run build:center` 更新嵌入页面。
- 用 `python3 deploy/dev/network_e2e.py --dex /path/to/dex` 验证私网接口权限、OIDC 邀请、透传注册、任务派发、Viewer 读取、审批、服务故障恢复、节点撤销和双 Worker 交接。
- 覆盖签名篡改、不同主体、过期和版本回退。覆盖跨 Job 或用途的信封拒绝、断连后同一结果重试，以及历史 Transit 可读。用 5,000 个模拟节点验证公钥查询和缓存。
