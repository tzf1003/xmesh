# 托管版用量与 Stripe 订阅

`Open(dir, issuer)` 在 `dir/hostbilling/` 下保存每个租户的月度计数和 Stripe 绑定。使用支持文件锁与原子重命名的本地持久卷，备份时保留整个目录。月度文件按 UTC 自然月 `YYYY-MM` 划分，套餐变更保留当月用量。

| 套餐 | 设备上限 | 每月请求上限 |
| --- | ---: | ---: |
| `free` | 2 | 10,000 |
| `pro` | 20 | 1,000,000 |

请求分发前调用一次 `Admit(tenantID)`。成功时计入一次请求，超过上限返回 `ErrQuotaExceeded`。完成后用 `Record(tenantID, rx, tx)` 累加收发字节，按调用时的月份入账。`Snapshot(tenantID)` 返回控制台使用的 `Usage`，设备绑定方检查 `DeviceLimit`。读取失败时快照上限为零，准入返回错误。

## 支付配置

默认仅启用 `free`。启用在线计费时，使用控制台的 HTTPS 源作为 `issuer`，通过服务端密钥管理注入以下三个环境变量，再启动服务。配置缺项时 `Open` 返回错误。

| 环境变量 | 用途 |
| --- | --- |
| `XMESH_STRIPE_SECRET_KEY` | 同一 Stripe 账户的服务端密钥，需能创建客户、创建和读取 Checkout Session、读取订阅、创建客户门户会话 |
| `XMESH_STRIPE_PRICE_ID` | Pro 的单一周期性价格 ID，订阅数量为 1 |
| `XMESH_STRIPE_WEBHOOK_SECRET` | 下述端点的签名密钥 |

启用 Stripe Customer Portal 的付款方式管理和订阅取消。使用 Stripe 默认托管域名 `checkout.stripe.com` 和 `billing.stripe.com`。API 版本为 `2026-08-26.dahlia`。测试与正式模式分别保存支付绑定，部署时为各环境使用独立状态目录。

`Register(mux, current)` 挂载以下 POST 路由，`current` 从登录会话提供租户 ID 和邮箱。

- `/v1/billing/checkout` 和 `/v1/billing/portal` 接收同源 `application/json` 请求 `{}`，返回 `{"url":"…"}`。结账和管理完成后返回控制台根路径。门户使用该租户已绑定的 Stripe Customer。
- `/v1/billing/webhook` 接收 Stripe 快照事件。签名校验使用原始请求体和 `Stripe-Signature`，时间容差为 5 分钟。订阅以下事件组。
  - `checkout.session.completed`、`checkout.session.expired`、`checkout.session.async_payment_succeeded`、`checkout.session.async_payment_failed`
  - `customer.subscription.created`、`customer.subscription.updated`、`customer.subscription.deleted`、`customer.subscription.paused`、`customer.subscription.resumed`

结账完成后，服务端核对会话、租户摘要、客户、订阅及价格，按 Stripe 返回的最新 `active` 订阅授予 Pro。立即取消、暂停收款、欠费或有效期届满时恢复免费额度。预约取消时，权益截止时间取 `cancel_at` 与订阅项 `current_period_end` 中较早者。已绑定订阅的用户通过门户管理续费，避免重复购买。事件 ID 与订阅状态一起原子保存，Stripe 查询失败返回 5xx 供重试。

## 本地验证

在仓库根目录运行 `rtk go test -race ./internal/hostbilling`。支付合约测试使用临时目录和本地回环 TLS 服务。
