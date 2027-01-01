# Agent 归档

在左侧 Agent 行或聊天页点击 **Archive**。归档后的 Agent 从日常列表移入 **Archived agents**。正在运行或状态不明时，界面会先提醒已派发的命令可能继续执行。归档确认后，可通过 **Undo** 或 **Unarchive** 移回工作区。处理过消息的 Agent 会保持停止，需要再点 **Resume** 才能继续执行。未接收过消息的 Agent 无需 Worker 确认。

归档列表支持按名称、Agent ID 和工作区搜索，按工作区筛选。切换到 **Active** 可以跨工作区选择至多 64 个 Agent 批量归档。提交后检查逐项结果，部分成功时无需重复处理已成功的条目。

## 运行与数据

| 生命周期 | 列表 | 可执行的操作 |
| --- | --- | --- |
| `active` | 日常 | 按运行状态发送消息、控制运行或归档 |
| `archiving` | 归档 | 读取历史，等待 Worker 保存停止状态 |
| `archived` | 归档 | 读取历史、从回复创建分支、取消归档 |
| `restoring` | 归档 | 读取历史，等待 Worker 解除归档限制 |

- Center 先持久化过渡状态，拒绝新消息、工具提交、推理配置请求和运行控制。Worker 离线时，在途推理可能继续到重连。只有收到对应版本的确认后才显示归档完成。
- Worker 保存检查点后取消模型请求、重试和压缩。归档指令单独投递，确认版本独立于工作区消息游标。Worker 或 Center 重启后可重投同一版本。
- 已派发的命令可以结束并返回结果。归档前排队的 Job 在明确 Resume 前暂停派发。授权到期、签名过期及结果未知仍遵循原有 Job 规则。归档不会延长授权。
- 归档期间可查看消息、图片、工具记录、Job 详情和用量。压缩区间需要 Worker 在线才能读取。分支沿用既有快照选择规则，拥有独立的生命周期。原 Agent 和已有分支互不唤醒。
- 沿用工作区 JSON 和 Worker v6 记录。旧数据缺少生命周期时按 active、版本 0 读取。归档不移动文件，不清除历史，也不回收磁盘空间。升级时应配套更新 Store、Center 和 Worker，旧 Worker 无法确认归档帧。

## HTTP 接口

所有请求使用 HTTPS 和登录会话。写请求需要同源 Origin 和 application/json。工作区接口中的 `{base}` 表示 `/v1/workspaces/{ws}/agents/{agent}`。

| 请求 | 说明 |
| --- | --- |
| GET /v1/workspaces/{ws}/agents | 可选 lifecycle=active、archived 或 all，默认 active。archived 包含过渡状态 |
| GET /v1/archived-agents | 可选 q、workspace_id、offset 和 limit，默认 25，最大 64。返回 items 和 total。待归档项在前，其余按归档时间倒序 |
| POST {base}/archive | 归档 |
| POST {base}/unarchive | 取消归档 |
| POST /v1/agents/archive | 批量归档，每项独立提交，按请求顺序返回 agent 或 error |

单项请求可以发送 `{}`。建议传入列表中的版本，例如 `{"lifecycle_version":0}`。同目标重试幂等，过期版本尝试改变状态返回 409，非所有者返回 404。等待 Worker 时返回 202，已完成返回 200。收到 SSE 的 `catalog` 事件后重读列表，断线重连后也应重读。

批量请求示例

```json
{"items":[{"workspace_id":"dev","agent_id":"review","lifecycle_version":0}]}
```

## 回归检查

```sh
go test ./...
go test -race ./pkg/engine/... ./internal/workeragent/... ./internal/store/... ./internal/center/...
(cd web && npm run lint && npm test && npm run build:center)
python3 -B deploy/dev/e2e.py --port-base 22543
```

端到端测试使用独立 Compose 项目和模拟模型，暂停 Worker 验证过渡状态，继续运行后检查历史和手动恢复。
