# xmesh 托管平台部署与验收

`xmesh-server` 在一个 HTTPS 端口上提供账号控制台、OAuth 授权、租户 MCP 和设备中继。客户端 `xmesh` 保留本地 Agent、可选 Gateway、离线配对和原有网络路径。两端应使用含 `bind` 与 `xmesh-server` 的同一版构建。可以先用隔离验收验证整条链路。

## SaaS Agent 与反向代理

[设备工作台](saas.md#在控制台操作设备)使用 `GET /v1/workspace` 的 WebSocket Upgrade，子协议为 `xmesh-workspace-v1`。反代应传递原始 Host、Origin、Cookie、Upgrade 和子协议，支持二进制文件的 Base64 文本分块与长连接，关闭此路径的缓存与请求体记录。设备侧 HTTPS 长轮询只替代设备链路，浏览器工作台仍需 WSS。

[SaaS 客户端](saas.md)使用独立签名通道。按[发行手册](../scripts/saas/README.md)导出已验签的六平台客户端，给服务添加 `--saas-client-dir /saas` 只读挂载。`--client-dir` 可同时为经典客户端提供下载。确保反向代理保留 Host、WebSocket Upgrade 和子协议，对 `/v1/device-poll` 的普通 HTTPS POST 禁用缓存与响应缓冲，读超时应覆盖长轮询。启用 `--device-websocket` 同时提供两条设备通道。浏览器端可在 Cloudflare 边缘使用 HTTP/3，回源使用经过证书验证的 HTTPS。

默认平台的自动模式会后台尝试 `stun.xs2api.com:3478`。公网 STUN 需要独立的 DNS 直连记录和 UDP 服务，建议部署在独立主机。自建平台通过 `--stun 主机:端口` 显式指定。见 [STUN 运维](../internal/saasstun/README.md)和[私有连接契约](contracts/saas-private.md)。STUN 不可达时仍能使用局域网候选和中继。

## 在开发机验证

在仓库根目录执行下列命令，需要 `go.mod` 指定的 Go 版本和 Python 3.11 或更新版本。验收适用于 macOS、Linux。

```sh
rtk go build -o ./bin/xmesh ./cmd/xmesh
rtk go build -o ./bin/xmesh-server ./cmd/xmesh-server
rtk python3 scripts/accept_hosted.py --server ./bin/xmesh-server --binary ./bin/xmesh
```

如已安装桌面开发依赖和 Google Chrome，可继续执行 `rtk node scripts/accept_hosted_browser.cjs`。脚本使用独立浏览器上下文完成注册、同意、PKCE 换票、读取和撤销，输出截图及 `browser.json` 到 `bin/hosted-proof/`。可用 `SERVER_BIN`、`CLIENT_BIN`、`PROOF_DIR` 更换路径。

验收器在临时目录启动一个服务端和两个同名节点，使用随机账号、环回端口和专用工作区。它会注册、绑定、授权、读回文件、重启、检查隔离与撤销。最后阶段仅在临时配置中授予第一台设备写文件、执行固定输出及交互终端的权限，并验证另一台设备保留只读权限。结束时进程退出，临时目录清理。最后一行的 `result` 应为 `PASS`。

## 打开控制台

```sh
rtk ./bin/xmesh-server --local --listen 127.0.0.1:9443 --state-dir "$HOME/.xmesh-server-preview"
```

访问 `https://127.0.0.1:9443/`。本机预览使用专属自签名证书，浏览器会提示信任状态。确认地址是自己刚启动的环回服务。`loopback.pem` 同时包含私钥，请保留在状态目录中。预览端点只供本机使用，远程云客户端需要能访问的受信任域名。

1. 注册账号。管理员设置 `XMESH_SIGNUP_CODE` 后，新用户需输入相同邀请码。每个账号拥有独立租户。
2. 在目标设备上用 `xmesh setup` 或桌面向导完成本机设置并启动服务。首次接入建议选只读和一个专用工作目录。确认 `xmesh bind --help` 可用。
3. 在控制台选择「添加设备」，点击「打开 xmesh」。也可以在桌面端的「设备 → 服务器绑定」使用剪贴板中的链接，或选 HTTPS 备用链接在同源页面打开应用。请核对域名、完整 SPKI SHA-256 指纹、工作区和授权后再确认。使用后清空剪贴板。绑定链接属于一次性秘密，10 分钟有效。
4. 控制台刷新显示设备在线后，复制专属 MCP 地址 `https://域名/t/租户标识/mcp`。在支持 Streamable HTTP 的客户端选择 OAuth，通过浏览器登录并核对客户端名、回调和权限，再授予访问权。调用 `devices_list` 检查别名。授权或设备更新后重新读取 `tools/list`。
5. 控制台「撤销」取消该设备在租户下的登记并关闭旧连接。客户端 `xmesh unbind` 只清除本机绑定，平台保留离线记录，需在控制台撤销以释放名额。重新绑定前先核对并移除旧授权。

### 用一条命令接入设备

登录控制台，打开「命令启动」。在目标设备选择适用的方式，复制命令到终端执行。

- **已安装的 macOS 桌面版**。运行后点「获取配对码」。该操作连接当前选中的常驻节点，首次使用先完成本机设置。请仔细检查已有的 `tag:*` 和 `tag:ingress` 授权。
- **已安装的命令行版**。运行 `xmesh connect --server https://mesh.example.com`。它会以独立身份启动前台只读节点，默认共享主目录中的 `XMesh Share`。指定已有子目录可用 `--workspace <目录>`。节点仅授予 `fs.read` 和 `sys.info`，本机服务的节点配置和密钥保持独立。
- **新机器**。选择「免安装」下的系统和芯片架构。macOS 和 Linux 需要 `curl`，分别使用 `shasum` 和 `sha256sum`。Windows 使用 PowerShell。命令下载同源客户端，校验 SHA-256 后运行，结束时清理临时程序。仅从受信任的平台复制命令。

将本机显示的 10 位配对码输入已登录的控制台。只输入自己设备上的配对码。回到客户端，核对平台、邮箱、证书公钥指纹、共享目录和权限，再确认绑定。若使用桌面版，先点「已输入并确认」。控制台会跟进设备上线状态。命令行版按 Ctrl+C 停止，重新运行时可复用绑定，仍需在本机确认共享范围。撤销后可在命令窗口勾选「已撤销的设备重新配对」或添加 `--forget`，在本机确认后清除独立绑定并重新配对。平台登记和设备身份保留。

### 命令行绑定

交互式 `xmesh bind <链接>` 会显示确认信息，但链接可能进入 shell 历史和进程参数。自动化时建议由已核对域名及公钥的调用方通过标准输入传入，使用 `xmesh bind --stdin --yes --state-dir <当前节点状态目录> --name <设备名>`。仅在已经完成上述人工确认时使用 `--yes`。状态目录必须与常驻节点一致，每个节点当前使用一个托管平台。

如果兑换成功而本机发布绑定文件中断，可用 `xmesh bind --resume --state-dir <同一目录>` 完成原子替换。响应途中中断时，同一设备和名称在首次兑换后 60 秒内可重试原链接。超时后请检查控制台的登记情况，必要时撤销旧记录并生成新链接。原来的 `xmesh pair` 和 `xmesh cloudflare invite` 可继续使用，迁移时可先验证新链路，再按需要停用旧入口。

## 部署在独立主机

为服务准备独立系统账户、持久化的私有状态目录（Unix `0700`）、域名和含中间证书的 TLS 证书链。下例以支持监听 443 的服务账户运行。公网注册前建议先配置 `XMESH_SIGNUP_CODE`，通过部署系统的密钥管理注入。默认允许自助注册。

```sh
rtk ./xmesh-server --listen :443 --issuer https://mesh.example.com \
  --cert /etc/xmesh-server/fullchain.pem --key /etc/xmesh-server/key.pem \
  --state-dir /var/lib/xmesh-server --surface unified
```

- 如需在控制台提供下载，将版本目录与 `manifest.json` 放在专用只读卷，传入 `--client-dir <目录>`。清单结构为 `{"version":"1.2.3","sha256":{"linux-amd64":"<64 位小写十六进制>"}}`，对应 `1.2.3/xmesh-linux-amd64`。服务启动时校验清单及每个文件的摘要。每次更新使用新版本号，切换只读目录并重启服务。未配置时可使用已安装版的命令。
- `--issuer` 使用与浏览器地址一致的小写 HTTPS 源，标准端口省略 `:443`，保留其他端口。默认可直连服务或用四层 TCP 透传。设备握手用 `device.xmesh.invalid` 作为 SNI 提示，浏览器用真实域名。两类连接都需要到达同一实例，HTTP Host 始终为平台域名。
- 当 CDN 或反向代理终止公网 TLS 时，在上例添加 `--device-websocket`，将 `--listen` 改为代理可达的内网地址。代理需保留真实 Host，用 HTTPS 连接并校验上游，支持 `GET /v1/device-transport` 的 HTTP/1.1 WebSocket Upgrade 和 `Sec-WebSocket-Protocol`，允许长连接。关闭响应缓存和流式结果缓冲，日志省略查询串。设备端需支持 [WSS 内的双向 TLS](contracts/relay.md#https-反向代理)。
- 公网控制台与 MCP 可通过边缘网关协商 HTTP/3，保留 HTTP/2 和 HTTP/1.1 兼容。设备握手使用 WSS。公网 HTTPS 证书和设备所固定的服务端公钥可以分别管理。绑定时核对 `xmesh-server --cert` 对应的公钥指纹。边缘证书单独续期不会改变设备信任。
- `GET /healthz` 返回 `{"ok":true}` 表示 HTTPS 可用。DNS、证书链、出站代理、跨网回连和外部 MCP 客户端需在目标网络复验。保持系统时钟同步，设备签名时间窗口为 60 秒。续签应复用已固定的公钥，换密钥时需重新核验并绑定。
- 本版使用单进程、单主机、本地事务文件。请将整个状态目录置于支持文件锁与原子重命名的本地卷。定期停机备份整个目录和 TLS 密钥，恢复时同时保留服务域名、密钥和最新撤销状态。严禁多实例共写或回滚到已撤销授权仍有效的旧快照。

## 授权和数据范围

账号工作台以 `--scopes` 为基础，默认可测试系统和只读文件工具。对管理连接在线的 SaaS Agent，可用 `--saas-workspace-grants "fs:write:studio pty:studio"` 单独允许账号在设备 `studio` 上写入工作区、打开本机已批准的终端。参数默认为空，支持按需选择其中一项。别名匹配所有租户中同名设备，`*` 匹配所有设备。附加授权随对应管理连接结束而失效。经典节点和 OAuth 客户端继续使用原有权限。终端具有设备系统用户权限。

`--scopes` 指定 OAuth 动态注册上限，默认为 `devices:read sys:* fs:read:*`。默认范围不含命令执行，[SaaS 设备的开启步骤](saas.md#让-claudeai-等-mcp-客户端执行命令)包含所需的 `exec` 范围。客户端和用户可缩减授权。设备端独立执行 `agent.authz`、`agent.cwd_policy` 及 `agent.policy`。`tag:*` 同样匹配 `tag:ingress`，请审核所有匹配的规则。平台有能力查看转发中的参数和结果，务必只信任自己认可的运营方。设备侧可从以下只读授权起步，合并到节点已有配置并移除冲突的宽泛授权。

```yaml
agent:
  authz:
    tag:ingress:
      tools: [sys_info, fs_read, fs_list, fs_stat]
      backends: []
```

| `--surface` | 调用方式 |
| --- | --- |
| `full`（默认） | 按设备列出，如 `workstation__fs_read` |
| `unified` | 相同输入结构的工具合并，调用 `fs_read` 时传 `device` 和 `path`。有参数冲突时使用 `tools_search` 和 `tools_call` |
| `compact` | 控制工具按权限列出。用 `tools_search` 查询设备和工具名，再用 `tools_call` 传 `device`、`tool`、`arguments` |

设备传输使用固定公钥的 WSS 和 `xmesh-link-v2`。120 秒内的短暂中断可恢复存活的逻辑会话。进程重启需要客户端重新初始化 MCP 会话，请先确认有副作用的调用状态再决定是否重试。Edge 终止 MCP，内层端到端加密字段处于保留状态。平台持久化账号、设备公钥、授权状态、订阅和计数，工具参数和结果仅在转发时处理。服务端返回随机的 `_meta["xmesh/trace_id"]`，可与设备本地审计的 `trace_id` 对账。

## 配额与支付

用量按 UTC 自然月累计。基础套餐默认为 Free，允许 2 台设备和每月 10,000 次工具调用。Pro 允许 20 台和每月 1,000,000 次。一次 `tools/call` 准入计一次，包含返回工具错误的调用。流量按参数及结果 JSON 的字节数计量，不设月流量上限。

### 为指定租户解除设备数和月请求数上限

1. 从目标租户登录后的 `GET /v1/me` 或 `GET /v1/overview` 响应中取得 `tenant_id`。在服务端私有目录准备文本文件，仅授予服务进程读取权限。文件应放在 `--client-dir` 和其他公开下载目录之外。
2. 每行填写一个完整 ID，例如 `t-0123456789abcdef0123456789abcdef`。服务端去除每行首尾空白并忽略空行，只精确匹配 `t-` 后接 12 至 64 位小写十六进制字符的 ID。邮箱、通配符和注释都会导致校验失败。
3. 在 `xmesh-server` 的运行环境中设置 `XMESH_UNLIMITED_TENANTS_FILE=/etc/xmesh-server/unlimited-tenants.txt`，将路径换成实际文件路径。服务在启动时读取文件，读取失败或任一行的 ID 非法都会导致启动失败。未设置变量、空文件或只有空白行时，所有租户沿用基础套餐。
4. 重启 `xmesh-server`，用目标租户核对[概览](contracts/schemas/examples/hosted-overview-unlimited.json)中的 `usage`。`plan` 应为 `unlimited`，`device_limit` 和 `request_limit` 均为 `-1`，`checkout_enabled` 为 `false`。

请求和字节数继续累计。单次请求和传输大小限制、速率保护、OAuth scope、设备侧策略和每租户 16 个待使用绑定链接的上限仍生效。

**已有 Stripe 订阅不会自动取消。** 已绑定的客户仍可按原条件进入管理门户。如需停止续费，请在门户单独取消订阅。

增删 ID 或更改环境变量后都需重启服务。移除 ID 后，租户按当时的订阅状态恢复 Free 或 Pro，当月用量和全部设备登记保留。若当月请求数已达到恢复后的上限，后续调用会受限。设备超额时优先允许最早绑定的设备，用户可在控制台撤销多余设备。

### Stripe 订阅

使用 Stripe 时，通过密钥管理同时注入 `XMESH_STRIPE_SECRET_KEY`、`XMESH_STRIPE_PRICE_ID`、`XMESH_STRIPE_WEBHOOK_SECRET`，为 `https://域名/v1/billing/webhook` 配置 Checkout 和订阅事件，启用 Customer Portal。详细事件、取消和重试规则随服务端包的 `billing.md` 提供，仓库原文在 `internal/hostbilling/README.md`。正式启用前请在自己的 Stripe 测试账户完成购买、续费、取消和退款核对，测试与生产环境分开保存状态。
