# Executor 边缘加密开发与上线计划

## 组件改动

1. 独立签发服务管理节点邀请、TLS 证书、节点吊销和 HPKE 声明。Center 移除 Enrollment CA 私钥配置及内建节点邀请接口。Center 管理页转到独立签发服务，注册入口保持地址并改为 TCP 透传。
2. Center 支持历史 Transit 信封和新 HPKE 信封。Worker 签署完整的新输入信封摘要。Executor 和 Worker 保留加密待发记录以应对重试，Worker 重用已登记过的信封，Executor 重用同一份最终输出密文。
3. Executor 使用 `zeroloop.executor` WebSocket 子协议。推送前由 Store 原子检查权限、取消、当前节点状态与会话，一次领取任务、持久化启动截止时间并返回签名信封和密文。Executor 本地验签、校验密文、防重放并执行。Center 发送运行中取消通知，Executor 回报结果。Executor 在接收新任务前补报已执行的 Dispatch，并共用 Store 的幂等完成规则。已经确认的报告可安全重试。不可调和的冲突保留为 `.conflict`，供运维检查。
4. Key Service 接受来自独立签发服务的审批中继身份，仅开放申请与领取。Viewer 和 Worker 保持单独的服务凭据。新密钥配置使用 Key Service 私有目录中的版本化 X25519 私钥。历史读取继续使用 Vault Transit。

## 部署和轮换

- 签发服务配置独立的 `Directory`、`Socket`、`Admin`、`Redemption`、CA 和绑定签名私钥。为管理主机设置独立 DNS、TLS 和 OIDC 回调。Center 只配置 `enrollment_socket`、`enrollment_upstream` 和 `enrollment_admin_origin`，并保留节点 CA 公钥。Center 通过签发服务的内部接口查询公开 HPKE 声明、转发节点签名请求和审批操作。CA 与管理私钥和状态目录仅挂载给签发服务信任域。
- Executor 首次启动前将邀请 Token 通过 stdin 交给 `zeroloop-executor redeem -enroll-url URL -ca ENROLLMENT_SERVER_CA -invite-id ID -out-dir DIR`。部署 `-binding-root`、`-hpke-key`、`-outbox` 和独立的 Worker 验签配置。运行使用 Center 的服务端 CA。首次注册使用能独立验证签发服务的 TLS 信任配置。
- Worker 启用任务工具时提供 `-binding-root`，沿用 `-key-service-socket` 和 Worker 服务凭据。Key Service 配置 `EdgeKeyDir` 和 Store 连接，并为签发服务提供 role 为 `authority` 的凭据。
- 轮换 Executor 输入密钥时，停旧进程，把当前 `.key` 移到同一私有目录中的保留文件，再启动进程自动生成和登记新公钥。Key Service 输出密钥可以用 `zeroloop-executor hpke-keygen PRIVATE_KEY_FILE` 在受信机器生成，先为 Key Service 加载新旧密钥，再在独立管理页发布新公钥。用版本和任务保留期限决定旧密钥何时归档或销毁。
- 密钥、TLS 证书和状态保留策略独立制定。开发签发器保持 24 小时节点证书期限。[Executor](EXECUTOR-EDGE-SECURITY.md#executor-证书续签) 和 [Worker](WORKER-INFERENCE.md#worker-证书续签) 均可启用自动续签。过期后运维可通过下述命令为同一已登记 TLS 公钥重签证书。

## 节点身份与吊销

Store 是 Worker 和 Executor 运行身份的唯一权威来源，保存节点角色、TLS 公钥指纹、启用或吊销状态、Executor 名称、Worker 签名公钥及状态变更审计。Enrollment 保管邀请、签发记录、CA 与 HPKE 绑定签名材料。节点证书和 HPKE 声明继续由 Enrollment 签发。

1. 节点经 Center TCP 透传向 Enrollment 兑换邀请。Enrollment 校验 Token 与密钥持有证明，保存可重试的签发记录，再调用 Store 的 `enroll-node`。Store 持久化成功后才能返回证书。遇到网络中断，可在邀请有效期内使用同一邀请和同一组密钥重试。
2. 管理员通过 Enrollment 的 OIDC 管理入口吊销，Enrollment 调用 Store 的 `revoke-node`。新的鉴权、任务提交和 Executor 调度读取提交后的状态，现存连接由 Center 在下一次校验时关闭。已交付的任务数据无法通过吊销收回。Workspace 所有者仍可通过 Viewer 读取已提交的历史。
3. Center 和 Key Service 直接读取 Store。Worker 可使用受限的 Store mTLS 接口查询自己工作区的可用 Executor，也可沿用 Center 的发现接口。任务提交继续经 Center，Store 在提交和调度时复查状态和授权。
4. Store 无法读取时，节点鉴权和派发拒绝。Enrollment 停机时，已有节点的身份校验及 Key Service 的历史读取仍可使用 Store，注册、HPKE 公钥查询和通过 Enrollment 转发的审批请求暂停。

## 部署与切换

1. 暂停新任务并排空在途任务。使用全新的 Store 和 Enrollment 状态目录，备份旧目录和配置信息。开发环境可使用全新的 Compose 项目。节点通过新邀请重新注册，工作区及执行规则用新版服务重新建立。
2. 同机部署时，启动 Store 并配置 `-enrollment-socket /private/enrollment-store/store.sock`。将该专用 socket 目录仅开放给 Store 和 Enrollment，Enrollment 配置 `StoreSocket` 指向该路径。Center 和 Key Service 使用 Store 的运行时连接。跨主机部署时，Enrollment 配置 `StoreNetworkConfig`，Store 为对应 mTLS 身份配置 `enrollment` 角色。 [配置与角色表](CENTER-ARCHITECTURE.md#内部服务跨主机部署)
3. 启动 Store、Enrollment、Key Service、Viewer 和 Center，验证邀请兑换、任务提交、历史读取、审批及吊销，再恢复任务派发。回滚时停止新版进程并用配套的旧版配置和备份状态恢复。
4. 已登记且启用的节点可用 `zeroloop-enrollment -config FILE -issue-csr CSR.pem -role executor -node NODE_ID` 重签同一 TLS 公钥，Worker 使用 `-role worker`。签发前查询 Store，CSR 必须匹配已登记的 TLS 公钥，PEM 证书写入 stdout。

分批升级派发协议时，先升级 Store，再升级 Center 和 Executor。Store 与 Executor 使用同步时钟，启动许可默认有效 3 秒。

## 验收

- `go test ./...`，为签发、Center、Executor、Key Service、Worker 路径运行 `go test -race`，用 `npm run build:center` 更新嵌入页面。
- 用 `python3 deploy/dev/network_e2e.py --dex /path/to/dex` 验证私网接口权限、OIDC 邀请、透传注册、任务派发、Viewer 读取、审批、服务故障恢复、节点撤销和双 Worker 交接。
- 覆盖签名篡改、不同主体、过期和版本回退。覆盖跨 Job 或用途的信封拒绝、断连后同一结果重试，以及历史 Transit 可读。用 5,000 个模拟节点验证公钥查询和缓存。
