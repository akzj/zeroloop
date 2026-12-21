# 三角色部署：执行器、中间服务、推理服务

本文描述已存在的部署原型。独立的 Center 重构见 [目标架构](CENTER-ARCHITECTURE.md) 和 [开发计划](CENTER-PLAN.md)；两套命令和安全边界不要混用。

`zeroloop-worker -config worker.json` 是新架构的本地推理入口，直接访问模型、不依赖下文的转发网关；见 [Worker 直连模型](WORKER-INFERENCE.md)。旧执行器入口已移到 `zeroloop-executor`。以往的 `zeroloop-worker connect` 启动脚本只需换可执行文件名，原配置、参数和协议不变。已有 `agent-cli -inference-url` 配置继续使用本文的独立网关。

```text
操作员 ── 本机 CLI / Web UI ── 中间服务 (agent-cli)
                                  │
机房 A 执行器 ── 出站 HTTPS ──→ 任务监听端口
机房 B 执行器 ── 出站 HTTPS ──→ 任务监听端口
                                  │
                                  └── 出站 HTTPS ──→ 内网推理服务 ──→ 自建 LLM
```

- **执行器** `zeroloop-executor connect`：主动通过 HTTPS 长轮询领任务并回传结果，不监听端口，不需要会话或模型配置。每个实例一次执行一个预登记任务。
- **中间服务** `agent-cli webui` 或 `agent-cli cli`：保管会话，组装模型请求、解释工具调用、调度任务、记录 Jobs。任务 HTTPS 端口和 Web UI 分开；执行器不能通过任务 API 提交新任务、读取会话或调用模型。
- **推理服务** `zeroloop-inference`：只负责把受认证的模型请求发到管理员指定的 OpenAI 兼容 LLM。上游密钥只在这里配置。模型不需要放到中间服务可直连的网段；但中间服务必须能经私网、专线或 VPN 访问推理服务的 HTTPS 入口。推理服务会看到发给模型的会话上下文和任务结果，不接收会话存储或执行任务。

旧的 [SSH Worker 模式](REMOTE-WORKER.md) 不变。一个中间服务实例不能同时使用 SSH Worker 和出站 Worker Hub。

## 1. 构建并准备连通性

```bash
go build -o agent-cli ./cmd/agent-cli
go build -o zeroloop-executor ./cmd/zeroloop-executor
go build -o zeroloop-inference ./cmd/zeroloop-inference
```

在各自环境中使用独立低权限账号，服务端证书的 SAN 必须包含客户端实际使用的 DNS 名或 IP。示例地址（`10.20.0.10`、`10.30.0.20`）和 `.example.net` 域名替换为实际地址。只放行执行机房到任务 HTTPS 端口，以及中间服务到推理 HTTPS 端口。两条连接都校验证书和主机名；私有 CA 可分别用 `-hub-ca` 和 `-inference-ca` 指定 PEM 文件，使用系统信任的证书时省略这两个参数。

由密钥管理器注入环境变量，不把凭据放在配置文件、参数或日志中。每个 worker 使用独立的随机 token，中间服务到推理服务另用一个 token，长度 32–256 个无空格的可打印 ASCII 字符。模型的上游 key 与这些 token 分开。中间服务和执行器应同步系统时钟。

## 2. 在内网启动推理服务

在推理服务环境注入 `ZEROLOOP_INFERENCE_TOKEN`；只有上游需要 key 时才注入 `PRIVATE_LLM_KEY` 并传 `-upstream-key-env`。

```bash
zeroloop-inference \
  -addr 10.30.0.20:9444 -tls-cert /etc/zeroloop/inference.crt -tls-key /etc/zeroloop/inference.key \
  -upstream http://127.0.0.1:8000/v1 -models local-model \
  -upstream-key-env PRIVATE_LLM_KEY
```

`-upstream` 包含 LLM 所需 API 前缀，例如 `/v1`。明文 HTTP 只允许数字回环地址；LLM 在另一台机器时使用 HTTPS（上游 CA 由推理服务所在机器的系统信任配置提供）。`-models` 填实际模型名，多个时以逗号分隔。支持非流式 `POST /v1/chat/completions`、`POST /v1/responses`，只转发 function tools，不启用模型供应方的托管工具或后台模式。实际支持哪些接口、工具调用和图片格式取决于上游；只提供 Chat Completions 的自建模型，配置用 `provider: chat`。`/compact` 始终使用 Chat Completions。请求和响应上限各 16 MiB。

## 3. 启动中间服务

例如 `/etc/zeroloop/hub.json`（只登记 ID 和环境变量名，不写 token）：

```json
{
  "workers": {
    "site-a": {"token_env":"ZEROLOOP_SITE_A_TOKEN", "tasks":["uptime"]},
    "site-b": {"token_env":"ZEROLOOP_SITE_B_TOKEN", "tasks":["uptime"]}
  }
}
```

模型配置 `/etc/zeroloop/models.yaml`：

```yaml
default_llm: private
llms:
  - id: private
    provider: chat
    model: local-model
```

注入两个 worker token 和与推理服务相同的 `ZEROLOOP_INFERENCE_TOKEN`，然后启动：

```bash
agent-cli webui -addr 127.0.0.1:8787 \
  -dir /var/lib/zeroloop -config /etc/zeroloop/models.yaml \
  -worker-hub-config /etc/zeroloop/hub.json -worker-hub-addr 10.20.0.10:9443 \
  -worker-hub-tls-cert /etc/zeroloop/hub.crt -worker-hub-tls-key /etc/zeroloop/hub.key \
  -inference-url https://inference.example.net:9444/v1 -inference-ca /etc/zeroloop/inference-ca.pem
```

`-inference-url` 固定所有模型和压缩请求的路由，覆盖各配置项的 `base_url` 和 `api_key_env`；推理不可用时报错，不回退到直连 LLM。需要终端交互时把 `webui -addr 127.0.0.1:8787` 换成 `cli`。Web UI 没有内建登录，只能绑定数字回环地址，不要暴露到公网。不要并行启动多个实例来写同一个会话目录。

## 4. 在每个机房启动执行器

沿用 [任务注册表格式](REMOTE-WORKER.md#目标机)。例如任务 `uptime` 对应管理员写死的 `argv: ["/usr/bin/uptime"]`、`dir: "/"` 和 `timeout_seconds: 5`（先核对该节点的可执行路径）。执行账号不得修改注册表、可执行文件或依赖，不要登记接受任意输入的 shell、解释器或提权工具。它不是 OS 沙箱。

仅向 `site-a` 进程的 `ZEROLOOP_WORKER_TOKEN` 注入与中间服务 `ZEROLOOP_SITE_A_TOKEN` 相同的值。`site-b` 用自己的 token 和 ID。

```bash
zeroloop-executor connect -id site-a -config /etc/zeroloop/worker.json \
  -hub https://middle.example.net:9443 -hub-ca /etc/zeroloop/hub-ca.pem
```

每个 worker ID 启动一个连接器实例，不同机房/节点用不同 ID。连接暂时不可用时自动重新轮询，认证被拒绝时退出。中间服务按 `节点.任务` 路由，例如 `run_task(task="site-a.uptime")`；同名任务不会发给别的机房。两端都要登记任务，只传任务 ID，不传命令、参数、工作目录或环境变量。Hub 模式不提供本地 `run_bash` 或失败回退。

## 超时、结果和首版边界

- 同一节点最多 32 个排队或执行中的任务。`-bash-timeout`（默认 30 秒）覆盖排队、执行和结果回传，应大于执行器自己的任务超时并留出传输时间。stdout/stderr 各最多 64 KiB，随结果回传，不实时流式传输。
- 结果复用 CLI / Web UI 的 Jobs、`read_job` 和工具历史。任务完成有退出码，非零不表示成功；调度、超时或执行错误单独报告。未被领走即超时的任务不会执行；一旦领走而未收到结果，报告**远端结果未知**。取消不能保证立即停止远端进程，任务仍受两个截止时间中较早的一个约束。调度器不会重派已领任务；有副作用的任务应核实实际状态再决定是否手动重试。
- Hub 使用单实例内存队列，不提供持久任务队列、故障迁移、多副本调度或跨节点自动改派；重启后不恢复未完成分派。节点凭据隔离不是 Workspace 级任务 ACL：同一中间服务上的 Agent 共享管理员公布的任务列表。
