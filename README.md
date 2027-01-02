# ZeroLoop

[两层 Agent 协作](docs/MULTI-AGENT.md) 介绍按 Agent 开启协作、选择子模型、管理授权与自动回传结果。

[个人 LLM 配置和多租户 Worker](docs/LLM-PROFILES.md) 介绍模型目录、用户密钥、创建 Agent 时选型及分层 Token 统计。

ZeroLoop 提供事件驱动的 Go Agent Engine，以及由 Center、Worker 和 Executor 组成的运行环境。

[长期战略与工程方法论](docs/strategy/README.md) 说明 ZeroLoop 如何在演化中沉淀系统设计、协议、接口与测试，以及何时值得引入更复杂的实现。

| 目录 | 职责 |
| --- | --- |
| [pkg/engine](pkg/engine) | Agent Engine 的公开入口与运行实现，导入路径为 `github.com/akzj/zeroloop/pkg/engine`。 |
| [cmd](cmd) | 各服务的可执行入口。 |
| [internal/workeragent](internal/workeragent) | Worker 的 Engine 组装、模型适配、压缩、本地 JSON 存储及 Center 客户端。 |
| [internal/executor](internal/executor) | Executor 的 Center 客户端、任务注册表和本地进程管理。 |
| [internal/center](internal/center) | Center 应用、节点连接入口、调度、告警和嵌入的 UI。 |
| [internal/centerprotocol](internal/centerprotocol) | 服务共用的消息、任务和节点运行协议。 |
| [internal/enrollmentprotocol](internal/enrollmentprotocol) | 节点邀请兑换和注册表契约。 |
| [internal/event](internal/event) | Store 业务事件契约与内存总线，详见[事件协议与恢复](docs/STORE-EVENTS.md)和[运行与排障](docs/OPERATIONS.md)。 |
| [internal/store](internal/store) | Store 的状态转换、JSON 持久化和 RPC 服务端。 |
| [internal/storeprotocol](internal/storeprotocol) | Store 的请求、响应、接口及错误契约，见[跨调用路径的行为测试](internal/store/storetest/contracts.go)。 |
| [internal/storeclient](internal/storeclient) | Center、Key Service 等调用方共用的 Store 客户端。 |
| [internal/centerenroll](internal/centerenroll) | 节点注册、签发、撤销及独立注册表。 |
| [internal/keyservice](internal/keyservice) | Key Service 客户端、服务端和 Vault Transit 适配。 |
| [web](web) | Center 前端源码。 |
| [deploy/dev](deploy/dev) | 本地开发环境的配置和启动入口。 |

在仓库根目录运行 `python3 deploy/dev/network_e2e.py --dex /path/to/dex`，用宿主机进程验证私网 mTLS、任务执行、审批与 Worker 交接。 [开发环境与测试说明](deploy/dev/README.md)

服务职责和部署配置见 [Center 架构](docs/CENTER-ARCHITECTURE.md)。升级现有注册表前参见 [升级说明](docs/EXECUTOR-EDGE-IMPLEMENTATION.md#升级已有部署)。Agent 事件运行机制见 [Engine 设计](docs/DESIGN.md)。
