# Center Key Service 设计

状态：目标设计。落地以 [开发计划](CENTER-PLAN.md) 为准；信任边界总览见 [架构](CENTER-ARCHITECTURE.md)。当前仓库仅有 in-process 夹具（`internal/centerkeysvc` + Center `/v1/admin` 路由），**不**代表生产部署。

## 要解决什么

| 目标 | 非目标 |
|---|---|
| Executor 失陷时，磁盘/备份上的任务参数与 stdout/stderr 不能被批量解出 | 不保证结果真实（节点仍可谎报） |
| Center（含调度 Admin）默认看不到、也调度不了「所有任务的解封权」 | 不禁止组织内的合法查看与审计 |
| 用户能在 WebUI 查看**自己的** Agent 任务日志 | 不把明文写回 Store 给 Center 常驻可读 |
| 审计员能在受控条件下还原危险操作证据 | 不把「调度 Admin」做成全局日志万能钥匙 |

密封初衷是缩小 **边缘失陷** 的爆炸半径；审计初衷是保留 **可问责性**。二者靠「独立发钥服务 + 分角色 unwrap」，而不是「永远无人能解」或「Center Admin 总能解」。

## 与现有三链的关系

| 链 | 权威 | Center 角色 |
|---|---|---|
| 任务签名 | 私钥在 Worker；Store 仅公钥 | 只转发已签名信封 |
| 节点 TLS | 节点自持；CA 独立 | 验 mTLS、查登记 |
| **日志解封** | **仅 Key Service → KMS/Vault** | **无 Approve、无解封材料** |

Store 继续做目录：job 元数据、`logs_ref`、归属用户、节点 id。公钥与密文引用泄漏仍解不开正文。

## 信任边界

```
Executor (mTLS)          用户 / 审计员 (OIDC)           Center
     │                         │                          │
     ▼                         ▼                          ▼
  Submit ticket           reveal / approve           Jobs 元数据
  (job+node+临时公钥)      (独立会话与 ACL)            无发钥 API
     │                         │
     └────── Key Service ──────┘
                  │
                  ▼
            KMS / Vault
```

- Key Service **独立进程与信任配置**：自己的监听、OIDC client（可同 IdP，必须不同 audience / client）、unwrap 授权、发钥审计。
- 只有 Key Service 的服务身份能访问用于日志解封的 KMS/Vault 权限。
- 共享数据库不等于共享写权限：Center 账号不能改审批/发钥记录。
- 包注释约定「Center cannot approve」必须成为 **部署与 IAM 事实**，不能只停留在 Go 包边界。

## 角色与权限

权限问的是：**这个身份，能否把某个 job 的 data key wrap 给某个 recipient_pub？**  
不是「是不是 Center `admins`」。

| 角色 | 身份来源 | 能力 |
|---|---|---|
| Requester（节点） | Executor mTLS + 登记身份 | 仅为**本节点**上已完成/可引用的 job 提交 ticket；不能 Approve |
| Owner（用户） | Key Service OIDC；`issuer+sub` 与 job 归属相同 | 对自己的 job **自助 reveal**（自动批策略允许时） |
| Auditor | Key Service OIDC + unwrap ACL 中的审计组 | 按 workspace / 环境 / 时间窗等范围 reveal；每次留痕 |
| Approver | 同上，人工批路径 | 对非自助范围批/拒；确认接收方指纹与范围 |
| Center 调度 Admin | Center `admins` | 节点邀请、派发策略等；**明确没有**全局解封与代批 |
| Center 进程 | 服务身份（若需要） | 最多只读 ticket 状态；**无 Approve、不持 recipient 私钥、不做服务端解密** |

### 与 Center / Store 的用户关联

- **要关联**：稳定主体 `issuer + subject`。Job 提交时写入 Store 的 `user`；Key Service 用**自己验过的** token subject 与之比对。
- **不要关联**：Center Cookie、session store、`admins` 名单、或「询问 Center 这人是谁」（Center 可被劫持撒谎）。
- 派发策略（`centerpolicy`）回答「能不能跑」；unwrap ACL 回答「能不能看跑完的密文」。两套策略，故意分开。

### Unwrap ACL（示意）

```text
subject (issuer+id)
  → owner_self: true|false          # 是否允许解自己发起的 job
  → auditor_workspaces: [...]       # 审计范围；空则无审计权
  → environments: [dev|staging|prod]
  → require_human_approve: ...      # 高敏范围强制人工批
  → deny_self_approve: ...          # 可选：申请人与批准人不得同一
```

开发期可用独立配置文件（对称于 Center `admins`，但是**另一份名单**）；生产再迁入权威存储，仍不与调度 Admin 合并。

## 密码学与票据流

沿用每任务随机 data key、边缘密封（`centersecret` 方向）、对 Key Service（KMS）wrap——**不是**长期 master 放在 Executor 环境变量（当前夹具需淘汰）。

1. **密封**：Executor 落盘前加密；失败不降级明文。Store 只收 `logs_ref` 与结果元数据。
2. **Submit**：节点 mTLS 提交 ticket：`ticket_id, job_id, node_id, recipient_pub`；`actor` 从证书注入，不信 body 自报。
3. **Reveal / Approve**：Key Service 校验 ticket、job↔node 归属、节点未撤销/未标失陷、调用方 unwrap ACL、批准范围 ≥ 密钥能解范围；原子记发钥；将 data key wrap 给 **Submit/Reveal 时绑定的** `recipient_pub`。
4. **RetryRelease**：仅返回同一 wrap；更换 `recipient_pub` 必须失败（与现夹具语义一致）。
5. **疑似失陷节点**：可拒发钥；只读查看与向边缘放权是不同操作。

过期不能收回已交出的密钥或明文；保留与销毁由合规策略另定。

## WebUI：用户查看自己的日志

当前 Jobs 页仅有 `exit_code` 与 `logs_ref`，产品上不可接受「主人无法看自己的 Agent 输出」。

推荐路径：

1. 用户在 Center SPA 打开自己的 Job（元数据仍由 Center + Store 鉴权）。
2. 浏览器生成一次性密钥对（私钥不出浏览器）。
3. **浏览器直连 Key Service**（或同域薄代理，见下）申请 reveal，带 `recipient_pub`。
4. Owner 策略命中则自动发钥；否则进入人工审批队列。
5. 浏览器拉取密文 + unwrap，在内存中展示。

Center **不得**为了方便在服务端解密后再把明文 JSON 回给前端。

### 浏览器是否直连 Key Service

| 方式 | 结论 |
|---|---|
| 浏览器 → Key Service | **目标路径**：发钥与审批属解封域；独立 OIDC audience |
| 浏览器 → Center 代理 → Key Service | 仅允许作同域工程折中：**只转发**；Center 不生成/存储 recipient 私钥，不解密 |
| Center 代理解密 | **禁止**：信任模型退回 in-process admin keysvc |

密文字节可走对象存储或受限下载口；**发钥只走 Key Service**。

## 审计：加密与可问责并存

「运维危险操作清库」需要找人，**不能**做成无人能解，也**不能**做成调度 Admin 默认可解全世界。

### 定责优先用元数据（常不必解 stdout）

Store / 审计流应能回答：

- 谁（`issuer+sub`）在何时提交
- 哪个 workspace / agent / job / 目标节点
- Worker **签名绑定的任务内容与参数**（意图在派发时已固定）
- exit code、策略版本、拒绝/撤销原因

审计记录本身不落凭据与完整输出；完整 stdout/stderr 走受控 reveal。

### 需要内容时：审计角色走 Key Service

- 审计员持 unwrap ACL 中的范围权，对指定 job 发 reveal（自动或双人批，按环境策略）。
- 每次发钥写入 Key Service 审计（操作者、对象、结果、recipient 指纹）；Center 不能改写。
- 高危工具可在**执行前**加强（双人、只读审批、短时凭据），不把事后翻日志当唯一管控。

## API 边界（设计级）

| API | 调用方 | 鉴权要点 |
|---|---|---|
| `POST …/tickets` Submit | Executor | mTLS；`node_id` = 对端登记身份 |
| `POST …/jobs/{id}/reveal` 或 ticket + approve | Owner / Auditor / Approver | Key Service OIDC + unwrap ACL |
| `POST …/tickets/{id}/deny` | Approver | 同上 |
| Retry / 取同一 release | 原 recipient 侧 | 同 `recipient_pub` |
| 列表与状态 | 按角色过滤 | 未授权方不得获取 raw key 材料 |

Center Web 口现有的 admin keysvc Submit/Approve **应移除或降为纯开发夹具且与生产配置互斥**；生产路径不得编译进同一 Admin 闸门。

## 落地顺序

1. 文档与契约：本文；Jobs 元数据与 reveal 语义固定。
2. 产品闭环（可仍同机）：Owner reveal API + SPA「查看日志」（浏览器临时钥 + 只收回 wrapped_key）；Center Admin 去掉发钥能力。
3. 进程拆分：`zeroloop-keysvc`；Approve 口与 Center 分离；节点 Submit 仅 mTLS。
4. 真 wrap：KMS；去掉 Executor env master 夹具。
5. 审计角色与人工审批 UI（Key Service 内网页）；高敏环境强制人工批。
6. 独立部署、独立审计存储、与 Center 多副本无关的可用性策略（Key Service 不可用 → 不解封，fail-closed）。

## 当前夹具对照

| 项 | 现状 | 目标 |
|---|---|---|
| `centerkeysvc` 状态机 | Submit / Approve / 同钥重试 | 保留语义，迁出 Center |
| 挂在 `/v1/admin/*` | 与调度 Admin 同一闸门 | 删除生产路径 |
| Wrap | 假 / Executor master env | KMS；仅 Key Service |
| Jobs UI | `logs_ref` 无正文 | Owner reveal → 浏览器解密 |
| 审计解封 | 无独立角色 | unwrap ACL 审计组 |

## 一句话

Key Service 是日志解封的唯一发钥面：与 Center 共享 **IdP 主体与 job 归属**，不共享 **会话与调度 Admin**；用户看自己的日志、审计员做受控还原，均经此服务；Center 永不调度「所有 key」。
