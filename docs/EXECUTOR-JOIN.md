# Executor 一条命令接入

## 管理员准备

先更新 Store、Center、Enrollment，发布含 `join` 和 `start` 的 `zeroloop-executor`。
管理页面由 Center 统一提供，Enrollment 不再渲染 HTML。Center 的 `enrollment_admin_socket` 与 Enrollment 的 `CenterAdminSocket` 指向同一个独立的 Unix socket，例如 `/run/zeroloop/enrollment-admin/api.sock`。目录必须预建为 0700，仅挂载给 Center 和 Enrollment，同一 OS 账户访问，不能复用节点网关目录。配置此通道即信任 Center 代表已登录管理员发起邀请、核验、撤销和发布公钥等操作；Center 校验管理权限及写请求 Origin，Enrollment 再核对 `Admins` 中的 issuer 和 subject。不要挂载给其他服务。未配置时 Center 注册页提示配置缺失，不会跳转或降级复用普通通道。此通道目前只支持同机或共享私有套接字的容器；原独立 HTTPS OIDC 接口保留为 JSON API，兼容已有自动化，仍需原配置。

在可信的 HTTPS 静态发布站点放置原始可执行文件（不压缩），名称为
`zeroloop-executor-linux-amd64`、`zeroloop-executor-linux-arm64`、
`zeroloop-executor-darwin-amd64` 或 `zeroloop-executor-darwin-arm64`。
例如 `GOOS=linux GOARCH=amd64 go build -o zeroloop-executor-linux-amd64 ./cmd/zeroloop-executor`。
在可信发布环境核对文件的 SHA-256，使用不可变版本目录。校验和仅验证下载内容是否与配置一致，不能取代安装脚本来源信任。

在 Enrollment JSON 中添加可选 `Join`（未配置时不开放安装接口，原手工邀请仍可用）。以下是字段示意，必须换成实际地址、路径和 64 位小写十六进制摘要：

```json
{
  "Join": {
    "Origin": "https://enroll.example.com",
    "Center": "https://executor.example.com",
    "CenterCA": "/etc/zeroloop/center-ca.pem",
    "RenewalCA": "/etc/zeroloop/enrollment-server-ca.pem",
    "ReleaseBase": "https://releases.example.com/zeroloop/v1.0.0",
    "SHA256": {"linux-amd64": "REPLACE_WITH_RELEASE_DIGEST"},
    "Workers": {"worker-a": "/etc/zeroloop/worker-a-public.pem"}
  }
}
```

- Origin 是目标机能访问的 Enrollment **Redemption** TLS 入口，不是管理站点；同时用于续期。Center 是 Executor TLS 入口，不是 WebUI。两者均为不带路径和末尾斜线的 HTTPS origin。续期需要客户端证书，保留 TLS 透传。
- 首次下载和注册使用系统信任，私有 CA 应预装到目标机。不要关闭 TLS 校验。ReleaseBase 直接提供二进制，不使用重定向。只列出实际发布的平台。
- 两个 CA 文件仅放公有 CA 证书，Workers 配置该批节点允许的 Worker ID 和 Ed25519 签名公钥 PEM 路径。所有路径相对于 Enrollment 服务运行环境。安装包不含私钥。此版每个 Enrollment 实例使用同一组 Worker 信任配置。
- 接入请求暂存在单个 Enrollment 进程，重启后未完成的申请需要重新创建。多副本暂不支持跨副本核验。已有注册身份和权限仍由持久化存储管理。

也可设置 `Join.ReleaseDirectory` 为只读发布目录，`ReleaseBase` 为 `Origin` 加 `/releases`。启动校验 SHA-256，只提供已配置平台的固定文件名。开发栈自动配置本机平台，`WaitForWorkerKeys` 仅用于首次启动时等待开发 Worker 注册，公钥就绪前不能生成命令。开发 CA 使用方式见 [本地开发说明](../deploy/dev/README.md)。

## 接入步骤

1. Center Admin → Add or verify Executor（`/app/admin/enrollment`），输入机器名，点击 Generate command，再点击 Copy command。链接 5 分钟有效，下载不消耗请求，URL 不含注册令牌。
2. 在目标机使用专用非 root 账户执行。脚本按系统和架构下载校验，安装至 `~/.zeroloop-executor`。终端显示本机公钥指纹。
3. Center 注册页每 4 秒刷新待核验记录，逐字比对终端显示的 32 位十六进制指纹，只核验对应机器。若出现多条申请，不要按先后顺序选择。确认后安装链接关闭，仅选定的 CSR 可在 5 分钟领取窗口内取回证书。安装器自动开启前台连接，运行时启用证书续期。
4. Center Admin 每 5 秒刷新机器连接状态。在线不等于授权。管理员先给用户授权，再由用户在各 Agent 的 Executor access 中启用。
5. 退出后使用 `~/.zeroloop-executor/zeroloop-executor start` 重启。默认工作目录为 `~/.zeroloop-executor/work`，不是沙箱；Shell 权限来自本地运行账户。此版本不自动安装系统服务，不覆盖已有节点身份。

## 可选的用户服务

使用完成 join 的同一普通账户，先停止前台进程。安装后立即启动。Linux 需要运行中的 systemd 用户管理器，macOS 需要图形登录会话。服务不会自动开启 Linux linger。

```sh
cd ~/.zeroloop-executor
./zeroloop-executor service install
./zeroloop-executor service status
./zeroloop-executor service stop
./zeroloop-executor service start
./zeroloop-executor service restart
./zeroloop-executor service uninstall
```

- Linux 生成用户配置目录下的 `systemd/user/zeroloop-executor.service`，通过 `journalctl --user -u zeroloop-executor` 看日志。
- macOS 生成 `~/Library/LaunchAgents/com.zeroloop.executor.plist`。运行日志保留在安装目录的 `executor.log` 和 `executor.log.1`，各最多 4 MiB。
- 同一 outbox 只能有一个运行实例。退出信号触发停止接收新任务，最多给当前连接 30 秒回传结果。若超出宽限期，尚未完成的任务可能显示结果未知。重启会补交已持久化的结果，不重跑命令。
- 卸载保留安装目录、身份、工作目录和待提交结果。手改过的服务文件需自行核对，命令会拒绝覆盖和删除。
