# 一次性设备绑定

## CTR-BOOT-01

一次绑定只授予一个租户与设备之间的传输信任。设备私钥、工作目录、命令权限、`agent.authz` 和既有本地配对由节点保管。平台源 `O` 与会话要求见 [CTR-HOSTED-01](hosted.md#ctr-hosted-01)。

### 签发与确认

控制台以会话、同源 Origin 和 JSON `{}` 调用 `POST /v1/bootstrap`，成功为 201，返回 [`url` 和 `expires_at`](schemas/examples/bootstrap-issued.json)。每租户最多 16 个待使用链接，未消费时有效 10 分钟。令牌由 `xmb1_` 和 32 随机字节的无填充 base64url 组成，总长 48。平台登记只保留令牌的 SHA-256 摘要。

```text
xmesh://bind?v=1&server=<QueryEscape(O)>&token=<token>&fp=<fp>
https://<真实平台地址>/bind#v=1&token=<token>&fp=<fp>
```

第一种是平台签发格式。第二种是客户端也能解析的 HTTPS 片段格式，源取自链接，令牌留在片段中。整个链接最多 2048 字节，版本固定为 `1`，每个字段恰有一份，禁止额外字段。`fp` 必填，为平台叶证书 DER SubjectPublicKeyInfo 的 SHA-256，完整 64 位小写十六进制。采用 HTTPS 反向代理时，核对内层 `xmesh-server` 证书的指纹。操作人须核对真实平台源和指纹。自动化确认后用 `xmesh bind --stdin --yes` 从标准输入提供链接，可指定 `--state-dir` 和 `--name`。禁止在日志、审计或错误消息中回显完整链接。

### 兑换与持有证明

设备按[设备 TLS 约定](relay.md#ctr-relay-01)向 `O/v1/bootstrap/redeem` 发送 HTTPS `POST`，`Content-Type: application/json`。不跟随重定向。请求是单个[兑换对象](schemas/examples/bootstrap-redeem.json)，租户由平台根据令牌摘要查得。

| 字段 | 约定 |
| --- | --- |
| `token` | 已确认链接中的完整令牌 |
| `device` | 版本 2 公开身份，含 `version`、`device_id`、`name`、`public_key` |
| `nonce` | 24 随机字节的 48 位十六进制表示，生成时用小写 |
| `ts` | Unix 秒，与服务端时钟相差至多 60 秒 |
| `proof` | 设备私钥签出的 64 字节 Ed25519 签名，标准 Base64 |

`public_key` 是 Ed25519 公钥 DER SPKI 的标准 Base64。`device_id` 为 `dev-` 加该 DER 的 SHA-256 小写十六进制。名称匹配 `^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`。签名输入按下列顺序以单个 LF 拼接 UTF-8 字节，末尾无换行。第三行是完整令牌 ASCII 字节的 SHA-256 小写十六进制。

```text
xmesh-bind-v1
<O>
<sha256(token)>
<device.device_id>
<device.name>
<nonce>
<ts 的十进制表示>
```

平台验证时间窗、格式、签名以及唯一一张客户端证书公钥导出的设备 ID。成功为 200，返回[绑定结果](schemas/examples/bootstrap-binding.json)。客户端核对 `server`、`fp` 与确认值相等，`device_id` 为本机 ID，`tenant_id` 合法，`server_identity` 为有效且区别于本机的版本 2 身份。平台为每租户生成独立设备身份，名称 `xmesh-server`。该身份用于逻辑链路，`fp` 用于认证 TLS 终点。

### 持久化与恢复

- 平台按租户和设备 ID 登记。`enrollments.json` 在一次原子替换中提交令牌消费与设备登记，随后按登记同步信任。首次成功消费起 60 秒内，原设备以相同名称和有效证明重试可取回该绑定，重试不会延长窗口。其他设备、名称变更、已撤销或窗口已过均拒绝。
- 首次启动没有登记文件时创建空登记。已有文件损坏、缺失 `links` 或 `devices`、恢复记录指向不存在的设备、登记 ID 与公钥不符时拒绝加载并保留原文件。
- 客户端在节点状态目录的 `hosted/` 内写 `receipt.json`，初始待处理收据不存令牌。`bind-operation.lock` 在跨进程兑换期间保护收据，已有完整收据时应先恢复或解绑。响应验证后写完整收据，再发布 `binding.json`。发布须匹配当前绑定代际，解绑可阻止在途响应重新发布旧绑定。
- `xmesh bind --resume` 从本地完整有效收据或现有绑定恢复。若未收到响应，需持原链接在恢复窗内重新兑换。窗口过后应在控制台核对登记，必要时撤销旧登记并签发新链接。
- `xmesh unbind` 删除本机绑定与收据并等待中继释放锁。需要删除平台登记时另用控制台 `POST /v1/revoke`，见[中继撤销](relay.md#撤销与断线)。两者均保留节点的其他设备配对。

### HTTP 错误

| 路径 | 状态与 `error` | 含义 |
| --- | --- | --- |
| 签发 | `400 invalid_request`、`429 pending_link_limit` | 请求无效或待使用链接达到上限 |
| 兑换 | `429 rate_limited` | 每个来源 IP 每分钟最多 30 次，含失败，`Retry-After: 60` |
| 兑换 | `503 tenant_unavailable` | 租户状态暂时不可用，可在恢复窗口内重试 |
| 兑换 | `403 invalid_proof` | JSON、设备文档、时间、签名或 TLS 设备身份检查失败 |
| 兑换 | `409 invalid_or_expired_link` | 未知、过期或不符合恢复条件 |
| 兑换 | `409 device_already_bound`、`429 binding_limit` | 新链接重复绑定已有设备，或额外准入拒绝 |
| 签发或兑换 | `409 device_limit`、`500 storage_unavailable` | 设备上限或登记写入失败 |
| 兑换 | `503 retry_binding` | 登记已提交，信任同步失败，按上述恢复规则重试 |

[Bootstrap Schema](schemas/bootstrap.schema.json) 校验签发、兑换和响应的结构。签名、时间、指纹、令牌状态和字段间对应关系依赖 [hostwire](../../internal/hostwire/bind.go)、[平台登记](../../internal/hosted/registry.go)和[本地绑定](../../internal/hostclient/binding.go)。
