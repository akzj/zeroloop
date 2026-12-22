# Worker 直连模型

`zeroloop-worker` 接入 Center Worker 口，在本进程内跑 Agent 推理并直连指定的 HTTPS 模型 API；不经推理网关。Center 不跑模型。

## 模型配置

`-config ~/.codex/config.toml` 可直接读取 Codex 的顶层模型配置。Worker 根据 `model_provider` 查找 `[model_providers.<id>]`，使用其中的 `base_url`、`wire_api = "responses"` 和可选的 `env_key`，并传递 `model_reasoning_effort`。该入口读取 LLM 字段，忽略 Codex 的项目、MCP、TUI 和其他非模型配置。凭据由选中 provider 指定的环境变量提供。

开发环境也可以从 Codex 配置摘出同样的字段，保存为单独的 `llm.toml`。对 `gpt-6.2-sol` 设置 `model_context_window = 272000`，默认在 provider 报告的总 token 数达到 244,800 时触发自动压缩。可通过 `model_auto_compact_token_limit` 指定低于窗口的阈值。压缩复用同一 Responses endpoint 和模型，保留最近一轮及历史摘要。它依赖 provider 返回 token 用量和压缩请求成功。

原有 Worker JSON 配置用法如下。

```json
{
  "base_url": "https://model.example.net/v1",
  "model": "local-model",
  "api_key_env": "PRIVATE_LLM_KEY"
}
```

## 本地闭环

可通过仓库内的 [Docker Compose 开发环境](../deploy/dev/README.md) 启动以下闭环，包括 Dex、Vault、Viewer 和一个示例 Agent。

1. 起 `zeroloop-store`（Unix socket）与 `zeroloop-center`。Web TLS 可绑定明确的内网 IP 或回环 IP，`web_origin` 使用同一个 IP 和端口。Executor、Enrollment、Worker 三个 TLS 端口绑定回环。Enrollment CA 必须使用 Ed25519，开发配置中的 `executor_ca` 使用同一个证书以信任签发给 Worker 和 Executor 的客户端证书。服务端证书须包含对应的 IP SAN。开发 OIDC 使用下文的共享 IdP。Center 配置 `admins` 使用登录后 `GET /v1/session` 返回的 issuer 和 subject ID。
2. 浏览器打开 Web origin，OIDC 登录（须为 admin 才能用 Admin 页）。
3. **Admin → Worker invite**（正式路径）：`POST /v1/admin/worker/invites` 拿到一次性 id/token，本机兑换：

```sh
./zeroloop-worker redeem \
  -enroll-url https://127.0.0.1:ENROLL_PORT \
  -ca center-ca.pem \
  -invite-id <id> -token <token> \
  -out-dir ./worker-creds
```

写出 `certificate.pem` / `key.pem` / `sign-key.pem`。开发仍可用 **Issue worker** 一次性下发 PEM。
4. 起 Worker：

```sh
./zeroloop-worker \
  -url https://127.0.0.1:WORKER_PORT \
  -cert worker.pem -key worker-key.pem -ca center-ca.pem \
  -config ~/.codex/config.toml \
  -sign-key worker-sign-key.pem \
  -key-service-socket "$KEY_SERVICE_SOCKET" \
  -state-dir ./worker-state
```

`-sign-key`（Ed25519 私钥 PEM）启用 `run_registered_task`，并须同时提供 `-key-service-socket` 和该 Worker 的服务凭据。Worker 使用 Key Service 密封任务输入后再提交，`content_ref` 为不透明密文引用。`-state-dir` 为必填，Worker 在其中为每个 Agent 写独立 JSON，`-max-active` 默认 32。开发用空目录启动。Worker 从节点证书读取 `worker_id` 并写入任务签名。

5. Executor 使用 `-worker-trust ./workers.json` 配置允许提交任务的 Worker。每个条目对应一个注册的 Worker，公钥路径相对配置文件解析。为每个 Worker 配置其验签公钥即可共享同一 Executor。Executor 也须提供 `-key-service-socket` 和该节点的服务凭据。

```json
{
  "workers": [
    {
      "worker_id": "worker-a",
      "sign_public_key": "worker-a.pub.pem"
    },
    {
      "worker_id": "worker-b",
      "sign_public_key": "worker-b.pub.pem"
    }
  ]
}
```

Center 根据 Worker 的 mTLS 身份和登记公钥检查任务签名。Executor 使用本地公钥配置独立验签，再以节点身份向 Key Service 解封签名绑定的任务输入。输入解封被拒绝时，任务以退出码 `125` 结束，连接继续处理后续任务。

6. SPA 上打开 **Workspaces** 创建 Workspace 和 Agent，再进入聊天发消息。**Jobs** 展示本用户的任务。Worker 离线时，已接收消息在 Center 排队。

mTLS 凭据走 CLI（或 Admin 下发的 PEM）；`worker.json` 的 `base_url` / `ca_file` 是**模型**信任，与 Center `-ca` 分开。

- `base_url` 和 `model` 必填。`provider` 默认 `chat`，可选 `responses`；Responses 不启用远端响应存储。模型必须支持对应 API 和函数工具调用。
- Center 对话提供 `wait` 和 `send_to(id, message)`。收件人 `user` 写入当前聊天，其他 ID 只在当前 Workspace 查找。发给 Agent 的消息进入 Workspace 的持久入站队列。
- 启用 `-sign-key` 后，模型可调用 `run_registered_task`、`list_executors`、`exec_command`、`jobs`、`read_job` 和 `cancel_job`。Executor 列表按当前用户和 Agent 的授权过滤，任务查询与取消按用户、Workspace、Agent 和 Executor 匹配。
- `exec_command(executor_id, shell, intent)` 要求用一句不超过 160 字符的话描述命令的目的。工具历史从调用开始显示这句话。工具在任务提交后等到任务结束或最多等 15 秒，然后返回 `job_id`。`read_job(executor_id, job_id, offset, size, timeout_sec)` 按字节读取 stdout 和 stderr 的合并输出，返回 `next_offset`；`timeout_sec` 留空或传 `null` 时默认五秒，最大单次读取 8 KiB，保留前 64 KiB 输出。`cancel_job` 取消排队任务或请求 Executor 停止正在运行的任务。
- `exec_command` 的 `shell` 支持多行 Bash 脚本，可用 `cat <<'EOF' > file` 写入文件。整个脚本（含 heredoc 内容）按 JSON 解码后的 UTF-8 字节计，最多 128 KiB。
- `exec_command` 需要对应用户、Agent、Executor 的 `shell` 授权。Executor 在宿主机使用 Bash 执行，工作目录由 `-shell-dir` 指定，默认为进程启动目录，单次最长两分钟。脚本适用 Executor 服务账号的文件和网络权限。Worker 签名并密封传输脚本，Executor 将输出密封后写入 Center Store。开发聊天和 Worker 会话文件会保留对话与工具调用结果。
- `base_url` 指向模型上游，通常包含 `/v1`。可选 `ca_file` 指定私有 CA（相对路径以配置文件所在目录为准）；仍校验主机名，不跟随重定向。`api_key_env` 是环境变量名，不是密钥；无认证的模型可省略。不会回退到 SDK 的默认地址、密钥或全局请求头。
- `timeout_seconds` 默认 60，范围 1–240。Center Hub 回合超时为 60s，需与模型超时匹配。
- Web 发送返回 `202 Accepted` 和已入队的消息。Center 为每个 Workspace 持久绑定一个 Worker。用户消息、Agent 间消息和任务完成事件在同一队列以 `workspace_seq` 排序，并按目标 Agent 独立分配 `agent_seq`。Center 批量推送，Worker 校验两层序号并持久写入目标邮箱后累计确认。断线重连从确认位置续传，同一事件重投沿用原 ID 和两个序号。模型和其他 Agent 的运行独立于投递序号。Agent 通过 `send_to` 发布用户可见消息。终态任务通过同一邮箱发送 `job_finished` 事件，包含任务 ID、状态及可用的退出码，读取输出仍用 `read_job`。

Executor 侧可用 `-replay-file` 持久化重放守卫，并从 Center `GET /v1/workers/{id}/sign-pub` 拉取 Worker 签名公钥。远端任务执行见 [Center 架构](CENTER-ARCHITECTURE.md)。

- WebUI 通过 SSE 接收 Agent 的 `running`、`waiting`、`stopped` 和 `compacting` 状态。状态推送即时转发，采用有界内存缓冲。浏览器断开后重新订阅，等待下一次状态变化。

- Agent 列表的圆环使用最近一次模型响应报告的 token 总数和 Worker 的上下文窗口。Codex TOML 使用 `model_context_window`。悬浮详情显示输入、输出以及模型上报的缓存和推理 token。

## 开发环境共享 OIDC

在宿主机运行 Dex v2.46.1，使用 HTTPS issuer 和 `memory` 存储。启用 `DEX_SESSIONS_ENABLED=true`，并在 Dex 的 `sessions` 中将 `ssoSharedWithDefault` 设为 `none`。为 Center 和 Viewer 分别注册 OIDC Client，每个 Client 配置独立的随机密钥、对应的 `<origin>/auth/callback`，并通过 `ssoSharedWith` 明确允许另一个 Client 复用登录。

Center 的 `oidc_issuer` 和 Viewer 的 `-oidc-issuer` 使用同一个 issuer。Center 和 Viewer 使用不同的 HTTPS 主机名，让浏览器分别保存两站会话。浏览器及两个服务都需要信任开发 CA。若已有 Workspace，保留现有 issuer 及 IdP 用户标识可以维持原有归属。

```sh
go build -o zeroloop-viewer ./cmd/zeroloop-viewer
# 通过服务环境注入 ZEROLOOP_VIEWER_OIDC_SECRET，并在需要时配置 SSL_CERT_FILE。
./zeroloop-viewer \
  -listen "$VIEWER_LISTEN" -origin "$VIEWER_ORIGIN" \
  -tls-cert "$VIEWER_CERT" -tls-key "$VIEWER_KEY" \
  -oidc-issuer "$OIDC_ISSUER" -oidc-client-id zeroloop-viewer-dev
```

用同一个浏览器登录 Center 后，直接打开 Viewer。两端的 `GET /v1/session` 应返回相同的 `Issuer` 和 `ID`，Viewer 应在无需再次输入密码的情况下建立自己的会话。Viewer 的执行输出和审批需要配置下文的 Key Service。Dex 使用内存保存单点登录会话，重启后需要重新建立 IdP 会话。

## 开发环境 Key Service

Key Service 在独立进程里运行。脚本、任务名、运行中输出快照和最终输出均使用每对象数据密钥加密。Vault Transit 使用绑定到 Job、用途和密文版本的 context 封装密钥，脚本还绑定签名信封引用的内容 ID。Center Store 保存密文。指定的 Executor 能解封任务输入并密封输出，登记该任务的 Worker 能解封运行中快照和最终输出。所有者可以在 Viewer 查看任务原始输入和最终输出。Executor 的例外审批只适用于最终输出。

在 Vault 启用 Transit，创建 `derived=true`、`exportable=false` 的 AEAD key。给 Key Service 发放只允许调用对应 `transit/encrypt/<key>` 和 `transit/decrypt/<key>` 的 Vault token，通过 `ZEROLOOP_VAULT_TOKEN` 注入。开发 Vault 可用宿主机文件后端和回环监听。独立 Vault 部署使用 HTTPS，定期轮换服务 token，并保管 Vault 的解封凭据。

Key Service 使用独立目录中的 JSON 文件保存任务绑定、审批和发放结果。Workspace 归属由运维维护在 Key Service 配置内。每个启用的 Workspace 需登记 OIDC 所有者和 Worker，任务由该 Worker 登记。Executor 和 Viewer 分配独立的随机服务 token，Center 无需 Key Service 或 Vault 凭据。

```json
{
  "Socket": "/private/key-service/service.sock",
  "State": "/private/key-service/state.json",
  "StoreSocket": "/private/center-store/store.sock",
  "VaultAddress": "http://127.0.0.1:18200",
  "VaultKey": "zeroloop-final-output",
  "Workspaces": {
    "dev-workspace": {
      "Owner": { "Issuer": "https://idp.example/dex", "ID": "<OIDC subject>" },
      "Worker": "dev-worker"
    }
  },
  "Callers": [
    { "Role": "worker", "Node": "dev-worker", "TokenEnv": "KEY_SERVICE_WORKER" },
    { "Role": "executor", "Node": "dev-executor", "TokenEnv": "KEY_SERVICE_EXECUTOR" },
    { "Role": "viewer", "TokenEnv": "KEY_SERVICE_VIEWER" }
  ]
}
```

运行 `zeroloop-key-service -config <file>`。启动 Worker、Executor 和 Viewer 时分别传 `-key-service-socket <socket>`，并通过各自的 `ZEROLOOP_KEY_SERVICE_TOKEN` 注入配置中的对应凭据。Center 的 `viewer_origin` 指向 Viewer 的独立 HTTPS 地址，Viewer 支持在工具历史的悬浮卡片内显示原始脚本、注册任务名和最终输出。通过可重复的 `-embed-origin` 参数指定允许嵌入的 HTTPS WebUI 地址。预览使用 Viewer 的独立登录会话。浏览器阻止嵌入式会话时，卡片提供在 Viewer 标签页打开内容的入口。旧共享密钥信封不提供 Viewer 链接，也无需迁移。升级时应在无在途任务的窗口替换 Key Service、Worker 和 Executor。开发宿主使用同一系统账号和私有 Unix socket，因此这里的服务凭据隔离适用于接口权限。要求防护宿主机上同 UID 的进程失陷时，需要独立系统身份及相应的服务访问边界。

在 Executor 主机使用对应节点的凭据发起申请。首次提交生成临时 X25519 私钥文件，重试需保留该文件。Viewer 首页列出当前所有者可审批的申请。

```sh
zeroloop-executor log-access submit -socket "$KEY_SERVICE_SOCKET" \
  -job "$JOB_ID" -ticket "$TICKET_ID" -key "$PRIVATE_KEY_PATH" -purpose "诊断任务输出"
zeroloop-executor log-access collect -socket "$KEY_SERVICE_SOCKET" \
  -ticket "$TICKET_ID" -key "$PRIVATE_KEY_PATH"
```

审批和领取限于该 Job 的最终输出版本、申请节点和接收方。申请有效期为 15 分钟。同一申请在有效期内可重复领取原结果。应用日志记录读取、申请、决策和领取的结果，Vault 审计可独立记录 Transit 调用。
