# ZeroLoop 本地开发环境

使用 Docker Compose 在本机启动 Center、独立签发服务、Worker、Executor、Store、Notify、Key Service、Viewer、Dex 和 Vault。浏览器端口绑定在回环地址。Executor 位于独立 Docker 网络，只通过 Center 接入。

## 启动

需要 Go（版本见 [go.mod](../../go.mod)）、Python 3.11+、Docker Compose、支持 Ed25519 的 OpenSSL 和 `htpasswd`。默认读取 `~/.codex/config.toml` 中选定的自定义 Responses provider。先在当前终端设置该 provider 的 `env_key` 对应的环境变量。

```sh
python3 deploy/dev/dev.py up
```

也可以在 `up` 后加 `--model-config /path/to/model.toml`。模型 API 必须能从 Docker 容器访问。需要更新嵌入的前端时，先在 `web/` 下执行 `npm ci` 和 `npm run build:center`，然后再运行 `up`。

开发账号和 CA 保存在 `~/.local/state/zeroloop-compose/config/` 下的 `login.json` 和 `web-ca.pem`。首次浏览器访问时将 CA 加入本机信任库。先登录 [Center](https://127.0.0.1:19443/app/workspaces)，再打开 [Viewer](https://localhost:19448/)。在 `dev-workspace` 的 `dev-agent` 中可以让 Agent 在 `dev-executor` 上运行注册任务 `hello`。

独立签发管理页位于 [Enrollment](https://enrollment.localhost:19449/)。如果浏览器环境不解析该开发主机名，将其映射到 `127.0.0.1`。首次使用新拓扑时指定新的 `--project` 和 `--state-dir`。

运行 `python3 deploy/dev/e2e.py` 可以使用本地测试模型完成隔离网络端到端验证。详细设计见 [Executor 边缘接入与加密](../../docs/EXECUTOR-EDGE-SECURITY.md)。

## 操作

```sh
python3 deploy/dev/dev.py status
python3 deploy/dev/dev.py unseal
python3 deploy/dev/dev.py down
```

`up` 会从当前工作树重新构建 Go 服务并启动容器。Vault 使用文件卷，`down` 保留 Docker 数据卷和本机配置，`up` 会解封 Vault。单独重启 Vault 后可运行 `unseal`。Worker 和 Executor 的开发节点证书有效期为 24 小时，过期后需要重新配置节点凭据。Vault 的 Transit 服务 token 有效期为 30 天。

可同时运行多个开发实例。为每个实例指定不同的 `--project`、`--state-dir` 和 `--port-base`，并在后续操作中使用同一组参数。上述配置目录含开发凭据，应保持私有。
