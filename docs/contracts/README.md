# 契约索引

契约描述跨边界的行为：调用方把什么送进来，成功时拿回什么，失败时拿回哪一个错误对象，以及哪些状态会变。实现与测试以编号为准。方案正文与契约冲突时，以契约为准，并应回头修正方案正文。

原文没有给出唯一行为的地方，先看 [裁定](rulings.md)。契约引用裁定编号，不在每份文档里重新争论。

错误的公共形状在 [CTR-ERR-01](errors.md#ctr-err-01)。下文每个工具只列自己会返回的 `error` 码。

[拆分 RFC](../design/21-split-bootstrap-saas-rfc.md) 的平台接入从 [CTR-HOSTED-01](hosted.md) 开始。控制台签发绑定链接，设备核对平台源和指纹，完成兑换后仅通过 WSS 反向接入。云端客户端从租户 `mcp_url` 发现 OAuth。原有本机 Gateway、离线配对、自托管 Ingress 的入口保持可用。

## 编号

| 编号 | 文档 | 内容 |
| --- | --- | --- |
| [CTR-ERR-01](errors.md#ctr-err-01) | 错误 | 信封、MCP 承载、错误码 |
| [CTR-ID-01](identity.md#ctr-id-01) | 身份 | `caller_id` |
| [CTR-CWD-01](cwd.md#ctr-cwd-01) | 路径 | Resolver |
| [CTR-SYS-01](sys.md#ctr-sys-01) | sys | `sys_info` |
| [CTR-EXEC-01](exec.md#ctr-exec-01) | exec | `exec_run` |
| [CTR-EXEC-02](exec.md#ctr-exec-02) | exec | `exec_output` |
| [CTR-DLG-01](delegate.md#ctr-dlg-01) | delegate | `delegate_list`、开关与可见性 |
| [CTR-DLG-02](delegate.md#ctr-dlg-02) | delegate | `delegate_run` |
| [CTR-DLG-03](delegate.md#ctr-dlg-03) | delegate | `delegate_output` / `delegate_cancel`、任务状态与保留 |
| [CTR-DLG-04](delegate.md#ctr-dlg-04) | delegate | `delegate_send` 与活会话注入 |
| [CTR-DLG-05](delegate.md#ctr-dlg-05) | delegate | 运行器参数与输出解析 |
| [CTR-DLG-06](delegate.md#ctr-dlg-06) | delegate | 配置、授权、下线、审计 |
| [CTR-DLG-07](delegate.md#ctr-dlg-07) | delegate | 活会话显式回信与本机预览确认 |
| [CTR-PTY-01](pty.md#ctr-pty-01) | pty | 状态机 |
| [CTR-PTY-02](pty.md#ctr-pty-02) | pty | 八个工具 |
| [CTR-FS-01](fs.md#ctr-fs-01) | fs | `fs_read` |
| [CTR-FS-02](fs.md#ctr-fs-02) | fs | `fs_write` |
| [CTR-FS-03](fs.md#ctr-fs-03) | fs | `fs_edit` |
| [CTR-FS-04](fs.md#ctr-fs-04) | fs | `fs_glob` |
| [CTR-FS-05](fs.md#ctr-fs-05) | fs | `fs_grep` |
| [CTR-FS-06](fs.md#ctr-fs-06) | fs | `fs_list` / `fs_stat` / `fs_sha256` |
| [CTR-FS-07](fs.md#ctr-fs-07) | fs | `fs_mkdir` / `fs_move` / `fs_delete` |
| [CTR-FS-08](fs.md#ctr-fs-08) | fs | `fs_download` / `fs_upload` |
| [CTR-BE-01](backend-lease.md#ctr-be-01) | 后端 | 透传与 token 剥离 |
| [CTR-BE-02](backend-lease.md#ctr-be-02) | 后端 | acquire / renew / release |
| [CTR-LEASE-01](backend-lease.md#ctr-lease-01) | 租约 | 内存表与过期 |
| [CTR-MUX-01](mcpmux.md#ctr-mux-01) | 多路复用 | id 重映射 |
| [CTR-MUX-02](mcpmux.md#ctr-mux-02) | 多路复用 | progressToken |
| [CTR-MUX-03](mcpmux.md#ctr-mux-03) | 多路复用 | sampling / elicitation |
| [CTR-MUX-04](mcpmux.md#ctr-mux-04) | 多路复用 | 崩溃与 list_changed |
| [CTR-GW-01](gateway.md#ctr-gw-01) | Gateway | 工具名 |
| [CTR-GW-02](gateway.md#ctr-gw-02) | Gateway | `devices_list` / `tools_search` |
| [CTR-GW-03](gateway.md#ctr-gw-03) | Gateway | `session_set_defaults` |
| [CTR-GW-04](gateway.md#ctr-gw-04) | Gateway | 发现 |
| [CTR-GW-05](gateway.md#ctr-gw-05) | Gateway | 下线 |
| [CTR-GW-08](gateway.md#ctr-gw-08) | Gateway | 工具表形态 `tool_surface`、`tools_call` |
| [CTR-HOSTED-01](hosted.md#ctr-hosted-01) | 独立平台 | 本地模式、控制台、租户、三种工具目录、MCP 会话与用量 |
| [CTR-BOOT-01](bootstrap.md#ctr-boot-01) | Bootstrap | 一次性链接、设备持有证明、原子登记与恢复 |
| [CTR-RELAY-01](relay.md#ctr-relay-01) | Server Relay | 同源 TLS、设备 SNI、WSS、逻辑会话与撤销 |
| [CTR-OAUTH-01](oauth-authz.md#ctr-oauth-01) | OAuth | 自托管与租户发现、动态注册、授权同意、PKCE 与令牌 |
| [CTR-OAUTH-02](oauth-authz.md#ctr-oauth-02) | OAuth | scope 语法 |
| [CTR-AUTHZ-01](oauth-authz.md#ctr-authz-01) | 授权 | 双层判定 |
| [CTR-AUD-01](audit.md#ctr-aud-01) | 审计 | 事件字段 |
| [CTR-CFG-01](config.md#ctr-cfg-01) | 配置 | `xmesh.yaml` |
| [CTR-MESH-01](meshadmin.md#ctr-mesh-01) | meshadmin | Provider 与两个控制面的差异 |
| [CTR-MESH-02](meshadmin.md#ctr-mesh-02) | meshadmin | 凭据、策略写入协议、模板 |
| [CTR-MESH-03](meshadmin.md#ctr-mesh-03) | meshadmin | 设备与 tag、接入、权限矩阵 |
| [CTR-MESH-04](meshadmin.md#ctr-mesh-04) | meshadmin | 第三方 DERP 与探测 |
| [CTR-MESH-05](meshadmin.md#ctr-mesh-05) | meshadmin | DERP 准入与放行名单同步 |
| [CTR-CTL-01](control.md#ctr-ctl-01) | 控制通道 | 传输、发现、身份 |
| [CTR-CTL-02](control.md#ctr-ctl-02) | 控制通道 | 约定、版本兼容、ETag、审计 |
| [CTR-CTL-03](control.md#ctr-ctl-03) | 控制通道 | `GET /v2/status`、警告、托盘状态判定 |
| [CTR-CTL-04](control.md#ctr-ctl-04) | 控制通道 | `GET /v2/events` 事件流 |
| [CTR-CTL-05](control.md#ctr-ctl-05) | 控制通道 | 对端与会话视图 |
| [CTR-CTL-06](control.md#ctr-ctl-06) | 控制通道 | drain / resume |
| [CTR-CTL-07](control.md#ctr-ctl-07) | 控制通道 | 配置读写 |
| [CTR-CTL-08](control.md#ctr-ctl-08) | 控制通道 | LAN 配对 |
| [CTR-CTL-09](control.md#ctr-ctl-09) | 控制通道 | PAT |
| [CTR-CTL-10](control.md#ctr-ctl-10) | 控制通道 | 入口客户端与口令 |
| [CTR-CTL-11](control.md#ctr-ctl-11) | 控制通道 | 审计视图 |
| [CTR-CTL-12](control.md#ctr-ctl-12) | 控制通道 | 路由表、Go 与 TypeScript 生成物 |
| [CTR-CTL-14](control.md#ctr-ctl-14) | 控制通道 | stdio 后端的环境变量 |
| [CTR-CTL-15](control.md#ctr-ctl-15) | 控制通道 | GitHub Actions 运行器托管 |

Computer 的开发中契约见 [computer.md](computer.md)，验收进度见 [三端方案](../design/19-computer.md)。

## 模式文件

| 文件 | 对应契约 |
| --- | --- |
| [schemas/error.schema.json](schemas/error.schema.json) | CTR-ERR-01 |
| [schemas/lease.schema.json](schemas/lease.schema.json) | CTR-LEASE-01 |
| [schemas/audit-event.schema.json](schemas/audit-event.schema.json) | CTR-AUD-01 |
| [schemas/config.schema.json](schemas/config.schema.json) | CTR-CFG-01 |
| [schemas/hosted.schema.json](schemas/hosted.schema.json) | CTR-HOSTED-01 |
| [schemas/bootstrap.schema.json](schemas/bootstrap.schema.json) | CTR-BOOT-01 |
| [schemas/relay.schema.json](schemas/relay.schema.json) | CTR-RELAY-01 |
| [schemas/control-*.schema.json](schemas/) 与 [schemas/control-routes.json](schemas/control-routes.json) | CTR-CTL-01 至 CTR-CTL-15，列表见 [control.md](control.md) |
| [schemas/examples/](schemas/examples/) | 契约正例、`invalid/` 反例及[校验方式](schemas/README.md) |
| [schemas/examples/control/](schemas/examples/control/) | 控制通道的正例，`invalid/` 下是反例，文件名 `<定义名>.<变体>.json` |

模式使用 JSON Schema draft 2020-12。`$id` 使用 `urn:xmesh:schema:*`，不依赖尚未决定的公网域名。配置文件是 YAML，校验前先按 YAML 1.2 解析成 JSON 数据模型，再套 `config.schema.json`。
