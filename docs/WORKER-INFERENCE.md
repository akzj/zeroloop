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

1. 起 `zeroloop-store`（Unix socket）与 `zeroloop-center`。Web TLS 可绑定明确的内网 IP 或回环 IP，`web_origin` 使用同一个 IP 和端口。Executor、Enrollment、Worker 三个 TLS 端口绑定回环。Enrollment CA 必须使用 Ed25519，开发配置中的 `executor_ca` 使用同一个证书以信任签发给 Worker 和 Executor 的客户端证书。服务端证书须包含对应的 IP SAN。开发 OIDC 可使用本地 Dex，注册 `<web_origin>/auth/callback`，由浏览器访问 Dex 的 HTTPS 入口，Center 和浏览器都需信任该证书。Center 配置 `admins` 使用登录后 `GET /v1/session` 返回的 issuer 和 subject ID。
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
  -seal-master-env ZEROLOOP_SEAL_MASTER \
  -seal-recipient <32-byte-hex> \
  -state-dir ./worker-state
```

`-sign-key`（Ed25519 私钥 PEM）启用 `run_registered_task`，并须同时提供 `-seal-master-env` / `-seal-recipient`：任务名先密封再提交，`content_ref` 为不透明密文引用。`-state-dir` 将引擎会话落到 `session.json`（省略则纯内存）。Executor 用同一 master/recipient 解封内容并上传密封日志。

5. SPA：**Workspaces** 创建 workspace/agent → 打开 chat 发消息；**Jobs** 只读查看本用户任务。无已连接 Worker 时发消息返回 503。

mTLS 凭据走 CLI（或 Admin 下发的 PEM）；`worker.json` 的 `base_url` / `ca_file` 是**模型**信任，与 Center `-ca` 分开。

- `base_url` 和 `model` 必填。`provider` 默认 `chat`，可选 `responses`；Responses 不启用远端响应存储。模型必须支持对应 API 和函数工具调用。
- Center 对话提供 `wait` 和 `send_to(id, message)`。收件人 `user` 写入当前聊天，其他 ID 只在当前 Workspace 查找。目标 Agent 的消息由 Store 排队，Worker 空闲后唤醒。已领取但失去确认的转发显示为 `unknown`。
- 启用 `-sign-key` 后，模型可调用 `run_registered_task`、`list_executors`、`exec_command`、`jobs`、`read_job` 和 `cancel_job`。Executor 列表按当前用户和 Agent 的授权过滤，任务查询与取消按用户、Workspace、Agent 和 Executor 匹配。
- `exec_command(executor_id, shell)` 等到任务结束或最多等五秒，然后返回 `job_id`。`read_job(executor_id, job_id, offset, size, timeout_sec)` 按字节读取 stdout 和 stderr 的合并输出，返回 `next_offset`；`timeout_sec` 留空或传 `null` 时默认五秒，最大单次读取 8 KiB，保留前 64 KiB 输出。`cancel_job` 取消排队任务或请求 Executor 停止正在运行的任务。
- 开发 Executor 要运行 Shell，需配置 `-shell-image` 指定已加载的容器镜像，并给该用户、Agent 和 Executor 授权 `shell` 操作。脚本由 Worker 签名并密封传输。隔离容器禁用网络与宿主目录挂载，以非 root 身份执行，最长两分钟。任务输出在 Executor 密封后写入 Center Store。开发聊天和 Worker 会话文件仍会保留对话内容与工具调用及结果。
- `base_url` 指向模型上游，通常包含 `/v1`。可选 `ca_file` 指定私有 CA（相对路径以配置文件所在目录为准）；仍校验主机名，不跟随重定向。`api_key_env` 是环境变量名，不是密钥；无认证的模型可省略。不会回退到 SDK 的默认地址、密钥或全局请求头。
- `timeout_seconds` 默认 60，范围 1–240。Center Hub 回合超时为 60s，需与模型超时匹配。
- 对话由 Center `user_turn` 驱动 `Session.Turn`。上下文按 Workspace 和 Agent 保存，有 `-state-dir` 时跨重启保留。顺序处理，每轮用户文本上限 8 KiB，Center 对话最多十二次推理调用。模型在给出文字前只调用 `wait` 时，Worker 用同一上下文在该预算内重试。模型回合失败通过 `turn_failed` 返回，Worker 可继续处理下一轮。

Executor 侧可用 `-replay-file` 持久化重放守卫，并从 Center `GET /v1/workers/{id}/sign-pub` 拉取 Worker 签名公钥。远端任务执行见 [Center 架构](CENTER-ARCHITECTURE.md)。
