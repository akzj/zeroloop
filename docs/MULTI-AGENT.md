# 两层 Agent 协作

## 启用与使用

需要启用个人模型配置，并使用支持 Profile 路由的 Worker。新建和已有 Agent 默认都关闭协作。右键主 Agent，选择 **Edit agent → Multi-agent**，指定 **Sub-agent profile** 后保存。创建 Agent 时也可以设置。主模型和子模型可分别选用不同的供应商，调用费用按实际请求记录。

可先用一项无需 Executor 的任务检查链路。

> 请创建一个名为 review 的子 Agent，只让它检查下面这段接口规范的歧义。收到报告后，逐项判断并给出最终版本。规范为「请求超时后客户端可以重试，服务端保证每个请求只执行一次」。

侧栏 **Team** 标记代表已开启。展开 **Sub-agents** 可以查看子 Agent 的对话、运行状态、工具记录和授权。子 Agent 复用普通 Agent 的停止、恢复和归档操作，无法再创建下一层。子 Agent 会保留到用户归档，方便继续同一项工作。

## 权限和数据

- 开启协作不自动共享 Executor。可以单独授权子 Agent，或者显式勾选 **Share current and future Executor grants**。共享仅适用于当前选定 Profile 的活跃直属子 Agent，父级也必须处于活跃生命周期。子级单独设置的授权或拒绝优先。用户级授权、有效期与派发前检查仍然生效。
- 父子之间的任务、中途消息和报告使用现有的明文 Agent 消息，保存在 Workspace，且会发到相应的模型端点。请勿在其中包含密钥或敏感数据。子 Agent 不会自动获得父级历史、压缩快照或私有推理状态。共享 Executor 会允许访问同一台机器上的文件，独立上下文不能隔离并发写入。
- 关闭协作时，新的派发、中途消息、报告和共享授权停止。已入队的消息、现有子 Agent、独立授权及已执行的命令保留。停止或归档父级不会级联停止子级。需要停止子级时请单独操作。
- 切换子模型配置只影响之后创建的子 Agent。已有子 Agent 保持原绑定，只有绑定与当前指定的 Profile 一致时才允许继续委派。用户可在编辑窗口单独换绑。不再使用的模型配置需要先解除引用才能删除。

## 控制与投递

创建和编辑 Agent 时，非空的 `child_profile_id` 代表用户选定了子模型并启用协作。PATCH 省略该字段保留原设置，传空串关闭。共享权限由 `share_executors` 单独控制。Store 在同一把锁下检查所有者、Profile、父子关系和生命周期。子 Agent 无权更改协作设置。

| 模型工具 | 用途 |
| --- | --- |
| `spawn_agent(id, message, intent)` | id 是短名称，返回系统生成的 agent_id。message 是独立任务说明。 |
| `list_agents(intent)` | 查询直属子 Agent、是否可派发和当前运行状态。已归档条目省略，状态缺失表示未确认。 |
| `send_to(id, message, intent)` | 主 Agent 用直属子级的 agent_id 继续委派或纠偏。已授权的子 Agent 用固定别名 `parent` 联系直属父级。DeepSeek Messages 使用 `send_message(agent, message, intent)`。 |

创建与第一条消息一起写入工作区，重复投递使用相同的 Delivery ID。委派、中途消息和报告均投递到持久化收件箱。主 Agent 可以结束当前轮次，等待事件唤醒。子 Agent 处理委派事件时，Worker 将非空最终答复自动回传，普通进度文本不自动转发。用户直聊时仍可按需使用通信工具，直聊答复不会自动回传。每条任务和中途消息最多 8 KiB，超长报告截断后可在子会话查看原文。终止性故障会向父级发送经过筛选的故障通知。多个事件可能由同一轮处理，报告来自子会话，不能作为每条任务均已通过验收的证明。

## 何时沟通

只有新信息会影响决策、范围、依赖或下一步行动时才联系对方。例如，发现约定字段在旧客户端是必填项，直接删除会破坏兼容性，应及时告知父级。能在本地解决且不影响其他工作的细节无需发送。禁止角色扮演、虚构对话、寒暄、确认收到和例行汇报。没有固定格式或频率。System Skills 约束模型行为，服务端检查权限和投递，不做自然语言关键词过滤。

子级发送后继续独立工作，只暂停必须等待决策的部分。Center 根据实际父子关系解析 `parent`，要求当前启用协作且子模型配置匹配。父级收到的 `recv_from` 事件带有 `stage=update`。仅在需要改变子级行动时回复。纠偏进入收件箱，在后续推理时读取，不抢占当前请求或已经派发的命令。WebUI 用 Update 和 Report 区分中途消息和自动报告。

## System Skills

Center 在模型绑定时按角色提供内置方法论。Worker 仅在普通推理请求中临时注入，保留最后的真实输入或工具调用及对应结果。Responses 使用本地重放，Chat Completions 采用 developer 消息，DeepSeek Messages 使用已有 user 内容中的提醒块。压缩、历史存储和基础 Prompt 文件不包含这段动态注入。工具权限由服务端独立验证。

### 用户监督与版本

用户可以直接进入子会话，询问、纠偏或停止任务。父级和子级的 v3 Skill 都包含相对于 v2 的变更摘要。每次普通推理重新取绑定，升级后下次推理即可感知变化，无需主动读取文件，不会唤醒空闲 Agent。子级即使在父级关闭协作后仍保留 implementation 工作规范，通信权限单独校验。

授权边界内，用户明确决定优先于任何后续父级消息，直到用户修改决定。只在必要时把影响协作的结论发给父级，禁止复制用户原话或透露用户要求保密的内容。直聊与委派共用子级上下文，保密指示和冲突判断依赖模型遵循规范。多条事件合并处理时，Worker 根据当前激活的来源决定是否自动回传，只有 `task:` 来源的最终答复走报告通道。请勿将明文协作当作保密通道。

在 **Workspaces → Monitor** 按工作区、名称、模型或状态筛选，查看父子关系、失败和重试、待处理事件，直接 Stop、Resume 或打开聊天。展开团队消息会读取该 Agent 最新一页中的最近五条入站协作消息，每 15 秒刷新，折叠后停止读取。状态使用原有 SSE 和 30 秒快照校准。

Monitor 和聊天 Status 都可展开 System skill。Agent 列表的 `system_skill` 显示 Center 当前定义、版本和变更，快照中的 `last_skill` 显示当前 Worker 最近成功推理采用的版本。后者只保存在进程内，Worker 重启后等待下一次推理确认。两者都不展示原始推理请求。

## 回归验证

- `go test ./internal/center -run TestChatAPI` 覆盖身份、配置、Worker 工具、重复投递、关闭开关和收件箱。
- `go test ./internal/store -run TestTeamIsolationAndLeases` 覆盖重启、权限共享、撤销和子级显式拒绝。
- `go test ./internal/workeragent/... -run 'TestTeamToolScope|TestDelegatedRoundTrip|TestDSInjection|TestTailSkill'` 使用模拟模型验证委派、中途通信、纠偏、工具权限、上下文隔离、注入位置和报告唤醒。
