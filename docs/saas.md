# XMesh SaaS Agent

`xmesh-saas` 在当前用户下运行一个 Agent。每台机器只需登记到自己的平台账号。设备目录、配置和撤销由平台管理。设备间使用按请求授权的应用层连接。经典桌面版的接入方式见[托管部署](hosted.md)。

## 第一次接入

1. 登录 [控制台](https://xs2api.com/)，打开「命令启动」。新机器选择对应系统和架构的 SaaS 临时客户端。只在自己的设备上运行来自可信控制台的命令。命令校验对应文件的 SHA-256，退出后清理临时可执行文件。设备身份保留在当前用户的私有状态目录。
2. 把本机显示的配对码输入已登录的控制台。在本机核对所属账号、平台、设备通道的 SPKI 指纹、工作区及授权。只有设备管理员确认后才会完成登记。默认共享用户主目录下的 `XMesh Share`。指定已有子目录可用 `--workspace`，只读锁用 `--readonly`。
3. 在设备管理里检查版本、工作区和访问模式。可以在共享根目录内选择现有子目录、调整审计保留天数、应用配置或重启 Agent 实例。热重启会关闭旧的工具会话，保留管理通道。重启范围限于 XMesh 的 Agent 运行时。
4. 对于只能配置 URL 的 AI 客户端，复制控制台中的 `https://xs2api.com/t/<tenant>/mcp`，选择 Streamable HTTP 并在浏览器里核对 OAuth 授权。使用 `devices_list` 检查设备列表。

## 持久安装和本地 MCP

从 [SaaS 预发布](https://github.com/tzf1003/xmesh/releases/tag/saas-v0.1.0-saas.6) 获取对应平台的客户端及签名清单。受管安装、离线安装和签名验证见[发行手册](../scripts/saas/README.md)。首个预发布使用的[发行公钥](../scripts/saas/publisher.pub)指纹为 `SHA256:yUAeR/pizNofq5sV1wTGciyhHpoI5vooivze69rmPJc`。请通过可信渠道核对指纹。下面以命令已加入 PATH 为例，开发环境的 `rtk` 前缀在普通终端可以省略。

```sh
rtk xmesh-saas connect --server https://xs2api.com
rtk xmesh-saas status
```

`connect` 默认在前台运行。从 v0.1.0-saas.6 起，已安装客户端可在「命令启动」勾选「后台运行并在登录时启动」，或使用以下命令。先停止同一平台的前台实例。启动项按当前用户和平台隔离。需要限制文件写入时加 `--readonly`。

```sh
rtk xmesh-saas connect --server https://xs2api.com --background
```

后台服务沿用本机已确认的工作区、只读锁与连接器偏好。在「设备管理 → 连接器」确认设备和 MCP 权限，或在另一终端执行 `connector enable`。已运行的新版 Agent 通过当前用户的本机认证通道接收请求，CLI 首次启用会通过浏览器完成 OAuth PKCE 登录。设备在线只表示管理连接已建立。请以连接器就绪状态及 MCP 实际调用为准。macOS 使用 launchd，Linux 使用 systemd 用户服务和 Secret Service，Windows 使用当前用户登录任务。需要可用的系统钥匙串和交互登录会话。

```sh
rtk xmesh-saas connector enable --server https://xs2api.com
rtk xmesh-saas connector status
rtk xmesh-saas connector disable
```

优先导入启用命令显示的 `mcp-stdio.json`，由同一程序读取本地钥匙串并桥接到回环 HTTP。支持安全环境变量注入的客户端也可使用 `mcp.json` 模板。地址默认是 `http://127.0.0.1:17689/mcp`，自动模式在端口被占用时选择备用端口。设备配置指定固定端口后，启用中的连接器会先验证实际监听，试运行失败则回滚配置。`/healthz` 仅表示本机服务就绪，`/status` 与 `/mcp` 需要本地 Bearer。平台 OAuth 授权与本地令牌分开管理。

| 本地工具 | 用途 |
| --- | --- |
| `devices_list` | 获取当前租户的设备和在线状态 |
| `tools_search` | 按设备 ID 或别名检索当前获准调用的工具 |
| `tools_call` | 指定 `device`、`tool`、`arguments`，写入操作请预先生成独立的 32 位小写十六进制 `request_id` |
| `request_status` | 在同一连接器进程的两分钟窗口内查询请求状态。遇到 `unknown` 时先核实目标状态 |

## 连接与权限

- **自动连接**从中继开始，后台并行验证同网段地址、可达 IPv6、IPv4 和 STUN 映射。已验证的 QUIC 路径从下一次调用启用。连接失效时，下一次调用可经中继完成。WSS 不可用时设备通道可经 HTTPS 长轮询。控制台 HTTP/3 与设备 QUIC 分别协商。
- **仅云端中继**使用 `--route relay`，关闭本机设备直连和 STUN。HTTP 代理由 Go 的 `HTTPS_PROXY`、`HTTP_PROXY` 和 `NO_PROXY` 环境变量控制。企业网络需允许平台 HTTPS、OAuth 回调和本机回环通信。
- `connector status` 和控制台连接详情显示上一次协商路径、握手时间、计数与 trace。云端 URL 由 SaaS 解析 MCP 请求。使用本地连接器时，设备之间的工具帧在直连和中继路径都由端点加密。浏览器配置、CI 和 Pi 对话会经过管理服务。详见[私有连接契约](contracts/saas-private.md)。
- 初始开发权限覆盖已确认工作区内的文件操作与系统信息。最终范围还受平台 OAuth 上限、授权者选择和设备只读锁限制。服务端默认 `devices:read sys:* fs:read:*`。确需写入时在专用部署配置 `--scopes 'devices:read sys:* fs:*'` 并重新授权。SaaS Agent 不提供任意 Shell、远程桌面或主机电源控制。
- 在「CI 管理」保存 GitHub、GitLab、Gitea 或 Forgejo 来源，再进入设备的「CI 运行器」选择来源、范围和目标。先验证配置，再绑定。隔离运行需要设备预置可信镜像。本机模式下，工作流拥有当前执行账户的权限。只绑定可信目标。已有运行器需逐一确认接管。
- 在「Pi 模型中心」保存网关、凭据和多个模型，选择目标设备和模型子集，再确认下发。在设备的「Pi 对话」选择已生效的配置与模型。设备需要 Node.js 22.19 或更高版本和可用的系统凭据存储。详见 [Pi 配置](../packages/saas-pi/README.md)。
- 在「配置中心」预览模板，在「任务中心」核对各设备回执。上线、备份与撤销流程见[管理契约](contracts/saas-control.md)。

## 从经典版切换到 SaaS

自动切换适用于包含 Agent 角色的经典版节点。支持 macOS LaunchAgent、Linux systemd 用户服务和 Windows 当前用户登录任务。旧服务须通过 `xmesh serve` 运行，使用同一状态目录内的 `xmesh.yaml`。

在每台旧机器上，以安装经典版的同一个用户运行。先完成旧节点任务，尤其是正在执行的工作流。旧节点如果还承担 Gateway 或 Ingress，切换时这些入口会一起停止。请提前确认调用方的 SaaS MCP 入口。远程操作时，请使用独立于旧节点的终端会话，确保停机后仍能执行回退。

**通过控制台安装并切换**。平台部署支持自动切换的控制台和签名发行包后，打开「命令启动 → 自动切换」，选择目标系统、工作区权限和连接策略，复制整条命令到原机器上执行。安装器校验来源和目标后将客户端安装到当前用户目录。同机有多个节点时，在命令中的 `--switch` 后插入 `--source '/原节点状态目录'`，Windows 则在 `-SwitchNode` 后插入 `-Source 'C:\原节点状态目录'`。路径应为绝对路径。安装选项放在括号或脚本块内。

**已安装支持切换的客户端**。默认平台为 `https://xs2api.com`，直接执行以下命令。

```sh
xmesh-saas switch
```

- 客户端命令 `xmesh-saas switch` 可加 `--dry-run` 预览来源、目标和工作区。多个节点用 `--source "旧节点的绝对状态目录"` 选择来源。可加 `--readonly` 锁定工作区只读，或用 `--route relay` 限制为中继。私有部署的切换与回退须使用相同的 `--server https://mesh.example.com`。
- 已登记的设备沿用同平台绑定。未登记时先把配对码输入控制台。核对归属、证书指纹和目录，确认后才会停用旧服务并导入。
- 等终端显示管理连接在线，再用 `devices_list` 核对设备并做一次获授权的文件读取。连接器授权、CI 运行器接管和 AI 客户端 MCP 配置分别管理。
- 导入、启动或管理连接确认失败时，程序会尝试恢复原服务。异常退出后可用下面的回退命令继续恢复。若系统无法确认 SaaS 已经停止，先检查该平台的后台服务和实例占用，再重试回退。

### 回退到经典版

先结束 SaaS 上的任务，再在同一台机器运行。使用 `rollback --dry-run` 可预览目标。

```sh
xmesh-saas rollback
```

回退按本机切换记录停止此次安装的 SaaS 登录服务，恢复旧节点之前的运行和自启状态。原配置、SaaS 本机授权、平台登记与迁移备份继续保留。再次执行 `switch` 会核对来源和备份，匹配后复用。服务登记、身份或目录策略有变化时请先核实。已有独立 SaaS 实例和先前手动迁移的设备没有这份切换记录，继续按原方式管理。

### 手动迁移与更新

前台节点、系统级服务和自定义安装可使用手动迁移。完成进行中的任务，停止旧节点及其自动重启。在控制台选择「手动迁移」，或使用以下命令。来源不唯一时追加 `--source` 指定旧节点状态目录。

```sh
rtk xmesh-saas connect --migrate --server https://xs2api.com
rtk xmesh-saas update --check
rtk xmesh-saas update
```

迁移校验原身份和同平台登记，在独立状态目录保存 `migration-backup` 和摘要，已绑定的节点从只读设置开始。未绑定的节点需要配对。原安装、CI、网络配置及经典授权由旧客户端保管。确认新节点在线并完成一次授权读取后再决定旧服务的保留方式。每次重启使用同一平台地址，省略 `--migrate`。回退时先停止 SaaS 实例和后台服务，再启动原节点，确保同一身份始终由单个实例持有。

`connector disable` 仅停用本机 MCP，设备管理、Pi 与 CI 继续运行。控制台可管理官方服务的下次登录自启。需要解除绑定时，`disconnect` 在本机确认后移除官方启动项并清除本机授权。平台上的设备登记需单独撤销。备份含设备私钥，按密钥材料保护和处置。更新程序只读取 SaaS 通道，按内置发行公钥验签并拒绝回退。更新后重启使用新版本。

从 `v0.1.0-saas.7` 起，GitHub 版本列表查询触发限流时，客户端会改从该仓库的公开发布订阅查找版本。旧版设备遇到这一情况时，可用 `xmesh-saas update --check --version v0.1.0-saas.7` 核对目标，确认后执行 `xmesh-saas update --version v0.1.0-saas.7` 并重启 Agent。

### 本机工作区授权

暂停该平台的 Agent 后，在设备终端执行 `xmesh-saas approve --server https://xs2api.com --workspace /absolute/workspace`。仅在允许平台授予工作区写权限时添加 `--unlock-readonly`。核对平台、设备、证书指纹和路径后确认。已有待重启配置时请先完成应用或回滚。下次启动项需使用新工作区，启动参数 `--readonly` 仍会限制写入。连接器的启停与重新授权可在 Agent 运行时执行。
