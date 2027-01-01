# 个人 LLM 配置和多租户 Worker

在个人配置模式中，一个 Worker 可以同时运行多个用户和多个模型。用户身份以登录系统的 issuer 和 subject 为准，工作区的所有者决定其 Agent 可使用哪些配置。不同用户可以有同名配置，不能互相列出或选用。一个用户可以在多个工作区复用同一个配置，也可以给同一个模型配置多把独立的 API Key。

## 用户操作

1. 登录后点击右上角邮箱（没有邮箱时显示 **My profile**），进入个人页（`/app/profile`）的 **My LLM profiles**。填写配置名，选择或手动输入模型 ID，填写个人 API Key，点击 **Add profile**。配置名最长 128 个字符，以英文字母或数字开头，其余可用英文字母、数字和 `_ : . -`。每用户最多 64 个配置。
2. 在工作区页面或侧栏的 **Create agent** 表单中，从 **LLM profile** 选择自己的配置。每个新 Agent 都要显式选择，聊天标题显示模型，悬停可查看配置名。创建成功意味着已经绑定配置，首次实际推理才会联系模型服务验证凭据。
3. 使用 **Replace key** 更新同名配置的密钥。已使用该配置的 Agent 在下次解析时使用新密钥。在途请求可能仍使用旧密钥。要更换模型、地址或协议，请先保存新配置，再在聊天页点击 **Edit agent**，核对目标地址后保存。可同时修改名称，Agent ID、消息、压缩快照和授权保持不变。后续模型请求会把当前上下文和工具结果发送到新地址，旧配置的模型私有状态不会随之传递。在途请求可能仍使用原配置。停止或失败的 Agent 需手动点击 **Resume**。
4. **Delete** 删除个人配置和保存的密钥，不会撤销提供方的 API Key。仍有 Agent 或分支引用时，先逐一换绑。归档的 Agent 需先取消归档，换绑后可重新归档。
5. **Workspaces → Usage → All workspaces** 展示当前用户最近 7 天的合计。可按日期和工作区过滤，点击活跃日柱图查看当天用量，展开工作区、Agent、模型或用途排名中的条目查看明细。选择单个工作区后可在下方管理预算。聊天页面的 **Status** 可查看单个 Agent 的用量。

统计按 UTC+8 划分自然日。缓存命中率按选定范围合计的缓存读取 Token 除以输入 Token 计算。DeepSeek Messages 输入包含普通输入、缓存写入和缓存读取。没有输入或存在未上报缓存用量的记录时显示 `—`。重试与压缩等调用也进入账本，按请求 ID 去重。用量以提供方回传数据为准，历史用量继续按原记录展示。

## 模型别名与代理

**Quick fill** 将服务器预设复制到表单。新建配置时可逐项修改模型、Base URL、API 格式、推理强度、上下文窗口和自动压缩阈值。切换目标地址或协议会清空已输入的密钥。保存后每个配置独立保留参数，更新密钥时沿用已有设置。模型 ID 可以填写服务支持的别名，例如 `team/model-v2:latest`。最多 256 个 ASCII 字符，首字符为字母、数字或下划线，后续还可用点、冒号、斜杠、加号、@ 和短横线。

使用自定义代理时，填写 HTTPS 基址（含版本前缀，如 `https://proxy.example.com/v1`），选择 API 格式。Worker 自动追加下表路径。请确认最终地址可信，代理会接收你的个人 API Key、会话上下文和工具结果。保存配置不发起推理，实际可用性取决于代理对模型、工具调用及流式协议的支持。

| API 格式 | 追加路径 |
| --- | --- |
| OpenAI Responses | `/responses` |
| OpenAI Chat Completions | `/chat/completions` |
| DeepSeek Messages | `/messages`，基址以 `/anthropic` 结尾时追加 `/v1/messages` |

自定义 URL 不接受凭据、查询串和片段。Worker 每次建立连接时校验解析出的实际 IP，禁止回环和链路本地地址，不跟随跳转。个人配置的网络权限独立于模型名、API 格式和 Quick fill。

- Worker 使用 `-dev` 时允许访问私网 HTTPS 代理。仅在可信开发环境启用。
- 生产环境默认仅允许公网地址。管理员可在每台 Worker 设置 `ZEROLOOP_LLM_TRUSTED_BASE_URLS=https://proxy.example.com/v1,https://other.example.com:8443/api`，重启 Worker 后生效。按完整 HTTPS 基址精确匹配，忽略末尾斜杠，包含端口和路径。升级前已有的目录配置（只保存模型名）继续按管理员预设解析，不受此策略限制；通过 Quick fill 或手动填写 Base URL 新建的配置属于自定义路由，即使地址与目录预设相同，使用内网地址时也需要把该基址加入列表（或在可信开发环境使用 `-dev`）。
- 网络策略拒绝推理请求时会报告 `model_network_denied` 并停止自动重试。修改策略后可手动恢复。临时网络故障仍按退避策略恢复。

个人配置的窗口和压缩阈值按 Token 计。窗口留空表示未知，阈值留空或为 0 表示关闭自动压缩。填写窗口时阈值必须小于窗口。Chat Completions 沿用现有的非流式适配，暂不支持自动压缩。

## DeepSeek Messages

`deepseek-flash` 和 `deepseek-v4.1-flash` 默认启用图片。`deepseek-v4-pro` 和其他别名默认仅发送文字。使用兼容代理时可在新建配置中用 **Image input** 覆盖此选择。文字模式保留图片说明并标明图片不可用。是否能识别图片取决于实际模型和代理。

Worker 在回放时读取已加密的图片，按顺序组装 Messages 的内联 `image` 内容块。不会另外使用 Files API。请求预算按解码后的字节数计，独立于浏览器单次上传限制和 Worker 的历史读取预算。超出请求预算时优先保留最新的整批图片，较早的图片改用提示文字。新输入超过预算会报告输入准备失败。

个人配置、目录条目和 Worker JSON 配置可包含以下 `deepseek` 对象。TOML 用同名的 `[deepseek]` 表。只在 Messages 下生效。

```json
{
  "deepseek": {
    "image_input": true,
    "max_tokens": 256000,
    "stream_idle_timeout_ms": 300000,
    "max_inline_request_image_bytes": 20971520,
    "max_images_per_request": 600,
    "harness_headers": true
  }
}
```

- 目录支持的 DeepSeek 型号默认输出上限为 256000，其他别名沿用 32768。可显式设置 1 至 256000。温度 `temperature` 可填 0 至 2，`stop_sequences` 是字符串数组，最多 16 项，每项最多 256 字节。个人页每行填写一项。省略时不发送这两个参数。压缩使用独立的输出限制，关闭思考且不传用户的温度和停止序列。
- 流式空闲超时按毫秒计。图片预算可下调，上限为 20 MiB、600 张。空闲超时不能延长 Worker 另行配置的总超时。
- 默认发送 `x-deepseek-harness-user-id` 和 `x-deepseek-harness-session-id`。ZeroLoop 以工作区和 Agent 分别生成按端点隔离的匿名标识，Worker 重启后更换。压缩请求还会发送 `x-deepseek-harness-compact: 1`。关闭 **Harness headers** 会移除这三个头，不影响认证。
- 根地址可填 `https://api.deepseek.com/anthropic` 或 `https://api.deepseek.com/anthropic/v1`。自定义网关按实际版本路径填写，例如 `https://proxy.example.com/v1`。

## 启动配置

先复制 [目录示例](../deploy/dev/llm-catalog.example.json)，把两个示例域名替换为实际获准接收消息和个人密钥的 HTTPS 服务。目录需要同时部署给 Center 和每台 Worker。目录只包含服务配置，禁止在其中放入个人凭据。支持下表列出的专用适配器。

| 模型 | 适配器 | 追加到 `base_url` 的路径 | 推理强度 |
| --- | --- | --- | --- |
| `gpt-6.3-astra` | Codex Responses | `/responses` | low、medium、high、xhigh |
| `deepseek-v4.1-flash` | DeepSeek Messages | `/messages`，基址以 `/anthropic` 结尾时追加 `/v1/messages` | off、low、high、max |

`base_url` 包含实际服务需要的路径前缀。`context_window` 和 `auto_compact_limit` 按供应商真实限制设置。只填写窗口时默认在约 90% 触发自动压缩，两者均省略时不启用自动压缩。可选 `ca_file` 指定 Worker 可访问的受信任 CA 文件。目录允许只启用一个模型。目录预设仅接受已注册型号。用户输入的模型名通过预设或自定义代理发送。

### 本机或服务部署

- Center 和 Worker 设置 `ZEROLOOP_LLM_CATALOG`，指向上述 JSON 文件。启用个人配置后用户可以使用目录预设，也可以指定 HTTPS 代理。使用已有的 Key Service 和 Worker 身份参数。
- 仅 Center 设置 `ZEROLOOP_LLM_KEY_FILE`，指向单独保管的 32 字节随机二进制文件，文件权限为 `0600` 或 `0400`。通过部署系统生成一次，多个 Center 实例使用同一密钥。备份与 Store 数据分开保管。更换或丢失该文件后需要恢复原文件或让用户重新录入密钥。
- 只创建个人配置 Agent 时，Worker 可省略旧的 `-config`。保留旧 Agent 的环境请同时保留原来的 `-config`、对应的凭据环境变量和 `ZEROLOOP_IMAGE_MODEL`、`ZEROLOOP_IMAGE_MODEL_URL`。只有明确没有绑定的历史 Agent 使用它。目录启用后不再创建新的未绑定 Agent。
- 保留现有的单模型启动方式时，Center 与 Worker 均不设置 `ZEROLOOP_LLM_CATALOG`。个人页会提示管理员尚未启用模型目录，创建 Agent 时隐藏配置选择框。已绑定的 Agent 遇到缺失配置会停止推理，不会切到共享密钥。
- 在维护窗口内同步更新 Store、Center、Worker 和 WebUI。先备份 Store 与配置，停止旧 Worker，再启动新版 Store、Center 和 Worker。个人模式协商 `zeroloop.worker.profiles.v1`，旧 Worker 不可接入该模式。验证各用户配置、推理和用量归属。回滚需要恢复匹配版本及相应备份，不能让不识别绑定的旧 Worker 接管已绑定 Agent。

### Compose 开发栈

新环境准备好目录后执行以下命令。

```sh
python3 -B deploy/dev/dev.py up --llm-catalog /absolute/path/models.json
```

迁移旧环境时另加 `--model-config /absolute/path/legacy.toml`。开发脚本会在 Center 私有目录生成并保留 `llm.key`，组装两端目录，并跳过创建无个人配置的示例 Agent。下次 `up` 继续传入同一目录参数。不要用未经修改的示例地址提交真实凭据。

## 服务边界

浏览器用 `GET /v1/llm-profiles` 获取模型和个人配置摘要，用同源 `PUT /v1/llm-profiles` 提交 `id`、`model` 与 `api_key`。新表单提交 `reasoning_effort`、`context_window`、`auto_compact_limit`、`base_url` 和 `wire_api`（`responses`、`chat` 或 `messages`）。创建时 `POST /v1/workspaces/{ws}/agents` 提交 `name` 和 `llm_profile_id`，`id` 可省略，省略时由系统分配；创建 Agent 仅引用配置名，不传递密钥、所有者或服务器环境变量名。

同源 `PATCH /v1/workspaces/{ws}/agents/{agent}` 提交 `name`、`previous_name`、`llm_profile_id` 和当前 `binding_version`。同源 `DELETE /v1/llm-profiles/{id}` 提交空 JSON 对象。配置仍被引用或编辑版本过期时返回 409。

Center 是个人密钥的受信任处理方。用独立的 AES-256-GCM 密钥加密凭据，将身份、配置名、模型和目的端点作为关联数据。Store 只保存加密凭据与配置元数据。Worker 在专用双向 TLS 接口按工作区和 Agent 请求绑定，Store 校验 Worker 的活动状态和分配关系。Center 解密后只给该 Worker 返回此绑定，Worker 校验本地预设或自定义地址并为单次推理或压缩设置凭据。更换端点后需要用户确认目的地并重新录入密钥。不要记录配置写入请求体或内部绑定响应。配置保管不提供按用户隔离的操作系统进程，Center 和被分配的 Worker 都应部署在受信任环境中。
