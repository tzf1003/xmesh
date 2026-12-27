# 独立托管平台

## CTR-HOSTED-01

[拆分 RFC](../design/21-split-bootstrap-saas-rfc.md) 的 P0 边界由[架构约束](../constraints/architecture.md#con-arch-02)和[网络约束](../constraints/network.md#con-net-08)定义。本文以单主机 `xmesh-server` 为准。管理面使用 HTTPS JSON，云端工具使用 [OAuth 保护的 MCP](oauth-authz.md#ctr-oauth-01)，设备通过[绑定](bootstrap.md)和[中继](relay.md)接入。

### 本机与平台

| 启动方式 | 行为 |
| --- | --- |
| `xmesh serve --local` | 开发用本机节点，保留回环 Agent。可使用已有本机 Gateway 和 PAT |
| `xmesh serve --local-only` | 回环 Gateway 使用 PAT，Agent 在进程内提供服务，无需启动设备网络监听。显式启用 Tailnet、Direct 或 Cloudflare 时，命令行会解除服务单元的 `--local-only` 限定 |
| `xmesh serve` 配置 `ingress` | 自托管单主体 OAuth，沿用原 `xmesh.yaml`、口令和设备配对 |
| `xmesh-server --state-dir <目录> --local` | 仅允许回环监听，按实际监听地址生成 HTTPS 源，自建并复用 `loopback.pem`。不得同时指定 `--issuer`、`--cert`、`--key` |
| `xmesh-server --state-dir <目录> --issuer <源> --cert <链> --key <私钥>` | 独立部署，校验证书主机名和有效期。`--listen` 默认 `127.0.0.1:9443`，与对外公布的源分开配置 |

两个节点本地模式都允许已有有效绑定的 Agent 主动建立出站 WSS。未绑定时本机使用、离线 `xmesh pair` 和设备直连均可独立运行。平台本地模式也使用 TLS、账号、OAuth 和指纹固定。更换回环端口会改变源，保留原状态目录与监听地址才能沿用原链接所指的源和密钥。

平台状态目录须独立、私有（Unix `0700`），禁止文件系统根目录。进程持有 `server.lock`。账号、计量和设备登记分别保存在 `accounts/`、`billing/`、`enrollments.json`。`tenants/<tenant>/` 下的设备身份、信任和 `oauth/` 仅归该租户使用。不得在两个发行者之间复用 OAuth 状态目录。

### 源和请求边界

平台源 `O` 是不带路径、末尾斜杠、用户信息、查询或片段的 `https://host[:port]`。允许 ASCII 域名、IPv4、方括号 IPv6，端口用规范十进制 `1..65535`，全长上限 300 字节。浏览器与设备共用该源的域名和端口，直连与反代的设备握手规则见 [CTR-RELAY-01](relay.md#ctr-relay-01)。

平台要求 TLS 和与 `O` 一致的 HTTP Host（含显式端口，忽略大小写），否则 `421 misdirected_request`。`RawPath` 非空或路径含反斜杠返回 `400 invalid_path`。响应设置 `Cache-Control: no-store`、`Referrer-Policy: no-referrer`、`X-Content-Type-Options: nosniff`。普通请求体上限 64 KiB，账号 JSON 另限 8 KiB，`/mcp` 为 16 MiB，计费 webhook 为 1 MiB。

### 控制台 HTTP

账号及设备管理的 POST 请求发送 `Origin: <O>` 和 `Content-Type: application/json`，每次一个 JSON 对象。账号接口的 GET 若带 Origin 也需同源。会话 Cookie 由注册或登录成功的响应设置。管理操作从会话取得租户，调用方不得在请求体里指定 `tenant_id`。错误形状为 `{"error":"<code>"}`。

| 方法和路径 | 请求 | 成功响应 |
| --- | --- | --- |
| `GET /healthz` | 无需登录 | 200 `{"ok":true}` |
| `GET /v1/device-transport` | 启用 `--device-websocket` 后接受 `xmesh-mtls-v1` 升级 | 101，随后完成[内层设备认证](relay.md#https-反向代理) |
| `POST /v1/signup` | `email`、`password`，平台设置 `XMESH_SIGNUP_CODE` 时加 `signup_code` | 200 `{tenant_id,email}`，创建账号及独立租户 |
| `POST /v1/login` | `email`、`password` | 200 `{tenant_id,email}`，签发会话 |
| `GET /v1/me` | 会话 | 200 `{tenant_id,email}` |
| `POST /v1/logout` | `{}` | 200 `{"ok":true}`，清除当前会话 |
| `GET /v1/overview` | 会话 | 200 [概览](schemas/examples/hosted-overview.json)，含 `mcp_url`、设备及用量 |
| `GET /v1/workspace` | 账号会话、同源 Origin、`xmesh-workspace-v1` | 101，建立[设备工作台](#设备工作台)的 WSS 连接 |
| `POST /v1/connect/start` | 目标设备，`{}`，无 Origin | 201 `{code,device_code,expires_at,interval}` |
| `POST /v1/connect/approve` | 同源登录会话，`{code}` | 200 `{"ok":true}`，配对码过期、已使用或无效为 409 |
| `POST /v1/connect/poll` | 目标设备，`{device_code}`，无 Origin | 等待 202 `{"pending":true}`，通过 200 `{url,email}`，失效 410 |
| `POST /v1/bootstrap` | 会话和 `{}` | 201 [一次性链接](bootstrap.md#ctr-boot-01) |
| `POST /v1/revoke` | 会话和 `{"device_id":"<设备 ID>"}` | 200 `{"ok":true}`，撤销本租户登记与信任 |

配对请求限制为 1 KiB 的严格 JSON 对象，参数只放在正文。10 位配对码有效 10 分钟，设备同时保管 32 字节随机值的无填充 Base64URL 编码，轮询间隔 2 秒。浏览器只提交配对码，设备凭随机值读取审批结果。首次领取后的 60 秒内可重取同一结果，原配对截止时间仍生效。进程重启会清空配对请求。审批复用现有登记和链接限额。设备核对同源的绑定链接，向用户展示授权邮箱和访问范围，本地确认后再兑换。

可选 `GET /client/manifest.json` 列出当前版本和可下载文件的 SHA-256。版本路径 `/client/<version>/xmesh-<os>-<arch>` 支持 `darwin`、`linux` 和 `windows` 的 `amd64`、`arm64`，Windows 文件后缀 `.exe`。`mac-dmg` 对应 `xmesh-mac-arm64.dmg`。仅清单列出的版本文件允许公开缓存，接受 GET、HEAD 和字节范围。命令使用控制台的 HTTPS 源并校验哈希，不含账号凭据或配对码。

邮箱去除首尾空白并转小写，最多 254 字节。密码须为有效 UTF-8，至少 8 个字符、最多 1024 字节，禁止全空白。平台保存独立盐的 Argon2id 校验值。每个账号创建一个 `t-` 加 32 位小写十六进制的租户 ID，协议接受 `^t-[a-f0-9]{12,64}$`。会话 Cookie 使用 `Secure`、`HttpOnly`、`SameSite=Lax`、`Path=/`，绝对有效期 7 天，每租户最多 16 个会话，服务端保存令牌摘要。控制台会话、OAuth Bearer 和设备证书各有独立用途。

注册按来源 IP 每小时 5 次，登录每分钟 30 次，超限返回 `429 rate_limited` 与 `Retry-After`。同一邮箱的失败预算为 15 分钟 5 次，与 OAuth 账号验证共享。无效凭据返回 `401 invalid_credentials`，邮箱重复返回 `409 email_in_use`，错误注册码返回 `403 invalid_signup_code`。管理操作无会话返回 `401 login_required`，Origin 错误返回 `403 invalid_origin`。跨租户或未知设备的撤销返回 `404 unknown_device`。

### 设备工作台

浏览器使用同源账号 Cookie，握手要求唯一、与平台源完全一致的 `Origin`，路径不带查询参数。每个租户最多 16 条工作台连接。一条连接绑定一台设备、一个下游调用方和至多一个终端。工具目录来自该设备的 MCP 会话，与 `--surface` 的外部展示形式相互独立。

1. 浏览器在 12 秒内发送首个 JSON 文本帧 `{"device_id":"…"}`，上限 1 KiB。平台根据会话租户、登记、在线状态、`devices:read` 和套餐选择设备。返回 `device_id`、`alias`、`tools`、外部工具名数组 `external`、`terminal_scope` 和 `write_scope`。工具项包含名称、说明及输入 Schema。权限提示反映平台上限，操作是否可用以实际目录为准。
2. 调用帧如 `{"id":1,"tool":"fs_list","arguments":{"path":"."}}`，上限 2 MiB。每个连接的正整数 ID 严格递增且小于 2⁵³，参数必须是对象。最多并发 6 个请求，单次上限 90 秒，响应按 ID 匹配。成功帧含 `id` 和 MCP `result`，工具错误保留 `isError`。协议错误含 `error` 和可选的 `id`。`{"cancel":1}` 取消等待中的请求，已执行的副作用由用户核实。
3. 平台使用服务端 `--scopes`、真实设备别名和后端过滤目录。当前登记代际的 SaaS v2 管理通道在线时，账号工作台可叠加 `--saas-workspace-grants` 指定的 `fs:write:<别名>` 和 `pty:<别名>`。使用附加权限的连接随管理通道关闭或替换而失效。调用与租户 MCP 复用授权、准入、用量、追踪和设备审计路径。请求和回包复核账号、设备登记与信任代际。空闲时也会检查授权。目录变化和链路丢失会使旧连接失效，连续 15 分钟没有入站请求时关闭连接。浏览器重连不重放命令或写入。
4. PTY 仅允许在当前连接打开、读写、调整大小、发信号和关闭。打开仅接收尺寸和可选起始目录。后续请求必须携带该连接创建的会话 ID。断开时尝试关闭会话。Agent 对孤立会话另有清理机制。授权边界见[设备管理契约](saas-control.md#登记与权限)。

### 工具目录与调用

`xmesh-server --surface` 选择平台向 MCP 客户端发布的工具形式，默认 `unified`，可选 `compact`、`full`。其他非空值启动失败。默认的列表长度随工具种类增加，与设备数量无关。该参数独立于节点 Gateway 的 `tool_surface`。三个模式都按同一租户、设备登记、套餐上限和 OAuth scope 过滤目标，`devices_list` 需要 `devices:read`。平台 `--scopes` 默认 `devices:read sys:* fs:read:* exec:*`。

下表以读取别名为 `workstation` 的设备上的 `marker.txt` 为例。各行都是 MCP `tools/call` 请求的 `params`。

| `--surface` | `tools/list` 中的设备工具 | 调用示例 |
| --- | --- | --- |
| `unified` | 同名、输入 Schema 一致且可合并的工具只发布一次，增加必填字符串 `device`。同时提供搜索与通用调用 | `{"name":"fs_read","arguments":{"device":"workstation","path":"marker.txt"}}` |
| `compact` | 仅保留目录与通用调用入口，不逐项发布设备工具 | `{"name":"tools_call","arguments":{"device":"workstation","tool":"fs_read","arguments":{"path":"marker.txt"}}}` |
| `full` | 每台设备分别发布 `<别名>__<工具>`，按 [CTR-GW-01](gateway.md#ctr-gw-01) 限长。直接使用原参数 | `{"name":"workstation__fs_read","arguments":{"path":"marker.txt"}}` |

`unified` 和 `compact` 共用以下规则。

- `tools_search` 需要 `devices:read`。可选 `device` 精确匹配别名，`pattern` 对原工具名做忽略大小写的子串匹配，空串或 `*` 匹配全部。返回的 `tools` 每项含 `device`、`tool`、`description`、`inputSchema`，仅列出已授权、仍登记且会话可用的目标。
- `tools_call` 要求明确的 `device` 和原始 `tool`，可选 `arguments` 对象原样传给目标。内层 `arguments.device` 属于工具本身。选择器仅在当前授权目录查找，缺少目标或无法匹配时返回 `invalid_or_unavailable_target`，不会改派其他设备。
- 调用或 `tools_search` 指定的设备尚未载入本会话，或连接已更换时，平台先刷新目录再处理，客户端无需重新读取 `tools/list`。
- `unified` 只合并名称合法、输入类型为对象且未占用 `device` 属性的工具。`devices_list`、`tools_search`、`tools_call` 为保留名。同名工具的输入 Schema 冲突或与路由字段冲突时，使用 `tools_search` 和 `tools_call` 按设备访问。直接调用合并工具时，平台取出顶层 `device`，其余参数交给原工具。

`tools/list` 遇到尚未返回过工具表的在线设备（新 MCP 会话，或设备连接已更换）时，最多等待 8 秒让设备返回工具表。8 秒内仍未返回的设备，在它成功返回、重新连接或过去 1 分钟之前只等待 1 秒。其余情况最多等待 1 秒，较晚的设备通过 `tools/list_changed` 补入。首次调用在目标工具可用后立即继续，不等待其他设备。

三种模式调用前均复核真实后端、工具权限和参数。`tools_call` 本身可见不授予对任意工具的调用权。实现见 [catalog.go](../../internal/hosted/catalog.go) 和 [edge.go](../../internal/hosted/edge.go)。

### 租户、会话与计量

1. 概览的 `mcp_url` 为 `O/t/<tenant>/mcp`。平台按路径选择已存在的租户，未知租户返回 `404 unknown_tenant`。每个租户使用独立 OAuth 服务、MCP HTTP 会话空间、设备目录和中继管理器。登录时必须再次核对邮箱所属租户。
2. MCP 会话空闲超时 15 分钟。SDK 身份绑定租户、`client_id`、授权族和排序后的有效 scope。刷新保留授权族，收窄 scope 后须重新建立会话。工具目录按授权过滤，调用时复核设备 ID、信任代际、登记、scope、参数和准入。显示别名只用于展示和匹配工具权限，目标连接始终按本租户的设备 ID 选择。
3. `devices` 只含本租户已登记且有对应信任的设备。`name` 为租户内别名，`online` 包含 `online` 与 `unstable`，`bound_at` 为登记时间。在线时 `last_seen` 为当前时间，离线时使用进程最近观察值，未知为 `null`。
4. `tools/call` 分发前按租户检查配额，准入失败返回工具错误 `quota_unavailable`。每次准入成功后 `requests` 加一，包括随后返回工具错误的调用。`rx_bytes` 和 `tx_bytes` 分别累计参数与结果的字节数。流量只计量，不设月流量上限。三项计数均为非负整数。
5. 平台可在绑定、中继、工具调用进行额外准入。计量事件仅含租户、设备、追踪 ID、工具组、长度、耗时和失败标志等元数据。设备侧继续执行 `agent.authz`、路径、命令、沙箱与配额规则，见 [CTR-AUTHZ-01](oauth-authz.md#ctr-authz-01)。

### 套餐与用量

`GET /v1/overview` 的 `usage` 返回当前生效的套餐。`period` 为 UTC 自然月 `YYYY-MM`，`checkout_enabled` 和 `portal_enabled` 分别表示能否发起结账和打开 Stripe 客户门户。

| `plan` | `device_limit` | `request_limit` | 含义 |
| --- | ---: | ---: | --- |
| `free` | 2 | 10000 | 默认基础套餐 |
| `pro` | 20 | 1000000 | 订阅生效时的基础套餐 |
| [`unlimited`](schemas/examples/hosted-overview-unlimited.json) | -1 | -1 | 设备数和月请求数不限，`checkout_enabled=false` |
| `""` | 0 | 0 | 计量读取失败，`period` 为空串，三项计数为零，两个支付开关均为 `false` |

只有 `unlimited` 可以使用 `-1`，且两项上限必须同时为 `-1`。基础套餐的两项上限均为正整数。读取计量失败时，平台拒绝新增设备和工具调用。

`xmesh-server` 启动时可通过 `XMESH_UNLIMITED_TENANTS_FILE` 指定服务端私有的只读文本文件。每行去除首尾空白，跳过空行，其余每行必须是一个符合 `hostwire.ValidTenant` 的完整租户 ID（`^t-[a-f0-9]{12,64}$`）。文件读取失败或任一 ID 非法时启动失败。未设置变量、文件为空或只含空白行时，所有租户使用基础套餐。

平台仅对完整 ID 精确匹配的租户应用 `unlimited`。单次请求和传输大小限制、速率保护、OAuth scope 及[每租户最多 16 个待使用绑定链接](bootstrap.md#ctr-boot-01)仍生效。匹配期间禁止新建 Checkout 会话。`portal_enabled` 仍由 Stripe 是否启用和租户是否已绑定客户决定。已有订阅按原约定续费，不自动取消。

文件或环境变量变更在重启后生效。移除匹配后按届时的订阅状态恢复 `free` 或 `pro`，保留当月用量和全部设备登记。若已达到恢复后的月请求上限，平台拒绝后续工具调用。设备超额时优先允许最早登记的设备。

[托管 Schema](schemas/hosted.schema.json) 覆盖账号、概览、OAuth 发现元数据、撤销和通用成功响应。租户与 URL 一致性、会话有效性和用量归属由运行时验证。实现入口见 [main.go](../../cmd/xmesh-server/main.go)、[server.go](../../internal/hosted/server.go)、[edge.go](../../internal/hosted/edge.go) 与 [http.go](../../internal/hostaccount/http.go)。
