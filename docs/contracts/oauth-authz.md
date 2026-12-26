# OAuth 与授权

## CTR-OAUTH-01

每个 `oauth.Server` 只服务一个发行者。以下用 `O` 表示无路径的 HTTPS 源，用 `I` 表示对外发行者，资源为 `I/mcp`。文中的 `/oauth/*` 和 `/mcp` 均相对于 `I`。

| 入口 | `I` | 登录与动态注册缺省上限 |
| --- | --- | --- |
| 节点 `ingress` | `O` | 单主体 `Password`，无账号注册，缺省 `devices:read` |
| [独立平台](hosted.md#ctr-hosted-01) | `O/t/<tenant>` | 邮箱、密码及显式同意，缺省 `devices:read sys:* fs:read:* exec:*` |

`oauth.Options.Issuer` 始终传 `O`，例如 `https://mesh.example:9443`。`HostedPrefix` 和 `HostedLogin func(email,password string) bool` 必须同时设置或同时省略。前缀匹配 `^/t/t-[0-9a-f]+$`，平台对其中的租户 ID 另要求 `^t-[a-f0-9]{12,64}$`。托管实例只调用回调，`Password` 和 `SetPassword` 不参与。回调验证账号并要求其租户与当前实例一致，成功也不签发控制台 Cookie。每个租户单独使用 `tenants/<tenant>/oauth` 作为 `StateDir`。

外层先选择租户并剥离一次前缀，保留原始查询串、Host 和请求体。`Server.Handler(mcpHandler)` 接收 `/mcp`、`/oauth/register`、`/oauth/authorize`、`/oauth/token` 和标准发现路径。`Server.Issuer()` 返回完整的 `I`。平台 URL 从配置推导，不取请求中自报的租户、资源或转发头。

### 发现

`GET I/.well-known/oauth-protected-resource` 返回 RFC 9728 资源元数据，`resource` 等于 `I/mcp`，`authorization_servers` 为 `[I]`，`bearer_methods_supported` 为 `["header"]`。也接受相对路径 `/.well-known/oauth-protected-resource/mcp`。

`GET I/.well-known/oauth-authorization-server` 返回 RFC 8414 元数据。

| 字段 | 值 |
| --- | --- |
| `issuer` | `I` |
| `authorization_endpoint` | `{issuer}/oauth/authorize` |
| `token_endpoint` | `{issuer}/oauth/token` |
| `registration_endpoint` | `{issuer}/oauth/register` |
| `code_challenge_methods_supported` | `["S256"]` |
| `grant_types_supported` | `["authorization_code", "refresh_token"]` |
| `response_types_supported` | `["code"]` |
| `token_endpoint_auth_methods_supported` | `["none", "client_secret_basic"]` |
| `authorization_response_iss_parameter_supported` | 托管模式为 `true` |

托管的两份元数据都用 `scopes_supported` 公布当前动态上限。带路径的发现请求还可从平台根源进入。外层将下表路径改写后送入同一租户的 Handler，响应中的 issuer 与资源始终保留前缀。

| 对外 GET 路径（相对于 `O`） | Handler 收到的路径 |
| --- | --- |
| `/.well-known/oauth-authorization-server/t/<tenant>` | `/.well-known/oauth-authorization-server` |
| `/.well-known/oauth-protected-resource/t/<tenant>/mcp` | `/.well-known/oauth-protected-resource` |

[授权服务器示例](schemas/examples/hosted-authorization-server.json)与[受保护资源示例](schemas/examples/hosted-protected-resource.json)共用一个租户。对应[托管 Schema](schemas/hosted.schema.json) 的 `AuthorizationServer` 与 `ProtectedResource`。客户端应交叉核对发行者、各端点和 `mcp_url` 的租户一致。

issuer 的来源必须与客户端实际访问的 HTTPS 源一致。平台先核对 TLS 与真实 Host（含显式端口），见[平台请求边界](hosted.md#源和请求边界)。自托管入口另有以下规则。

- 启动时核对 issuer 与监听方式。`public:443` 的 issuer 主机必须等于 `ingress.domain`（不接受 443 以外的端口）；`funnel` 的 issuer 必须是该节点的 `ts.net` 源。不一致拒绝启动，错误指向 `/ingress/oauth/issuer`。`tunnel` 没有可核对的域名，由下一条在运行时兜底。
- 运行时每个请求的 `Host` 必须等于 issuer 的主机（忽略大小写和默认的 443 端口），否则返回 HTTP 421，`error` 为 `misdirected_request`。发现文档、授权、令牌、注册和 `/mcp` 都适用，所以元数据不会在另一个域名下返回。`tunnel` 只监听回环地址，外层隧道可能把 `Host` 改写成回环地址：此时回环 `Host` 被接受；隧道带 `X-Forwarded-Host` 时取其最后一项，必须等于 issuer 的主机。核对通过后，入口把转给 MCP 处理器的请求 `Host` 改为回环地址，因为 MCP SDK 的 DNS 重绑定保护会拒绝回环监听上的公网 `Host`（403），隧道因此可以直接转发公网 `Host`。

### 动态客户端注册

`POST /oauth/register` 实现 RFC 7591 的最小子集：

| 请求字段 | 要求 |
| --- | --- |
| `client_name` | 必须，非空，最多 200 字节 |
| `redirect_uris` | 必须，1 到 20 个绝对 URI。支持 HTTPS 与本机 CLI 的 `http://127.0.0.1`、`http://localhost`。托管 HTTPS 主机和端口须满足[回调源约束](#回调源与浏览器策略) |
| `grant_types` | 可选，成员限 `authorization_code`、`refresh_token` |
| `token_endpoint_auth_method` | `none`（缺省）或 `client_secret_basic`。两者都强制 PKCE |
| `scope` | 托管客户端可用空格分隔字符串请求上限内的子集。省略取整个动态上限，空串仅登录，越界为 `400 invalid_scope`，非字符串为 `400 invalid_client_metadata` |

JSON 注册成功返回 201，含 `client_id` 和空格分隔的 `scope`。`client_secret_basic` 还返回一次 `client_secret`。注册只建立客户端元数据，访问工具仍需用户授权。平台的 `--scopes` 以空格分隔，禁止空值。`hosted.Open` 未提供上限时采用表中托管缺省值。直接构造 `oauth.Options` 时 `DynamicScopes == nil` 取对应模式缺省值，显式空切片只允许 OAuth。

自托管配置里的 `clients.codex` 与 `clients.claude` 是预注册客户端，与动态注册并存。预注册客户端没有回调记录时，在首次成功授权后固定回调地址。

自托管动态注册沿用 `ingress.oauth.dynamic_client_scopes`，缺省 `["devices:read"]`，空数组表示只能完成 OAuth。两种模式重启时均按当前上限收窄持久化的动态客户端，配置中的预注册客户端不受该上限影响。已签发令牌的寿命与撤销独立处理。

### 限速

下列限额见 [CON-SEC-11](../constraints/security.md#con-sec-11)。每个 OAuth 实例在内存中独立按来源 IP 计数，重启后清零。超限响应为 HTTP 429，并带 `Retry-After`（秒）。

「来源 IP」取决于监听方式：

| 监听方式 | 来源 IP |
| --- | --- |
| `xmesh-server` | 连接对端，按租户隔离，忽略自报转发头 |
| `public:443` | 连接的对端地址。`X-Forwarded-For` 由客户端自填，不采信 |
| `funnel` | 连接的对端地址。tsnet 把 Funnel 流的源地址（真实客户端，不是 Funnel 节点）作为对端地址，`X-Forwarded-For` 不采信 |
| `tunnel` | 隧道代理追加的 `X-Forwarded-For` 的**最后一项**；更左边的项由客户端自填，忽略。缺失或不是 IP 地址时退回连接对端（回环地址），所有请求共用同一计数 |

只有 `tunnel` 采信代理头，因为只有它前面恰好有一层受信代理，且监听只在回环地址上，外部无法绕过代理直接连入。

| 动作 | 限额 | 锁定如何结束 |
| --- | --- | --- |
| `POST /oauth/register` | 每个 IP 每小时最多 5 次，不论成功失败 | 窗口滑动，满一小时的旧请求不再计数 |
| 登录口令校验失败 | 每个 IP 连续失败 5 次 | 锁定 15 分钟。一次成功把该 IP 的失败计数清零 |
| `GET /oauth/authorize` | 每个 IP 每分钟最多 60 次 | 窗口滑动 |

口令比对必须消耗大致固定的时间，避免用响应快慢判断口令前缀。锁定期间登录提交直接 429，不再做口令比对。托管回调运行期间同实例同来源 IP 的并发登录也返回 429。账号服务还执行[邮箱级失败限制](hosted.md#控制台-http)。

### 授权码与 PKCE

`GET /oauth/authorize` 要求 `response_type=code`、`client_id`、`redirect_uri`、`code_challenge`、`code_challenge_method=S256`、`state`。缺 `code_challenge` 返回 400，不发码。

### 登录页与自动化验收

1. 用注册时的回调和新的 `state` 发起上述 GET。`code_challenge` 为 `BASE64URL(SHA256(code_verifier))`，无填充。可选 `scope` 省略时展示并授予客户端允许的全部项，显式空串仅登录，越界返回 `400 invalid_scope`。托管 `resource` 可省略，提供时必须恰有一个且等于 `I/mcp`，否则 `400 invalid_target`。
2. 保留 `xmesh_csrf` Cookie，读取隐藏表单字段 `csrf` 和表单 `action`。Cookie 的 Path 为 `<HostedPrefix>/oauth/authorize`，`Secure`、`HttpOnly`、`SameSite=Strict`，有效期 300 秒。页面展示客户端名、`#scopes`、`#callback`，托管页另有 `#resource` 和默认未勾选的同意框。托管注册与授权都省略 `scope` 时，在缺省配置下应看到 `devices:read sys:* fs:read:* exec:*`。
3. 向表单 action 原样 POST `application/x-www-form-urlencoded`。action 为 `<HostedPrefix>/oauth/authorize?<原始查询串>`，CSRF 绑定 Cookie 和原始查询串。自托管提交 `csrf`、`password`。托管提交 `csrf`、`email`、`password`、且恰有一个 `consent=yes`，不得把 scope 改放在表单正文里。CSRF 或同意无效返回 `400 invalid_request`，账号不匹配返回 `401 access_denied`。
4. 成功消费 CSRF 后 302 到已验证的原 `redirect_uri`，回调带 `code`、原 `state`，托管另带 `iss=I`。客户端核对 `state` 和 `iss`。授权码有效 60 秒，只可成功兑换一次。

### 回调源与浏览器策略

Chromium 对提交表单后的 302 目标也检查 `Content-Security-Policy` 的 `form-action`。授权页始终把登录表单提交到本发行者的授权端点。`#callback` 经 HTML 转义展示本次回调的源（协议、主机和端口，省略路径与查询），主机保留 URI 中的写法（#259）。`style-src` 只按 `loginStyle` 的 SHA-256 放行页面内联样式。

| 回调 | 自托管单主体 | 托管租户 |
| --- | --- | --- |
| `http://127.0.0.1`、`http://localhost` | 在 `'self'` 后追加本次合法回环源 | 同左 |
| HTTPS | `form-action 'self'`，保持原策略 | 在 `'self'` 后只追加本次选中的一个已注册、合法的 HTTPS 源 |

托管注册和授权都校验 HTTPS 回调。主机总长至多 253 字符，每个标签 1 到 63 个 ASCII 字母、数字或连字符，首尾须为字母或数字。拒绝通配符、用户信息、片段、空主机、空端口和非法端口。端口范围 `1..65535`。写入 CSP 时主机转为小写，省略默认 443，其他端口按十进制规范化。路径、查询、客户端名称和同一注册中的其他回调源均不进入策略。HTTP 回环只接受上表两种主机和合法端口，`http://[::1]` 因 Chromium 的限制返回 `400 invalid_redirect_uri`（#251、#266）。

例如注册 `https://Client.example.test:9443/callback?app=cli` 后，本次授权选择该完整 URI，授权页允许 `form-action 'self' https://client.example.test:9443`。该策略随 GET 页面返回。只有同一授权请求的 CSRF、邮箱密码、租户归属和显式 `consent=yes` 全部通过，服务端才向已登记的完整 URI 发出 302。匹配回调及换码仍要求原始 `redirect_uri` 一致，同源的其他路径不自动获得许可。

### 令牌与恢复

`POST /oauth/token` 提交 URL 编码表单。公共客户端传 `client_id`，机密客户端使用 HTTP Basic。换码传 `grant_type=authorization_code`、`code`、原 `redirect_uri`、`code_verifier`。授权时提供了 `resource`，换码时必须原样带上，漏传为 `400 invalid_grant`。刷新传 `grant_type=refresh_token`、`refresh_token`，可通过 `scope` 进一步收窄。托管换码和刷新中任何显式 `resource` 都须唯一且等于 `I/mcp`。成功返回 `access_token`、`token_type: Bearer`、`expires_in`、`refresh_token`、`scope`。

access token 有效期固定 1 小时。refresh token 旋转：每次使用后旧 refresh token 失效，新的重新计时；有效期默认 30 天，用 `ingress.oauth.refresh_token_ttl` 在 1 小时到 365 天之间调整。

提供 `StateDir` 时，`oauth-clients.json` 记录客户端与回调，`oauth-tokens.json` 以令牌摘要为键记录授权。重启恢复成功落盘且仍有效的令牌，丢弃过期和未知客户端的记录。令牌写盘失败时内存中的令牌在本进程仍可使用。授权码、CSRF 与 OAuth 限速不落盘。未提供状态目录的实例只使用内存。

### 保护 MCP

访问 `I/mcp` 缺少有效 Bearer（包括拿另一租户令牌访问）返回 `401 invalid_token` 及 `WWW-Authenticate: Bearer resource_metadata="<I>/.well-known/oauth-protected-resource"`。有效令牌建立连接后按工具授权。自托管入口的 scope 拒绝为 `unauthorized`。平台转发前复核失败返回工具错误 `policy_denied`，目标设备不可用为 `device_unavailable`。

`tools/list` 按 scope 过滤设备工具。托管 `unified` 和 `compact` 的 `tools_call` 是通用调用入口，目标必须来自当前租户获准的目录，具体规则见[托管工具目录](hosted.md#工具目录与调用)。

## CTR-OAUTH-02

### 规范 scope

```text
scope        = "devices:read"
             | "exec:" device
             | "pty:" device
             | "fs:read:" device
             | "fs:write:" device
             | "sys:" device
             | "backend:" device ":" backend
             | "computer:" ("observe" | "control" | "clipboard-read" | "clipboard-write") ":" device
device       = "*" | node-name
backend      = "*" | backend-name
node-name    = 配置里的 node.name 语法：字母数字、`-`，长度 1 到 63
backend-name = 字母数字、`-`，长度 1 到 63
```

### 简写

| 简写 | 展开 |
| --- | --- |
| `exec:*` | `exec:*` |
| `pty:*` | `pty:*` |
| `fs:*` | `fs:read:*` 与 `fs:write:*` |
| `fs:<device>` | `fs:read:<device>` 与 `fs:write:<device>` |
| `sys:*` | `sys:*` |

比较前先展开。工具与 scope 的对应：

| 工具前缀 | 需要的 scope |
| --- | --- |
| `devices_list`、`tools_search` | `devices:read` |
| `<device>__sys_*` | `sys:<device>` 或 `sys:*` |
| `<device>__exec_*` | `exec:<device>` 或 `exec:*` |
| `<device>__delegate_*` | `exec:<device>` 或 `exec:*`（委托运行命令，与 `exec_run` 同级，见 [delegate 契约](delegate.md#ctr-dlg-06)） |
| `<device>__pty_*` | `pty:<device>` 或 `pty:*` |
| `<device>__fs_read`、`fs_download`、`fs_glob`、`fs_grep`、`fs_list`、`fs_stat`、`fs_sha256` | `fs:read:<device>` |
| `<device>__fs_write`、`fs_upload`、`fs_edit`、`fs_mkdir`、`fs_move`、`fs_delete` | `fs:write:<device>` |
| `<device>__<backend>_<tool>` | `backend:<device>:<backend>` 或带 `*` 的相应项 |
| `<device>__backend_acquire` 等 | 与该后端相同的 backend scope |
| `session_set_defaults` | `devices:read` |
| `computer_*` 内置工具 | `computer:observe:<device>` 或 `computer:control:<device>`，操作与剪贴板另按[桌面契约](computer.md)核对参数 |

`<backend>_<tool>` 的后端名取 Agent 在该工具 `_meta["xmesh/backend"]` 里记录的真实后端名，Gateway 按「设备 → 对外工具名 → 后端名」的映射判定，不从工具名里反推：对外名超过长度上限时后端前缀会被截断并附哈希，反推会让完整后端名的 scope 失配，也会让另一个恰好叫截断名的后端串用 scope。Gateway 只信任 `sys_info` 里声明了 `backend_meta: true` 的 Agent：旧 Agent 会原样透传后端自带的 `_meta`，后端可以冒充别的后端名借用其 scope，所以未声明的 Agent 给出的值一律当作缺失；新 Agent 对后端工具无条件覆盖该键。查不到真实后端名（旧 Agent 未声明、工具不在目录里）时拒绝，不放行，错误信息提示需要升级目标设备上的 Agent。旧点号写法 `<backend>.<tool>` 的点号前就是后端名，仍直接使用。

`fs_read` 类工具不接受只拥有 `fs:write` 的 token。写工具也不接受只拥有 `fs:read` 的 token。（调用侧传入旧点号或 `/` 前缀工具名时，鉴权按归一化后的工具语义判定，不放宽任何限制。）

## CTR-AUTHZ-01

### 顺序

```text
传输身份
  → 入口或 Gateway 的 scope / PAT / 节点允许列表
    → 路由到目标 Agent
      → 已验证的设备身份与本地授予的 tag
        → agent.authz 的 backends 与 tools
          → cwd 与命令策略
            → 资源配额、租约、owner
              → 执行
```

任一步失败都停住。错误码：

| 步骤失败 | error |
| --- | --- |
| 没有 token 且不是允许的 tailnet 身份 | HTTP 401，或工具 `unauthenticated` |
| scope 不够 | 自托管 `unauthorized`，托管转发复核为 `policy_denied`，选择器未找到授权目标为 `invalid_or_unavailable_target` |
| 设备身份验证失败（含原 WhoIs 路径） | `unauthenticated` |
| tag 未列出，或工具/后端不在允许列表 | `unauthorized` |
| 策略 | `policy_denied` 或 `invalid_cwd` |

### tag 允许列表

`agent.authz` 的值：

```yaml
tag:ingress:
  backends: ["ida"]
  tools: ["sys_*", "exec_*", "pty_*", "fs_*"]
```

`agent.authz` 的键是 tag，也可以含 `*`，按 `path.Match` 与调用方的 tag 比较：`tag:*` 匹配任意 `tag:` 开头的 tag，`tag:ingress-*` 匹配 `tag:ingress-eu` 而不匹配 `tag:ingress`。调用方有多个 tag 或多个键同时匹配时，允许列表取并集；没有任何键匹配仍然拒绝。

`tools` 的项支持末尾 `*`，只匹配一个路径段里的前缀，不跨 `/`。`fs_*`（向后兼容旧 `fs.*`）匹配 `fs_read`、`fs_delete`，不匹配 `fsx_read`。`backends: ["*"]` 表示全部后端。后端工具还要同时通过 `tools` 与 `backends`：`ida_decompile_function` 需要 backends 含 `ida` 或 `*`，且 tools 含 `ida_*`（或 `ida.*`）或 `*`。

内置工具不受 `backends` 限制，只受 `tools` 限制。

### 默认拒绝

tag 没有配置项 → 拒绝。`tools` 为空数组 → 该 tag 不能调用任何工具。禁止「缺省允许」。

### PAT

PAT 是入口之外的本地凭据，绑定一组与 OAuth 相同的 scope。PAT 只呈给本机 Gateway。Agent 仍然按可信身份与 tag 做第二层授权，不接受调用方把 PAT 转贴到工具参数里。

配置为 `gateway.pats.<name>.token_file` 和 `scopes`。名称区分本机会话身份与调用预算；Gateway 转发时保留本节点身份。每次请求重新认证，文件轮转、删除配置及 scope 收窄立即约束后续请求，scope 改变须重新建立 MCP 会话。具体文件约束见[配置](config.md#密钥)。
