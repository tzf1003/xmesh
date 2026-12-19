# 设备出站中继

## CTR-RELAY-01

已[绑定](bootstrap.md#ctr-boot-01)的节点主动连接 `xmesh-server`。云端客户端使用 `https://<真实平台地址>/t/<tenant>/mcp`，由租户入口完成 OAuth 与 MCP 会话校验。平台从已登记设备中选择目标，复用出站连接上的逻辑会话转发。Agent 保留执行、策略、配额、租约与 PTY 的最终决定权。

### 同源 TLS

浏览器 HTTPS、设备 HTTPS 兑换和 WSS 共用真实域名与端口。直连和四层透传时共用服务器证书，最低 TLS 1.3。以 `https://mesh.example:9443` 为例，各层的值如下。

| 层 | 浏览器和 MCP 客户端 | 设备兑换及中继 |
| --- | --- | --- |
| DNS、连接目标、使用代理时的 CONNECT | `mesh.example:9443` | `mesh.example:9443` |
| TLS ClientHello SNI | 正常域名 `mesh.example` | 固定 `device.xmesh.invalid`，触发平台请求设备证书 |
| 客户端证书 | 浏览器无需选择证书 | 必须提交单张设备证书 |
| 服务端认证 | 客户端按真实源验证 HTTPS | 检查叶证书有效期以及 `SHA-256(RawSubjectPublicKeyInfo)` 与已确认 `fp` 相等 |
| HTTP Host | `mesh.example:9443` | `mesh.example:9443` |
| HTTP 协议 | HTTPS | 兑换使用 HTTPS，中继只支持 HTTP/1.1 Upgrade 到 WSS |

Go HTTP 传输在 Upgrade 时会清理 ALPN。平台按 SNI 选择设备 TLS 配置，要求客户端证书并只列出 `http/1.1`。**SNI 仅提示握手分支**，禁止把提示名用于 DNS、代理目标、HTTP Host、issuer 或绑定 URL。按 SNI 分流的前置设施须将设备握手透传至同一平台 TLS 监听器。平台在 HTTP 处理阶段再验证设备持有证明或本租户的有效登记与证书公钥。证书续期可保留原公钥，密钥更换须重新确认指纹。

### HTTPS 反向代理

服务端启用 `--device-websocket` 后，设备可在同源 `GET /v1/device-transport` 上升级为 WSS，子协议为 `xmesh-mtls-v1`。外层按真实域名校验公有或系统受信任证书，最低 TLS 1.3。请求不带查询参数、Origin、绑定令牌或设备证书。代理需要传递 Host、Upgrade、Connection 与子协议，禁用 WebSocket 缓存与缓冲。外层握手成功只表示可传输二进制帧。

设备在二进制流中按上表发起独立 mTLS。平台要求单张设备证书，内层只处理 `POST /v1/bootstrap/redeem` 和设备中继升级请求，沿用同源、持有证明、租户和撤销校验。绑定链接中的 `fp` 取自内层平台证书。浏览器登录、OAuth 与 MCP 经普通 HTTPS 访问，终止这些连接的代理需要受信任。

支持这一传输的客户端在域名地址先尝试 WSS。IP 和 `localhost` 使用直连。外层升级不可用时，设备可尝试原有的双向 TLS 直连。内层认证失败即终止，不重发设备请求。外层公网证书续签独立于内层公钥。实现见[设备传输](../../internal/hostwire/transport.go)和[平台入口](../../internal/hosted/transport.go)。

### WSS 建连

```text
wss://<真实平台地址>/v1/relay/<tenant>/mesh/v2/link
```

设备按绑定记录拼接路径，发起 WebSocket `GET`，无 `Origin`，`Sec-WebSocket-Protocol: xmesh-link-v2`。成功为 `101 Switching Protocols`，双方须确认选中该子协议。禁止跟随重定向、降级为 `ws://` 或改走 HTTP/2 隧道。

| 升级前的拒绝 | 条件 |
| --- | --- |
| `401 device_identity_required` | 缺设备证书、证书数量错误或带非空 Origin |
| `401 device_unavailable` | 该租户不存在 |
| `503 tenant_unavailable` | 租户状态暂时不可用，客户端保留绑定并按退避策略重试 |
| `401 unbound_device` | 证书未通过该租户的设备信任校验或登记已失效 |
| `429 relay_limit` | 平台额外的中继准入拒绝 |

缺少握手必需的客户端证书时，TLS 也可能直接失败。平台将验证通过的路径交给 `devicelink` 的 `server_relay` 管理器。该管理器只接收入站设备连接。节点端单独创建信任快照和目录，路径只包含本次绑定，不参与普通节点的 `smart` 选路。

### 链路与逻辑会话

每条 WebSocket 二进制消息携带一个 JSON 帧。设备先发 `hello`，平台回 `hello`，双方核对对方 `device_id` 与期望身份。`boot_id` 标识进程代际，`connection_id` 区分物理连接。`caps` 公告可选的 `path-quality-v1` 和 `dual-slot-v1`。按字节序较小的设备 ID 分配正整数 `epoch` 并发 `commit`，另一方检查 `boot_id`、代际与连接 ID 后以 `committed` 回显 `epoch` 和连接 ID。

| 帧 | 行为 |
| --- | --- |
| `open`、`opened`、`rejected` | 平台提供 `open_id`、`oauth_client` 与尝试序号 `sequence`。设备接受后返回 `session_id` 与恢复用 `token`，拒绝时带 `error` |
| `data`、`ack`、`wait` | 每逻辑会话独立排序与确认。`payload` 用标准 Base64，单包最多 16 MiB。大包按 192 KiB 切片，共用 `sequence`，`parts` 为总数，`part` 从 0 开始，零值可省略 |
| `resume`、`resumed`、`ended` | 以会话 ID、恢复令牌、OAuth client、序号与已确认位置恢复，已结束或身份不符的会话拒绝恢复 |
| `close`、`closed`、`shutdown`、`revoked` | 关闭逻辑会话、进程停机或信任撤销。恢复令牌不得用作 OAuth、绑定或控制台令牌 |

平台侧把已绑定设备登记为 `tag:peer`。节点只接受绑定的 `server_identity.device_id`、非空 `oauth_client` 和唯一角色 `tag:ingress` 的逻辑会话。调用方身份见 [CTR-ID-01](identity.md#ctr-id-01)。TLS 保护每一跳，平台终止 MCP 并转发，当前不提供云端客户端到 Agent 的端到端加密。

### 撤销与断线

默认心跳 5 秒，静默阈值 30 秒，短断线可在 120 秒内恢复原逻辑会话。重拨退避按 1、2、4、8、16、30 秒递增，上限 30 秒。恢复期间请求截止时间和租约 TTL 照常推进。禁止把在途请求改派给其他设备。

控制台撤销先删除该租户的设备登记与关联恢复记录，再同步派生信任并重查活动链路。同步失败关闭中继路径并返回 `503 trust_unavailable`。设备收到 `revoked` 或升级返回 401、403 时停止当前绑定代际的重连。重新绑定或本机解绑会关闭旧管理器，其他配对和本机 Gateway 继续工作。

[中继 Schema](schemas/relay.schema.json) 约束 WSS 地址字符串及 `hello`、`commit`、`committed`、`open`、`resume`、`data` 等主要帧的发送格式。地址只用于建连，不是线上 JSON 控制消息。完整状态机见 [manager.go](../../internal/devicelink/manager.go) 和 [carrier.go](../../internal/devicelink/carrier.go)。TLS 与升级实现见 [bind.go](../../internal/hostwire/bind.go)、[server.go](../../internal/hosted/server.go) 和 [relay.go](../../internal/hostclient/relay.go)。
