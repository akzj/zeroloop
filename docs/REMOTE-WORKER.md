# 远端执行器（旧 SSH 协议）

本文是 SSH 模式。若需要多个机房的执行器主动接入中间服务，并分离内网推理，请见 [三角色部署](DISTRIBUTED.md)。

`agent-cli` 的 CLI / Web UI 仍由 `apphost` 管理 Agent、模型、会话和 Jobs。可单独把 `zeroloop-executor` 部署到一台或多台你管理的 Unix 主机，复用各机器的 OpenSSH 服务。Executor 不运行模型、不读会话数据库、不额外监听端口。一次 SSH 调用执行一个预登记的任务；也可不启动 Agent，直接从终端运行任务。

升级说明：原 `zeroloop-worker serve` 改为 `zeroloop-executor serve`，需调整 `authorized_keys` 的 forced-command 可执行文件路径。原 `zeroloop-worker run` 改为 `zeroloop-task`，不再加 `run`。线上 SSH 命令标识 `zeroloop-worker-v1`、任务 JSON 和 `agent-cli` 客户端不变。

## 目标机

构建目标平台对应的二进制：`go build -o zeroloop-executor ./cmd/zeroloop-executor`。将它安装到目标机的固定位置，例如 `/usr/local/bin/zeroloop-executor`。使用低权限专用账号（例如 `zlworker`，不要使用 root）。由管理员管理程序、配置、任务脚本及其依赖；不要让执行账号修改它们。不要登记交互 shell、接受任意输入的解释器、提权工具或会读取/输出凭据的任务。

例如 `/etc/zeroloop/worker.json`：

```json
{
  "tasks": {
    "uptime": {"argv": ["/usr/bin/uptime"], "dir": "/", "timeout_seconds": 5}
  }
}
```

`argv[0]` 和 `dir` 必须是绝对路径；超时范围 1–300 秒。所有参数都写在目标机配置里，客户端只传任务 ID，不传命令、参数、环境或工作目录。任务由 worker 直接启动，不做 shell 展开。任务账号的文件权限仍然有效，这不是 OS 沙箱。

为该账号配一把专用 SSH key，并在 `authorized_keys` 中限定 forced command；不要复用拥有普通登录权限的密钥。下方最后一段应替换为实际公钥：

```text
restrict,command="/usr/local/bin/zeroloop-executor serve -config /etc/zeroloop/worker.json" <public-key-type-and-data>
```

`restrict` 禁用 PTY、转发等能力。也可以由 sshd 对专用账号集中配 `ForceCommand`、禁用密码登录及转发。若不同调用者需要不同任务权限，使用不同账号或不同 forced-command 配置。**本地任务列表不是权限边界；认证后的 SSH 密钥可请求远端注册表里的所有任务。**

## 发起端

在 `~/.ssh/config` 配置 SSH 别名，保持 `known_hosts` 里的主机密钥经受信渠道核对（未知或变化的密钥默认拒绝）：

```sshconfig
Host build-worker
    HostName build-worker.example.net
    User zlworker
    IdentityFile ~/.ssh/zeroloop_worker
    IdentitiesOnly yes
```

手动执行，不需要模型：

```bash
go build -o zeroloop-task ./cmd/zeroloop-task
./zeroloop-task -target build-worker uptime
```

从 CLI 或 Web UI 使用：

```bash
agent-cli cli -worker-target build-worker -worker-tasks uptime
agent-cli webui -addr 127.0.0.1:8787 -worker-target build-worker -worker-tasks uptime
```

每个 `agent-cli` 实例首版固定一个 SSH 别名；用不同别名可连接不同地点，如启动多个实例请用不同状态文件（放在不同目录）和 Web UI 端口。`-worker-tasks` 逗号分隔，是提供给本地 Agent 的任务列表，两侧均须登记。启用 worker 后不提供本地 Bash，也不会在 SSH 失败后回退执行。Worker 模式的 Web UI 仅监听数字回环地址并限制 WebSocket 来源；直接用 `http://127.0.0.1:8787` 访问，不要把这个无登录的页面反代到公网或共享不可信的本机环境。若要远程看 UI，走另外配置的可信通道。

Agent 调用 `run_task` 后沿用 Jobs / `read_job`。stdout、stderr 各最多 64 KiB，随最终结果返回而非实时流式传输。任务有退出码或明确错误。发起端 `-bash-timeout`（默认 30 秒）限制整个 SSH 调用；应设得比远端任务超时更长。SSH 断线/取消时远端结果可能未知，任务可能运行到远端超时，不会自动重试。执行具备副作用的任务后遇到断线，先查实际状态再考虑重试。首版不包含常驻任务队列、跨主机调度、自动重连或任意 shell。
