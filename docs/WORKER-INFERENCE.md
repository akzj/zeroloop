# Worker 直连模型（开发入口）

`zeroloop-worker` 只负责 Worker 进程内的 Agent 推理。它复用与 `agent-cli` 共用的引擎和模型适配器，直接访问指定的 HTTPS 模型 API，不启动 `zeroloop-inference`，也不使用旧网关 token。

`worker.json`：

```json
{
  "base_url": "https://model.example.net/v1",
  "model": "local-model",
  "api_key_env": "PRIVATE_LLM_KEY"
}
```

```sh
go build -o zeroloop-worker ./cmd/zeroloop-worker
printf '%s\n' '{"workspace_id":"local","agent_id":"assistant","text":"你好"}' | \
  ./zeroloop-worker -config worker.json
```

- `base_url` 和 `model` 必填。`provider` 默认 `chat`，可选 `responses`；Responses 不启用远端响应存储。模型必须支持对应 API 和函数工具调用。模型只收到 `wait` 停驻工具，没有 Bash、任务执行或 Agent 间消息功能。
- `base_url` 指向模型上游，不是旧网关，通常包含 `/v1`。可选 `ca_file` 指定私有 CA（相对路径以配置文件所在目录为准）；仍校验主机名，不跟随重定向。`api_key_env` 是环境变量名，不是密钥；无认证的模型可省略。不会回退到 SDK 的默认地址、密钥或全局请求头。
- `timeout_seconds` 默认 60，范围 1–240。旧开发入口 `infer` 和模型启动参数已由这份配置替代；Worker 不再接受子命令。
- stdin 每行一条带 `workspace_id`、`agent_id`、`text` 的 JSON，stdout 每轮一条带相同身份字段和回复文本的 JSON。同一进程、同一身份对才保留上下文。只接受可信本机调用方；两个 ID 不构成认证或授权。
- 会话只驻内存；EOF 或退出后丢弃，不读写 `.zeroloop`。顺序处理，最多 64 轮；每轮用户文本上限 8 KiB、最多四次模型调用。失败不输出部分回复，进程以非零状态退出。

## 旧命令迁移

| 旧用法 | 替换为 |
|---|---|
| `zeroloop-worker connect …` | `zeroloop-executor connect …`，原参数和任务注册表不变 |
| `zeroloop-worker serve …` | `zeroloop-executor serve …`，调整 SSH forced-command 的可执行文件路径 |
| `zeroloop-worker run -target ALIAS TASK` | `zeroloop-task -target ALIAS TASK` |

旧 Hub 和 SSH 线上协议不变。`zeroloop-executor` 目前仅承载这些旧协议，不是已接入 Center 的新 WSS 客户端。Worker 仍用本机 stdin/stdout，未接 Center 或 Web UI；依赖旧 `agent-cli -inference-url` 的部署仍需保留 `zeroloop-inference`。
