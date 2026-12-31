# ZeroLoop 本地开发环境

[个人 LLM 配置和多租户 Worker](../../docs/LLM-PROFILES.md) 介绍模型目录、用户密钥、创建 Agent 时选型及分层 Token 统计。

## 宿主机端到端测试

在仓库根目录执行以下命令。需要 Go、Python 3.11+、Bash、支持 Ed25519 的 OpenSSL、Node.js 22.14+、Vault CLI 和 Dex v2.46。运行环境须能绑定多个 `127.0.0.x` 地址。

```sh
python3 deploy/dev/network_e2e.py --dex /path/to/dex
```

脚本使用独立的回环地址启动临时内存 Vault，使用测试专用 Transit 密钥验证加密聊天。脚本编译当前工作树，启动独立服务和确定性模型，在多个回环地址之间使用真实 mTLS。测试覆盖角色授权、节点注册、Executor 和 Worker 经 Center 自动续签、任务执行、Viewer、审批、存储重启、Enrollment 停机、Worker 直查、撤销和双 Worker 交接。脚本退出时清理进程及临时目录。使用 `--keep-state /path/to/new-directory` 可以保留日志。宿主机部署的配置字段见 [Center 架构](../../docs/CENTER-ARCHITECTURE.md#内部服务跨主机部署)。

## Compose 开发入口

Store 内置[业务事件总线](../../docs/STORE-EVENTS.md)，Center 通过现有 Store 连接配置订阅。升级时重新生成开发配置并移除旧通知服务参数，保留 Store 数据。事件流与调度恢复测试可用 `go test -v ./internal/center -run TestEvent` 单独运行。

使用 Docker Compose 在本机启动 Center、独立签发服务、Worker、Executor、Store、Key Service、Viewer、Dex 和 Vault。浏览器端口绑定在回环地址。Executor 可以在 macOS 本机或独立 Docker 网络运行，均只通过 Center 接入。

### macOS 本机 Executor

在仓库根目录运行以下命令，其他服务仍由 Compose 管理。

```sh
python3 deploy/dev/dev.py up --host-executor "$PWD"
```

**本机任务以当前 macOS 登录用户的权限运行。** 目录参数只指定初始工作目录，不限制文件和网络访问。只为可信的开发账号、Worker 和 Agent 开放 Shell 授权。Bash 使用 `--noprofile --norc`，不加载交互式终端配置。

- 首次切换前等待当前任务完成。脚本停止同项目的旧容器，再将节点身份、HPKE 密钥、待回传结果和防重放记录迁入状态目录的 `native/`。旧卷保留，不要手动启动旧容器。原 `/runtime/tasks` 中的工作文件不随身份迁移。
- Center 额外监听 `127.0.0.1:19444` 和 `127.0.0.1:19445`，分别用于 Executor 通信、注册与自动续签。自定义端口时使用基准端口加 1 和加 2。
- 同一项目会记住本机模式和工作目录。此后用 `python3 deploy/dev/dev.py up` 启动，`status` 查看 launchd 加载状态和容器列表，`down` 停止本机进程和容器。当前登录会话结束后需重新运行 `up`。日志位于 `~/.local/state/zeroloop-compose/native/executor.log`。
- 全新项目未指定 `--host-executor` 时仍使用独立容器。自动化隔离测试使用自己的临时项目。

### 启动

需要 Go（版本见 [go.mod](../../go.mod)）、Python 3.11+、Docker Compose、支持 Ed25519 的 OpenSSL 和 `htpasswd`。默认读取 `~/.codex/config.toml` 中选定的自定义 Responses provider。先在当前终端设置该 provider 的 `env_key` 对应的环境变量。

```sh
python3 deploy/dev/dev.py up
```

启用[加密文本与图片消息](../../docs/IMAGE-INPUT.md)前，先用合成图片确认当前模型支持视觉输入。然后运行 `python3 deploy/dev/dev.py up --chat-images`。该选项为当前项目记录已验证的模型和端点，并配置独立 Vault Transit 密钥及 `chat-images` 归档卷。之后运行普通的 `up` 即可沿用配置。更换模型或端点后，重新验证并运行带此选项的命令。首次发送前在浏览器中登录 Viewer。

也可以在 `up` 后加 `--model-config /path/to/model.toml`。模型 API 必须能从 Docker 容器访问。需要更新嵌入的前端时，先在 `web/` 下执行 `npm ci` 和 `npm run build:center`，然后再运行 `up`。

切换到 DeepSeek Flash 时先确认新模型和代理可以接收该项目的对话。使用 `python3 deploy/dev/dev.py up --model-config deploy/dev/deepseek.toml --chat-images` 为此模型和端点重新登记加密聊天。这里的 `--chat-images` 同时启用文本解密，Flash 行为配置只把文字发送给模型。切回时指定原模型配置并重新登记。详见[行为差异](../../docs/WORKER-INFERENCE.md#按模型选择行为)。

Compose 默认使用 Vault Transit 加密 Worker 本地状态。需要检查明文 JSON 时，用独立的项目、状态目录和端口运行 `up --worker-dev`。已有明文状态的项目可在停止旧 Worker 并备份后运行 `up --migrate-worker-state`。完整配置见 [Worker 本地状态](../../docs/WORKER-INFERENCE.md#worker-本地状态)。

开发账号和 CA 保存在 `~/.local/state/zeroloop-compose/config/` 下的 `login.json` 和 `web-ca.pem`。首次浏览器访问时将 CA 加入本机信任库。先登录 [Center](https://127.0.0.1:19443/app/workspaces)，再打开 [Viewer](https://localhost:19448/)。

仅测试模型在策略为空时初始化两级授权。真实模型需要管理员先给用户授权，再由用户在 Agent 的 Executor access 中开启。可通过 `exec_command` 执行 Bash 命令，例如 `pwd`。容器模式下的工作目录为 `/runtime/tasks`，不会自动挂载宿主机项目。已有授权策略不会随重启重置，旧直接授权和 Workspace 委派只供核对，需要重新设置两级授权。

在 [Center Admin → Add or verify Executor](https://127.0.0.1:19443/app/admin/enrollment) 生成初始化命令并核对指纹，复用 Center 登录，不需要单独登录 Enrollment。`up` 会构建当前宿主机平台的安装包，开发版仅供本机测试（地址为回环地址）。若没有预装开发签发 CA，在执行安装命令的终端先设置 `export CURL_CA_BUNDLE="$HOME/.local/state/zeroloop-compose/config/redemption-ca.pem"`，自定义状态目录时换成实际路径。仅在该终端使用，完成后 `unset CURL_CA_BUNDLE`，不要跳过证书校验。`python3 -B deploy/dev/join_e2e.py` 使用独立 Compose 项目、模拟模型和临时 HOME 验证从 Center 登录到新机器上线的流程。

运行 `python3 deploy/dev/e2e.py` 可以使用本地测试模型完成隔离网络端到端验证。详细设计见 [Executor 边缘接入与加密](../../docs/EXECUTOR-EDGE-SECURITY.md)。

### 操作

```sh
python3 deploy/dev/dev.py status
python3 deploy/dev/dev.py unseal
python3 deploy/dev/dev.py down
```

`up` 会从当前工作树重新构建 Go 服务并启动容器。Vault 使用文件卷，`down` 保留 Docker 数据卷和本机配置，`up` 会解封 Vault。单独重启 Vault 后可运行 `unseal`。开发节点证书有效期为 24 小时，Compose 为 [Executor](../../docs/EXECUTOR-EDGE-SECURITY.md#executor-证书续签) 和 [Worker](../../docs/WORKER-INFERENCE.md#worker-证书续签) 启用自动续签。Vault 的 Transit 服务 token 有效期为 30 天。

可同时运行多个开发实例。为每个实例指定不同的 `--project`、`--state-dir` 和 `--port-base`，并在后续操作中使用同一组参数。上述配置目录含开发凭据，应保持私有。
