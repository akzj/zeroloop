# ZeroLoop

ZeroLoop 提供事件驱动的 Go Agent Engine，以及由 Center、Worker 和 Executor 组成的运行环境。

| 目录 | 职责 |
| --- | --- |
| [pkg/engine](pkg/engine) | Agent Engine 的公开入口与运行实现。原有根包入口兼容保留。 |
| [cmd](cmd) | 各服务的可执行入口。 |
| [internal/center](internal/center) | Center 应用、Web 路由与嵌入的 UI。 |
| [internal/centerprotocol](internal/centerprotocol) | Center 与各服务共用的消息和任务类型。 |
| [internal/centerstore](internal/centerstore) | Center 状态接口、持久化和状态转换。 |
| [internal/keyservice](internal/keyservice) | Key Service 客户端、服务端和 Vault Transit 适配。 |
| [web](web) | Center 前端源码。 |
| [deploy/dev](deploy/dev) | 本地开发环境的配置和启动入口。 |

在仓库根目录运行 `python3 deploy/dev/dev.py up` 启动开发环境。依赖和账号位置见 [开发环境说明](deploy/dev/README.md)。

设计说明见 [Engine](docs/DESIGN.md) 与 [Center 架构](docs/CENTER-ARCHITECTURE.md)。
