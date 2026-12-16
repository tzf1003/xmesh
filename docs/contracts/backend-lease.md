# 后端与租约

## CTR-BE-01

Agent 把后端的每个工具暴露为 `<backend>_<tool>`（超过 48 字符时带确定性哈希截断，确保满足 `^[a-zA-Z0-9_-]{1,64}$`；调用侧仍兼容 `<backend>.<tool>`）。`backend` 是配置键，`tool` 是后端 `tools/list` 返回的名字。两者用第一个 `_`（或兼容路径的第一个 `.`）分割配置键，因此后端名不得包含 `.` 或 `_`（若含特殊字符会被规范化）。

### 转发

1. 解析工具名，找到后端与原始工具名。
2. 读取并删除参数中的 `_lease_token`，见 [RUL-06](rulings.md#rul-06)。
3. `exclusive`：按 [CTR-BE-02](#ctr-be-02) 校验 token。失败则不向后端发送任何请求。
4. `per-caller`：选择该 `caller_id` 的进程，没有则拉起。
5. 经 [CTR-MUX-01](mcpmux.md#ctr-mux-01) 把请求送入该后端的 actor。
6. 后端的成功或工具错误原样返回。Agent 不包裹后端自己的 `isError` 正文，除非传输失败。后端以 JSON-RPC 错误应答（例如工具名不存在）时连接仍然存活：Agent 返回 `not_found`，带 `resource`（`backend:<名>`）、`tool` 与 `reason`（后端的错误信息），不标记后端崩溃，也不撤销 exclusive 租约。HTTP 层的拒绝由 go-sdk 按下面的规则分类（依赖 SDK 默认行为，即未设置 `MCPGODEBUG=noprotocolerrorbody=1`）：SDK 的瞬时状态码 429、500、502、503、504 与连接失败，不论响应体是什么，都是传输失败；其余错误状态码（如 400、401、403、404）若响应体是 JSON-RPC 错误对象，是后端的应答，按上文 JSON-RPC 应答的规则处理；响应体不是 JSON-RPC 错误对象的（包括带会话 ID 的 404），是传输失败。传输失败时返回 `backend_unavailable`，标记后端崩溃，撤销 exclusive 租约。

### 启动

stdio 后端的 `command` 数组直接作为进程 argv，不经 shell。工作目录是 `agent.default_cwd`，除非该后端配置了 `cwd`。环境过滤器与 exec 相同，避免 IDA 插件进程继承到 auth key。

stdio 后端可配置 `shutdown_timeout`（正 duration，最大 30 秒）控制关闭 stdin 后的退出宽限期，缺省沿用 250 毫秒。`process_cleanup: tree` 启用受管进程树：Windows 在创建时绑定 Job，Unix 跟踪进程组及具有匹配启动身份的后代。关闭连接后先允许后端保存结果，再回收所属进程。Unix 使用轮询，只保证原进程组及已观察到且身份匹配的后代；后端必须让子进程留在原进程组，或在父进程退出前由自己的 supervisor 注册、清理脱离进程组的辅助进程。快速调用 `setsid` 并在扫描前重归父进程的后代不在该保证内。需要创建时完整归属约束的环境应使用 Windows Job 或独立容器/虚拟机的生命周期管理。HTTP 后端不接受这两个字段。

UI 测试后端使用 `policy: per-caller`、`shutdown_timeout: 10s` 与 `process_cleanup: tree`。长测试通过后端内部任务 ID 查询，工具提交立即返回，使串行转发期间仍可查询和取消。安装、协议和环境配置见 [UI 测试 MCP](../../packages/ui-mcp/README.md)。

HTTP 后端连接配置的 `url`。该 URL 必须是回环地址或 tailnet 地址。禁止配置公网 URL，以免 Agent 成为开放代理。

### 崩溃

stdio 进程退出、HTTP 连接断开，或一次转发给后端的工具调用因传输失败而返回时：

1. 把后端标为 `crashed`。只有转发给后端的工具调用因传输失败而返回时，才在把错误返回给调用方之前完成这一步，不等待监督协程异步观察到断开；因此该错误返回之后发起的 `backend_acquire` 不会在已断开的后端上获得租约。长任务的结果查询（轮询）与目录刷新遇到的传输失败不属于这一承诺：它们不在返回前标记 `crashed`，在监督协程观察到断开之前，`backend_acquire` 仍可能获得该后端的租约。调用方自身的超时（context 到期，返回 `timeout`）不算传输失败，不在此时标记 `crashed`：若后端恰在此时断开，状态保持 `running`，直到监督协程观察到断开，这段窗口内 `backend_acquire` 仍可能获得该后端的租约。
2. 若是 `exclusive`，在同一临界区内使当前租约失效并递增 fencing 计数，使旧 token 不能再被使用。陈旧连接（已被后续拉起替换）上的失败不得使新连接的租约失效。
3. 按指数退避拉起，最多连续 5 次。仍失败则保持 `crashed`，后续调用返回 `backend_unavailable`。
4. 拉起成功后对所有上游发送 `notifications/tools/list_changed`，见 [CTR-MUX-04](mcpmux.md#ctr-mux-04)。

## CTR-BE-02

内置工具，仅对 `policy: exclusive` 的后端有意义。对 `shared` 或 `per-caller` 调用它们返回 `invalid_args`，并带 `reason: not_exclusive`；后端名不存在时同样 `invalid_args`，带 `reason: unknown_backend`。

### backend_acquire

成功返回前，后端已经就绪且其当前工具目录已同步到 Agent 的 MCP 视图。调用方可以立即调用该目录中的工具；后端重启后的目录刷新不会暂时移除同名的保留工具。Gateway 对设备目录里尚未出现的后端工具，持有覆盖该设备的后端 scope（设备段为 `*` 或该设备名，后端段任意）的调用方会先重新读取该设备的目录再鉴权，不因 `list_changed` 尚未送达而拒绝（见 [CTR-GW-01](gateway.md#ctr-gw-01)）。

授予之后，Agent 先读取后端当前的运行连接，同步调用方的工具目录，再确认租约。确认要求同一条连接仍在运行（后端崩溃会使 exclusive 租约失效，重启会替换连接），且租约仍是这次授予的 token；否则撤销这次授予（`Release`），返回 `backend_unavailable`（后端已不在运行，或连接已被替换），或 `resource_busy`（`reason: token_stale`，租约已在后端崩溃时失效）。调用方因此不会拿到指向空目录、已失效 token，或被替换连接上的成功结果。

参数：`name`（后端名）、`ttl`（duration 字符串，必须，最大不超过配置的 `idle_timeout`，默认上限 30 分钟）。

- 当前没有未过期租约：创建租约，token 加 1，owner 为调用方，`Expires = now + ttl`。返回租约对象。
- 已有未过期租约且 owner 是调用方：把 TTL 延长到 `now + ttl`，**不**更换 token。返回同一租约。这使重试 acquire 是幂等的。
- 已有未过期租约且 owner 不是调用方：`resource_busy`，`reason: held`。

### backend_renew

参数：`name`、`_lease_token`、`ttl`。`_lease_token` 必须等于当前租约的 `token` 且 owner 匹配，否则 `resource_busy`（`token_mismatch` 或 `token_stale`）。成功则延长 `Expires`，`token` 不变。参数名见 [RUL-06](rulings.md#rul-06)。

### backend_release

参数：`name`、`_lease_token`。owner 与 `_lease_token` 都匹配时删除租约。token 计数器不减小。重复 release 同一个 `_lease_token` 返回成功，`released: true`，便于重试。不匹配返回 `resource_busy`。

业务工具校验：

| 情况 | 错误 |
| --- | --- |
| 未带 `_lease_token` | `lease_required` |
| 没有有效租约，或 `_lease_token` 不等于当前 `token` | `resource_busy` / `token_stale` |
| `_lease_token` 等于当前 `token` 但 owner 不是调用方 | `resource_busy` / `token_mismatch` |
| `_lease_token` 与 owner 都匹配，但已过期 | `resource_busy` / `token_stale`，并删除租约 |

## CTR-LEASE-01

租约对象：

```json
{
  "resource": "backend:ida",
  "owner": "node-abc/s7f",
  "token": 3,
  "expires": "2026-10-15T06:00:00Z"
}
```

| 字段 | 规则 |
| --- | --- |
| `resource` | `backend:` 加后端名 |
| `owner` | [CTR-ID-01](identity.md#ctr-id-01) |
| `token` | 正整数。同一进程、同一 resource 内只增不减 |
| `expires` | RFC3339 UTC |

存储是 `sync.Mutex` 保护的 map。过期检查发生在 acquire、renew、release 和业务工具入口，也发生在每 30 秒的清扫。清扫删除过期项，不回收 token 计数器。

Agent 进程退出后 map 消失。新进程的第一个 token 是 1。旧 token 自然失效。

模式：[schemas/lease.schema.json](schemas/lease.schema.json)。

### 谁来心跳

Gateway 若代表会话持有租约，应在 TTL 的一半时刻 `renew`，直到上游 MCP 会话结束。Agent 不因为看到业务流量而自动 renew，见 [RUL-03](rulings.md#rul-03)。
