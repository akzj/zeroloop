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

1. 起 `zeroloop-store`（Unix socket）与 `zeroloop-center`（Web / Executor / Enrollment / Worker 四口；本地配置里 Enrollment CA 与 Executor CA 用同一信任根，以便 Admin 签发的 Worker 叶可被 Worker 口接纳）。
2. 浏览器打开 Web origin，OIDC 登录。
3. **Admin → Issue worker**：`POST /v1/admin/workers` 生成密钥、签发叶证书并登记；页面展示一次性 `certificate_pem` / `key_pem`，自行落盘为 `worker.pem` / `worker-key.pem`。
4. 起 Worker：

```sh
./zeroloop-worker \
  -url https://127.0.0.1:WORKER_PORT \
  -cert worker.pem -key worker-key.pem -ca center-ca.pem \
  -config worker.json
```

可选 `-sign-key`（Ed25519 私钥 PEM）以启用 `run_registered_task` 并向 Center 提交签名任务。

5. SPA：**Workspaces** 创建 workspace/agent → 打开 chat 发消息。无已连接 Worker 时发消息返回 503。

mTLS 凭据走 CLI（或 Admin 下发的 PEM）；`worker.json` 的 `base_url` / `ca_file` 是**模型**信任，与 Center `-ca` 分开。

- `base_url` 和 `model` 必填。`provider` 默认 `chat`，可选 `responses`；Responses 不启用远端响应存储。模型必须支持对应 API 和函数工具调用。
- 无 `-sign-key` 时模型只有 `wait`；有密钥时另有 `run_registered_task`（仅 `executor_id` + 登记任务名）。
- `base_url` 指向模型上游，通常包含 `/v1`。可选 `ca_file` 指定私有 CA（相对路径以配置文件所在目录为准）；仍校验主机名，不跟随重定向。`api_key_env` 是环境变量名，不是密钥；无认证的模型可省略。不会回退到 SDK 的默认地址、密钥或全局请求头。
- `timeout_seconds` 默认 60，范围 1–240。Center Hub 回合超时为 60s，需与模型超时匹配。
- 对话由 Center `user_turn` 驱动 `Session.Turn`。同一进程、同一身份对才保留上下文；会话只驻内存，退出后丢弃。顺序处理，最多 64 轮；每轮用户文本上限 8 KiB、最多四次模型调用。失败不输出部分回复。

远端任务执行走 `zeroloop-executor`（见 [Center 架构](CENTER-ARCHITECTURE.md)）。
