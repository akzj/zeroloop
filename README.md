# ZeroLoop

ZeroLoop 提供事件驱动的 Go Agent Engine，以及由 Center、Worker 和 Executor 组成的运行环境。

| 目录 | 职责 |
| --- | --- |
| [pkg/engine](pkg/engine) | Agent Engine 的公开入口与运行实现。原有根包入口兼容保留。 |
| [cmd](cmd) | 各服务的可执行入口。 |
| [internal/center](internal/center) | Center 应用、Web 路由与嵌入的 UI。 |
| [internal/centerprotocol](internal/centerprotocol) | Center 与各服务共用的消息和任务类型。 |
| [internal/centerstore](internal/centerstore) | Workspace 归属、消息、任务和路由投影的持久化。 |
| [internal/centerenroll](internal/centerenroll) | 节点注册、签发、撤销及独立注册表。 |
| [internal/keyservice](internal/keyservice) | Key Service 客户端、服务端和 Vault Transit 适配。 |
| [web](web) | Center 前端源码。 |
| [deploy/dev](deploy/dev) | 本地开发环境的配置和启动入口。 |

在仓库根目录运行 `python3 deploy/dev/network_e2e.py --dex /path/to/dex`，用宿主机进程验证私网 mTLS、任务执行、审批与 Worker 交接。 [开发环境与测试说明](deploy/dev/README.md)

服务职责和部署配置见 [Center 架构](docs/CENTER-ARCHITECTURE.md)。升级现有注册表前参见 [升级说明](docs/EXECUTOR-EDGE-IMPLEMENTATION.md#升级已有部署)。Agent 事件运行机制见 [Engine 设计](docs/DESIGN.md)。
