# 契约模式

这些 JSON Schema 是契约的机器可读部分。人类可读的规则仍以对应的 `CTR-*` 文档为准。二者冲突时先改文档，再改模式，然后跑校验脚本。

| 模式 | 契约 | 正例 |
| --- | --- | --- |
| [`error.schema.json`](error.schema.json) | [CTR-ERR-01](../errors.md#ctr-err-01) | `examples/error-*.json` |
| [`lease.schema.json`](lease.schema.json) | [CTR-LEASE-01](../backend-lease.md#ctr-lease-01) | `examples/lease.json` |
| [`audit-event.schema.json`](audit-event.schema.json) | [CTR-AUD-01](../audit.md#ctr-aud-01) | `examples/audit-event.json` |
| [`config.schema.json`](config.schema.json) | [CTR-CFG-01](../config.md#ctr-cfg-01) | `examples/xmesh.config.json`、`examples/xmesh.ingress-public.json`、`examples/xmesh.ingress-multihost.json`、`examples/xmesh.ingress-tunnel.json` |
| [`bootstrap.schema.json`](bootstrap.schema.json) | [CTR-BOOT-01](../bootstrap.md#ctr-boot-01) | [签发结果](examples/bootstrap-issued.json)、[兑换](examples/bootstrap-redeem.json)、[绑定](examples/bootstrap-binding.json) |
| [`relay.schema.json`](relay.schema.json) | [CTR-RELAY-01](../relay.md#ctr-relay-01) | [WSS 地址](examples/relay-endpoint.json)、[握手](examples/relay-hello.json)、[会话](examples/relay-open.json)、[恢复](examples/relay-resume.json)、[数据](examples/relay-data.json) |
| [`hosted.schema.json`](hosted.schema.json) | [CTR-HOSTED-01](../hosted.md#ctr-hosted-01)、[CTR-OAUTH-01](../oauth-authz.md#ctr-oauth-01) | [账号](examples/hosted-account.json)、[概览](examples/hosted-overview.json)、[授权服务器](examples/hosted-authorization-server.json)、[受保护资源](examples/hosted-protected-resource.json)、[撤销](examples/hosted-revoke.json) |

三份平台模式的根使用 `oneOf`，已知端点或帧类型时可直接选用 `$defs` 中的定义。Bootstrap 的 `Issued` 约束平台发出的规范链接，`Redeem` 和 `Binding` 分别约束兑换请求和响应。中继 `Endpoint` 为拨号地址，帧定义覆盖当前发送格式的主要子集。设备信任、URL 与租户一致性、签名和恢复窗口由运行时检查。示例使用虚构域名和固定时间，令牌只作格式示例。示例中的公钥、设备 ID 和签名可离线核对。

`config.schema.json` 的顶层必填项是 `node`、`mesh`、`agent`，与 `roles` 无关：只启用 `gateway` 或 `ingress` 角色的配置也必须带 `agent` 段，并且 `agent.cwd_policy.allow` 必须存在（可以为空）。这比 [CTR-CFG-01](../config.md#ctr-cfg-01) 的角色联动表（“`roles` 含 `agent` 才要求 `cwd_policy.allow`”）严格；以模式和实际校验行为为准。

`examples/invalid/` 里的文件必须校验失败。它们防止模式被放宽到能接受「占用中却没有持有者」、`relay` 模式、Funnel 上再写自定义域名、`pty_limit` 使用字段 `active`，或在审计摘要里写入命令输出。

依赖写在 [`requirements.txt`](requirements.txt)。GitHub Actions 工作流 `.github/workflows/go.yml` 的 `contracts` 作业在 PR 和 master 推送上运行同一条命令。

```bash
python3 -m pip install -r docs/contracts/schemas/requirements.txt
python3 docs/contracts/schemas/check_examples.py
python3 docs/contracts/schemas/check_control.py
go test ./docs/contracts/schemas
```

`check_examples.py` 检查正例通过、反例失败，并检查文档库里的相对链接是否都能落到文件。Go 契约测试将本机临时实例的真实响应和握手与指定定义对照。

控制通道（[control.md](../control.md)）的模式是 `control-*.schema.json`，共用 `$defs` 里的类型，没有根类型。它们由 [`check_control.py`](check_control.py) 单独检查。夹具放在 `examples/control/<定义名>.<变体>.json`，反例在 `examples/control/invalid/`，路由表 `control-routes.json` 的每个请求与响应定义都必须有正例。Go 类型在 `api/control/v2`，TypeScript 类型由 `scripts/gen-control-ts` 生成到 `api/control/v2/ts/control.ts`，见 [CTR-CTL-12](../control.md#ctr-ctl-12)。
