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

## 切换和回滚

暂停派发并排空任务，备份原 Store、Key Service 状态、Vault 和证书材料。为独立签发域建立新节点 CA，重新签发运行凭据并更新可信根。使用 `zeroloop-enrollment -config FILE -import-registry BACKUP_STORE_JSON` 从经过核验的离线 Store 备份导入节点绑定。导入目标必须为空，保留节点 ID、吊销状态和公钥绑定。旧邀请一律失效，重新邀请未兑换的节点时分配新 ID。用 `zeroloop-enrollment -config FILE -issue-csr CSR.pem -role executor -node NODE_ID` 重签现有节点证书。Worker 使用 `-role worker`。重签要求 CSR 与导入的节点 TLS 公钥一致，并将 PEM 写到 stdout。签发私钥和迁移命令在独立签发环境内操作。离线重签只用于已有私钥仍受信的节点。如果旧 Center 曾生成或能读取节点私钥，使用新身份重新注册，并更新相应的工作区配置与执行授权。保留归档中的 Vault Transit 密钥和 Key Service Job 绑定。新服务启用前验证输出公钥已发布且匹配 Key Service 私钥。

开发环境使用全新 Compose 项目和状态目录。生产切换后若要回滚调度，先排空新格式在途任务，并保留可读取 HPKE 信封的 Key Service。新旧信封可以在同一 Store 中长期共存。

## 验收

- `go test ./...`，为签发、Center、Executor、Key Service、Worker 路径运行 `go test -race`，用 `npm run build:center` 更新嵌入页面。
- 用 `python3 deploy/dev/e2e.py` 从干净状态创建隔离网络的 Compose 栈。检查独立 OIDC 邀请、透传注册、Worker 派发、快照、Viewer 读取、审批领取、Key Service 暂停期间完成任务，以及轮换和吊销。
- 覆盖签名篡改、不同主体、过期和版本回退。覆盖跨 Job 或用途的信封拒绝、断连后同一结果重试，以及历史 Transit 可读。用 5,000 个模拟节点验证公钥查询和缓存。
