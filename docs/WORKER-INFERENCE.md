# Worker 直连模型

`zeroloop-worker` 接入 Center Worker 口，在本进程内跑 Agent 推理并直连指定的 HTTPS 模型 API；不经推理网关。Center 不跑模型。

`worker.json`：

```json
{
  "base_url": "https://model.example.net/v1",
  "model": "local-model",
  "api_key_env": "PRIVATE_LLM_KEY"
}
```

## 本地闭环

1. 起 `zeroloop-store`（Unix socket）与 `zeroloop-center`（Web / Executor / Enrollment / Worker 四口；本地配置里 Enrollment CA 与 Executor CA 用同一信任根，以便 Admin 签发的 Worker 叶可被 Worker 口接纳）。Center 配置 `admins` 列出可操作 `/v1/admin/*` 的 OIDC subject（issuer/id）。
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
  -config worker.json \
  -sign-key worker-sign-key.pem \
  -seal-master-env ZEROLOOP_SEAL_MASTER \
  -seal-recipient <32-byte-hex> \
  -state-dir ./worker-state
```

`-sign-key`（Ed25519 私钥 PEM）启用 `run_registered_task`，并须同时提供 `-seal-master-env` / `-seal-recipient`：任务名先密封再提交，`content_ref` 为不透明密文引用。`-state-dir` 将引擎会话落到 `session.json`（省略则纯内存）。Executor 用同一 master/recipient 解封内容并上传密封日志。

5. SPA：**Workspaces** 创建 workspace/agent → 打开 chat 发消息；**Jobs** 只读查看本用户任务。无已连接 Worker 时发消息返回 503。

mTLS 凭据走 CLI（或 Admin 下发的 PEM）；`worker.json` 的 `base_url` / `ca_file` 是**模型**信任，与 Center `-ca` 分开。

- `base_url` 和 `model` 必填。`provider` 默认 `chat`，可选 `responses`；Responses 不启用远端响应存储。模型必须支持对应 API 和函数工具调用。
- 无 `-sign-key` 时模型只有 `wait`；有密钥时另有 `run_registered_task`（仅 `executor_id` + 登记任务名）。
- `base_url` 指向模型上游，通常包含 `/v1`。可选 `ca_file` 指定私有 CA（相对路径以配置文件所在目录为准）；仍校验主机名，不跟随重定向。`api_key_env` 是环境变量名，不是密钥；无认证的模型可省略。不会回退到 SDK 的默认地址、密钥或全局请求头。
- `timeout_seconds` 默认 60，范围 1–240。Center Hub 回合超时为 60s，需与模型超时匹配。
- 对话由 Center `user_turn` 驱动 `Session.Turn`。同一进程、同一身份对才保留上下文；有 `-state-dir` 时跨重启保留。顺序处理，最多 64 轮；每轮用户文本上限 8 KiB、最多四次模型调用。失败不输出部分回复。

Executor 侧可用 `-replay-file` 持久化重放守卫，并从 Center `GET /v1/workers/{id}/sign-pub` 拉取 Worker 签名公钥。远端任务执行见 [Center 架构](CENTER-ARCHITECTURE.md)。
