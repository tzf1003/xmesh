# XMesh SaaS Agent

`xmesh-saas` 在当前用户下运行一个 Agent。每台机器只需登记到自己的平台账号。设备目录、配置和撤销由平台管理。设备间使用按请求授权的应用层连接。经典桌面版的接入方式见[托管部署](hosted.md)。

## 第一次接入

1. 登录 [控制台](https://xs2api.com/)，打开「命令启动」。新机器选择对应系统和架构的 SaaS 临时客户端。只在自己的设备上运行来自可信控制台的命令。命令校验对应文件的 SHA-256，退出后清理临时可执行文件。设备身份保留在当前用户的私有状态目录。
2. 把本机显示的配对码输入已登录的控制台。在本机核对所属账号、平台、设备通道的 SPKI 指纹、工作区及授权。只有设备管理员确认后才会完成登记。默认共享用户主目录下的 `XMesh Share`。指定已有子目录可用 `--workspace`，只读锁用 `--readonly`。
3. 在设备管理里检查版本、工作区和访问模式。可以在共享根目录内选择现有子目录、调整审计保留天数、应用配置或重启 Agent 实例。热重启会关闭旧的工具会话，保留管理通道。重启范围限于 XMesh 的 Agent 运行时。
4. 对于只能配置 URL 的 AI 客户端，复制控制台中的 `https://xs2api.com/t/<tenant>/mcp`，选择 Streamable HTTP 并在浏览器里核对 OAuth 授权。使用 `devices_list` 检查设备列表。

## 持久安装和本地 MCP

从 [SaaS 预发布](https://github.com/tzf1003/xmesh/releases/tag/saas-v0.1.0-saas.1) 获取对应平台的客户端及签名清单。受管安装、离线安装和签名验证见[发行手册](../scripts/saas/README.md)。首个预发布使用的[发行公钥](../scripts/saas/publisher.pub)指纹为 `SHA256:yUAeR/pizNofq5sV1wTGciyhHpoI5vooivze69rmPJc`。请通过可信渠道核对指纹。下面以命令已加入 PATH 为例，开发环境的 `rtk` 前缀在普通终端可以省略。

```sh
rtk xmesh-saas connect --server https://xs2api.com
rtk xmesh-saas status
```

`connect` 在前台运行。先退出同平台前台实例，再在需要本地 MCP 的机器上启用当前用户的后台连接器。首次启用会通过浏览器完成 OAuth PKCE 登录。macOS 使用 launchd，Linux 使用 systemd 用户服务和 Secret Service，Windows 使用当前用户登录任务。需要可用的系统钥匙串和交互登录会话。

```sh
rtk xmesh-saas connector enable --server https://xs2api.com
rtk xmesh-saas connector status
rtk xmesh-saas connector disable
```

优先导入启用命令显示的 `mcp-stdio.json`，由同一程序读取本地钥匙串并桥接到回环 HTTP。支持安全环境变量注入的客户端也可使用 `mcp.json` 模板。地址默认是 `http://127.0.0.1:17689/mcp`，端口被占用时自动选择备用端口。`/healthz` 仅表示本机服务就绪，`/status` 与 `/mcp` 需要本地 Bearer。平台 OAuth 授权与本地令牌分开管理。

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
- GitHub Actions 由设备管理员预先设置 `XMESH_SAAS_CI_ALLOWED_REPOS` 及 `XMESH_SAAS_CI_GITHUB_TOKEN`。仅授权可信的私有仓库，按 `owner/repo` 逗号分隔。管理员在控制台绑定或解绑仓库，作业使用设备服务账号运行。请通过设备的凭据管理设施提供令牌。
- Pi 在设备上运行，需 Node.js 22.19 或更高版本。提供方密钥由设备配置，账号可以在控制台选择模型、对话或重置上下文。见 [Pi 配置](../packages/saas-pi/README.md)。

## 迁移与更新

先完成进行中的任务，停止旧节点及其自动重启。控制台选择迁移，或使用以下命令。来源不唯一时追加 `--source` 指定旧节点状态目录。

```sh
rtk xmesh-saas connect --migrate --server https://xs2api.com
rtk xmesh-saas update --check
rtk xmesh-saas update
```

迁移校验原身份和同平台登记，在独立状态目录保存 `migration-backup` 和摘要，已绑定的节点从只读设置开始。未绑定的节点需要配对。原安装、CI、网络配置及经典授权由旧客户端保管。确认新节点在线并完成一次授权读取后再决定旧服务的保留方式。每次重启使用同一平台地址，省略 `--migrate`。回退时先停止 SaaS 实例和后台服务，再启动原节点，确保同一身份始终由单个实例持有。

`connector disable` 停止后台启动，`disconnect` 在确认后清除本机授权。平台上的设备登记需单独撤销。备份含设备私钥，按密钥材料保护和处置。更新程序只读取 SaaS 通道，按内置发行公钥验签并拒绝回退。更新后重启使用新版本。
