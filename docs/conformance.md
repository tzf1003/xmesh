# 符合性矩阵

阶段验收时按本表勾选。一行的「首次」是这条规则最早必须被测试抓住的阶段；后面的阶段不得把已经绿的测试改成跳过。

建议测试名用 `Test_<编号去横线>`，例如 `Test_CONCONC03_并发打开不超过上限`。表里只写编号和观察点，避免与契约正文漂移。

### 编号引用与机械核对

每个编号至少要有一处测试声明覆盖它，声明方式二选一：

- 测试函数名以 `Test_<编号去横线>` 开头；`Test_CTRFS02_03_...` 同时声明 CTR-FS-02 与 CTR-FS-03。
- `_test.go` 里写一行注释 `// conformance: CON-TOOL-04 CON-TOOL-05`（脚本里用 `# conformance: ...`），放在测试函数上方或函数体内。

`python3 scripts/conformance_check.py` 对照本表与测试代码：表里有编号却没有声明、或注释里引用了表里没有的编号，都会失败（CI 的 contracts 作业每次都跑；`--list` 列出每个编号对应的位置）。它只证明“有人声明了”，不证明断言足够，所以声明只能写在真正断言了观察点的测试上。环境变量才开启的测试（如 `XMESH_TEST_TAILNET_*`）同样要声明，并在下面注明由哪条工作流运行。

自动化与环境覆盖（触发条件和任务合并见 [CI 运行策略](ci.md)）：

| 内容 | 位置 |
| --- | --- |
| CON-ARCH-02 命令入口和交叉编译 | `Test_CONARCH02_ClientAndServer` 检查模块和命令目录，`Test_CONARCH02_HostedServerDependencies` 和 `Test_CONARCH02_SaaSAgentDependencies` 检查服务端与独立 Agent 的传递依赖。`XMESH_TEST_CROSSBUILD=1` 时 `Test_CONARCH02_CrossCompile` 构建节点六个目标及服务端 Linux amd64、arm64 |
| 门 1、门 2 的进程级冒烟 | `scripts/smoke_local.py`（L1 与 `--pat`）、`scripts/smoke_backend.py`，在 `go.yml` 三个系统的矩阵里运行 |
| 门 3 的 tailnet 互联（仅直连路径） | `headscale.yml`：一次性 Headscale、两个 tsnet 节点互调、`Test_TailnetPeerConnectivity` |
| 门 4 的 OAuth 协议路径 | `headscale.yml` 里的 `scripts/oauth_client.py`：动态注册、PKCE、登录、`tools/list`、`exec_run`；证明协议，不证明 claude.ai 的展示 |
| 发布门禁 | `release.yml` 等待同一提交、同一发布标签触发的完整 `go.yml` CI 成功，包含三平台、契约、UI、Headscale 和桌面执行器验收 |
| L2 沙箱的真实拒绝 | `go.yml` 的 `l2-unix`（ubuntu 装 bubblewrap 并放开 user namespace，macOS 用 sandbox-exec）：`XMESH_TEST_L2=1 go test -race ./internal/policy ./internal/pty ./internal/exec -run L2`，其中 `Test_L2CannotConnectToControlSocket` 证明沙箱连不上控制套接字 |
| Windows L2 联合验证 | `windows-diagnostics.yml` 的 `joint` 手动任务：开关打开的 `serve`（`Test_WindowsL2Serve*`，含 `Test_WindowsL2ServeSandboxCannotOpenControlPipe`）、`Test_WindowsManagedRunner*` 与全部 `WindowsAppContainer` 反例连续三轮 |
| 控制面管理 | `headscale.yml` 的 meshadmin 集成步骤：`go test -race ./meshadmin ./cmd/xmesh`，带校验过的 Headscale 0.29.5 二进制运行集成场景 |

## 门 1 · 阶段 1 工具基础

本机 MCP，不依赖 tailnet。节点还没有 tailnet 身份时，`caller_id` 使用 `local/<session>`。已有身份后的环回改用本节点 ID，见 RUL-02。

| 编号 | 观察点 |
| --- | --- |
| CON-ARCH-02 CON-ARCH-03 CON-ARCH-06 | 一个进程提供 Agent；没有 worktree 工具 |
| CON-ARCH-05 | 拒绝是同一次调用里的结构化错误 |
| CON-TOOL-01 CON-TOOL-02 CON-TOOL-03 | `~`、`@别名`、软链逃逸；响应带 `resolved_path` |
| CON-TOOL-04 CON-TOOL-05 CON-TOOL-06 CON-TOOL-07 CON-TOOL-08 CON-TOOL-09 | 换行与 BOM、上限、递归删除、原子写、唯一编辑 |
| CON-CONC-01 CON-CONC-03 CON-CONC-04 CON-CONC-05 | 20 路并发 open；第 21 路 `pty_limit`；非 owner 不能写 |
| CON-CONC-09 CON-CONC-10 | 幂等缓存按 caller 隔离；exclusive 等 shared 排空 |
| CON-SEC-04 CON-SEC-05 CON-SEC-10 | 凭证不进 env；不拦 PTY 内的 cd；`["rm","-rf","/"]` 命中删除根的规则 |
| CON-IMPL-01 CON-IMPL-03 CON-IMPL-04 CON-IMPL-05 | 包顺序可在本机测；锁分离；Windows shell；grep 两路同构 |
| INV-02 INV-05 INV-06 INV-07 | `closed` 不占名额；`pty_limit.in_use` 不含 closed；拒绝无副作用；原子写；cursor 覆写 |
| CTR-ERR-01 CTR-ID-01 CTR-CWD-01 | 错误模式、身份、路径 |
| CTR-SYS-01 | `sys_info` 字段与配置一致 |
| CTR-EXEC-01 CTR-EXEC-02 | 不经 shell、截断与分页、超时不留下失控进程 |
| CTR-PTY-01 CTR-PTY-02 | 四状态、long-poll、关闭顺序、列表不含缓冲文本 |
| CTR-FS-01 CTR-FS-02 CTR-FS-03 CTR-FS-04 CTR-FS-05 CTR-FS-06 CTR-FS-07 CTR-FS-08 | 各文件工具的错误码与成功字段 |
| CTR-CFG-01 | `examples/xmesh.config.json` 通过模式；Funnel 配了 domain 的反例失败；非法配置拒绝启动 |
| CTR-CFG-02 | 对应 [CTR-CFG-01](contracts/config.md#ctr-cfg-01) 的“热加载与冷加载”一节（该节尚未单独编号，测试以 `Test_CTRCFG02_*` 命名）：热加载失败保持上一份有效配置，写入 `policy_reload_failed` 审计事件并累计到 `sys_info` 的 `policy_reload_failures`；`node.name`、`node.roles` 里 `agent` 的增减、`mesh`、`audit` 变更只置 `restart_required`、不改变运行中的值；`gateway.listen`、`ingress` 段与 `node.roles` 里 `gateway`、`ingress` 的增减在运行中生效，没能应用的部分留在 `apply_errors` 与 `policy_reload_failed` 警告里，运行中的状态不变；禁止目录文件无法加载时沿用上一份；后端监督循环随配置增删后端 |
| RUL-01 RUL-04 RUL-05 RUL-07 RUL-08 RUL-10 RUL-11 RUL-12 | 排队含 `retry_after_ms`；缓存；内联阈值；状态名；MCP 承载；编辑错误码；规范化命令行；closed 配额 |

Claude Code 连上本机 URL，完成一次 `fs_read`、一次 `fs_write`、一次 `pty_open` + `pty_write` + `pty_read`。这是门 1 的人工观察，不代替上表的单元测试。

Windows Server 2025 的原生进程、ConPTY、文件及 HTTP MCP 测试已通过，证据见 [Windows 验收记录](validation/2026-10-15-windows.md)。Claude Code 连接与目标用户登录会话仍按各自场景验收。

## 门 2 · 阶段 2 后端与并发

| 编号 | 观察点 |
| --- | --- |
| CON-TOOL-10 CON-TOOL-11 | 透传；`_lease_token` 不进入后端 |
| CON-TOOL-12 | stdio 后端按配置带上环境变量，服务商凭据名在这里允许、在调用方 `env` 里仍被拒绝，劫持类名与 `env.deny_names` 仍拒绝；改动只重启该后端，相同的变量集合不重启，远程后端不受影响；值只写入 `0600` 文件，从不出现在响应、状态、配置、审计里；手改文件内核下一秒应用，文件损坏不被覆盖（`Test_BackendEnvReachesTheProcessAndRestartsOnlyThatBackend`、`Test_BackendEnvNamesInOverviewAndHandEditsApply`、`TestBackendEnvironmentRelaxesOnlyProviderCredentialNames`） |
| CON-CONC-02 CON-CONC-06 CON-CONC-07 CON-CONC-08 CON-CONC-11 CON-CONC-12 | 身份、actor 串行、token、重启清空、断线 Orphan、id 重映射 |
| CON-IMPL-02 | 映射测试不依赖真实后端二进制与 tsnet |
| INV-01 INV-04 | 一个持有者；剥离 token |
| CTR-BE-01 CTR-BE-02 CTR-LEASE-01 | 两个客户端同时调 exclusive 工具，无租约方得到 `resource_busy`；后端刚重启、目录通知未到时，调用先重读设备目录，不因未知后端被拒；协议错误（如工具名不存在）得到 `not_found` 且保留后端与租约；HTTP 层拒绝按 SDK 分类：429、500、502、503、504 与连接失败为传输失败（不论响应体），其余错误状态码的响应体若是 JSON-RPC 错误对象（如 400、401、403、404）为应答，否则为传输失败；传输失败撤销 exclusive 租约；授予后目录同步前后端崩溃则撤销授予，确认失败不返回成功；重启后旧连接的过期目录不覆盖新连接（`Test_BackendToolCallRefreshesCatalogueBeforeRefusing`、`Test_MissingBackendToolReadsDeviceOnlyForDeviceScope`、`Test_CTRBE01_ProtocolErrorKeepsLeaseAndBackend`、`Test_CTRBE02_GrantIsRevokedWhenBackendCrashesBeforeSync`、`Test_CTRBE02_ConfirmKeepsGrantWhileBackendRuns`、`Test_CTRBE02_StaleListingCannotReplaceRestartedCatalogue`、`Test_CTRBE02_ConfirmRefusesMissingConnection`、`Test_CTRBE02_ConfirmRefusesReplacedConnection`、`Test_CTRBE01_HTTPRejectionRevokesExclusiveLease`、`Test_CTRBE02_AcquireFailsWhenGrantRevokedBeforeSync`、`Test_CTRBE01_TransportRejectionIsNotAnAnswer`、`Test_CTRBE01_PeerJSONRPCErrorOverHTTPIsAnAnswer`、`Test_CTRBE01_FailedCallRecordsCrashBeforeReturning`、`Test_CTRBE01_StaleBridgeFailureKeepsCurrentLease`） |
| CTR-MUX-01 CTR-MUX-02 CTR-MUX-03 CTR-MUX-04 | 相同上游 id 不串线；进度不广播；无持有者拒绝 sampling；崩溃后旧 token 失效且两端都收到 `backend_unavailable` |
| RUL-03 RUL-06 | acquire 不自动续期；renew 与 release 的参数名也是 `_lease_token` |

门 2 的场景固定为：后端用一个脚本模拟 IDA，记录收到的参数里没有 `_lease_token`。杀掉脚本后，旧 token 的下一次调用失败，新 acquire 得到更大的 token。这个场景由 `scripts/fake_ida.py` 与 `scripts/smoke_backend.py` 实现：两个 MCP 会话、从外部杀掉后端进程、旧 token 失败、新 token 更大。

## 门 3 · 阶段 3 互联

| 编号 | 观察点 |
| --- | --- |
| CON-ARCH-08 | 关掉入口后，两台设备仍能互调 |
| CON-NET-01 CON-NET-02 CON-NET-03 CON-NET-04 CON-NET-05 CON-NET-06 CON-NET-07 CON-NET-09 | Agent 无公网监听；tsnet 无 TUN；两种控制面；DERP 兜底；tag 二次授权；lan 配对（文档或连接密码）后 mTLS |
| CON-NET-08 | 配置 `relay` 时模式校验失败，进程不启动 |
| CON-SEC-01 CON-SEC-03 | 缺可信设备身份即拒绝，未配置的 tag 默认拒绝。版本 2 设备链路以公钥信任为准 |
| INV-09 | 节点断开后不再路由，不改派 |
| CTR-GW-04 | 发现与 30 秒能力缓存；连接一断立即停路由；HTTP 层拒绝（503）同样断开设备连接（`Test_CTRGW04_TransportRejectionDropsDevice`） |
| CTR-AUTHZ-01 | 入口 scope 通过后，Agent 仍可按 `tag:ingress` 拒绝后端 |

官方 Tailscale 与 Headscale 各跑通一次三台设备。至少一台路径是 DERP 而不是直接打洞，用控制面的连接状态确认，而不是只看 ping 成功。

`headscale.yml` 只在单台 runner 上证明加入、互调和直连连通；DERP 兜底（`XMESH_TEST_TAILNET_REQUIRE_DERP=1`）和三台物理设备仍按[验收记录](validation/2026-10-15-headscale.md)多机进行。

## 门 4 · 阶段 4 Gateway 与 OAuth

| 编号 | 观察点 |
| --- | --- |
| CON-ARCH-01 CON-ARCH-04 CON-ARCH-07 | 云端工具使用 MCP + OAuth，Gateway 重启不丢 Agent 上的租约，自托管入口单主体登录 |
| CON-SEC-02 CON-SEC-09 CON-SEC-11 | 入口不能关认证；PKCE 与动态注册可用；注册和登录口令超限返回 429 |
| INV-03 INV-08 | Gateway 无设备状态；云端工具名没有 `local__`（也不含 `local/`） |
| CTR-GW-01 CTR-GW-02 CTR-GW-03 | 前缀、搜索、会话默认值只活在当前连接 |
| CTR-OAUTH-01 CTR-OAUTH-02 | 发现文档、授权码（含登录页显示回调域名、放行本机回调后的浏览器跳转）、scope 展开与 `tools/list` 过滤 |
| RUL-02 RUL-09 RUL-13 | 入网后本机环回用本节点 ID，入口下游逻辑会话或兼容 HTTP 头携带 OAuth client，`fs:*` 展开，orphaned 接管要求同一个 OAuth client，active 的 transfer 是 owner 自愿交接 |

claude.ai 自定义连接器与 Codex 都完成 OAuth。模型实际看到 `win-dev-01__exec_run`（或 `unified` 模式下的 `exec_run`）并成功调用一次。连接器只显示已连接、对话里没有工具，视为门 4 失败。

## 独立平台 P0 契约与接入验收

本节补充[拆分 RFC](design/21-split-bootstrap-saas-rfc.md) 的验证点。保持门 1 至门 4 原有本机、直连和自托管回归。`check_examples.py` 校验结构和相对链接，`go test ./docs/contracts/schemas` 将公开示例与协议实现、本机临时服务的实际响应对照。

| 编号 | 观察点 |
| --- | --- |
| CON-ARCH-02 CON-ARCH-03 CON-NET-08 | 两个命令共享根模块，服务端依赖图隔离设备执行包。`Test_CONNET08_ServeRejectsRelayAndPublicGatewayBeforeListening` 保留配置拒绝。`TestHostedAgent` 覆盖 local 与 device-network 的回连、热加载、重连和解绑 |
| CTR-HOSTED-01 | `TestHostedWireSchemas` 校验控制台注册、租户 MCP URL 和设备概览。`TestPrivateStateAndTenantIsolation`、`TestHTTPSConsoleLifecycle`、`TestMonthsPersistenceAndUsageContract` 核对租户、会话和 UTC 月计量。三种 `--surface` 的目录与调用见[工具目录与调用](contracts/hosted.md#工具目录与调用) |
| CTR-HOSTED-01 | [套餐与用量](contracts/hosted.md#套餐与用量)的正反例校验 `unlimited` 的两项上限和结账开关。`TestUnlimitedGrantsAndStorageFailures`、`TestUnlimitedTenantMeteringAndRemoval` 核对文件校验、精确匹配、持续计量和恢复配额。`TestUnlimitedRetainsBillingPortal` 检查订阅管理，`TestUnlimitedEnrollmentAndDowngrade` 检查恢复基础套餐后的设备登记与可用范围 |
| CTR-HOSTED-01 CTR-BOOT-01 | `TestConnectEnrollment`、`TestConnectConcurrentApprovalAndPoll`、`TestConnectRequestBoundary`、`TestConnectPrivateStateAndGrant`、`TestConnectLocalConsent`、`TestClientDownloads` 覆盖命令配对、并发、工作区、用户确认与下载完整性。控制台命令复制和移动布局见 `internal/hostportal/portal.test.mjs`，桌面协议见 `ui/test/unit/binding-connect.test.ts` |
| CTR-BOOT-01 | `Test_CTRBOOT01_ExampleProof` 验证公开示例签名和身份。`TestHostedWireSchemas` 校验签发、设备证明和绑定响应。`TestBindProofCanonicalMessageAndClockSkew`、`TestRegistryConcurrentSingleUse`、`TestRegistryInviteAndRecoveryDeadlines`、`TestResumeInterruptedBinding`、`TestUnbindFencesInFlightRedemption` 覆盖时间窗、并发消费、收据和解绑 |
| CTR-RELAY-01 | `TestHostedWireSchemas` 在同一 TLS 端口核对浏览器、设备 SNI、真实 Host、WSS 子协议和二进制 `hello` 身份。`TestDeviceUpgradeCarriesOnlyPinnedMTLS`、`TestDeviceUpgradeUnavailableKeepsOriginalRequest` 校验反代内层身份、错误公钥拒绝以及直连回退只投递一次。`TestRelayDialChecksOriginPinAndProtocol`、`TestWatchRejectsStaleAndRefusedBindings`、`TestServerRelayResumeInFlight` 校验指纹、重定向、拒绝后的重连与在途会话恢复 |
| CON-ARCH-07 CON-SEC-01 CON-SEC-09 CON-SEC-11 CTR-OAUTH-01 CTR-OAUTH-02 | `TestHostedOptions`、`TestHostedDiscoveryAndDefaultConsent`、`TestHostedTenantIsolation`、`TestHostedScopeLimits`、`TestHostedLoginLimitPerTenant`、`TestHostedRevocationDuringLogin` 覆盖前缀、默认同意范围、PKCE、CSRF、资源、跨租户拒绝和登录期间撤销。`TestHostedHTTPSConsentCallback` 核对单一合法 HTTPS 回调源，`XMESH_TEST_BROWSER` 启用 `TestHostedBrowserConsent` 的双标签页回归 |
| INV-03 INV-05 INV-09 | `TestRegistrySameKeyTenantIsolationAndRevocation` 核对同一设备公钥在不同租户下独立登记与撤销。设备执行状态仍由 Agent 持有，旧绑定不得改派或恢复已撤销的路由 |
| CTR-HOSTED-01 | `TestWorkspaceOwnerScopeAndUsage`、`TestWorkspaceManagedGrants`、`TestWorkspaceGrantsRequireMatchingManagedAgent`、`TestWorkspaceFilesAndTerminal`、`TestWorkspaceCancelAndDisconnect` 验证登录、租户、目录、计量、分块、会话归属、取消与关闭。`TestTerminalLocalApproval` 和 `TestTerminalRequiresConsoleTransportAndDeveloperAccess` 验证终端授权。`TestConsoleBindingDefaultsAndOptOut`、`TestConsoleDeviceDirectories` 和 `TestDevicePathsPreserveProtections` 验证新绑定默认值、旧授权、绝对路径、跨目录编辑与客户端隔离。`TestCloudAccessStartsReadOnlyAndPersistsEachChoice` 和 `TestInitializeReadOnlyMigratesExistingReceiptsOnce` 验证云端双向切换、重启持久化与旧版只读授权迁移。用 `SERVER_BIN`、`SAAS_BIN` 指向本机构建，执行 `rtk node --test internal/hostportal/workspace.browser.mjs` 验证浏览器真实调用、文件冲突与终端交互。 |

进程级验收另用 `scripts/accept_hosted.py`。两租户从控制台创建绑定，在本地节点建立出站连接，分别完成发现、动态注册、同意、换码及 MCP 调用。核对 `full` 的设备前缀、`unified` 的顶层 `device` 和 `compact` 的 `tools_call` 嵌套参数。检查跨租户 Bearer 被拒，平台重启后设备重新上线，撤销一方时其原有 MCP 会话不能继续转发，另一方仍可读。客户端字段见[登录页与自动化验收](contracts/oauth-authz.md#登录页与自动化验收)。

## 阶段 5 · 治理与硬化

没有下一道门。下列条目完成本身就是阶段 5 的验收。

| 编号 | 观察点 |
| --- | --- |
| CON-SEC-06 CON-SEC-07 CON-SEC-08 | 改策略不重启；不录像；审计无正文 |
| INV-10 | 编码器拒绝把 stdout 写进审计 |
| CTR-AUD-01 | 正例通过模式；含 stdout 的反例失败 |
| CTR-GW-05 | `drain: keep` 拒绝新调用并保留旧 PTY；`drain: kill` 终止会话 |
| CTR-GW-07 | 每个请求都要令牌（含回环）；来源、Host、令牌任一层拒绝即 401；地址列表只列真正可达的地址 |
| CTR-GW-08 | `unified` 去重并注入 `device`；`device` 改写与 `tools_call` 在审计、配额、授权之前完成，与直接调用一致；列表长度不随设备数增长 |
| CON-SEC-10 | L2 沙箱在 Linux 上用 bwrap 或 nsjail 跑一条被允许的命令，并挡住网络与凭证目录 |

云沙箱加入 tailnet 是实验：Codex Cloud 与 Claude Code 云沙箱至少一家用 ephemeral pre-auth key 连上并调用一次对端工具。失败时写下出站限制，主路径（公网入口）的门 4 结果仍然有效。

## 控制面管理（meshadmin）

不依赖设备门，随 `meshadmin` 与 `xmesh mesh` 交付。Tailscale 一侧只用夹具（请求形状对照官方客户端），Headscale 一侧用真实 v0.29.5 二进制：本机用 `XMESH_TEST_HEADSCALE_BIN` 指向二进制即可运行，`headscale.yml` 的 meshadmin 集成步骤在 CI 里下载并校验后运行。DERP 的真实公网探测与官方控制面联调不在自动化里，见 [运行手册](operations.md) 的“tailnet 管理”一节。

| 编号 | 观察点 |
| --- | --- |
| CON-MESH-01 | `meshadmin` 不引用 `internal/`；内核、Gateway、Agent 不引用 `meshadmin` |
| CON-MESH-02 | 登录与所有 CLI 输出里搜不到凭据和新建的 auth key；只读凭据发起写请求被拒 |
| CON-MESH-03 | 默认只预览；`--apply` 才写；etag 冲突不覆盖；快照可回滚 |
| CON-MESH-04 | 含用户注释、规则与同名 tagOwners 的策略往返后只有标记片段变化 |
| CON-MESH-05 | region id 在 900 到 999；探测失败后策略恢复为写前文本 |
| CON-MESH-06 | 放行文件损坏时拒绝；真实 `derpserver` 拒绝未放行节点；管理端点需要 token |
| CTR-MESH-01 | 两个 Provider 的设备、tag、key 请求形状；明文 HTTP 只许环回 |
| CTR-MESH-02 | 模板、托管片段幂等与回滚、凭据文件格式 |
| CTR-MESH-03 | 设备检查、权限矩阵合并网络层与工具层 |
| CTR-MESH-04 | DERP 片段写入、Headscale 生成的 YAML 被真实 Headscale 加载、探测的每项原因 |
| CTR-MESH-05 | 准入接口契约、控制面设备同步到放行名单 |
| RUL-20 RUL-21 RUL-22 | 只经 `Capabilities` 区分控制面；Headscale 版本检查为客户端侧；读写凭据分离 |

## 阶段 6 · 桌面 UI 与本机控制通道（U0 契约）

契约先行：模式、夹具、Go 类型、TS 生成物。内核实现（U1、U2）与 UI（U3 起）各自追加自己的行，不改下表。

| 编号 | 观察点 |
| --- | --- |
| CTR-CTL-02 CTR-CTL-03 | 状态与错误体：每个夹具通过模式，解码进 Go 类型再编码后语义不变；反例（未知字段、字符串形式的警告、缺毫秒的时间戳）失败；Go 枚举与错误码到 HTTP 状态的映射和模式相同 |
| CTR-CTL-04 | 事件：九种类型的夹具各有一个；载荷解码进类型化结构；SSE 帧是 `id`、`event`、`data`；含 stdout 的调用事件、含终端数据的会话事件被拒绝 |
| CTR-CTL-05 CTR-CTL-06 CTR-CTL-07 | 对端、会话、drain、配置读写的请求与响应夹具；终端缓冲字段被拒绝；`replace` 缺 `before` 被拒绝 |
| CTR-CTL-08 CTR-CTL-09 CTR-CTL-10 CTR-CTL-11 | 配对（文档、连接密码、发现、连接）、PAT、入口、审计夹具；令牌与 `secret_hash` 泄漏的反例失败；口令出现在响应里的反例失败；`PatSecret` 之外的类型没有令牌字段；审计元素含 stdout 的反例失败 |
| CTR-CTL-14 | 后端环境变量的请求、响应夹具；`env_names` 夹具；含值的响应与状态被拒绝 |
| CTR-CTL-15 | 运行器托管的请求、响应夹具；三种绑定方式恰好用一种；掩码以外的令牌、任务输出、未知实例状态被拒绝；配置 `ci` 段的默认值、重复 id 与重复仓库、未知账号、相对目录、配置里出现令牌都被拒绝（`Test_CTRCTL15_CIConfigDefaultsAndValidation`、`Test_CTRCTL15_CIConfigHasNoSecretFields`）；路由：没有监督器时 `not_implemented`、令牌方式绑定到改并发暂停重启重新注册再解绑的全过程且令牌不进配置不进响应、公开仓库需二次确认、三种方式恰好一种与字段校验、接管已有目录的各种拒绝原因（`Test_CTRCTL15_BindingLifecycle` 等）；账号：令牌经 GitHub 验证后只存私有文件、同一登录名换令牌、只列有管理员权限的仓库、账号被绑定占用时不能删（`Test_CTRCTL15_AccountLifecycle`）；监督器：状态机、崩溃重启、会话冲突、运行器被删除、任务中不睡眠、排空、关闭、解绑时向 GitHub 注销而接管的运行器原样保留（`internal/ci`） |
| CTR-CTL-12 | 路由表通过模式，路由编号与「方法加路径」唯一，每个能力至少一条路由，请求与响应类型都有 Go 类型与正例；TS 生成物与模式一致（`go.yml` 的 contracts 作业） |

内核实现（U1）追加：

| 编号 | 观察点 |
| --- | --- |
| CTR-CTL-01 | 端点文件记录传输、地址、boot id 与能力；客户端能从状态目录或逐个枚举用户目录找到通道，停机后端点文件被删除 |
| CON-ARCH-09 | 运行中的节点：端点是套接字或管道而不是 TCP 地址；Agent 与 Gateway 的 TCP 监听都不应答控制路径；任何 MCP 工具列表都不含控制或 drain 工具 |
| CON-ARCH-10 | 事件订阅者不告而别（模拟 UI 崩溃）后，终端会话、节点状态与通道本身不变，终端仍可正常关闭 |
| CON-SEC-12 | Unix：只接受内核同一 euid 的对端（别的 uid 被丢弃），套接字 0600、目录 0700；Windows：描述符只含当前用户、SYSTEM、管理员与显式追加的 SID，别名与宽泛主体被拒，运行中的管道不含 Everyone 与 AppContainer；L2 工作区含套接字时被拒绝；非 GET 请求以 `actor=control` 写审计（`Test_ControlCallsAreAudited`） |
| CTR-CTL-14 | 内核实现：值只写不读，响应、配置、状态、审计、事件里都没有值；非法变量名、含空字符或过长的值、同名同时 set 与 unset、超过 64 个、被策略拒绝的名字（`reason` 为 `env_denied`）返回 `invalid_args` 且不写文件；没有存储时 `unavailable`；删除配置里的后端时一并清掉它的变量，先于后端存放的变量保留（`Test_ControlBackendEnvKeepsValuesWriteOnly`、`Test_ControlBackendEnvRejectsWithoutWriting`、`Test_ControlBackendEnvGoesWithItsBackend`） |
| CTR-CTL-08 CTR-CTL-09 CTR-CTL-10 | 内核实现：连接密码只写不读、长度与首尾空白规则、限流锁定与清零、连接错误映射到 `pair_rejected` / `rate_limited` / `invalid_args`，并在确认前核对指定指纹（`Test_CTRCTL08_*`）；配对导入核对用户确认的指纹、文档指纹及设备公钥摘要，LAN 与 Tailnet 共用设备信任并立即生效；PAT 创建、轮转、删除后正在运行的 Gateway 立即按新凭据认证，令牌正文只出现在 `PatSecret`，配置外的令牌文件删除时保留；入口路由无角色 `role_disabled`，撤销客户端使其 token 全部失效，口令只写不读（`Test_ControlPairExportImport`、`Test_ControlPats`、`Test_ControlIngress`、`Test_ControlPatsReachTheGateway`） |

## 阶段 7 · Agent 委托（delegate，一期）

契约见 [delegate.md](contracts/delegate.md)。测试名去掉横线后以 `Test_CTRDLG01_`、`Test_CTRDLG02_` 等开头，或在测试上方写 `// conformance: CTR-DLG-01`。

| 编号 | 观察点 |
| --- | --- |
| CTR-DLG-01 | `delegate_list` 的字段；`enabled: false` 时五个工具不出现在 `tools/list`，调用返回 `policy_denied`、`rule: delegate.disabled`；`allow_sessions: false` 时 `sessions[]` 为空 |
| CTR-DLG-02 | `delegate_run` 的参数校验与执行顺序；`mode: write` 被拒（`delegate.write_disabled`）；超过 `max_timeout` 按上限执行；`wait_ms` 内结束则直接带回结果；幂等重试返回原任务，参数不同返回 `invalid_args` |
| CTR-DLG-03 | `delegate_output` 按序号分页与长轮询；`delegate_cancel` 终止进程树且幂等；并发达到上限返回 `delegate_saturated`；他人的 `task_id` 返回 `not_found`；已结束任务按保留时长与 64 个上限淘汰 |
| CTR-DLG-04 | 会话发现：cwd 不在允许范围或进程已退出的会话不列出、不可寻址；注入帧的框定与转义，对端文本不能闭合或伪造框；收件 socket 不存在或写失败返回 `delegate_unavailable` 并带 `reason`；真实 Claude Code 进程（Linux，`-p` 模式）收到框定文本，忙碌回合的注入排到回合结束后的请求中，`allow_sessions` 为假时 `sessions` 为空、`send` 返回 `policy_denied` |
| CTR-DLG-05 | 运行器参数拼接（续聊替代、模式追加、末尾 `-` 之前插入、提示词只经标准输入）；Claude 的会话 id 与最终答复；非 JSON 行记为 `raw`；非零退出为 `failed`；超时终止进程树为 `timeout` |
| CTR-DLG-06 | draining 时 `delegate_run` 与 `delegate_send` 被拒（`mesh.draining`）；`enabled` 关闭或 Agent 关闭时终止全部任务；审计不含提示词与输出正文；`agent.delegate` 的缺省值与校验（`max_timeout` 不小于 `default_timeout`；后端不得叫 `delegate`）；被委托任务内禁止再委托硬性保证（不依赖 `XMESH_DELEGATE`，覆盖 `Agent`、`Gateway` PAT、`exec_run` 间接派生、会话劫持与控制通道 HTTP 403，`policy_denied` 的 `rule: delegate.redelegate_denied`） |
| CTR-DLG-07 | 活会话显式回信：`allow_session_replies` 默认关闭且关闭时拒绝回信/批准；正文超过 8 KiB（8192 字节）或非合法 UTF-8 拒绝；未获本机预览与批准前 `delegate_output` 不可读到正文；未预览直接批准返回 `preview_required`；批准后 `delegate_output` 返回已确认正文；拒绝、确认超时过期、回信窗口超时、取消及开关热关断各自落入对应终态并清空未发送草稿；审计与 `GET /v2/delegate` 不含回信正文 |

## 模式夹具

每次改契约或模式，都要执行：

```bash
python3 docs/contracts/schemas/check_examples.py
```

正例在 `docs/contracts/schemas/examples/`，反例在同目录的 `invalid/`。这一步不代替上表的行为测试，它只保证错误、租约、审计和配置的形状没有被改松。


### SaaS 管理通道

[Pi 设备工具](contracts/saas-control.md#pi-设备工具)的验收项如下。

- `TestPiDeviceModes`、`TestPiDeviceSession` 和 `TestPiDevicePaths` 核对执行模式与版本字段、两种模式的权限交集、目录边界及配置重载。
- `TestPiDeviceModePersistence` 核对默认模式、选择持久化、登记代次隔离和模式版本冲突。`TestPiDeviceOwnerChannel` 通过账号管理通道核对模型配置版本、调用准入与计量、实际文件读写、拒绝、重复请求、历史回执和纯文字重新生成。切回逐次确认后须拒绝旧页面的完整访问请求及尚未放行的后续调用。
- `TestPiToolConfirmation` 和 `TestPiWorkerToolLimits` 验证单次确认、拒绝、停止和调用限额。`TestPiToolRoundTrip` 使用本地模型接口验证四种协议的流式和非流式调用。`TestPiIncompleteToolCall` 核对模型输出截断或缺少有效调用结束标记时的行为。
- 设备持有的轮次由 `TestTurn*` 和 `TestPiDeviceTurns` 核对断线续看、停止与输出上限时保留内容、错误分类、无响应超时、崩溃草稿恢复、无浏览器执行工具、重连后只计量一次和平台库无对话内容。`studio.test.mjs` 核对界面的续看、对话内确认、失败重试、继续和停止。真实厂商模型和真机未验证。
- 附件由 `TestAttachment*`、`TestVision` 和 `TestPiAttachments` 核对分块上传、重复与乱序、校验失败不留文件、重启后重传、空间上限与清理、四种协议的图片请求、长文本读取、旧图省略、对话文件格式不变，以及平台数据和日志里没有文件名和内容。`studio.test.mjs` 核对粘贴、选择、重试、移除、看图提示、发送和历史里的预览与下载。PDF、文件卡和设备文件选取由 `TestPiShowFile` 和 `studio.test.mjs` 核对文字与扫描页分开上传、损坏文件的提示、HTML 按纯文本显示、下载内容一致、文件不存在和没有权限时的提示。

`internal/hostportal/portal.test.mjs` 核对目录与审计周期选择、模板自动命名、资料复用及折叠配置的保存结果。`studio.test.mjs` 覆盖模型选择、凭据隔离、来源授权范围与运行器预览确认。`TestCIRosterKeepsExpectedDevices`、`TestCIRosterRemovedDeviceAndCancelledTask`、`TestCIRosterOnlineDevice`、`studio.test.mjs` 和 `portal.test.mjs` 核对项目设备名单、缺台与异常提示和从项目移除。Pi 对话需核对默认逐次确认、原始参数展示、允许与拒绝、开启完整访问时的确认、模式保留与手动切回、旧版 Agent 兼容、中断提示和工具回执。`workspace.browser.mjs` 使用本地 Agent 验证目录点选、取消、应用与终端起始目录。

[监控数据与历史](contracts/saas-control.md#监控数据与历史)由 `TestDashboardShowsAgentReportsAndCalls`、`TestHistoryBelongsToItsOwner`、`TestJobHistorySurvivesDeviceRestarts`、`TestJobsTakeWorkflowNamesFromGitHub`、`TestNearbyJobsAreNotConfused`、`TestPresenceMarksOutages`、`TestOldHistoryIsRemoved`、`TestCallsCompareOnlyWithAFullPreviousPeriod`、`TestCIFiguresCoverEveryRun`、`TestRunSlotsKeepLocalDayBoundaries`、`TestDashboardRefreshesTheRunnerRoster`、`TestStaleJobListKeepsFinishedResults` 和 `TestOnlyFillableDisksAreReported` 覆盖上报到接口的链路、账号隔离、任务合并、工作流名称查询、在线记录、过期清理和磁盘过滤。

`TestSaaSArchivedDownloads` 和 `TestSaaSArchiveIntegrity` 验证历史安装资源、当前更新目标、清单与文件一致性。`internal/hostportal/portal.test.mjs` 核对六平台复制的脚本版本、备用下载地址和校验顺序。

`TestCloudUpdateGuardAndRetry`、`TestUpdateCanaryPauseAndRecovery`、`TestUpdateResumesChecksWithoutReplayingInstall` 与 `TestHealthCommitOrRollback` 覆盖更新去重、回执、暂停恢复、任务持久化和本机回滚。`internal/hostportal/updates.browser.mjs` 使用隔离的签名发行目录和两个实际 Agent 验证关闭网页、启动失败和恢复后的运行版本。

| 编号 | 观察点 |
| --- | --- |
| CON-SAAS-01 | 离线模型下发、租户隔离、请求去重、密钥轮换和加密信封 |
| CON-SAAS-02 | 连接中断后回读实际配置，避免重复执行 |
| CON-SAAS-03 | 运行器绑定回读、来源引用保护和解绑。`TestClassicUserRunnerDiscovery` 和 `TestClassicDiscoveryDirectoryScope` 验证跨平台用户目录、动态发现、去重和本机路径限制。`TestWindowsVersionedBin` 验证同一实例内的版本目录联接、目录锁与路径限制。`TestClassicTakeoverTransaction`、`TestAgentSourceProtectsOnlyLiveMigration`、`TestWindowsPrivateChild` 和 `TestWindowsClassicTakeover` 覆盖 Windows 接管、原节点锁、目录权限、作业拦截、回退、重启及相邻实例保护。 `TestControlTakeoverCheck`、`TestTakeoverSourceCheck` 和 `TestTakeoverRechecksAfterPreview` 覆盖单个来源权限、注册状态、只读预检和提交前复查。 `TestLinuxRunnerTakeover` 验证 Linux 同机多实例交接 |
| CON-SAAS-04 | `TestSwitchToManagedAgentAndBack` 验证配对或沿用登记、管理回读、原节点锁、回退和再次切换。`TestSwitchPreviewConsentAndRecovery`、`TestSwitchCancellationAndInterruptedRollback`、`TestInstallTakeover*` 与 `TestClassic*` 覆盖普通安装确认、卸载次序、程序归属、备份冲突、失败恢复和启动设置。`TestClassicOOMPolicyRollback`、`TestSwitchRootPolicyBoundaries` 和 `TestInstallRootToShare` 验证 systemd 补充配置、禁止目录和缩小后的工作区授权 |
