# 实现记录

本文件记录代码与验证状态；规范行为仍以契约和[符合性矩阵](conformance.md)为准。

## 2026-10-15 实现范围

| 范围 | 已实现行为 |
| --- | --- |
| 文件与路径 | 允许目录、别名、软链检查、UTF-8/BOM、原子写入、哈希冲突、精确编辑、删除预检、glob/grep 双引擎及嵌套忽略规则 |
| 命令 | 公平队列、shared/exclusive、幂等隔离、超时清理、输出分页、L1 策略、Linux bwrap 与 macOS Seatbelt L2 |
| PTY | 四状态、游标读取、配额、owner、断线孤儿、OAuth client 接管约束、转移串行化、Unix 会话进程组清理、Windows Job Object 进程树清理与创建期归属 |
| 后端 | stdio/HTTP MCP、actor 串行、exclusive fencing lease、空闲回收、故障失效、策略重载保留有效租约 |
| MCP 多路复用 | 上下游请求映射、通知、进度、sampling 路由、断线取消 |
| 设备网络 | tsnet 注册与 WhoIs、tag 授权、临时节点内存身份与退出注销、LAN 证书配对与续期、mTLS、mDNS 发现 |
| Gateway | 设备前缀、每设备独立能力刷新与重试退避、搜索、连接默认值、断线停路由、持续 drain 状态、本机 PAT 文件认证与 scope、凭据轮转和会话绑定 |
| OAuth 与入口 | 元数据、动态注册、PKCE S256、单主体口令、CSRF、scope、令牌轮转、客户端注册及回调 URI 持久化、Funnel/隧道/HTTPS 入口装配 |
| 治理与运行 | 元数据审计、热加载失败记录、重启提示、调用预算、Agent 主体与入口跨设备 PTY 预算、keep/kill drain、CLI 与服务失败退出、Windows 用户登录任务与可选 SCM 安装 |

27 个 Agent 内置工具已接入；Gateway 另提供设备列表、搜索和会话默认值。操作方法见[运行手册](operations.md)。

## 已执行验证

- macOS：`XMESH_TEST_L2=1 go test -race ./... -timeout=60s` 全量通过；`go vet ./...` 通过。HTTP 集成覆盖文件、exec、PTY、后端及 OAuth→Gateway→Agent 所有权隔离。
- Windows amd64 与 Linux amd64：`go build ./...` 交叉编译通过。
- 配置、错误、租约、审计的正反例及文档链接：`check_examples.py` 通过。
- Ubuntu 24.04 amd64 原生：PTY 6 项、exec 6 项、文件搜索 5 项及 policy 3 项通过。使用实际二进制的 L1、L2 MCP 冒烟均通过文件、exec、PTY、审计正文排除及正常退出检查。
- macOS 与 Ubuntu 实际二进制：带 PAT 的 L1 MCP 冒烟通过；覆盖 CLI 凭据读取、文件、exec、PTY、审计及退出。Gateway 认证测试覆盖 scope 过滤、写入拒绝、凭据轮转和跨凭据会话隔离。脚本为 `scripts/smoke_local.py --pat`。
- macOS 27.0.1 L2：原生测试验证目录外读取和写入拒绝、符号链接越界拒绝、网络拒绝、父进程信号与环境读取拒绝，以及含引号目录的参数传递。带 PAT 的真实 MCP L2 冒烟通过 exec 与 zsh PTY、审计及退出清理。
- Ubuntu 24.04 L2 PTY：在 PID 命名空间内通过 util-linux `setsid --ctty` 建立控制终端；原生测试连续三次通过窗口调整、API SIGINT、键盘 Ctrl-C、shell 持续交互与关闭后的后台进程清理。Linux L2 PTY 需要系统提供 `setsid`。
- Windows 用户任务：XML 注册参数、用户隔离命名、普通权限与登录会话配置、持续运行和失败重试、注册失败传播及临时文件清理的跨平台测试通过；新增权限检查通过 Windows amd64/arm64 vet 与 amd64 测试交叉编译，`63fd0e3` 的原生任务通过 XML 注册、身份、Session 2、目录、复杂参数和 token 类型检查；Runner 为内置 Administrator，非提升运行仍需标准或 UAC 分离 token 账户验收。
- Windows Server 2025 ConPTY：生产环境过滤器下，窗口调整、Ctrl-C 后持续交互、TERM/KILL/shell 退出后的后代清理、输出排空、重复关闭和启动失败清理均通过原生 race 回归。
- Windows Server 2025 exec：准入前挂起、加入 Job 后恢复、正常退出与超时后的进程树及阻塞 stdin 清理通过。命令启动使用创建期 Job 属性与显式标准句柄继承；`d4e96c4` 的参数、目录对象身份、输入、环境、退出码及宿主崩溃原生回归通过。PowerShell 5.1/7 标准与 Job 启动通过，包括父进程未设置或清空模块路径的场景；HTTP MCP 集成通过。
- Windows Server 2025 文件：共享读取期间原子替换、锁定目标保留与临时文件清理、长路径读取和替换通过原生 race 测试。Windows vet 与构建通过；逐项证据见 [Windows 验收记录](validation/2026-10-15-windows.md)。用户任务的登录触发与目标登录会话仍需验收。
- 三平台 CI：`3fd6730` 的 push 与 PR 工作流均通过 macOS、Ubuntu、Windows 全量 race 测试、vet 和构建，Windows 独立原生回归通过。MCP 进度在响应完成前捕获并保留转发路由；慢转发与同后端查询回归连续 100 轮通过。
- 入口 PTY 预算：两 Agent 集成测试覆盖跨设备并发准入、跨 MCP 会话主体计数、独立 client、入口重启后的孤儿计数与接管、关闭释放、向满额接收方转移拒绝、设备离线、结果不确定的持久化阻断与 Agent 重启恢复、状态写入失败的副作用阻断。控制资源授权与快照一致性测试通过。
- Ubuntu 原生入口预算：上述两 Agent 集成场景在甲骨文主机连续两轮通过；使用独立临时工作目录与真实 Linux PTY。该验证使用主机内两个 Agent，跨物理主机的入口验收仍待执行。
- 同机多入口预算：共享本地预算文件，通过操作系统文件锁串行查询和调用，每次准入重读持久化状态；共享配额不一致时拒绝。macOS 两独立入口子进程对两 Agent 的并发回归连续 5 轮通过，每轮 12 次请求只创建限额内的 3 个终端；进程崩溃释放锁、等待取消与待完成标志重读测试通过。
- Ubuntu 同机多入口原生复验：`4e3be0b` 测试二进制的双入口并发、共享待完成状态、配额冲突、锁等待取消与崩溃释放连续 5 轮通过。Windows 原生文件锁回归通过。Windows 重命名缓冲区保留 UTF-16 NUL 终止符后，100 文件精确名称回归及 Gateway 连续 50 轮回归通过。
- Windows 双入口：`ec78006` 的 push 与 PR 原生任务均通过 ConPTY 预算集成连续 3 轮，包括两独立入口进程、共享待完成状态和配额冲突、跨设备并发、孤儿、转移、离线及状态写入失败阻断；三平台全量 race、vet 与构建在 PR 工作流通过。
- Windows SCM：`07d5adf` 的 PR 原生任务通过实际 CLI 安装和启动构建出的二进制，验证 LocalSystem、Session 0、MCP 文件读写、正常停止、进程与监听退出、卸载及注册项删除；三平台全量 race、vet 与构建通过。验收配置由共享夹具经过生产解析器检查。用户任务 CI 按 Runner 会话条件启用，运行时增加非提升权限检查。
- 甲骨文 Ubuntu 的 bwrap 隔离环境：使用共享主机网络、独立 PID/文件系统与临时目录，连续两轮临时节点注册获得不同身份；每轮成功调用 macOS 和既有 Linux 节点，既有 Linux 节点反向调用成功。退出正常、节点离线、身份状态不落盘、临时工作目录清理均通过。此环境与既有 Linux 节点共用主机。

Linux 测试机为本任务安装了发行版 `bubblewrap` 与 `ripgrep`。该机 AppArmor 限制非特权 user namespace：普通用户 L2 验证使用只绑定测试目录中 bwrap 可执行文件、允许 `userns` 的临时 profile，测试结束已卸载。root 下的独立 L2 用例也通过。普通用户结果依赖该临时 profile，部署时须配置对应主机策略。

官方 Tailscale 上的 macOS 与 Ubuntu xmesh 节点使用独立 tsnet 状态，双向发现、节点身份、文件读写、exec、PTY owner 和资源清理均已通过。独占节点状态的网络探测确认使用区域 900 `oracle-jp` DERP，且远端 Agent 正常响应。已保存用户授权的 `tag:device → tag:device tcp:7433` 规则；私有 DERP 的系统节点通过定向 ICMP 规则获得 xmesh 节点可见性，客户端校验正常工作。

Headscale v0.29.5 的 macOS 与 Ubuntu 节点双向工具调用通过，独立探测确认 DERP `7/tok` 路由；Ubuntu 隔离沙箱连续两轮完成对两端的调用及反向调用，重启获得新身份。临时控制面、转发、节点、凭据与 AppArmor profile 已清理。环境、观测值和物理设备边界见[Headscale 验收记录](validation/2026-10-15-headscale.md)。

`874ea35` 的 push 与 PR 工作流均通过三平台全量 race、vet、构建及 Windows 独立原生任务。创建期 Job 绑定的挂起子进程在宿主被强制终止后退出，未绑定对照继续存活；AppContainer 准确 SID 的环回豁免策略、宿主可达对照和监听端读回组合通过。

`d4e96c4` 的 push 与 PR 工作流均通过三平台全量 race、vet、构建及 Windows 独立原生任务。普通命令原生契约验证显式相对路径与扩展名、Unicode 和引号参数、含 NUL 的 stdin、业务环境传入和父进程凭证过滤、stderr 与非零退出码；启用 macOS L2 的 exec、PTY 和 policy 本地 race 回归通过。

`4a00a00` 的 push 工作流通过三平台全量 race、vet、构建和 Windows 独立原生任务；PR 的 Windows 原生与 Windows/Ubuntu 全量检查通过。单对象 AppContainer 授权验证 Medium 文件读写与目录创建、完整性标签保持、已有子目录及目录外拒绝、另一 profile 的 ACE 保留、文件与目录改名和路径替换后的准确回收，以及硬链接、重解析点和 null DACL 拒绝。PR macOS 审计测试跨分钟轮转时只读取首个日志分片；断言改为读取全部分片、检查正文排除及两类事件各一条，本地连续 200 轮与全量 race、vet 通过。

`a7d8d00` 的 [push 工作流 38787143686](https://github.com/tzf1003/xmesh/actions/runs/38787143686) 与 [PR 工作流 38787146967](https://github.com/tzf1003/xmesh/actions/runs/38787146967) 全部通过三平台全量 race、vet、构建及 Windows 独立原生任务；契约夹具与文档链接也通过。Windows 原生 job 为 `116601950766` 和 `116601961820`。

工作树选择已通过 703 对象、多批枚举、Unicode、根与祖先绑定、文件编辑、空目录改名/路径替换及关闭后的目录改名验收。所选对象按卷号、128 位 ID 和类型重新核对后授权；独立且不可继承的身份与窄权限安全句柄保持对象绑定。原生验收覆盖路径替换、改名、delete-pending 文件与空目录的准确回收，以及其他 profile ACE 和 Medium 标签保持。根授权保持普通继承与受保护 DACL 的全部控制位、所有者、组和已有子对象 ACL。

现有对象的组合授权按序准入，取消或中途身份变化时逆序回滚；释放继续清理独立项，失败项保留句柄与 profile 引用供重试。release、rollback、cancel、retry 四个子例全部通过原生验收。Windows 功能测试为 PowerShell 首次启动和 HTTP MCP `exec.run` 保留 30 秒期限，实际超时与清理用例继续通过。完整工作树的新对象继承、目录改名兼容、跨进程 ACL 协调、Windows 凭证目录的大小写/卷/祖先与别名准入、持久恢复和 exec/ConPTY 接入继续推进。

工作树授权新增内部 `grantWorkspace`：既有目录的准确 profile ACE 可向后续子目录与文件继承；回收先撤下显式授权源，再从仍固定的根重扫，按已选对象清理当前 profile 的已知继承 ACE。回收完成前独立持有 profile 引用和根 guard，失败可重试。调用方须独占 profile、协调外部命名空间及 ACL 写入，并在回收前结束全部沙箱进程。新增真实 AppContainer 用例覆盖多层新对象创建读写、回收后拒绝、其他 profile ACE 与标签保持，以及扫描超限后的 profile/guard 保留与重试。本地全量 race/vet、Windows 双架构 vet 和 amd64 交叉编译通过，原生结果待 CI。运行期目录改名、跨进程协调、持久恢复和启动接入仍待完成。


`914d912` 的 push 与 PR 三平台 race、vet、构建和契约均通过；两个 Windows 原生任务在新工作树用例失败。PR job `116608439513` 的清理报告未知继承 ACE，扫描超限用例随后发现空根目录可改名。根与祖先现在请求 `FILE_LIST_DIRECTORY` 参与共享访问检查，配合省略 delete sharing 固定空目录绑定；新增独立空工作树用例。继承 ACE 错误增加 flags/mask 诊断，格式归属仍严格检查，本地 Windows 双架构 vet 与 amd64 编译通过，原生复验待执行。

凭证目录准入使用进程 token 的 profile 与 RoamingAppData，覆盖 `.ssh`、`.config/gcloud`、`.azure`、`.aws` 和 Windows RoamingAppData 下的 `gcloud`。逐组件打开并按卷号和 128 位 ID 比较根、祖先与工作树对象；检查大小写、短路径和重定向目录的实际身份，已存在前缀的目录句柄保留至回收结束。缺失目录的祖先仍参与检查；非目录、无法检查和取消均停止准入。调用方继续协调外部命名空间写入，包括 reparse 数据修改和缺失组件创建。新增原生用例验证重叠拒绝、独立兄弟目录允许、别名身份、句柄释放及 token 目录选择；原生结果待 CI。


`a36fcfe` 的 push 工作流 `38789841811` 与 PR 工作流 `38789849845` 均通过三平台 race、vet 和构建，契约通过。两个原生任务的凭证目录重叠/别名/token 选择、空根与祖先 guard、清理扫描超限重试均通过；完整工作树回收仍失败。PR job `116611269756` 的新目录 ACE 为 `flags=0x3, mask=0x1201ff`：权限位与授予值一致，NTFS 复制继承 ACE 时没有设置 `INHERITED`。

回收现在按初始快照中的卷号和对象 ID 区分既有与新对象。仅新对象可回收权限位完全一致、传播位与文件/目录类型完全一致的复制 ACE；既有对象仍要求继承位，异常 mask、inherit-only 或传播位继续拒绝。新增十种 ACE 格式测试验证准确归属、其他 profile 与不透明 ACE 的字节顺序、重复回收，并补充缺失凭证目录祖先及大小写身份拒绝断言。Windows 双架构 vet、amd64 测试编译及契约检查通过，原生复验待 CI。生产 L2、目录改名寿命、跨进程协调与持久恢复保持待完成。


`d528fed` 的三平台全量 race、vet、构建与契约检查通过；原生十种 ACE 格式、凭证边界、空目录 guard 和清理超限重试通过，完整工作树用例在回收后的既有子目录 ACL/标签恢复断言失败。新增诊断记录测试夹具的恢复前后 ACL 字节和完整性标签，以定位恢复差异；完整恢复仍为准入要求。

新增内部按卷句柄与 128 位对象 ID 重开原语，打开后核对卷、ID、类型及链接属性，不依赖已记录路径。原生用例释放后代句柄、改名非空目录并替换原路径，再对原身份授权和准确回收，验证替代对象 ACL 保持、错误卷/ID/类型拒绝以及根绑定保持。该原语尚未用于执行期句柄释放或持久恢复；现有工作树授权继续持有子句柄，生产 Windows L2 保持关闭。Windows 双架构 vet、amd64 测试编译通过，原生结果待 CI。


`5c89e7b` 的原生身份重开用例通过，验证非空目录改名及路径替换后的卷/ID 准确授权回收。`0eb826a` 的 PR 原生 job `116618046774` 三阶段追踪显示：根控制位保持 `0x8004`，子目录与文件从 `0x8004` 变为 `0x9004`，其既有 ACE 的 `INHERITED` 位在授权时已清除，标签保持。授权/回收的描述符读取改为直接 `NtQuerySecurityObject`，与直接内核写入配套；使用有界、八字节对齐缓冲区，并对描述符增长重试和错误停止处理。原生追踪同时记录 Win32 与内核控制位，既有准确恢复断言保持。Windows 双架构 vet、amd64 测试编译通过，原生复验待 CI；生产 L2 及执行寿命、跨进程协调、持久恢复保持待完成。


## 工作树与凭证准入验收通过

`36fe04e` 的 [push 工作流 38793149462](https://github.com/tzf1003/xmesh/actions/runs/38793149462) 与 [PR 工作流 38793159291](https://github.com/tzf1003/xmesh/actions/runs/38793159291) 均通过三平台全量 race、vet、构建、完整 Windows 原生回归及契约检查。原生 job 为 `116622602815` 与 `116622638732`。

两个原生日志均确认工作树多层新对象读写、目录外拒绝、完整回收后的再次访问拒绝、已有对象 ACL 与 Medium 标签恢复、新对象标签和另一 profile ACE 保持通过；扫描超限时 profile/根 guard 保留及重试、空目录与祖先绑定、凭证缺失祖先/大小写/短路径/别名/token 目录选择、按卷/ID 重开改名后的原对象均通过。delete-pending 文件和目录、null DACL 拒绝及既有隔离回归也通过。

三阶段证据显示既有文件的 Win32 查询在授权期间可返回 `0x9004`，直接内核查询仍为 `0x8004`；回收后两种查询均为 `0x8004`，ACL 字节恢复。授权和回收使用直接内核读取，避免将 Win32 继承规范化视图写回对象。null 相对描述符的分配至少覆盖 Go 结构体视图，race/checkptr 回归通过。新增断言直接比较授权前后内核 DACL 字节和全部控制位，本地 Windows 双架构 vet 与 amd64 编译通过，该增强断言的原生复验待 CI。

生产 Windows L2 继续等待完整执行期状态追踪、命名空间协调、持久 journal 与异常退出恢复、exec/ConPTY 接入。工作树准入已接入事务式后代文件 ID 句柄切换，`564e8b0` 的两个工作流及 Windows 原生组合验收通过；调用方仍须独占 profile、协调外部 ACL/命名空间/reparse 和缺失凭证组件写入，并在回收前结束全部沙箱进程。


`c827749` 的 [push 工作流 38793872886](https://github.com/tzf1003/xmesh/actions/runs/38793872886) 与 [PR 工作流 38793883865](https://github.com/tzf1003/xmesh/actions/runs/38793883865) 全部通过三平台 race、vet、构建、契约和完整 Windows 原生回归，原生 job 为 `116625088924` 与 `116625127249`。增强断言通过：根、既有子目录及文件的直接内核 DACL 字节与全部控制位在回收后逐项等于授权前；Win32 视图、完整性标签、其他 profile、新对象回收和再次访问拒绝同时通过。上述直接内核恢复增强验收在此关闭。

## 目录改名与跨进程 ACL 验收通过

`564e8b0` 的真实 AppContainer 非空目录改名、原路径替换、新对象写入及原对象内核 DACL/控制位/标签准确回收通过。`925663f` 的 [push 工作流 38797335992](https://github.com/tzf1003/xmesh/actions/runs/38797335992) 与 [PR 工作流 38797342317](https://github.com/tzf1003/xmesh/actions/runs/38797342317) 全部通过三平台 race、vet、构建、契约及完整 Windows 原生回归，原生 job 为 `116637069766` 与 `116637088255`。按对象 ID 的跨进程 ACL 互斥覆盖显式与继承回收；改名后的争用、替代对象独立、abandoned 所有权及三个进程同时授权/回收均通过。跨用户/服务会话部署、命名空间协调、执行期完整状态追踪和持久崩溃恢复继续推进。

## 持久授权恢复

`b660819` 的有界 CRC 帧 journal 存储及 `62e23d5` 的显式对象写前授权/异常退出恢复均通过 push 与 PR 的三平台、契约及完整 Windows 原生验收。`62e23d5` 工作流为 `38800965262` / `38800972160`，原生 job 为 `116649567333` / `116649591053`；六种文件/目录强制退出阶段、原对象身份恢复、准确内核描述符/标签恢复和 profile 创建/删除窗口全部通过。

内部工作区准入现刷盘初始身份快照并逐项记录显式授权；正常清理与恢复共同验证有界当前树及初始身份并集，按对象 ID 清理显式与已知继承 ACE，再刷盘工作区回执，之后才允许 profile 删除和 complete。初始目录移出根树及原路径替换仍按身份处理，根替换、未知 ACE、扫描超限与无法核实的初始对象保留恢复义务。本地全量 race、Windows 双架构 vet 与 amd64 编译通过。`21509d7` 的 push `38803306614` 与 PR `38803311627` 通过三平台、契约及完整 Windows 原生回归；原生 job `116657631475` / `116657649099` 确认真实沙箱多层写入后，在准入、显式回执、工作区回执三阶段强制退出所有者均准确恢复，其他 profile、标签、控制位保持。运行期移出根树的新对象持久追踪、进程确认、状态目录绑定、恢复调度及 exec/ConPTY 接入继续推进。

## 私有恢复目录绑定

内部恢复目录创建先固定父链，再按父句柄以准确 owner/SYSTEM 可继承受保护 DACL 创建；打开现有目录时重新验证 owner、完整权限及继承标志。journal 文件按已验证目录句柄相对打开，目录和祖先以非继承、禁止删除共享的目录数据句柄保持至 journal 关闭。独立 journal 可共用目录；损坏文件的已验证前缀继续持有绑定，文件关闭失败仍释放目录句柄并返回错误。

工作区与状态目录按卷号/128 位 ID 双向排除相互包含；独立显式对象也在写前意图与 ACL 修改前排除状态目录、子对象及目录祖先。六种显式对象与三种工作区强制退出用例已切到绑定入口。本地全量 race/vet、Windows amd64/arm64 vet、amd64 测试编译及契约检查通过。`3f4d91a` 的 push `38805654929` 与 PR `38805661032` 原生 job `116665692072` / `116665713070` 确认目录绑定、安全与边界用例及九种强制退出阶段全部通过；push 全量通过，PR Windows 常规测试的首次 PTY 创建超过 5 秒测试期限，功能测试已单独延长该调用期限。`48dedb6` 的 push `38806381284` 与 PR `38806389287` 均通过三平台 race/vet/build、契约和完整 Windows 原生验收，Windows 常规运行时组合测试实际重跑通过；原生 job `116668218899` / `116668245728` 再次确认目录安全/绑定/边界与九种强制退出恢复通过。目录句柄保护路径绑定，原地 reparse/ACL 写入仍需调用方协调；运行期新对象持久追踪、进程确认、恢复调度和 exec/ConPTY 接入继续推进。

## 私有目录恢复调度

新增内部有界恢复 sweep，先固定私有目录与祖先，再完成普通 `.journal` 文件的完整形状扫描；超限、目录、reparse 和其他文件名在任何协调回调或恢复变更前拒绝。最多 256 份 journal，批次已验证记录合计受 64 MiB/65536 条上限约束。所有可打开文件按同一目录句柄相对独占打开，并核对枚举 ID；按 profile 名称与 SID 检测重复所有权，损坏前缀也参与重复检查。每份记录返回 retained/busy/complete/recovered 状态和错误，独立有效记录可继续恢复；占用、损坏、空记录和失败文件保留，完成文件保留供后续复验及停机归档。

目录创建和恢复 sweep 共用按卷号/128 位 ID 命名的 Global mutex，等待可取消且有 30 秒上限，避免扫描期间由绑定入口创建新 journal。恢复前向调用方提供独立复制的 profile、工作区快照、对象和卷清单，必须取得非空 guard；guard 须维持全部 profile 进程已结束、外部写入已协调、创建对象清单完整的前提及卷句柄寿命，保持至 profile 删除与 complete 刷盘之后。协调失败、取消、guard 缺失停止该项恢复并释放已返回 guard；释放错误返回调用方。显式对象恢复支持按记录卷号选择已核实的卷句柄，全部绑定与准确 ACE 在首次 ACL 编辑前验证。

本地全量 race/vet、Windows amd64/arm64 vet 和 amd64 测试编译通过。新增原生用例覆盖混合状态、重复 profile、扫描形状/限额、guard 失败/取消/释放错误，以及跨进程创建阻塞与恢复后继续；六种显式对象和三种真实工作区强制退出场景改用调度入口，保留准确 ACL、控制位、标签及其他 profile 断言。`60bb9a3` 的 push `38808986565` 与 PR `38808991746` 均通过三平台 race/vet/build 和完整 Windows 原生回归，契约工作流 `38808986560` / `38808991737` 同样通过。原生 job `116677107893` / `116677124889` 的日志各确认 23 项必要 PASS：混合 sweep、11 种预检/guard 子例、跨进程创建协调、六种显式对象与三种真实工作区强制退出恢复。该调度器为内部恢复基础设施；实际执行协调器、完整运行期新对象追踪和 exec/ConPTY 接入继续实现，生产 Windows L2 保持 `sandbox.unavailable`。

## Job 进程树退出确认

内部 `winjob.WaitEmpty` 同时确认内核活动成员归零及所有保留的生命周期进程句柄已发出退出信号，支持取消、调用方期限及 30 秒总上限。可信调用方须证明句柄成员归属，从准入起保留每个成员的句柄（包含已退出根和后代），并持续阻止全部新启动；总分配成员数必须与最多 10000 个独立保留身份一致，缺失、重复或未追踪的短生命周期成员保留错误。查询错误与异常返回长度均保留失败。`TerminateAndWait` 在终止前核对生命周期清单，随后请求终止并确认 Job 清空，取消前不发出终止请求，确认失败保留句柄供重试。调用方必须持有有效句柄并阻止后续准入，在资源回收完成前维持该条件；单个 Job 清空仅证明该 Job 的成员退出，profile 的其他 Job 和异常宿主退出仍须由实际执行协调器统一确认。

新增 Windows 原生回归覆盖主进程结束后存活的后代、挂起成员、等待超时、取消终止、查询权限失败、准确退出码、重复确认与独立进程保持；AppContainer 工作区 helper 在返回前也终止并确认整个专属 Job 清空，使恢复夹具的进程退出前提覆盖全部 Job 成员。本地全量 race/vet、Windows 双架构 vet 和 amd64 编译通过，`2260382` 的两组工作流均通过三平台常规检查和契约，原生 Job 用例发现活动计数归零早于进程句柄退出信号；后续修订保持即时退出断言并加入完整生命周期句柄等待，原生复验待 CI。实际生产执行协调器和 exec/ConPTY 接入继续推进，生产 Windows L2 门禁保持。

## Job 成员身份追踪

`3403647` 的 push `38812219316` / PR `38812226365` 原生诊断确认额外成员为 Windows 自动创建的 `conhost.exe`；运行及挂起后恢复的单 helper 从一个成员增加为 helper 与 console host 两个成员，根加后代场景为三个成员。完整清单检查继续保留这些成员。

新增 `winjob.NewProcessCensus` 在空私有 Job 首次准入前绑定 completion port，持有独立的非继承 Job 句柄及每个已核实成员的同步/查询句柄；`IsProcessInJob` 验证通知 PID 归属，保留句柄防止身份复用。最多 10000 个身份，捕获失败、越界、通知丢失或累计计数不一致均保留错误；通知不保证送达，完整性以累计计数核对。PID 通过整数 syscall 槽读取，避免将其作为 Go 指针交给 GC。确认串行化句柄寿命，检查完整清单后等待活动归零及全部退出信号；Close 只释放观察资源，失败时持久恢复义务由调用方保留。

AppContainer helper 和存活后代用例已接入该追踪器，系统 console host 与应用进程共同参与退出确认。新增真实内核用例移除通知关联后启动挂起成员，须同时返回期限与清单不完整错误并保持进程存活；另覆盖迟建观察器拒绝、取消、空 Job、重复关闭与关闭后拒绝。本地全量 race/vet、Windows 双架构 vet 和 amd64 编译通过，本阶段原生复验待 CI。生产执行协调器仍须跨宿主异常退出识别全部 Job、控制准入，并完成完整对象持久追踪与 exec/ConPTY 接入，生产 L2 继续 `sandbox.unavailable`。

## 待实现与待验收

| 项目 | 当前边界 |
| --- | --- |
| 入口 PTY 总预算 | 单入口跨设备及同机共享预算文件的多入口准入已实现；macOS、Ubuntu、Windows 原生多入口与文件锁通过；跨主机入口协调（`ingress.pty_budget_authority`）已实现并通过进程内两入口测试，真实多主机验收待执行 |
| Windows L2 | 已通过配置开关 `agent.policy.windows_appcontainer`（默认关闭，改动需重启）接入生产启动链：`exec`、`delegate` 与 `ConPTY` 经托管 `winbox.Runner`、工作区授权/变更追踪、guard keeper + 内核写入围栏、持久 journal 恢复；`windows-native` CI 覆盖 `Test_WindowsL2Serve*`、`Test_WindowsManagedRunner*` 与 `WindowsAppContainer` 反例；**默认开关保持关闭，待 `#201` 真机标准用户验收通过后放开** |
| 原生 Windows | Server 2025 的 ConPTY、进程清理、文件、PowerShell 5.1/7、HTTP MCP 及本机模式 SCM 生命周期已验证；用户任务的登录触发、目标会话与生产服务设备网络待验收，其他 Windows 版本待验证 |
| 三设备互联 | 官方 Tailscale 与 Headscale 的双主机及隔离沙箱、DERP 路由已验证；三台物理设备互联待验收；Mac 与 Windows 两台物理机的 LAN mDNS 发现已在 `5ca58c9` 上双向通过（#50 一条） |
| 云端连接器 | claude.ai 与 Codex 的 OAuth、实际工具可见性及调用待验收 |
| 公网入口 | 三种监听路径已装配；真实域名、Funnel/隧道及云客户端待验收 |
| 云沙箱入网 | 甲骨文 bwrap 环境已通过；Codex Cloud 与 Claude 云沙箱的实际出站策略仍待验收 |
| 本机客户端 | Claude Code 人工连接观察待执行 |

以上自动测试覆盖已实现行为；各门的外部验收仍按[符合性矩阵](conformance.md)逐项执行。

2026-10-16 的逐项实现与真实验收清单见[验收清单](validation/2026-10-16-acceptance-checklist.md)，按代码实现、模拟/CI 验证与真实环境验收三层记录；真实环境的逐项操作步骤见[真实环境验收步骤](validation/real-environment-runbook.md)。


`d15b8e6` 的 push `38811272065` 与 PR `38811278114` 通过三平台常规与契约，但原生 job `116684808965` / `116684831396` 的完整清单检查发现额外累计成员：根与后代为 `assigned=3 retained=2`，单 AppContainer helper 为 `assigned=2 retained=1`。挂起成员的退出信号、取消和查询拒绝用例已通过。新增原生诊断在启动前绑定 Job completion port，记录成员创建/退出事件与可查询的映像文件名，并对运行及挂起后恢复的单进程读取 Job 清单和计数；用于核实额外成员来源，当前完整进程清单与生产协调器仍继续实现，L2 门禁保持。

## Job 成员追踪原生验收通过

`c39e012` 的 [push 工作流 38813706311](https://github.com/tzf1003/xmesh/actions/runs/38813706311) 与 [PR 工作流 38813712623](https://github.com/tzf1003/xmesh/actions/runs/38813712623) 均通过三平台全量 race、vet、构建和完整 Windows 原生回归；契约工作流 `38813706361` / `38813712792` 通过。原生 job `116692997828` / `116693021271` 的完整日志各确认 107 个独立 Job/AppContainer PASS 标记。Job 退出确认三子例、成员观察 guard 三子例、运行及挂起后恢复的成员诊断均通过；漏通知用例同时保留期限与清单不完整错误，挂起成员保持存活。AppContainer 真实隔离、工作树新对象、目录改名、准确 DACL/控制位/标签恢复、其他 profile 保持及三种工作区强退恢复均通过。

本阶段完成单 Job 成员身份追踪与退出确认原语的原生验收。生产执行协调器仍须跨宿主异常退出确认全部 profile Job、持续控制准入，并保持完整新对象持久追踪及外部 ACL/namespace/reparse 写入协调；exec/ConPTY L2 接入继续实现，生产 Windows L2 保持 `sandbox.unavailable`。

## 活动 profile 的统一进程寿命

新增内部 `executionProcesses` 活动 profile 进程所有者：单 profile 同时仅允许一个受管所有者，最多保留 256 个启动 Job；独立属性入口使用过的 profile 不能再采用受管模式，活动所有者期间也拒绝独立属性入口。每次启动在独占准入门内创建专属 kill-on-close Job 与成员观察器，创建期绑定 AppContainer/Job，根进程先挂起，由 `RetainProcess` 核实归属并复制非继承同步/查询句柄后恢复。参数、环境与取消检查先于实际创建，调用方持有返回的根进程/线程句柄。

回收先关闭所有启动准入，对全部 Job 发出终止请求，再逐项核对完整成员清单、活动归零及退出信号；等待含准入门竞争均支持取消和 30 秒总上限。取消前不改变准入或终止进程；部分终止或确认失败保留全部 Job/census 及 profile 引用供重试，profile 删除和所有者释放均拒绝。确认成功后所有者句柄释放与 profile 删除分别执行，ACL/journal/外部 writer guards 的寿命由调用方继续保持。该所有者属于当前宿主的进程寿命管理；跨宿主异常退出恢复仍待实现。

AppContainer 工作区 helper 已通过该入口创建和回收。新增原生组合用例覆盖已退出根的存活后代、第二个启动 Job、限额、准入等待取消、终止前取消、一个真实无效 Job 句柄导致的部分失败与独立 Job 继续清理、保留 profile 后重试、准确退出码、独立存活对照、封闭后拒绝和重复释放；根身份用例覆盖外部成员拒绝、取消、重复通知/固定及来源句柄关闭后的独立身份寿命。本地全量 race/vet、Windows amd64/arm64 vet 和 amd64 测试编译通过，Windows 原生验收待 CI。生产执行协调器仍须实现异常宿主恢复、完整新对象持久追踪、外部 ACL/命名空间/reparse 写入协调和 exec/ConPTY 接入；生产 Windows L2 保持 `sandbox.unavailable`。

`69718ff` 的 push `38816238636` 与 PR `38816245901` 均通过三平台常规 race/vet/build 和契约；两个 Windows 原生任务 `116701500718` / `116701526180` 的既有 AppContainer 工作区 helper 与恢复回归通过，新增所有者组合用例在根未发布后代身份的 15 秒期限失败。根身份固定的 Job guard 回归通过。新增结构化阶段/错误/PID 证明以及根进程即时退出检测，用于定位 AppContainer 内创建后代的实际失败边界；后代存活、部分失败保留与准确退出码断言继续作为验收条件。完整生产协调器、异常宿主恢复、对象持久追踪、外部 ACL/namespace/reparse writer 协调及 exec/ConPTY L2 接入仍待完成。

`e25ab92` 的 push `38816982550` / PR `38816986177` 均通过三平台常规与契约；原生 job `116704020181` / `116704032544` 的结构化证明一致报告 `child-start open NUL: Access is denied.`。根进程已运行并写入证明，失败发生在 Go `exec.Cmd` 为缺省标准流打开 `NUL` 时。后代夹具现显式创建 profile 目录内的普通标准流文件，向子进程传递该文件句柄，继续要求继承的 AppContainer/Job 后代存活、两个 Job 的部分失败与准确回收。该修订的原生结果待 CI；生产 L2 仍等待异常宿主恢复、完整对象追踪、外部 ACL/namespace/reparse writer 协调与 exec/ConPTY 标准句柄集成。

## 活动进程所有者原生验收通过

`f4ece7d` 的 [push 工作流 38817610430](https://github.com/tzf1003/xmesh/actions/runs/38817610430) 与 [PR 工作流 38817613274](https://github.com/tzf1003/xmesh/actions/runs/38817613274) 均通过三平台全量 race、vet、构建和完整 Windows 原生回归；契约工作流 `38817610428` / `38817613349` 通过。原生 job `116706103394` / `116706110551` 的完整日志各确认 109 个独立 Job/AppContainer PASS 标记。活动 profile 所有者组合用例通过真实 AppContainer 内的后代创建、根退出后后代存活、第二个专属 Job、限额、取消等待/回收、一个 Job 句柄失败时其他 Job 继续终止、保留 profile/句柄后重试、准确退出码和独立存活对照；根身份固定、工作区 helper、准确 DACL/控制位/标签/其他 profile 保持及三种工作区强退恢复也均通过。

本阶段完成当前宿主内有界进程所有者的原生验收。异常宿主退出后的全部 Job 识别与退出确认、完整新对象持久追踪、外部 ACL/命名空间/reparse writer 协调及 exec/ConPTY 集成仍须由生产执行协调器完成，Windows L2 保持 `sandbox.unavailable`。

## 持久执行意图与退出回执

journal-backed profile 的受管所有者在任何进程准入前刷盘唯一 `execution` 意图；同一 journal 同时只保留一个未确认执行，历史有 256 个所有者上限。全部专属 Job 的生命周期清单、活动归零和退出信号确认后，才刷盘引用意图序号的 `execution-reaped` 回执。取消、部分终止失败和日志不可写保留进程义务；重复确认保持单个回执。带 journal 的独立启动属性入口要求受管所有者。

显式 ACL、工作树、profile 删除及恢复 sweep 均检查退出回执门；未确认意图在恢复协调回调前保留 journal 和描述符。工作树释放在显式及继承回收各阶段持续关闭新所有者和启动属性准入。本地全量 race/vet、Windows amd64/arm64 vet、amd64 测试编译及契约检查通过。新增原生测试覆盖真实存活进程的回收拒绝、取消/失败回收与重试、准确描述符/标签恢复、回执持久回放及宿主在意图后、首次进程准入前强退的恢复拒绝；原生结果待 CI。

该阶段建立持久回收门。异常宿主退出后，未确认意图继续等待独立存活监督组件提供完整进程身份退出证据；当前恢复 sweep 保留此类记录。完整新对象持久追踪、外部写入协调和 exec/ConPTY 集成继续推进，生产 Windows L2 保持 `sandbox.unavailable`。

`add5663` 的 push `38820343213` 与 PR `38820348917` 均通过三平台 race/vet/build，契约 `38820342624` / `38820348874` 通过。两个原生 job `116715121985` / `116715139372` 的意图后强退拒绝、日志可用性及三种既有工作区强退恢复均通过；新增存活进程用例的失败断言只接受等待超时，实际返回无效 Job 句柄及 `assigned=2 retained=1` 清单不完整。console host 可在两次计数核对之间加入；该错误同样要求保留完整义务。断言现接受这两种明确的清单失败，继续要求无效句柄错误、进程保持存活、意图/记录保持、退出未确认及后续准确回收；生产确认条件保持。Windows 双架构 vet 与 amd64 测试编译通过，原生复验待 CI。

## 执行回执门原生验收通过

`804b005` 的 [push 工作流 38820877346](https://github.com/tzf1003/xmesh/actions/runs/38820877346) 与 [PR 工作流 38820884356](https://github.com/tzf1003/xmesh/actions/runs/38820884356) 均通过三平台全量 race、vet、构建和完整 Windows 原生回归；契约工作流 `38820877319` / `38820884300` 通过。原生 job `116716882755` / `116716904331` 的完整日志各确认 116 个独立 Job/AppContainer PASS 标记，包含上一阶段全部 109 项与新增 7 项。

新增显式对象和工作树两组真实进程用例确认：存活时 ACL 回收拒绝，描述符、标签和 journal 记录保持；取消与无效 Job 终止保留执行意图及进程存活，成功重试后只有一份准确退出回执，回收恢复原始内核 DACL/控制位/标签，重开仍保留回执和 complete。意图后、首次准入前强退的两个夹具均确认恢复结果为 retained、协调回调未执行且 journal/安全描述符保持；日志不可写与重复确认保护通过。既有活动进程所有者、根身份固定、准确安全恢复和三种工作区强退恢复全部通过。

本阶段完成持久执行回收门的原生验收。运行中宿主强退后的独立进程监督与全部身份退出确认、完整新对象持久追踪、外部 ACL/命名空间/reparse writer 协调及 exec/ConPTY 集成继续推进，生产 Windows L2 保持 `sandbox.unavailable`。

## 单次执行的独立进程监督

新增内部执行监督路径：同一 xmesh 二进制的临时辅助入口在首次准入前创建专属 Job 和完整成员观察器，将 Job 句柄直接复制到已固定的宿主进程。根进程挂起创建，经管道请求在监督进程内固定身份并核对 Job 归属后恢复。监督进程继承独占 journal file object、私有状态目录及祖先句柄，持续保持日志独占与命名空间身份；正常关闭要求全部 Job 退出确认。辅助入口使用显式继承句柄和有界、顺序化的严格 JSON 管道协议。

宿主退出时，监督进程先封闭准入并终止全部 Job，再确认完整累计清单和每个成员退出信号；仅在固定的宿主进程已发出退出信号后重放独占日志，核对执行 ID/意图序号并刷盘唯一退出回执。取消后的已发请求继续按序收齐回复并保留借入句柄；关闭确认可在取消后继续等待辅助进程退出。辅助进程失败或缺少完整清单时，持久执行意图继续约束后续回收。

本地全量 race/vet、Windows amd64/arm64 vet、amd64 测试编译和契约检查通过。新增协议边界测试，以及正常/取消/限额/外部成员拒绝、真实 CLI 调度、两个 Job、已退出根的存活后代、宿主强退、独立存活对照、唯一回执与准确安全恢复的原生夹具；Windows 原生结果待 CI。完整新对象持久追踪、外部 ACL/命名空间/reparse writer 协调及 exec/ConPTY 集成继续推进，生产 Windows L2 保持 `sandbox.unavailable`。

监督恢复新增真实内核竞态回归：固定已退出宿主的进程身份，先确认空 Job，再通过原借出句柄准入挂起成员；断开处理必须重新终止并确认该成员退出后才写回执。此用例区分管道断开时的确认和宿主退出后的最终确认，原生结果待 CI。

## 独立监督首轮原生结果

`fec3ec2` 的 [push 工作流 38824002316](https://github.com/tzf1003/xmesh/actions/runs/38824002316) 与 [PR 工作流 38824008605](https://github.com/tzf1003/xmesh/actions/runs/38824008605) 均通过三平台全量 race、vet、构建和完整 Windows 原生回归；契约 `38824002376` / `38824008415` 通过。原生 job `116727049875` / `116727068706` 的完整日志各确认 123 个独立 Job/AppContainer PASS，保留全部既有 116 项。

新增七项覆盖测试入口/真实 CLI 的监督生命周期、取消后的顺序和关闭重试、限额、外部成员拒绝、启动失败 EOF 与空所有者回滚，以及显式对象/工作树两组真实宿主强退：两个 Job、已退出根的存活后代、独立存活对照、独占日志保持、监督进程正常退出、唯一执行回执、准确描述符/控制位/标签恢复和持久 complete 均通过。

继续新增正常存活 AppContainer 的受监督回收用例，要求取消时根和执行意图保持、成功回收的准确退出码、重复确认只有单回执、辅助进程正常释放及准确安全恢复/重放；该用例的 Windows 双架构 vet 和 amd64 编译通过，原生结果待 CI。借出句柄的宿主退出后重新确认用例已在 `e8f3295` 提交，原生复验仍在运行。生产 Windows L2 继续等待完整新对象持久追踪、外部 writer 协调和 exec/ConPTY 集成。

## 独立执行监督原生验收通过

`8dfe57b` 的 [push 工作流 38824952226](https://github.com/tzf1003/xmesh/actions/runs/38824952226) 与 [PR 工作流 38824957115](https://github.com/tzf1003/xmesh/actions/runs/38824957115) 均通过三平台全量 race、vet、构建和完整 Windows 原生回归；契约 `38824952217` / `38824957053` 通过。原生 job `116730124523` / `116730144565` 的完整日志各确认 125 个独立 Job/AppContainer PASS，保留上一执行回执阶段的全部 116 项。三轮两边日志分别为 123、124、125 项；`e8f3295` 的 push `38824367845` / PR `38824372934` 及契约 `38824367750` / `38824372936` 也全部通过。

九个新增标记覆盖真实 CLI 和测试入口监督生命周期、取消后回复顺序/关闭重试、限额与外部成员拒绝、提前退出的管道 EOF 和空执行回滚、显式对象/工作树的两 Job 宿主强退恢复、宿主退出后对晚准入挂起成员重新确认，以及存活 AppContainer 的正常回收。宿主强退用例验证已退出根的后代与第二 Job 全部退出，独立对照保持存活，监督进程写入唯一准确回执，恢复 sweep 还原原始内核 DACL/控制位/标签并持久完成。正常回收验证取消时根和意图保持、准确退出码 85、重复确认只有单回执及完整释放/重放。

本阶段完成单次执行独立存活监督与持久退出回执原语的原生验收。完整新对象持久追踪、外部 ACL/命名空间/reparse writer 协调、生产执行协调器及 exec/ConPTY 集成继续推进；生产 Windows L2 保持 `sandbox.unavailable`。

## 工作区已观察新增身份持久化

工作树日志新增 `workspace-created` 批次，累计保存已核实的新增卷/128 位文件 ID/目录类型；初始快照与新增身份合计上限 10000。整批校验排除初始身份、历史重复、类型冲突、跨卷对象和混合载荷，成功同步写入后才推进内存所有权。恢复协调器收到独立复制的新增身份清单。

实时清理与恢复共同预检初始身份、全部历史新增身份和当前根目录树，保留根与祖先绑定句柄，并在第一次 ACL 修改前刷盘本次新发现身份。新增对象随后移出根目录或原路径被替换，重试仍按原 ID 重开。无法打开的身份、合并清单超限、描述符归属不明和日志写入失败会保留回收义务。内部 checkpoint 可在执行意图待确认期间只读检查并累计观察身份；ACL 清理仍要求进程退出回执。

本地全量 race/vet、Windows amd64/arm64 vet、amd64 测试编译及契约检查通过。原生夹具新增 checkpoint 后非空新目录移出根、部分新对象 ACL 清理后宿主强退、原路径替换、协调器清单复制，以及合并限额、不可用历史新增 ID、写盘失败和待确认执行的预检拒绝；Windows 原生结果待 CI。已有日志仍可读取；含新记录的日志要求本版本或更新版本恢复，旧版本会保留错误并停止恢复，应保留相应恢复二进制。该清单记录已观察对象；完整执行期事件追踪、漏事件检测、删除证明、外部 writer 协调、生产协调器及 exec/ConPTY 接入继续推进，生产 Windows L2 保持 `sandbox.unavailable`。

## 已记录新增对象的原生预检复验

`e66fdba` 的 push `38827358423` / PR `38827364012` 通过三平台 race/vet/build，契约 `38827358384` / `38827363981` 通过。原生 job `116737823187` / `116737841112` 均通过新增非空目录 checkpoint 后移出根、部分新对象清理后宿主强退、准确描述符/标签恢复、路径替换和协调器清单复制；合并限额、追加失败及待确认执行拒绝也通过。

原生拒绝夹具以仅元数据访问的排他句柄模拟不可重开对象，但 NTFS 允许当前所需的按 ID 元数据重开，因此该夹具预期失败。现改用已持久记录、移到根外的对象增加硬链接，验证身份预检在 ACL 修改前拒绝；清除额外链接后按原 ID 重试完成。Windows 双架构 vet 和 amd64 编译通过，修订后的原生结果待 CI。

## 已观察新增对象持久清单原生验收通过

`a425465` 的 [push 工作流 38827918905](https://github.com/tzf1003/xmesh/actions/runs/38827918905) 与 [PR 工作流 38827924004](https://github.com/tzf1003/xmesh/actions/runs/38827924004) 均通过三平台全量 race、vet、构建及完整 Windows 原生回归；契约 `38827918671` / `38827924041` 通过。原生 job `116739626943` / `116739640979` 完整日志各确认 132 个独立 Job/AppContainer PASS，包含全部既有 125 项及七个新增标记。

新增用例验证真实 AppContainer 创建非空目录后 checkpoint，移出根并替换原路径，宿主强退后按持久身份回收；部分新增对象已清理后再强退也可恢复。原始对象和新增目录树准确保留其他 profile、内核 DACL/控制位及完整性标签，恢复协调器清单独立复制，完成状态可重放。合并清单超限、树外历史对象增加硬链接、追加失败和待确认执行均在 ACL 修改前拒绝并保留日志义务；解除测试故障后重试完成。

本阶段完成已观察新增身份的持久累计、清理前刷盘和恢复合并验收。完整执行期事件追踪、漏事件检测、删除证明、外部 ACL/命名空间/reparse writer 协调、生产执行协调器及 exec/ConPTY 接入仍须完成；生产 Windows L2 保持 `sandbox.unavailable`。

## NTFS 变更日志补读与持久游标

内部 `beginWorkspaceChangeTracking` 在初始授权完整、尚无执行或新增对象、外部 writer 自快照起已协调的条件下，重新核对工作树并刷盘现有 NTFS USN 日志 ID/起始游标。读取源使用保留卷根的 GUID，重开 GUID 根核对完整身份；仅打开可读取的既有日志。该路径不创建或调整系统 USN 日志，不启用 token 特权。

`checkpointWorkspaceChanges` 有界补读全部 reason，支持 V2 的 NTFS 文件引用和 V3 的完整 ID，验证记录长度、版本、字段边界、严格 USN 顺序和返回游标。读取前后核对日志 ID、FirstUsn、LowestValidUsn 和 NextUsn；重建、截断、回退、未知格式或无进度均保留错误。已知目录移出根后仍作为继承源，后续创建身份继续累计；每批新增 ID 核实并刷盘后才写游标。两帧之间强退会重读旧游标并按已记录 ID 去重。每次最多 65536 条事件、累计最多 10000 个身份，恢复协调器收到独立复制的游标。

已启用追踪的实时清理和恢复在 ACL 修改前先补读到调用时水位，再合并全部持久身份与当前树；若扫描仍发现未被流覆盖的对象，保留历史不完整错误。目录扫描 checkpoint 同样先消费流。进程退出回执与外部 writer 协调要求持续有效。删除、硬链接/reparse 变更和未知对象导入需要后续完整证明，当前保留义务；删除回执、导入子树证明、后台周期 checkpoint、生产协调器和 exec/ConPTY 接入继续实现，生产 Windows L2 保持 `sandbox.unavailable`。普通账号及卷不提供完整可读 USN 流时，该内部准入返回错误。

本地全量 race/vet、Windows amd64/arm64 vet、amd64 编译和契约检查通过。便携测试覆盖二进制 V2/V3 解析、畸形边界、流连续性、移出目录的子对象、整批拒绝、游标重放/拒绝/写入失败；原生夹具新增真实 AppContainer 在任何新对象 checkpoint 前移出非空目录后的强退补读，以及已消费游标的强退重放。原生 guard 验证日志身份/未来游标、事件/身份限额、取消、追加失败和卷绑定。含 `workspace-tracking` / `workspace-tracked` 新记录的日志须由本版本或更新恢复二进制处理。

`2acf1a0` 的 push `38830534408` 与 PR `38830540080` 均通过三平台 race/vet/build 及完整 Windows 原生任务，契约 `38830534314` / `38830540079` 通过。原生 job `116748040696` / `116748057987` 各有 142 个独立 Job/AppContainer PASS 标记，完整保留上一阶段 132 项并新增 10 项。真实 AppContainer 在首次新增对象 checkpoint 前将非空目录移出根、创建原路径替代目录后宿主强退，恢复通过 USN 补读准确回收树外原 ID 与根内替代对象；已持久消费游标的强退路径同样完成。取消、流身份/未来游标、事件/身份限额、追加失败与卷绑定故障均保留游标、身份清单及描述符；解除故障后重试清理成功。

## NTFS 最终删除回执

内部追踪现对整个有界 checkpoint 水位先完成补读和计划，再刷盘身份与游标。删除必须同时有完整流中的 `FILE_DELETE | CLOSE` 记录、准确卷/128 位 ID/类型及当前 NTFS 占用记录查询证明原槽位未占用或序列号已更替；查询权限、几何/记录格式异常、仍占用的原身份和类型冲突保留恢复义务。新增对象在首次 checkpoint 前已创建并最终删除时，仍先记入累计身份，再写 `workspace-deleted` 回执，最后推进 `workspace-tracked` 游标。累计身份限额继续包含已删除对象。

删除回执保存原身份和最终 close USN；目录生命周期结束后的新子对象、同身份后续变更、冲突删除回执及工作区根删除均拒绝。创建帧、删除帧和游标帧之间的完整持久前缀可独立重放，已记录身份及删除回执去重。回收在首次 ACL 修改前重新确认全部已删除 ID 不存在，跳过其描述符并在其余对象清理成功后确认对应初始 grant；待确认进程仍阻止清理。恢复协调器收到独立复制的删除回执。

本地全量 race 共 300 项、vet、Windows amd64/arm64 vet、amd64 测试编译及契约检查通过。新增便携回归覆盖完整创建/删除计划、回执前缀重放、非法生命周期及日志迁移/拒绝/写入失败。Windows 原生夹具使用真实 AppContainer 创建并删除目录和文件，覆盖首次观察前删除、已 checkpoint、删除回执后游标前宿主强退、初始文件删除后宿主强退、仍有数据句柄时保留错误及追加失败重试；六个原生子场景均通过。

初始对象的存活身份句柄可延迟最终 close；当前在该条件下保留错误，宿主强退并关闭其句柄后由恢复路径重新核实。生产协调器仍须处理这些句柄的清理与关闭、外部 writer 协调、导入子树证明和周期 checkpoint，并接入 exec/ConPTY；Windows L2 生产门禁保持 `sandbox.unavailable`。含 `workspace-deleted` 的日志须由本版本或更新恢复二进制处理。

`7a1ef30` 的 [push 工作流 38834238017](https://github.com/tzf1003/xmesh/actions/runs/38834238017) 与 [PR 工作流 38834241340](https://github.com/tzf1003/xmesh/actions/runs/38834241340) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38834237927` / `38834241346` 通过。原生 job `116759632979` / `116759645800` 的完整日志各确认 149 个独立 Job/AppContainer PASS 标记，保留全部既有 142 项。六个删除子场景均通过：首次观察前删除、已 checkpoint、删除回执后的持久前缀、初始文件删除、classic delete-pending 句柄及追加失败重试。最终状态验证准确根 DACL/控制位、树内 profile ACE 清理、协调器清单复制、重复恢复和持久 complete 重放。classic disposition 用例先读回内核 `DeletePending`，验证句柄存活时保持游标与日志、关闭后重试完成。

## 存活宿主的最终关闭协调

已追踪工作区的 `workspaceGrant.Close` 在确认进程退出、核对持久身份所有权后，先释放本所有者持有的后代身份/安全句柄，再补读 USN 并回收。句柄移交后持续封闭新的进程和授权准入，包含清理失败后的重试期间。根、祖先和凭证绑定及所有 profile 引用保持到完整回收成功；最终删除由 close USN 和当前 NTFS 记录共同确认。外部句柄仍使删除不完整、身份无法重开或日志追加失败时，持久义务与根绑定保留，关闭外部句柄或重开日志后可按原 ID 重试。完成后统一释放各 grant 引用，重复关闭保持零引用与日志不变。

Windows amd64/arm64 vet 与 amd64 测试编译通过。新增真实 AppContainer 原生用例验证 classic disposition 删除初始文件、未确认退出时句柄保持、正常关闭、外部数据句柄保留错误与重试、追加失败后重开日志重试、根绑定保持、准确 DACL/控制位/标签恢复和持久完成重放；三个原生子场景均通过。独立 checkpoint 在执行期间继续持有初始句柄时可保留最终 close 错误。生产执行协调器须接入该关闭协议，并继续完成导入子树证明、周期 checkpoint、外部 ACL/命名空间/reparse writer 协调及 exec/ConPTY 集成；Windows L2 保持 `sandbox.unavailable`。

`644d177` 的 [push 工作流 38835272980](https://github.com/tzf1003/xmesh/actions/runs/38835272980) 与 [PR 工作流 38835280980](https://github.com/tzf1003/xmesh/actions/runs/38835280980) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38835272987` / `38835281068` 通过。原生 job `116762888408` / `116762912424` 的完整日志各确认 153 个独立 Job/AppContainer PASS 标记，保留全部既有 149 项。三个新增子场景验证存活宿主的正常关闭、外部句柄阻塞后的重试，以及日志追加失败后重开恢复。真实 AppContainer 设置 classic disposition 后，未确认退出时保留初始句柄，确认后关闭本所有者的后代句柄；失败期间根绑定、profile 引用和准入封闭保持，成功后准确恢复存活对象 DACL/控制位/标签、清空 grant 引用，并持久重放完成状态。

## 执行期周期 USN checkpoint

新增内部 `workspaceChangeMonitor`，在已追踪工作区、唯一执行所有者且尚无 Job 准入时创建；入口先完成一次有界补读，再以 10 毫秒至 1 分钟的周期运行。工作区操作门与 profile 互斥锁串行后台 checkpoint、进程退出回执和关闭交接；外部命名空间/reparse/ACL writer guard 仍由调用方自快照起持续持有。累计身份、事件和 journal 容量继续受既有限额约束，周期调度不能替代 USN 保留区间与连续性证明。

后台补读错误或生命周期取消先永久封闭该 profile 的启动与授权准入，再以独立 30 秒期限请求终止全部受管 Job 并确认退出。原始错误与退出确认失败共同保留，写盘失败时不确认执行。已有初始句柄延迟最终 close、未知导入或链接/reparse 证明不足同样使监视器保留错误并终止执行，须由后续生产协调完善这些执行期证明。监视器不修改 ACL；根/祖先/凭证绑定和 profile 引用保持到清理成功。

正常 `Stop` 要求持久进程退出确认，故障后可收取已终止监视器的结果；停止会等待在途 checkpoint 结束后才解除工作区/profile 附着，超时继续保留所有权。观察 `Wait` 的取消或超时只影响观察者。附着期间禁止第二监视器、新执行所有者和新授权，工作区关闭须先完成监视器交接。后续工作区关闭继续执行最终 USN 补读及按 ID 回收。

本地全量 race 共 300 项、vet、Windows amd64/arm64 vet 与 amd64 测试编译通过。新增四个真实 AppContainer 原生场景覆盖周期持久化、已移出目录的后续子对象、生命周期取消、历史连续性故障和写盘失败后的终止/恢复；并检查重复准入、停止前退出门禁、等待/停止期限、准确安全恢复与持久重放。四个原生子场景均通过。导入子树证明、执行期延迟 close 协调、外部 writer 协调、生产执行协调器和 exec/ConPTY 集成继续推进，Windows L2 保持 `sandbox.unavailable`。

`20df0c0` 的 [push 工作流 38837835870](https://github.com/tzf1003/xmesh/actions/runs/38837835870) 与 [PR 工作流 38837840099](https://github.com/tzf1003/xmesh/actions/runs/38837840099) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38837835871` / `38837840086` 通过。原生 job `116770827835` / `116770840522` 的完整日志各确认 158 个独立 Job/AppContainer PASS 标记，保留全部既有 153 项。四个新增子场景验证真实 AppContainer 存活期间周期登记新增 ID，目录移出根后继续登记其新增子对象，以及取消、历史连续性故障和写盘失败后的封闭准入、进程终止与重试恢复。等待/停止期限保留附着，正常停止要求持久退出确认，写盘失败保持执行未确认；恢复完成后根描述符/控制位/标签准确、树外对象 profile ACE 清空，完成状态可持久重放。


### 执行期删除观测跨 checkpoint 保留

监视器先通过保留的初始身份句柄读取 `FileStandardInfo.DeletePending`，验证准确卷/对象身份与类型，将内核待删除观测刷盘为 `workspace-delete-pending`；该记录保留初始对象的 live census 义务。NTFS 可在最终关闭前延后发出删除事件，因此内核观测独立于 USN 删除证明。内部 USN 规划器对尚未出现最终 `FILE_DELETE | CLOSE` 的删除观测生成 `workspace-delete-intent`，记录准确卷/对象身份与首次观测 USN。新增身份和删除意图刷盘后才推进游标；每个完整持久前缀可重放、去重，游标必须覆盖意图 USN。累计对象限额继续包含这些身份。恢复清单独立复制意图，恢复前核对完整持久所有权。

两类删除观测均保留对象在 live census 中的义务。已登记对象继续允许后续有界事件和目录继承源追踪；ACL 和存活身份句柄保留到进程退出确认。后续最终 close 仍须结合 NTFS 当前占用记录证明原身份不存在才登记删除回执。撤销 disposition 后仍存活的对象走正常身份核实和 ACL 回收；意图记录作为历史观测保留。新增但无法按 ID 核实的 delete-pending 对象、缺少独立不存在证明的最终 close、历史缺口和导入/link/reparse 证明不足继续保留错误。

本地全量 race 共 358 项、vet、Windows amd64/arm64 vet 与 amd64 测试编译通过。原生监视器新增延迟删除和撤销 disposition 两个场景，覆盖执行期内核待删除观测持久化、独立恢复清单、所有权校验、最终删除或存活回收和完成重放；两个新增原生场景均通过。含 `workspace-delete-intent` / `workspace-delete-pending` 的日志须由本版本或更新恢复二进制处理。外部 writer 协调、导入子树证明和生产执行协调器及 exec/ConPTY 集成继续推进，Windows L2 保持 `sandbox.unavailable`。

`2876bb4` 的 [push 工作流 38840835541](https://github.com/tzf1003/xmesh/actions/runs/38840835541) 与 [PR 工作流 38840840124](https://github.com/tzf1003/xmesh/actions/runs/38840840124) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38840835501` / `38840840015` 通过。原生 job `116780285725` / `116780300698` 的完整日志各确认 160 个独立 Job/AppContainer PASS 标记，保留全部既有 158 项。两个新增场景验证保留身份句柄上的内核待删除状态被周期刷盘、存活执行继续、独立恢复清单和所有权校验；退出后分别确认最终删除或撤销 disposition 后的存活回收，根安全状态和树外 ACE 回收准确，完成状态可重放。


### 受协调的导入源子树准入

内部 `workspaceGrant.admitImport` 在命名空间变更前，按准确卷/对象身份扫描整个目录子树或单文件，核对工作区、journal 和凭证目录边界。可信协调器须从扫描前开始冻结全部源 namespace/reparse/ACL writer，并保持到移动结束，同时继续保持工作区所需的外部 writer guard。该原语补齐既有 USN checkpoint，将源根、完整身份清单和准确游标一次刷盘为 `workspace-import`，随后才允许调用方移动源。原语本身只记录身份，命名空间移动及访问授权由生产协调器承接。

已准入源及其原有后代参与后续连续 USN 追踪，即使移动被取消、源目录或后代在下一 checkpoint 前再次移出工作区，仍保留完整回收义务。重叠已登记身份只计一次；重复完整准入复用既有记录，累计 10000 身份上限包括导入和删除身份。恢复清单深复制完整导入证明，日志重放及编辑前核对游标绑定、物理身份、类型、重复和退休状态。回收通过原身份核实当前对象，保留其他 ACL 字节，并处理后续新增或删除的子对象。

本地全量 race 390 项、vet、Windows amd64/arm64 vet 与 amd64 测试编译通过。新增 Windows 原生场景覆盖后代在 checkpoint 前移出并删除、取消移动、单文件、写盘失败后重开重试、完整准入重放和限额，以及根/journal/祖先/reparse/hardlink 拒绝；本阶段六个导入子场景和五个边界拒绝子场景均通过 Windows 原生 CI 验收。含 `workspace-import` 的日志需本版本或更新恢复二进制。生产协调器仍须实现源 writer 冻结、移动与授权的完整事务、未知导入的处理、外部 writer 生命周期和 exec/ConPTY 集成；Windows L2 保持 `sandbox.unavailable`。


`9797ddc` 的 [push 工作流 38843909295](https://github.com/tzf1003/xmesh/actions/runs/38843909295) 与 [PR 工作流 38843915406](https://github.com/tzf1003/xmesh/actions/runs/38843915406) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38843909297` / `38843915387` 通过。原生 job `116789955052` / `116789973291` 完整日志各确认 173 个独立 Job/AppContainer PASS 标记，保留全部既有 160 项。六个导入子场景和五个边界拒绝子场景均通过：完整导入清单在移动前持久化，取消或后代提前移出后仍按原 ID 回收；单文件、追加失败重开、重复准入、限额、独立清单及篡改拒绝、实际 AppContainer 后续写入、准确安全状态和完成重放均已执行。测试访问授权由专用 fixture 写入，生产移动/授权事务及源 writer 生命周期继续实现。


### 导入源的身份绑定移动与访问授权

内部 `workspaceGrant.moveImport` 在工作区操作门和 profile 互斥锁下，补齐 USN 水位，按词法范围及实际根身份绑定已追踪目标父目录，拒绝覆盖现有目标。全部源身份和可写安全句柄完成预检后，先刷盘完整 `workspace-import` 清单，再释放阻止目录移动的路径句柄，从仍绑定的源父目录相对重开源根，核对完整原 ID/类型，再以目标父目录句柄执行同卷移动。原始源父目录、工作区根及目标父链持续绑定。

移动后核对实际目标身份，逐对象在跨进程 ACL 锁内重新读取并添加准确 workspace 格式 ACE；已登记身份上的相同显式或继承权限可复用，未知身份已有 profile 权限、重复或非预期 SID 项在变更前拒绝。其他 DACL 字节、控制位及完整性标签保持。事务局部句柄关闭后完成最终 USN checkpoint；导入清单独立承担每个身份的回收义务，包括尚未授权或仅部分授权的对象。

返回值单独报告移动是否已经发生。移动后的取消、ACL 或 checkpoint 错误永久封闭该 profile 的准入，以独立期限终止并确认受管 Job；确认写盘失败继续保留执行义务。后续按完整清单回收 ACL，保留已经发生的 namespace 移动。调用方仍须在入口前冻结全部源和目标 namespace/reparse/ACL writer，并持续持有工作区外部 writer guard；生产 writer 生命周期、未知导入处理和 exec/ConPTY 接入继续实现，Windows L2 保持 `sandbox.unavailable`。

本地全量 race 390 项、vet、Windows amd64/arm64 vet 及 amd64 测试编译通过。新增原生场景覆盖目录、单文件、嵌套目标、重复导入、日志重开、真实 AppContainer 后续写入、准确安全回收和完成重放；拒绝覆盖、越界、reparse、hardlink、预存 profile ACE、追加失败、取消、移动被占用及限额。移动后 ACL 边界的取消和日志关闭故障同时验证真实受管进程终止、持久执行确认与恢复重试。本阶段移动/授权、准入拒绝及移动后故障场景已通过双轮 Windows 原生 CI 验收。

原生首轮 `4996819` 的 [push 38846510170](https://github.com/tzf1003/xmesh/actions/runs/38846510170) 与 [PR 38846513723](https://github.com/tzf1003/xmesh/actions/runs/38846513723) 中，三平台常规检查及契约通过，九个导入拒绝子场景通过；五个移动场景及两个移动后故障场景在 namespace 调用处返回参数错误。绑定目标父目录的相对重命名现通过 `NtSetInformationFile(FileRenameInformation)` 执行；Win32 `FileRenameInfoEx` 接口要求 `RootDirectory` 为空，不能承接该绑定。双架构 vet 与 amd64 测试编译通过，修复后等待原生复验。

`42c9b35` 的 push `38847064551` 与 PR `38847069438` 中，原生直接调用仍在使用按 ID 打开的源句柄时返回参数错误；其他三平台检查和契约通过。移动源句柄现从仍绑定的原父目录按单个名称相对打开，并在获得 DELETE 权限后核对完整卷/ID/类型；安全编辑和回收继续使用按 ID 句柄。新增原路径替换拒绝用例验证替代对象不能取得原身份的移动权限。原生复验待 CI。

`8b31320` 的 [push 工作流 38848057826](https://github.com/tzf1003/xmesh/actions/runs/38848057826) 与 [PR 工作流 38848061817](https://github.com/tzf1003/xmesh/actions/runs/38848061817) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38848057944` / `38848061875` 通过。原生 job `116802934885` / `116802947514` 完整日志各确认 193 个独立 Job/AppContainer PASS 标记，保留全部既有 173 项。五个移动/授权子场景、九个准入拒绝子场景、原路径替换拒绝，以及两个移动后故障子场景均通过。真实 AppContainer 对导入目录/文件后续写入、重复导入和日志重开、准确 DACL/控制位/标签回收及持久完成重放均已执行；移动后取消和日志关闭故障确认受管进程已终止，执行回执仅在持久写入后确认，重开后可按完整身份清单重试回收。生产外部 writer 冻结生命周期、未知导入处理和 exec/ConPTY 集成继续推进，Windows L2 保持 `sandbox.unavailable`。


## Windows 卷级命名空间操作协调

新增内部 `namespaceWriterLease`，从绑定目录句柄核对卷身份，以卷序列号命名 Global mutex。同卷工作区、祖先重叠和驱动器别名共享协调键；不同卷发生序列号碰撞时额外串行。工作区准入在完整扫描前持锁，活动工作区按“operation gate → namespace lease → profile mutex”的顺序持锁，覆盖监视 checkpoint、导入清单、移动/ACL 授权与清理，操作结束在取得锁的 goroutine 释放。等待支持取消与 30 秒总期限；失败释放操作门。检测到持锁进程退出时返回错误，后续完整身份证明和 journal 恢复仍由协调器负责。

该 lease 协调参与协议的 `winbox` 操作。其他文件系统、reparse 和 ACL writer、执行期全程冻结，以及异常宿主后的外部 guard 寿命仍须由生产协调器实现；Windows L2 保持 `sandbox.unavailable`。

本地全量 race 390 项/22 包、vet、Windows amd64/arm64 vet 与测试编译通过；契约夹具和文档链接通过。新增原生回归覆盖卷身份/空身份拒绝、句柄不可继承、重复释放、同卷不同工作区的跨进程互斥与释放后实际写入、持锁子进程退出、操作等待取消及门恢复，以及活动监视器与重复工作区准入并发。Windows 原生 CI 双轮验收通过。


`8b5dfdf` 的 [push 工作流 38851654880](https://github.com/tzf1003/xmesh/actions/runs/38851654880) 与 [PR 工作流 38851658583](https://github.com/tzf1003/xmesh/actions/runs/38851658583) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38851654913` / `38851658640` 通过。原生 job `116813968249` / `116813979672` 的完整日志各确认 245 个独立测试 PASS 标识，其中 Job/AppContainer 为 199 个，保留全部既有 239/193 项。新增卷身份校验、跨进程同卷互斥及释放后实际写入、持锁进程退出拒绝、等待取消与操作门恢复、活动监视器与重复准入并发均通过。子进程 helper 的顶层 SKIP 单独记录。该 lease 仅协调参与协议的操作；外部 writer 生命周期、崩溃后 guard 保持和生产 L2 集成继续实现。


### 工作区 journal 恢复参与卷级协调

内部 `recoverWorkspaceJournalContext` 在独占 journal 与进程退出证明核实后，绑定记录中的准确工作区根，取得同一卷级 namespace lease，再执行 USN 补读、完整身份清单与 ACL 回收；根/祖先绑定和 lease 保持到 profile 完成记录刷盘。已持久 `workspace-released` 的日志可继续完成 profile 清理，完成日志保持幂等。目录 sweep 将调用方 context 传入该恢复路径；取消贯穿 namespace 等待、USN、清单扫描、ACL 锁等待及回收边界。ACL mutex 采用有界轮询并在取消后释放取得的所有权与线程绑定，保留原有对象锁/abandoned 描述符重读语义。

新增原生场景在强退宿主后制造卷锁争用和 abandoned 所有权，要求失败前 journal、根 ACL 与完成义务保持，再由正常 sweep 重试并核实全部原始、移出和新增身份的准确安全状态与持久完成。另有 ACL 锁取消和释放后立即取得的原生验证。本地 390 项/22 包 race、vet、Windows amd64/arm64 vet 与 amd64 测试交叉编译通过。新恢复场景已通过双轮 Windows 原生 CI。参与协议的锁持续独立于协调器的外部 namespace/reparse/ACL writer、完整 census 和异常宿主后 guard 寿命条件；生产 Windows L2 保持 `sandbox.unavailable`。

验收文档提交 `e747cb8` 的 [push 38852203973](https://github.com/tzf1003/xmesh/actions/runs/38852203973) 在原生删除恢复 catchup 用例的 AppContainer 子进程返回退出码 66；[PR 38852208479](https://github.com/tzf1003/xmesh/actions/runs/38852208479) 的三平台检查与完整原生任务通过。两轮三平台常规检查和契约均通过；失败原生日志保留，退出原因尚待定位。受限测试 helper 现将 race 诊断写入私有工作目录，并在失败时有界读取到测试日志；退出码与失败判定保持。新的 CI 将验证该诊断及恢复实现。


`f52fb1f` 的 [push 工作流 38853397328](https://github.com/tzf1003/xmesh/actions/runs/38853397328) 与 [PR 工作流 38853403336](https://github.com/tzf1003/xmesh/actions/runs/38853403336) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38853397594` / `38853403345` 通过。原生 job `116819403285` / `116819420476` 的完整日志各确认 248 个独立测试 PASS 标识，其中 Job/AppContainer 为 202 个，保留全部既有 245/199 项。强退宿主后的 namespace 争用取消、abandoned 所有权拒绝、释放后 sweep 重试和 ACL 锁取消三个新增场景均通过；原始/移出/新增身份安全状态准确回收，完成记录可持久重放。失败前 journal 和根 ACL 保持，取消的 ACL 等待恢复后可立即再取得锁。完整 winbox 用时分别为 89.341 秒和 75.290 秒，CI 总超时扩至 180 秒；各原语自身的等待上限保持。两轮均未重现 `e747cb8` 的子进程退出码 66，其原因仍未确认，失败诊断采集继续保留。外部 writer/完整 census/异常宿主后 guard 生命周期和生产 L2 集成条件继续适用。


### 受管 AppContainer 标准流

内部 `executionProcesses.startWithStdio` 接受可信调用方显式提供的 stdin/stdout/stderr 文件或管道句柄。入口验证三项句柄，创建可继承的私有副本，并通过 `PROC_THREAD_ATTRIBUTE_HANDLE_LIST` 与 `STARTF_USESTDHANDLES` 传入子进程；原句柄继承标记及寿命保持，启动返回时关闭副本。显式流是调用方授予的访问能力，可承载工作区 ACL 范围以外的对象。创建时 Job 绑定、挂起准入、身份清单登记后恢复及独立监督路径继续适用。

新增原生回归覆盖管道、stdout/stderr 共用文件和受监督启动，核实 Unicode/换行/NUL 输入、双输出、实际 AppContainer token、其他可继承文件句柄隔离、原句柄保持，以及无效句柄/取消/启动失败的清理义务。工作区测试 helper 使用 NUL 输入与 profile 私有运行日志，失败时有界采集标准输出、标准错误及 race sidecar。本地全量 race 390 项/22 包、vet、Windows amd64/arm64 vet 和 amd64 测试编译通过；新增场景已通过双轮 Windows 原生验收，证据见下。ConPTY、生产执行协调器和外部 writer 生命周期继续实现；Windows L2 保持 `sandbox.unavailable`。


`bf7ec68` 的 [push 38855624507](https://github.com/tzf1003/xmesh/actions/runs/38855624507) 与 [PR 38855628133](https://github.com/tzf1003/xmesh/actions/runs/38855628133) 均通过三平台常规检查和契约；新增标准流的三个运行场景未通过。共享文件场景的完整日志定位到测试 helper 对未继承句柄调用 `GetFileInformationByHandle`，在 AppContainer 内触发 `0xc0000008`；管道场景在父进程等待退出时超时。句柄隔离核验现由父进程在 helper 等待 stdin 时复制并核对准确文件身份，管道输出同时排空并有界保留诊断。修正后的原生复验结果见下；既有退出码 66 的原因继续待查。


`cd48542` 的 [push 工作流 38856278814](https://github.com/tzf1003/xmesh/actions/runs/38856278814) 与 [PR 工作流 38856284255](https://github.com/tzf1003/xmesh/actions/runs/38856284255) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38856278672` / `38856284293` 通过。原生 job `116828346274` / `116828362178` 完整日志各含 253 个独立测试 PASS 标识、322 个 PASS 行，其中 Job/AppContainer 为 207 个，保留全部既有 248/202 项且零失败。管道、共享文件、独立监督三个运行场景及标准流准入均通过：Unicode/换行/NUL 输入和双输出准确，实际 token 为 AppContainer，无关可继承文件能力保持隔离，原句柄寿命/继承标记保持，取消与失败启动保留准确回收义务。父进程的句柄身份核验及并发排空已通过原生验证；helper 顶层 SKIP 单独记录。既有 `e747cb8` 的退出码 66 在两轮均未重现，其原因仍未确认。


### 受管 AppContainer ConPTY 准入

内部 `executionProcesses.startWithConsole` 接受可信调用方持有的 HPCON，在创建时合并 pseudoconsole、Job 与 AppContainer 启动属性；统一执行挂起创建、完整进程身份登记和恢复准入，支持独立监督所有者。终端标准流由 ConPTY 提供，进程启动采用显式标准句柄配置。调用方持续排空输出并管理输入、窗口尺寸、HPCON 与管道寿命，保持到全部附着进程退出；关闭 HPCON 期间仍须排空输出。

新增原生场景覆盖普通和受监督启动的 Unicode 输入、真实 AppContainer token、运行中窗口调整与正常退出，以及阻塞终端输入时的 Job 终止、准确退出码和持久执行确认；另验证无效 HPCON、预取消和启动失败后的 Job/调用方终端所有权。本地全量 race 390 项/22 包、vet、Windows amd64/arm64 vet 及 amd64 测试编译通过。ConPTY 新增原生场景已通过双轮 CI，证据见下；生产执行协调器、外部 writer/异常宿主 guard 生命周期及工具层 exec/ConPTY 接入继续实现，Windows L2 保持 `sandbox.unavailable`。


`6636522` 的 [push 工作流 38856824625](https://github.com/tzf1003/xmesh/actions/runs/38856824625) 与 [PR 工作流 38856830319](https://github.com/tzf1003/xmesh/actions/runs/38856830319) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 `38856824554` / `38856830444` 通过。原生 job `116830059342` / `116830075739` 的完整日志各含 259 个独立测试 PASS 标识、328 个 PASS 行，其中 Job/AppContainer 为 213 个，保留全部既有 253/207 项且零失败。四个 ConPTY 子场景及准入场景全部通过：普通和受监督进程的 Unicode 输入、真实 AppContainer token、运行中调整至 137×43、正常退出，以及阻塞终端输入时 Job 终止、准确退出码和持久执行确认均已执行；无效 HPCON、取消、启动失败与调用方终端所有权保持也通过。helper 顶层 SKIP 单独记录。该阶段完成内部受管 ConPTY 能力原语的原生验收；生产外部 writer/异常宿主 guard 生命周期、完整 census、未知导入及工具层 exec/ConPTY L2 接入继续推进，Windows L2 保持 `sandbox.unavailable`。两轮均未重现 `e747cb8` 的 helper 退出码 66，其原因继续待查。


### Windows 工作区执行生命周期协调

新增内部 `workspaceExecution`，先取得可信调用方提供的外部 namespace/reparse/ACL writer guard，再依次建立私有 journal、新 profile、工作区授权、USN 追踪、独立进程监督器和监视器。普通进程与 ConPTY 启动串行执行，并在准入时检查生命周期取消。部分准备失败返回持有清理义务的所有者及错误，调用方须保留所有者并重试关闭。

关闭先封闭准入，终止并确认全部 Job，将完整进程清单确认回执持久化，再停止监视器、按准确身份回收 ACL、删除 profile 并刷盘 complete，最后依次关闭 journal 与外部 guard。调用方 context 贯穿进程关闭和工作区 journal 清理；取消、期限到达及清理失败保留剩余义务。guard 关闭失败继续保留供重试，poisoned journal 保留原文件和恢复义务。

本地全量 race 390 项/22 包、vet、Windows amd64/arm64 vet、amd64 测试编译及契约检查通过。新增 Windows 原生测试覆盖真实进程、ConPTY 与生命周期取消，新增/移出身份与待删除对象，根 DACL 字节、控制位和标签准确恢复，以及 guard 释放前 complete 的持久读回；另覆盖准备、journal、工作区和监督器失败，关闭取消/期限、guard 重试及并发关闭。新增场景已通过双轮 Windows 原生 CI，证据见下。

该阶段提供内部活动执行协调。生产外部 writer 机制及异常宿主后 guard 保持、完整 census 集成、未知导入处理和工具层 exec/ConPTY L2 接入继续推进；生产 Windows L2 保持 `sandbox.unavailable`。

`5398f18` 的 [push 38858803793](https://github.com/tzf1003/xmesh/actions/runs/38858803793) 与 [PR 38858808808](https://github.com/tzf1003/xmesh/actions/runs/38858808808) 均通过三平台常规检查和契约，新增实际进程、ConPTY 与生命周期取消场景通过。关闭期限后的重试在两轮均失败：监督器已收到 close 并开始退出，协调器重试再次发送 reap，导致管道错误并保留未完成所有者。

进程所有者现显式记录关闭阶段，在完整持久确认后继续资源释放事务；协调器先停止监视器，再关闭监督器。新增握手用例将监督器保持在已确认 close、实际进程尚未退出的状态，在此时取消等待，验证持久回执、剩余所有者和重试完成。工作区操作门争用后的重试继续保留覆盖。本地全量 race、vet、Windows amd64/arm64 vet 与 amd64 测试编译通过；修复后的原生复验已通过，证据见下。

`4b6889e`（`4b6889e9134133c280a28b63fe4c09673bb10df9`）的 [push 38859559082](https://github.com/tzf1003/xmesh/actions/runs/38859559082) 与 [PR 38859562973](https://github.com/tzf1003/xmesh/actions/runs/38859562973) 均通过三平台全量 race、vet、构建和完整 Windows 原生任务；契约 [38859558994](https://github.com/tzf1003/xmesh/actions/runs/38859558994) / [38859562978](https://github.com/tzf1003/xmesh/actions/runs/38859562978) 通过。原生 job [116838507734](https://github.com/tzf1003/xmesh/actions/runs/38859559082/job/116838507734) / [116838518990](https://github.com/tzf1003/xmesh/actions/runs/38859562973/job/116838518990) 的完整日志各含 274 个独立测试 PASS 标识、343 个 PASS 行，其中 Job/AppContainer 为 228 个，保留全部既有 259/213 项，零失败；两轮均包含全部 15 个生命周期 PASS 标识。覆盖真实进程、ConPTY、取消，新增/移出/待删除身份，根 DACL 字节、控制位和标签准确恢复，guard 释放前 complete 持久读回，准备/journal/工作区/监督器失败，guard 重试，关闭取消、操作门争用期限和并发关闭。新增握手控制回归在监督器确认关闭后取消、保持 helper 存活，再核实持久确认保留和释放重试成功。进程所有者保留关闭释放阶段，生命周期在 reap 后停止监视器，再释放进程所有者；`5398f18` 的 busy-close 重试失败经该修正通过双轮验收。历史 `e747cb8` helper 退出码 66 的原因仍未确认。生产外部 writer 机制、异常宿主后 guard 寿命、完整 census 集成、未知导入和工具层 exec/ConPTY L2 接入继续推进；Windows L2 保持 `sandbox.unavailable`。

Windows workspace execution 已将协调导入纳入与启动、关闭共用的串行入口。受信源协调回调在 census 和移动前接收源、目标路径；回调返回的 guard（包括伴随准备错误返回的 guard）由生命周期持有，上限为 256 个。关闭先完成受监督进程回收、ACL 恢复及 profile/journal 的持久化清理，再逆序释放源 guard，最后释放原 workspace guard；释放失败保留剩余 owner，供关闭重试。移动后故障封闭准入，并通过既有导入原语回收受监督 Jobs。

原生测试已补充文件与目录的受监督子进程访问、准备错误、缺失 guard、取消、目标冲突、释放重试、顺序与上限、移动后取消、并发启动/关闭等待，以及 DACL/control/label 恢复和 guard 释放前的 durable complete 断言。本地 22 个包、390 项 race 测试、go vet、Windows amd64/arm64 vet、amd64 测试编译及契约/链接检查通过；协调导入及测试观察同步已在 `f121709` 通过 push/PR 双轮完整 Windows 原生 CI，证据见下。源 guard 的生产协调与宿主故障后持续保护仍待接入，Windows 生产 L2 保持 `sandbox.unavailable`。

`7bbc1c8` 的 [push 38861711672](https://github.com/tzf1003/xmesh/actions/runs/38861711672) 与 [PR 38861715771](https://github.com/tzf1003/xmesh/actions/runs/38861715771) 均通过三平台全量 race、vet、构建及完整 Windows 原生任务；契约 [38861711640](https://github.com/tzf1003/xmesh/actions/runs/38861711640) / [38861715890](https://github.com/tzf1003/xmesh/actions/runs/38861715890) 通过，原生 job 为 [116845248205](https://github.com/tzf1003/xmesh/actions/runs/38861711672/job/116845248205) / [116845261313](https://github.com/tzf1003/xmesh/actions/runs/38861715771/job/116845261313)。`f121709`（`f12170989d8b873a7562632b8513bf40498ffdc8`）将测试中的活动 journal 导入计数与进程确认观察置于 `profile.mu` 下，与监视器写入同步；其 [push 38862020090](https://github.com/tzf1003/xmesh/actions/runs/38862020090) 与 [PR 38862024942](https://github.com/tzf1003/xmesh/actions/runs/38862024942) 同样通过三平台全量 race、vet、构建和完整 Windows 原生任务，契约 [38862020058](https://github.com/tzf1003/xmesh/actions/runs/38862020058) / [38862024953](https://github.com/tzf1003/xmesh/actions/runs/38862024953) 通过。原生 job [116846229468](https://github.com/tzf1003/xmesh/actions/runs/38862020090/job/116846229468) / [116846244701](https://github.com/tzf1003/xmesh/actions/runs/38862024942/job/116846244701) 的完整日志各含 291 个独立 `Test_` PASS 标识、360 个 PASS 行、245 个 WindowsJob/AppContainer 标识和全部 17 个 WorkspaceExecutionImport 标识，零失败及 data race；准确 PASS 集合与 `7bbc1c8` 双轮一致，保留 `8235e92` 的全部 274/228 项基线。历史 `e747cb8` helper 退出码 66 的原因仍未确认。生产源 namespace/reparse/ACL writer 协调、导入身份在完整清理期间的保护、宿主故障后的 guard 存续及工具层 L2 集成仍待完成；Windows 生产 L2 保持 `sandbox.unavailable`。


## 独立 guard keeper（宿主崩溃后保持目录绑定）

新增 `internal/winbox/keeper_*.go` 与隐藏子命令 `__sandbox-guard`，在 journal 与 profile 创建前启动独立 keeper 进程。keeper 以共享模式固定工作区根、祖先链和 journal 目录链，并在宿主退出后继续持有。宿主死亡后，keeper 通过仅当前用户与 SYSTEM 可访问的单实例私有命名管道允许一个恢复方接管；恢复入口为 `recoverJournalDirectoryWithKeepers`，释放入口为 `releaseCompletedKeepers`，`Hold(handle)` 可追加来源 guard。keeper 只在自行读到已绑定 journal 的持久 `complete` 记录后同意释放；同一 workspace 只允许一个 keeper；缺少 keeper 时默认失败关闭，可传入 fallback。`lifecycle_windows.go` 仅在 journal 打开后增加绑定调用。

`1f2616b` 的 [CI 38865833738](https://github.com/tzf1003/xmesh/actions/runs/38865833738) 三平台检查与 windows-native 通过。原生场景 `Test_WindowsAppContainerGuardKeeper*` 在真实 `workspaceExecution` 与 AppContainer 进程运行中强杀宿主：supervisor 回收并退出后 keeper 仍存活，工作区、祖先和 state 目录改名被拒；活动宿主期间不可接管，第二恢复方被拒，恢复方断开后可重新接管；journal 未完成时释放被拒；恢复在 keeper 保护下完成，根与文件的 DACL、控制位和标签与原值一致，journal 为 complete；恢复后 keeper 退出码为 0 且目录可改名。另覆盖 absent/complete/incomplete/unbound 释放判定、重复 keeper 拒绝、`Hold`、无 keeper 失败关闭及协议单测。

边界：keeper 只固定目录绑定，不冻结树内 ACL/reparse 写入，该约束仍属外部写入者强制约束，可通过 `Hold` 挂接；整机重启、登出或外层 Job 的 kill-on-close 会连同 keeper 一起结束，此时走 fallback 或保持失败关闭；同用户恶意进程可终止 keeper 或占用唯一接管连接；选择性对象 journal（无 workspace）不在覆盖范围；尚未接入生产启动路径（prepare 中的 `launchGuardKeeper` 与启动恢复中的 `recoverJournalDirectoryWithKeepers`）。这是真实 Windows runner 上的原生验证，生产 Windows L2 保持 `sandbox.unavailable`。

## 未知导入记录与 census 归并

此前，目录中出现未预先登记且无创建记录的对象（例如被外部移入的目录）时，USN 规划器返回无类型错误，此后每次 checkpoint（含关闭回收）均失败，已知对象的 ACL 无法回收。现在规划器把这类对象归为未知导入，journal 新增 `workspace-unknown-import` 记录并持久拥有这些身份；关闭时按当前目录树把落在未知导入目录下的剩余成员纳入。活动执行中的 checkpoint 仍以 `errWorkspaceUnknownImport` 报错，监视器照旧终止执行，重放旧游标不会使该标记消失；关闭完成后，生命周期把该类型错误返回调用方。硬链接、reparse、类型或父目录不符等证明不足的情形仍然报错；出现未知导入后不再接受新的协调导入。改动位于 `usn.go`、`usn_windows.go`、`journal.go`、`journal_import.go`、`journal_workspace_windows.go`，`lifecycle_windows.go` 仅调整 `closeContext`。

`37645b5` 的 [CI 38866014846](https://github.com/tzf1003/xmesh/actions/runs/38866014846) 中 windows-native、ubuntu 与 windows-latest 检查通过：`Test_WindowsAppContainerWorkspaceUnknownImport` 的 directory、file、replay、deleted、created-inside 五个子场景（含 ACE 回收与完成重放）和 `Test_WindowsAppContainerWorkspaceExecutionUnknownImport`（监视器报错、关闭后 journal 完成、类型错误返回）通过；另有规划器分类/重放/上限/删除回执及 journal 重放、19 种非法转换和写盘失败的平台无关单测。

边界：这是事后归并，不证明子树完整；未知导入目录内原有子对象若在被观察前已移出工作区，仍无法找回；回收沿用严格 ACE 格式规则，带非工作区格式 profile ACE 的导入对象仍回收失败并保留。这是代码实现加 GitHub Windows runner 的模拟验证，不是真实生产环境验收，生产 Windows L2 保持 `sandbox.unavailable`。

三个子任务（guard keeper、未知导入归并、内核写入围栏）合入同一分支后，本地全量 race、vet、Windows amd64/arm64 vet 与 `internal/winbox` 测试交叉编译通过。`27d8ba2` 的 [push 工作流 38867849083](https://github.com/tzf1003/xmesh/actions/runs/38867849083) 与 [PR 工作流 38867854889](https://github.com/tzf1003/xmesh/actions/runs/38867854889) 的 macOS、Ubuntu、Windows 全量 race/vet/build 和 windows-native 任务全部通过，契约工作流通过。本次仅记录任务结论：运行环境无法下载原生日志的存储主机，未逐项核对 PASS 标识计数，该计数核对仍待补。

合入后的 CI 中，`internal/pty` 的 `Test_JobControlInterruptAndClose` 在 Ubuntu 与 macOS 各出现一次失败。根因是测试时序：dash 前台任务若在输出就绪标记之后、`exec` 之前收到 SIGINT，会推迟 trap 并在 `exec` 时丢弃该信号，shell 便一直等待 `sleep`。在 32 个并行进程的压力下该失败约为 12/480；测试现在重复“中断加探针”直到 shell 响应，同压力下 0/480，产品代码未改。同一用例在容器内还会因孤儿僵尸进程被 `kill(pid,0)` 判为存活，测试现读取 `/proc/<pid>/stat` 并把僵尸视为已退出。

## 内核写入围栏（workspaceWriterFence）

新增 `internal/winbox/fence*.go`，以内核强制的 `workspaceWriterFence` 替代“非空 closer 即视为外部写入者已冻结”的假设。卷根到工作区、卷根到 journal 私有目录两条目录链以无 delete 共享的目录数据句柄钉住，外部 rename/delete 被内核拒绝；并对钉住的目录复核身份、类型、reparse、单链接和 DACL 字节指纹，同时读取 NTFS 变更日志——钉住对象上出现删除、改名、reparse、硬链接或安全描述符记录即判违规，改后改回原样也会被发现。违规与“无法证明未变”（日志丢失、描述符不可读）均为永久状态，仅取消不算违规。

生命周期接入：`RequireWriterFence` 选项在创建任何 journal 之前拒绝无法 Verify 的不透明 guard；准备阶段先把生命周期自己打开的目录链与围栏钉住的对象绑定为同一批，再封存工作区根描述符；准入、每个 monitor 周期、启动/导入前与清理前都会 Verify。违规时 monitor 终止全部 Job，清理仍按身份完成并把违规一并返回。改动位于 `fence.go`、`fence_windows.go`、`fence_lifecycle_windows.go`，并小幅调整 `lifecycle_windows.go`、`workspace_windows.go`（`writerCheck`）与 `usn_monitor_windows.go`（checkpoint 开头调用）。

`99ced05`（实现 `3bea72f`）的 [push 工作流 38866545510](https://github.com/tzf1003/xmesh/actions/runs/38866545510) 三平台与 windows-native 通过，契约 [38866545471](https://github.com/tzf1003/xmesh/actions/runs/38866545471) 通过。原生用例 `WriterFencePins`、`WriterFenceDetection`（六个子场景）、`WriterFenceBinding`、`WorkspaceExecutionWriterFence`（opaque-guard-rejected、clean、violation）通过；clean 场景覆盖沙箱自身创建、本包授权与清理且无误报。首轮 `3bea72f` 的两处失败均为测试夹具问题，已在 `99ced05` 修复。

边界：围栏不能阻止持有 WRITE_DAC 的同用户写入者修改 DACL，只保证其被发现，Win32 API 的 ACL 改动还可能经继承传播到子对象；工作区后代的 SECURITY_CHANGE 尚未纳入，目前只覆盖钉住的目录链与工作区根；读取 NTFS 变更日志需打开卷设备，普通非管理员账号可能无法使用，须在目标账号上验收；`RequireWriterFence` 默认关闭，围栏尚未接入生产工具层，且宿主崩溃后围栏随进程消失，崩溃存活由 guard keeper 负责，二者尚未组合。生产 Windows L2 保持 `sandbox.unavailable`。

## exec/ConPTY 托管 runner 接入与 helper 退出码 66 结论

新增平台无关接口 `internal/sandbox.Runner{Start, StartTerminal}`：托管型 runner 自行创建并清理进程，不改写 argv。`internal/policy` 增加 `UseSandboxRunner` / `SandboxRunner()`（仅 `Isolation == "L2"` 且已安装 runner 时非空），`internal/exec` 与 `internal/pty` 在存在 runner 时走托管路径（`managed.go`），否则保持原启动器路径（`launched.go`）；超时、取消和清理失败（`exec.sandbox_cleanup`）有明确语义，清理使用与调用上下文脱钩、带 90 秒上限的上下文。`internal/winbox/runner_windows.go` 与 `runner_terminal_windows.go` 的 `Runner` 每次调用建立一个完整 `workspaceExecution` 并按既有 `closeContext` 顺序回收；清理失败的执行保留并在下次准入前重试（失败即关闭），ConPTY 终端在整个执行被终止并回收后才关闭伪控制台。`WorkspaceCoordinator` 是调用方必须提供的受信 writer 边界，仓库内没有生产实现；`cmd/xmesh` 不安装 runner，Windows L2 仍返回 `sandbox.unavailable`。

`2632168` 的 [Go 实现 38871936002](https://github.com/tzf1003/xmesh/actions/runs/38871936002) 通过三平台检查，[压测工作流 38871936071](https://github.com/tzf1003/xmesh/actions/runs/38871936071) 的 `runner` 作业通过 7 项 `Test_WindowsManagedRunner*` 原生用例：真实 AppContainer token、工作区内可写与工作区外读取被拒、stdin/stdout/stderr/退出码/环境、进程树在超时与正常退出后消失、并发执行、失败路径、ConPTY（`mode con` 调整到 137 列）及终端 KILL 后后代消失，每项之后核对 journal/ACL/profile 准确回收。这些用例原只由压测工作流运行；合入后主 `go.yml` 增加独立步骤运行 `Test_WindowsManagedRunner`，并把既有 `WindowsAppContainer` 步骤的超时由 180 秒调为 300 秒。runner 分支基于 `199f7a3`，其“未完成”清单中的 guard 存续、未知导入和写入围栏已由其他分支合入，三者与 runner 的组合须由合并后的原生 CI 重新验证。

边界：测试中的 coordinator 是测试替身，不构成生产证明；每次调用做完整准入（小工作区约 0.2 秒，不带 `-race`；CI 里带 `-race` 的约 1.4 秒；大工作区的实测见 T10 条目）；终端 `Signal("INT")` 以写入 0x03 实现，未对所有前台程序验证。

退出码 66 调查（`e747cb8` 的 helper 失败）：66 是 Go race 检测器的默认退出码，数据竞争报告与运行时自身中止都返回 66。在 windows-latest 真实 AppContainer 中，含真实数据竞争的子进程容器外退出 66 并写出 `DATA RACE` 报告，容器内 3 次均退出 66 但只留下 `ThreadSanitizer: failed to restore address` 的内部中止；不含竞争的 race 构建子进程容器内 600 次中 1 次 66（`failed to allocate … error code: 487`，发生在测试代码运行之前），容器外 300 次均为 0；40 万次加锁与 256 MiB 分配各 10/10 通过；`Test_WindowsAppContainerWorkspaceDeletionRecovery` 在 race 构建下重复 25 次、两轮均通过。结论：存在两种与 `e747cb8` 一致的“66 且无可读原因”机制（race 运行时启动期固定地址映射失败，以及容器内真实竞争的报告路径被运行时中止吞掉），因 `e747cb8` 的失败日志未保留 TSan 输出，无法确定属于哪一种，也没有证据指向产品逻辑；产品二进制不使用 `-race`，只影响测试 helper。建议 helper 将 `GORACE=log_path=<相对名>` 写入已授权工作目录并在失败时输出，对“启动期映射失败”签名至多重试一次，其余 66 仍判失败（带盘符的绝对路径是非法 TSan 选项，会直接退出 66）。

四个子任务（guard keeper、未知导入归并、内核写入围栏、exec/ConPTY 托管 runner）及 PTY 测试修复全部合入后，`c9957a6` 的 [push 工作流 38874155582](https://github.com/tzf1003/xmesh/actions/runs/38874155582) 与 [PR 工作流 38874161580](https://github.com/tzf1003/xmesh/actions/runs/38874161580) 的 macOS、Ubuntu、Windows 全量 race/vet/build 以及 windows-native 任务（含新并入的 `Test_WindowsManagedRunner` 步骤）全部通过，契约工作流 [38874155547](https://github.com/tzf1003/xmesh/actions/runs/38874155547) 通过；windows-native 用时约 8 至 9 分钟。这里记录的是任务结论，运行环境无法下载原生日志存储主机，逐项 PASS 标识计数仍待补。四条线的组合仍只在各自夹具内验证：生产启动路径未把 keeper、写入围栏、未知导入归并与 runner 接成一条链，`cmd/xmesh` 不安装 runner，Windows 生产 L2 保持 `sandbox.unavailable`。

复核命令（逐条在仓库根目录运行；最后两条需在 Windows 原生环境用 PowerShell 执行）：

- `GOOS=windows go vet ./internal/winbox`
- `go test -count=1 ./internal/exec ./internal/pty ./internal/policy ./internal/sandbox`
- `$env:XMESH_TEST_WINDOWS_SANDBOX = "1"; go test -race -count=1 ./internal/winbox -run Test_WindowsManagedRunner -v`
- `$env:XMESH_TEST_WINDOWS_SANDBOX = "1"; $env:XMESH_TEST_WINDOWS_RACE_STRESS = "300"; go test -race -count=1 ./internal/winbox -run 'Test_WindowsAppContainerRace' -v`

## 跨主机入口 PTY 总预算（权威 Agent 租约）

此前总额只在同一主机的入口之间原子：入口把各 Agent 的快照相加，再在本机文件锁内准入，两台主机上的入口可能同时读到“还差一个”并各自创建，导致超发。现在新增可选配置 `ingress.pty_budget_authority`（一台 Agent 的设备名）。所有入口在每次 `pty.open`/`pty.transfer` 的查询、准入和调用期间持有该 Agent 托管的带围栏令牌互斥租约；总额仍由各 Agent 的实时快照得出，权威 Agent 不保存账本。

实现：`internal/pty/authority.go` 为内存互斥租约与待完成记录（`acquire`、`mark`、`release`）；`internal/role/agent/budget.go` 以 `xmesh://control/pty-budget-authority{?q}` 资源模板暴露，只对 `tag:ingress`、带 OAuth client 且获 `pty.open`/`pty.transfer` 授权者开放，所有者由认证的节点身份加进程随机数组成，策略重载立即撤销；`internal/role/gateway/pty_budget*.go` 在本机 gate 之后、文件锁之前取得租约，调用上下文截止于租约到期前 5 秒，不依赖主机间时钟，不新增对云端可见的工具。失败语义：权威离线、不可达、10 秒取不到租约或响应无效返回 `policy_denied`/`quota.unavailable`；结果不确定的调用（含持有者崩溃、租约过期）在权威侧保留待完成记录，其他入口在同一目标 Agent epoch 上拒绝新增，直到该 Agent 重启；权威 Agent 重启后一个有效期（30 秒）内不发放租约，使上一进程的租约必然失效。契约见 [CTR-GW-06](contracts/gateway.md#ctr-gw-06)，配置见 [CTR-CFG-01](contracts/config.md)，运行说明见[运维手册](operations.md)。

验证：`internal/pty` 的 6 个权威状态机用例（启动静默期、互斥与围栏令牌、待完成记录、已确认但未送达的释放、过期后晚到的释放、非法请求）；`internal/role/agent` 的授权与节点绑定用例；`internal/role/gateway` 的两个入口共享一个权威 Agent 的 5 个用例（16 个并发 open 在限额 3 下恰好准入 3 个；权威离线不创建终端；不确定调用跨入口生效且 Agent 重启后恢复；调用上下文受租约截止时间约束；未配置时保持原行为）。对照实验：临时关闭租约后同一并发用例多次出现超发（观察到准入 4 个，限额 3），带租约时 10 次 `-race` 运行通过。三平台 vet、`go test -race ./...`、契约夹具检查通过。

边界：这是进程内模拟（多个入口网关与 Agent 在同一进程，传输为内存），没有证明真实多主机、真实 tailnet 或 LAN 网络下的延迟、分区与时钟漂移行为；租约的安全性只依赖各持有者本地单调计时快于或等于权威计时，不依赖主机间时钟一致，但依赖进程时钟速率大致准确。权威 Agent 是单点：它离线时全部入口拒绝新增终端；它的内存记录不持久，重启前须确认没有结果不确定的调用。同一入口配置多个 OAuth client 时，同一进程内仍由本机 gate 串行。真实验收需要至少两台入口主机，见[验收清单](validation/2026-10-16-acceptance-checklist.md)。

`c64857c`（含跨主机预算与真实环境验收步骤）的 [push 工作流 38877354733](https://github.com/tzf1003/xmesh/actions/runs/38877354733) 与 [PR 工作流 38877359493](https://github.com/tzf1003/xmesh/actions/runs/38877359493) 的 macOS、Ubuntu、Windows 与 windows-native 检查及契约检查全部通过。同一代码的上一个提交 `32e3e43` 在 PR 工作流的 windows-native 中失败过一次：`internal/winbox` 中所有使用 `XMESH_TEST_WINDOWS_BINARY` 的 `cli-true` 子用例报 `fork/exec D:\a\_temp\xmesh-service-test.exe: The system cannot find the file specified`，说明该次运行中测试二进制在构建后被移除，失败用例与本次改动（不涉及 winbox 与 Windows 启动路径）无关；未能下载完整日志确认移除原因（可能是 runner 清理或杀毒软件隔离），换到 `c64857c` 后同类用例通过。若再次出现，应让该步骤在运行前校验二进制存在并在缺失时重新构建。

## 生产写入协调器（keeper 与内核围栏合成）

新增 `winbox.NewWorkspaceCoordinator`（`internal/winbox/coordinator_windows.go`）：每次执行先启动独立 guard keeper（固定工作区与 journal 目录链并在宿主崩溃后存活），再获取内核写入围栏，二者作为一个 guard 返回。该 guard 实现 `writerVerifier`：每次启动与导入前 `Verify` 围栏，`bindJournal` 把 journal 身份交给 keeper；`Close` 先让 keeper 在读到 journal 持久完成记录后释放，keeper 拒绝时两者都保留以便重试，之后才释放围栏。`RunnerConfig.RequireWriterFence` 使 runner 拒绝任何无法验证写入边界的 guard。

新增原生用例 `Test_WindowsManagedRunnerProductionCoordinator`（真实 keeper 加围栏，连续两次真实 AppContainer exec，核对 token、工作区内写入、工作区外读取被拒、根 descriptor 逐字节恢复、journal 无残留）与 `Test_WindowsManagedRunnerRequiresVerifiableGuard`（测试替身 guard 在要求围栏时被拒绝且已释放），随主门禁运行。

边界：`cmd/xmesh` 仍不安装 runner，Windows 生产 L2 保持 `sandbox.unavailable`。该 guard 不冻结树内写入，围栏只检出而不能阻止持有 WRITE_DAC 的同用户修改 DACL，census 仍是事后归并，普通账号读取变更日志待真实验收；因此这一步使前述各部件在同一条生产代码路径上可组合验证，并不证明安全条件已满足。

## 2026-10-16 并行实现第一波合并记录

以下内容按合并顺序记录第一波并行子任务（每项一个独立 PR，Windows 原生结果以 `windows-native` 作业为准）。Windows 生产 L2 在 `agent.policy.windows_appcontainer` 接入合并前后均默认关闭，仍返回 `sandbox.unavailable`。

- **文档漂移与 CLI 输出（T8，#6）**：已修复差距清单中的第 1 至 6、8 至 11、13 至 16 项；第 7 项与第 12 项分别由 T4、T5 的实现收敛（`progress_unrouted` 审计事件与 CTR-CFG-02 小节标题），随各自 PR 一并处理。
- **Agent 契约偏差（T6，#10）**：对等端离开后清理、早期饱和拒绝、grep 类型过滤、mDNS 行为、relay 提示信息、严格工具 schema；隔离级别 L0 与 L1 等价。
- **Windows 外部写入者安全条件（T2，#5）**：四项安全条件（树内写入冻结、同用户 WRITE_DAC、后代 SECURITY_CHANGE、完整 census）的原生实现与验证已合入 `lifecycle_windows.go`，并随 T1（#7）接入 `agent.policy.windows_appcontainer` 生产启动链。
- **OAuth、授权与配额（T5，#8）**：动态注册客户端 scope 默认只授予 `devices:read`；funnel 监听不信任 `X-Forwarded-For`，只有隧道监听在内核中处理单跳转发头；授权标签匹配使用 `path.Match`；调用配额进入配置。
- **一致性检查与 CI 门禁（T7，#11）**：契约覆盖率检查脚本、门 2 固定场景、本机冒烟与 Headscale CI、发布门禁。
- **跨主机入口 PTY 预算测试稳定性（#18）**：权威租约测试使用 4 秒租约，消除 1 秒租约在高负载 Windows runner 上的偶发失败，并避免该失败连带跳过 `windows-native` 后续步骤；生产有效期（30 秒，余量 5 秒）不变。
- **网关、mcpmux 与 drain（T4，#9）**：网关三个工具发布真实 JSON schema；会话默认 `cwd`/`env` 只注入声明了这些参数的内置工具；网关为已获取的 lease 做心跳续约；未知进度令牌写入 `progress_unrouted` 审计事件；审计 `caller` 为 `<节点>/<会话>` 并记录 `oauth_session`；`gateway.expose_backends` 变化报告 `restart_required`；新增 `xmesh drain --scope device|mesh --mode keep|kill`；在线 Agent 返回的协议错误不再把设备标记为断开。真实 tailnet 与 LAN 下的 `drain --scope mesh` 待真实环境验收。
- **发布流水线与验收步骤（T11，#20）**：推送 `v*-beta*` 标签生成预发布，带六个二进制与 `SHA256SUMS`，归档包含验收脚本；真实环境验收按[验收步骤](validation/real-environment-runbook.md)逐步执行。
- **Windows 生产 L2 接入（T1，#7）**：`agent.policy.windows_appcontainer`（默认关闭，改动需重启）打开后，Windows 节点启动时用「keeper 加内核写入围栏」的生产协调器构建 AppContainer runner，并执行启动恢复（keeper 仍在则接管；没有 keeper 时先用新的内核围栏冻结工作区再回收）；runner 无法启动或恢复时 L2 保持失败关闭并在 `sys.info.warnings` 留下说明。runner 的启动与清理失败映射为 `policy_denied`（规则 `sandbox.runner_failed`、`sandbox.cleanup_pending`），原因写入节点日志。stdio 后端的 L2 仍然失败关闭；服务停止时为 runner 清理额外等待最多 2 分钟。五个 `Test_WindowsL2Serve*` 原生用例驱动真实二进制验证（exec、PTY、宿主崩溃恢复、无 keeper 恢复、不可恢复 journal 保持失败关闭），合并前在 `windows-native` 通过。该开关仍是实验性的：四项安全条件在代码层面已具备，但默认值保持关闭，普通账号下的真实验收仍欠。
- **winbox 小项（T3，#4）**：非管理员账号读取 NTFS 变更日志时返回 `ErrChangeJournalAccess` 并拒绝，给出明确原因；helper 退出码 66 遇到启动期映射失败时至多重试一次；补全 Ctrl-C 兼容矩阵（cmd、PowerShell、pwsh 与循环、休眠进程）。
- **L2 联合原生验证（T9，#31）**：新增 `windows-l2-joint` 工作流（路径过滤，也可手动触发），在 Windows runner 上连续三轮运行 managed runner、`WindowsL2` serve 用例和全部 `WindowsAppContainer` 反例，三轮全部通过；`l2-unix` 任务（ubuntu 加 bubblewrap、macOS 加 sandbox-exec）把 `XMESH_TEST_L2=1` 的 L2 用例（含 `Test_L2CannotConnectToControlSocket`）纳入 CI；新增 `Test_WindowsL2ServeSandboxCannotOpenControlPipe`，证明开关打开后沙箱内进程打不开节点的控制管道而节点自己的账户可以。两个偶发 winbox 测试已处理：`junction` 的根因是监视器按对象 ID 重开时先于 USN 的 reparse 记录看到目录已被换成联接，现在统一报告为 `errWorkspaceLinkChange`（围栏违规，行为与断言不变）；`delayed-delete` 的 20 秒就绪超时只补了诊断（helper 提前退出会立刻带退出码、race 运行时日志和失败原因报错）和一次性重试（仅限 exit 66 加 race 运行时 `failed to allocate`），预算放宽到 60 秒，**根因没有证实**，再出现时错误信息会指出原因。普通账户验收步骤见 [windows-l2-acceptance.md](validation/windows-l2-acceptance.md) 与 `scripts/accept_windows_l2.py`。T9 建议暂不默认开启 L2：真实普通账户、杀软或 AppLocker、非 NTFS 或网络卷、小时级运行都没有证据，等普通账户验收通过后由用户决定。
- **准入成本与大工作区（T10，#30）**：此前每次 Windows L2 调用的准入成本随工作区增长快于线性（CI runner 上约 1000 个对象 14 至 32 秒，4000 个 59 至 69 秒，9000 个 139 至 148 秒），主要来自授权日志每次追加都复制全部状态并逐条 fsync，外加每个对象两次线性扫描。现在授权意图整批校验、写成一个帧批次并一次 fsync，且仍先于第一次 ACL 修改落盘，释放确认同样批量；日志文件格式和恢复流程不变。同样的调用现在约 0.2 秒（极小工作区）、0.9 至 1.5 秒（1000 个）、约 3.2 秒（4000 个）、7 至 8 秒（9000 个），安全语义不变；`Test_WindowsAdmissionCost`（含 CI）和 `sandbox_execution_timing` 调试日志使这些数字可复现。对象数超过 10000 的工作区在创建任何 profile、keeper 或围栏之前就以 `policy_denied`、规则 `sandbox.workspace_too_large`（带 `limit` 字段）拒绝，`default_cwd: ~` 不再被建议，见 `operations.md` 与 `contracts/config.md`。**没有做** profile 或 execution 复用：复用的 execution 在空闲时会被写入围栏冻结，宿主编辑会被当成外部写入者；复用的 profile 会让并发调用共用沙箱身份。
- **Windows 状态目录 ACL（#24）**：`serve`、审计目录与 `pair` 通过 `privdir.Ensure` 创建状态目录：新建目录带受保护的 DACL（关闭继承），只授予运行用户、`SYSTEM`、`Administrators` 完全控制并带对象/容器继承；已有目录按句柄检查，拒绝符号链接或联接、普通文件和属主不是运行用户、`SYSTEM`、`Administrators` 的目录，必要时重写 DACL 并扫描整棵树，遇到链接或外来属主条目失败关闭。局限：无法撤销目录曾经开放期间已经发生的读取，之前开放过的目录里的密钥应视为已暴露（见 `operations.md`「状态目录权限」）。`Test_WindowsSystemServiceRuntime` 同时断言 SYSTEM 服务的状态目录 DACL 受保护。`install --system` 下登录用户读不了状态目录，因此 `privdir.GrantRead` 只对 `control.json` 这一个文件追加只读授权（#16 在每次写入时对 `--control-allow-sid` 的账户调用）。
- **工具列表渐进式披露（2026-11-01）**：契约 [CTR-GW-08](contracts/gateway.md#ctr-gw-08) 与 CTR-GW-02 的更新已实现并合入：`gateway.tool_surface`（`unified`、`compact`、`full`；缺省原为 `full`，2026-11-01 起的下一个版本改为 `unified`，旧配置不写此键的节点升级后得到 `unified`，写 `full` 可保持旧行为；控制接口 2.6 增加 `PUT /v2/ingress/tool-surface` 与 `status.ingress.tool_surface`，管理界面「入口」页可改）、`listed_groups`、`pinned_tools`、`max_listed_tools`，`devices.list` 的 `groups` 与 `backend_info`，`tools.search` 去重与分档，`tools.call`，`?surface=` 按连接覆盖，`unified`/`compact` 在只列内置组时首次列表不等待其他设备。后端名不得与内置组同名的配置校验与后端可选 `desc`（最长 200 字符）已实现。
- **桌面 UI（阶段 6）**：本机控制通道契约 v1（#14）、Electron 托盘壳与 Control API 客户端（#17）、electron-builder 的 Windows/macOS 打包（#21）、Windows/macOS 平台集成（#19，Windows 上除用户配置目录外还读取 `%ProgramData%\xmesh\*\control.json` 以发现系统服务内核，契约文档已同步）、内核本机控制通道（#16，UDS 与命名管道，SSE 事件、审计视图、drain/resume、整文件配置读写）、meshadmin 库与 `xmesh mesh` CLI（#15，含内部 DERP 准入服务）、面板八页与首次向导（#25）、tailnet 管理页面（#28）均已合入。UI 侧已知缺口：只支持 `default` 凭据档案、不传 `--credential-file`；tailnet 管理只在 Headscale 上做过集成测试，Tailscale 仅有按官方客户端请求形状写的夹具测试；内核缺少关闭终端的接口，面板只能列出孤儿终端；pair、PAT、ingress 三类路由已由 #27 在内核控制通道上实现（合约 CTR-CTL-08 至 10 的九条路由，能力 `pair`、`pats`、`ingress` 已声明）：配对导出并导入局域网证书（指纹三方核对，仅 lan 模式），PAT 经配置文件与令牌文件增删轮换（Gateway 每次请求重读，令牌只出现在创建与轮换的响应里），ingress 列出并吊销 OAuth 客户端及其全部授权码与令牌、轮换登录口令。面板的设备（配对）、授权（PAT）、Ingress 三页（#25）早已按合约调用这些路由，合入时只对着假内核夹具测过；`xmesh control` 的 pair、pats、ingress 子命令由 #36 加入。入口口令首尾有空白时由前端拦住（#37）。2026-10-17 用户在 macOS（arm64，本地构建的未签名安装包）和 Windows 11（管理员账户的未提权令牌）上对真实内核做了实测，PAT 创建、轮转、删除及其对网关的效果、配对导出与导入、面板各页都走通；发现的问题见下一条。
- **用户实测后的修复（2026-10-17，#41、#44、#43、#42、#46、#47）**：实测的脱敏摘要见 [2026-10-17-hands-on-test-summary.md](validation/2026-10-17-hands-on-test-summary.md)；原始报告（`macos-test-report.md` 和 `windows-test-findings.md`）含本机路径和环境细节，保存在项目共享文件里，没有放进仓库。#41（macOS 报告）：`Test_ControlAuditView` 在正时区机器上因查询串里的 `+` 失败，已转义；面板配置页现在能保存只改注释的修改；网关启用 PAT 时复制出的 Claude Code 命令和 Codex 配置带令牌占位符（真实令牌不经过 UI）；控制通道连不上时给出可读的错误；`pair --export` 写 `"tags": []`，面板同时接受旧文件里的 `null`；导入对端证书后状态带 `restart_required`，托盘显示需要重启。#44（Windows 报告）：`ui/package.json` 加 `repository`，本地打包不再以退出码 1 结束；控制通道改写 JSON 配置后仍是缩进的合法 JSON；`xmesh control events` 增加 `--timeout`，`--count` 把 hello 也算在内；没有符号链接权限的账户上相关测试改为跳过；新增可选配置 `mesh.lan.interface`，缺省跳过 VMware、VirtualBox、Hyper-V、WSL、Docker、Tailscale 等虚拟网卡，指定的网卡不存在或没有私有 IPv4 时拒绝启动；Windows 未安装服务时 `start|stop|restart|uninstall --json` 返回 `{"error":"not_found","reason":"not_installed"}` 而不是透传 schtasks 原文。#43：未提权账户打开 `agent.policy.windows_appcontainer` 时，启动前先探测能否读 NTFS 变更日志，读不了就不创建运行器状态，调用方的错误、`sys.info.warnings` 和控制通道新增的 `sandbox_unavailable` 告警（契约次版本，向后兼容）都带同一条原因，托盘变黄、面板概览显示；`policy_reload_failed` 在配置重新可加载后清除。#42 修了 P2，P1 的修复经 #47 补正后才成立（见下面待办表的「Windows 进程启动与终端恢复」一行）；#46 让 `Test_CTRFS06_07_MetadataAndDelete` 在创建符号链接失败时跳过其中的符号链接段（其余检查照常）；#58 之后只在 Windows 缺符号链接权限（`ERROR_PRIVILEGE_NOT_HELD`）时跳过，其他错误让测试失败，并把 Mihomo、Clash 网卡按虚拟网卡处理。这些修复没有放松 L2 的任何安全要求。没有改的两处：删除最后一个 PAT 后残留空的 `pats: {}`（与缺省等价，清理会误删用户注释）；TMPDIR 过长导致套接字路径超限（环境问题）。复测状态分三类：#42 修的 P2 已由用户在 Windows 上复测通过；P1 与 S7 的修复（P1 以 #47 补正后的版本为准）由协调线转述的 Windows 真机 17/17 复测覆盖，pwsh 7 后代回收仍未验证（见「Windows 进程启动与终端恢复」一行）；#41、#43、#44、#46 等其余修复只有代码与 CI 层的证据，尚待复测的项目列在下面待办表的「实测后待用户本机复测」一行，复测结果还没有。
- **LAN 发现换成单网卡 mDNS 层（#50）**：Mac 发现不了 Windows 设备，反向可以。根因是 `golang.org/x/net/ipv4` 在 Windows 上不支持 ControlMessage，`grandcat/zeroconf` 靠 `IfIndex` 选出口的写法被忽略，组播走了系统默认接口（Clash TUN 的 metric 比 WLAN 低）。新增 `internal/mdns`（miekg/dns 加 x/net/ipv4，仅 IPv4、单网卡），用 `SetMulticastInterface` 把出口固定为 `mesh.lan.interface` 选出的网卡，应答按 RFC 6762 §6.7 单播，每 10 秒周期通告，退出发 goodbye，并移除 zeroconf 依赖；主机名只带一次 `.local`，旧版 `.local.local.` 公告仍能解析。PR 描述记录了 2026-10-17 的 Mac（xiaosong-mac）与 Windows（win-lan）真机复测，两个方向 `smoke_peer` 与 10 项 `cross_probe` 都通过，Windows 上 6 块网卡抓包显示报文源地址都是 WLAN 的 IP，goodbye 与重启后重新上线也验证了；这是两台机器在同一局域网的证据，不等于三台设备的验收。#50 合入后在 `5ca58c9` 上两端用同一提交又跑了一遍，`smoke_peer` 与 10 项跨机探测双向通过，审计记录逐条对得上（协调线转述，Windows 终报在项目共享文件，不在仓库）。Windows 防火墙需放行 UDP 5353 入站，重新配对不需要。#52 已做事件触发刷新：收到 LAN 发现、移动或 goodbye 事件后立即刷新 `devices.list`，两台真机上离线标记约 0.31 秒、上线约 0.22 秒（协调线转述）。刚发现的设备带 `stale: true` 是设计行为，字段来自首次 `sys.info` 刷新。#54：LAN 模式正常关停（Ctrl+C / SIGTERM）退出码改为 0；之前对已关闭的监听器二次关闭会报 `use of closed network connection` 并以 1 退出。两台真机已验证（协调线转述）。
- **发布：UI 安装包进入 beta 发布（#53）**：`release.yml` 的 UI 作业（`e88740a`）把桌面 UI 安装包接进 beta 发布。用户已推送 `v0.1.0-beta.1`（指向 `21698d4`），已作为预发布发布（协调线转述，链接见下方「beta 标签」一行）。安装包未签名；Windows 代码签名与 Apple 开发者证书仍待用户提供。
- **仓库卫生**：#16 把一个 50 MB 的 `xmesh` 二进制带进了 master 历史；#7 的 squash 合并把它从树中删除，并在 `.gitignore` 加入 `/xmesh` 与 `/xmesh.exe`，历史中的 blob 无法撤回。

### Windows 原生测试复核（#206）

| 用例 | 历史证据与待验证项 |
| --- | --- |
| `Test_WindowsAppContainerWorkspaceChangeMonitor/delayed-delete` | 原始就绪超时的根因仍待确认。保留提前退出诊断、60 秒预算和仅在识别到 race 启动失败后的一次重试。`flakes` 诊断新增 40 次独立重复运行以采集复现日志。 |
| `Test_Gate1_MCPRealHTTP` | 原日志记录 `exec.run` 的 30 秒调用超时。`46e8810` 已将 Windows 测试命令由冷启动 PowerShell 改为 `cmd /c echo hello`。同提交和近期 master 的 Windows `go test -race ./...` 均通过 agent 包。[原失败日志](https://github.com/tzf1003/xmesh/actions/runs/38964825127/job/117188580586) · [修复提交的 Windows 结果](https://github.com/tzf1003/xmesh/actions/runs/38972911778/job/117215344619) |
| `Test_WindowsManagedRunnerTerminalInterrupt` | #49 修复了 cmd 的 ConPTY 就绪匹配。#55 在管理员 runner 重复执行 PowerShell 和 pwsh 各 120 次均通过，原 PowerShell 退出挂起未复现，后续失败会记录进程快照和屏幕输出。 |
| `Test_WindowsAppContainerWorkspaceExecution/cancel` | 原日志记录 helper 在 20 秒内未就绪，缺少该次进程退出证据。现有就绪检查会在 helper 提前退出时提供退出码和诊断。 |
| `Test_WindowsManagedRunnerExecConcurrent` | 原记录只有 exit 66。#40 观察到同类 AppContainer 启动失败并改用普通 payload 映像，该次 exit 66 缺少可核实的 TSan 日志。 |
| `Test_WindowsManagedRunnerTerminalKill` | 原日志确认 ThreadSanitizer 在 AppContainer payload 启动时分配影子内存失败（Windows 错误 487）。#40 的普通 payload 映像绕开了该失败路径。 |

上述五项 winbox 用例在近期 [master 定时原生 CI](https://github.com/tzf1003/xmesh/actions/runs/45088343200/job/137412088328) 和[另一轮原生 CI](https://github.com/tzf1003/xmesh/actions/runs/44565446108/job/135706015927) 均逐项通过。新的 CI 准备步骤在测试命令之前构建并校验普通映像，避免每个进程的冷编译占用外层测试时限。历史就绪超时发生在用例内部，仍需 Windows 上的复现日志确认原因。新流程（#222）合入后，`windows-native` 作业在 master 上实际运行的六次 push CI 全部通过，且没有出现上表任何用例的失败：[`6cc9594`](https://github.com/tzf1003/xmesh/actions/runs/45779973402)、[`5dfe052`](https://github.com/tzf1003/xmesh/actions/runs/45918412511)、[`301ddb7`](https://github.com/tzf1003/xmesh/actions/runs/46272308526)、[`78f0dd3`](https://github.com/tzf1003/xmesh/actions/runs/46274034747)、[`06e67d9`](https://github.com/tzf1003/xmesh/actions/runs/46276270507)、[`bd492c5`](https://github.com/tzf1003/xmesh/actions/runs/46279365741)（其间 `6cc9594` 的 `ui / verify (windows-latest)` 与 `78f0dd3` 的 `headscale` 失败，均与这些用例无关）。`flakes` 诊断中 `delayed-delete` 的 40 次独立重复已在 #222 的运行里 0 失败。**`delayed-delete` 的根因仍未证实**：没有复现，所以只能保留诊断与重试，不能声称已修复；#206 因此保持开启，等再次出现时用诊断日志定位，或由用户决定按「未复现」收口。

### 新增待办

| 项目 | 说明 |
| --- | --- |
| 状态目录 ACL 真实验收 | 代码已合入（#24）；需要在真实普通账号上验证 `install --system` 之后登录用户的 UI 能读取 `%ProgramData%\xmesh\<节点>\control.json`，而状态目录其余内容不可读。#16 写入 `control.json` 时的只读授权由 #16 实现，真机行为仍待验证。 |
| 普通账号使用 Windows L2 | 非管理员账号读不了变更日志，已被明确拒绝（T3，#4）；#43 把拒绝提前到运行器启动前，原因进入调用错误、`sys.info.warnings` 和控制通道 `sandbox_unavailable` 告警，验收页已改为普通账户预期被拒。`windows-native` 的 runner 是提权账户，只覆盖提权一侧，未提权账户下托盘与面板的显示待用户真机验收。 |
| winbox 偶发原生测试 | `junction` 已修（T9，#31）；`delayed-delete` 的原始超时根因未证实，见本节的 #206 CI 复核。 |
| 普通账户 L2 验收 | 按 [windows-l2-acceptance.md](validation/windows-l2-acceptance.md) 和 `scripts/accept_windows_l2.py` 在真实标准用户机器上执行（含杀软或 AppLocker、非 NTFS 或网络卷、小时级运行），需用户环境；通过前 L2 开关保持默认关闭。 |
| 偶发 Windows 原生测试 | T10 与 T9 的 CI 里各出现过一次：`windows-l2-joint` 的 `TerminalInterrupt`（powershell 退出时序抖动）和 `Test_WindowsManagedRunnerTerminalKill`（`-race` 下 ThreadSanitizer 内存分配失败，属于 `raceRuntimeStartFailed` 已知类别）。均重跑通过、无证据指向产品逻辑；再出现时保留日志定位。此后又见三例：控制通道的 `Test_ControlPolledEvents`（事件基线竞态，只改测试，#38 已加固）、`Test_WindowsAppContainerWorkspaceExecution/cancel`（生命周期 helper 就绪等待 20 秒超时）和 `Test_WindowsManagedRunnerExecConcurrent`（并发请求中有一个 exit 66）。#40 确认沙箱内带 race 运行时的 helper 可在启动期因 ThreadSanitizer 映射影子内存失败而退出（`failed to allocate ... error code: 487`）。`Test_WindowsManagedRunnerTerminalKill` 有这条日志。`Test_WindowsManagedRunnerExecConcurrent` 使用 `GORACE=log_path` 将诊断重定向到文件，历史日志只保留了 exit 66。修法是让 payload helper 从不带 race 运行时的普通构建运行；#206 的 CI 准备步骤将映像检查纳入门禁。`cancel` 的 20 秒超时是否同因没有单独证实，#40 合入后的 CI 里观察。#41 合入提交的 push CI 里还出现过 `windows-native` 的三个步骤失败，日志没有逐个读，没有证据区分是这个 exit 66 还是别的原因；此后 #43、#44 的 push CI 全绿。另有一例新的：#42 合入提交 `8d6738f` 的 `test (windows-latest)` 里 `internal/control` 的 `Test_CONSEC12_LivePipeDACL` 跑满 2 分钟超时，goroutine 栈卡在 `control.(*Server).Close` → `http.Server.Shutdown` → 命名管道 listener 的 `Close`，同一提交的 `windows-native` 通过。只见一次，疑似 Windows 命名管道 listener 关闭时的挂起；该例已由 #49 查明并修复：go-winio 监听循环会重试“客户端连上又立刻断开”的连接（`ERROR_NO_DATA`），若 Close 请求落在这条路径上，循环会重新等待一个已被消耗的关闭请求，Close 永远不返回；现在监听器包装每 25ms 重发 Close，直到循环真正停止。#49 的 `pipe-close` 作业在裸 go-winio 监听器 3000 轮里复现了 1 次（需第二次 Close 才放行），带保护的监听器 3000 轮 × 3 次全部通过；复现率约 1/3000，所以单次 CI 通过不能证明修复，证据主要是转储和这次复现。同一 PR 还修了两项：`Test_WindowsManagedRunnerTerminalInterrupt/cmd`（ConPTY 把 OSC 标题与光标序列放在 READY 前后，匹配现在允许这些序列，仍拒绝标题里的 READY）和 `Test_CLIControlPair`（错误指纹有 1/256 概率与真指纹同前缀，改为保证不同）。`TerminalInterrupt/powershell` 的退出挂起在管理员 runner 上 240 次真实运行（powershell 与 pwsh 各 120 次）未复现，复现 PR #55 已关闭（诊断代码已在 master：`descendantProcesses()` 与屏幕文本）。之后若再出现，以该诊断为证据；设备上的非管理员运行全部 SKIP，不作为证据。 |
| 控制通道 pair、PAT、ingress 的使用端 | 内核路由（#27）、`xmesh control` 子命令（#36）和面板三页（#25）已合入，口令首尾空白拦截已合入（#37）；#122 将系统托盘图标收敛为表示本机内核连接（正常/离线/版本不匹配），详细健康（排空、需重启、降级）留在提示文本、菜单、紧凑浮层与面板内。代码与自动化测试补齐：Go 端覆盖 LAN mDNS 入口解析/goodbye 清理/多播互发现与 `POST /v2/pair/connect`、配对导入与 `ingress` 角色（含 `tool_surface`、客户端撤销、口令轮转及 `role_disabled` 对照）控制通道端到端测试；UI 端覆盖 LAN 配对导入/发现刷新与实例切换、`ingress` 启用及 `role_disabled` 分支、`restart_required` 状态与菜单/浮层/面板单测及 Electron E2E（对假内核）。**未验证（待真机冒烟）**：多物理机真机 LAN mDNS 互相发现、真实公网 OAuth `ingress` 页面联调、Windows/macOS 桌面托盘图标与菜单外观真机目视检查，以及 #41 之后配对导入「需要重启」图标与状态在真机安装包上的复测。已用旧默认状态目录装好的 SYSTEM 服务要重新 `install --system` 才会改用 `%ProgramData%\xmesh\<节点名>`（#26）。 |
| Windows 进程启动与终端恢复 | P2（`drain --mode kill` 后 `pty.open`）已由 #42 修复，用户在 Windows 上复测通过。P1（商店版 `pwsh` 的应用执行别名）#42 的第一版修复没有过用户复测：回退沿用了失败创建里引用过的 Job，之后每次 `AssignProcessToJobObject` 都被拒，而且 Store 包激活会把后代放进包自己的 Job，关闭 exec 或终端时杀不掉。#47 改为：JOB_LIST 失败后换全新的 Job 再挂起创建、加入、核对、恢复；应用执行别名（`IO_REPARSE_TAG_APPEXECLINK`）不再作为命令启动，`exec.run` 的 `cmd` 和显式指定的 shell 返回 `invalid_args`、`reason: app_execution_alias`，`default_shell: auto` 跳过别名形式的 pwsh，依次试 PATH 上的真实 pwsh、`%ProgramFiles%\PowerShell\7\pwsh.exe`、`powershell`。S7 也在 #47：输出不是合法 UTF-8 时按系统 OEM 代码页转成 UTF-8，合法 UTF-8 不变，原始字节仍在 `output_ref` 背后的文件里。协调线转述的 Windows 真机复测是 17/17 通过（报告在项目共享文件，不在仓库）；还没验证的是：真实安装版 pwsh 7 的后代在关闭终端时是否被一并回收（该机器没有 MSI 安装）。遗留的环境假定（`scripts/smoke_local.py` 写死 pwsh，三个 Windows 测试假定 pwsh 存在或 ping 输出是英文）已由 #51 处理。 |
| 实测后待用户本机复测 | Windows：未安装服务时 `xmesh stop --json`，多网卡机器的 LAN 选网卡，无符号链接权限账户上 `go test ./internal/privdir ./internal/cwd`，未提权账户下 L2 被拒的托盘与面板显示；macOS：Gatekeeper 与 `xattr` 放行、登录项自启、`install` 与 launchd 用户服务、向导最后的安装步骤、通知弹窗。 |
| beta 标签 | 用户已推送 `v0.1.0-beta.1`（指向 `21698d4`），已作为预发布发布：<https://github.com/tzf1003/xmesh/releases/tag/v0.1.0-beta.1>，含 6 个 Go 归档、4 个未签名 UI 安装包和 `SHA256SUMS`（协调线转述）。`release.yml` 的 UI 安装包已由 #53 接入。会话代理仍拒绝推送标签，之后的标签仍需用户推送。 |
| Windows 代码签名与 Apple 开发者证书 | 桌面 UI 正式发布前需要；在此之前 beta 为未签名构建。 |

## 2026-11-16 Agent 委托（delegate）一期

- **契约**（本 PR）：新增 [delegate.md](contracts/delegate.md)，编号 CTR-DLG-01 至 06。同步 [errors.md](contracts/errors.md)（`delegate_saturated`、`delegate_unavailable`）、[config.md](contracts/config.md)、`schemas/config.schema.json`（`agent.delegate` 与 `disabled_tools` 中的五个工具名）、[gateway.md](contracts/gateway.md) 的组列表、[05-tools.md](design/05-tools.md)、[11-decisions.md](design/11-decisions.md) 与 [符合性矩阵](conformance.md) 的阶段 7。
- **实现**（本 PR 第二个提交）：`internal/delegate`（任务管理器、运行器 argv 与输出解析、会话发现与推送式注入，Unix socket 与 Windows 命名管道）、`internal/config/delegate.go`、`internal/role/agent` 的分发、停用与 draining 检查、任务结束审计、`internal/exec/stream.go`（`RunStream`，供委托边运行边读输出），以及保留组名与审计摘要的 schema。
- **验证**（2026-11-16，开发容器）：`go vet ./...` 通过；`go test -race ./...` 39 个包通过，无数据竞争；`GOOS=windows` 与 `GOOS=darwin` 下委托相关包 `go vet` 通过，`GOOS=windows go build ./cmd/xmesh` 通过；`scripts/conformance_check.py` 153/153；`docs/contracts/schemas/check_examples.py` 通过。
- **Codex 运行器冒烟**（2026-11-26，Linux）：修正续聊时 `--sandbox` 的位置。真实 Codex CLI 0.172.0 上的新任务和按 `session_id` 续聊已通过，见 [验证记录](validation/2026-11-26-codex-delegate-runner.md)。
- **未验证**：
  - 向真实运行中的 Claude Code 会话注入：2026-12-02 起由真实 Claude Code 进程的自动测试覆盖（`-p` 模式，见下方 2026-12-02 一节）；交互式 TUI 的忙碌回合排队仍未覆盖。
  - Windows 上的命名管道写入、进程存活判断与进程树终止，以及 macOS 上的进程树终止：只做了交叉编译，未在对应系统上运行。
- **补充单测（#211）**：用内存连接和虚拟时钟覆盖注入写入的 `write_timeout` 与 `write_failed` 两个原因码。
- **契约已补充的两处细节**（见 [delegate.md](contracts/delegate.md)）：`mode: write` 未开启时，在解析 `cwd` 之前即返回 `policy_denied`；`session_id` 续聊限定为同一调用方、同一运行器的任务返回过的值。
- **审查修正**（Devin 审查 `a9ce846` 的发现，已确认并修复）：
  - 命令自行退出后，Unix 启动器形式终止同一进程组中残留的子进程。此前任务已显示 `done`，子进程仍在运行，且 `delegate.cancel` 对已结束的任务无效。`exec.run` 的生命周期不变。
  - 事件文本截断后复制，不再让超长行（单行上限 16 MiB）整段留在内存中。
  - 委托开关在调用读取配置与登记任务之间被关闭时，任务不登记、不启动（`Manager.Generation`，`Request.Gen`）。
  - 错误码契约：`error.schema.json` 补入 `delegate_saturated`、`delegate_unavailable` 及其必填字段；委托的 `policy_denied` 带 `reason`；`not_found` 带 `name`，与 `output_ref` 一致。
- **CodeRabbit 审查修正**（`b8d46c9` 之后的发现，已逐条核对）：`processAlive` 拒绝超出有符号 32 位（Unix）与 DWORD（Windows）范围的 pid；Windows 的 `deliver` 只打开命名管道，普通文件直接拒绝，不再被覆盖；事件预算按每条事件 64 字节的记录开销计，空事件也有上限；最终答复与备用答复各上限 4 MiB，截断时带 `result_truncated`；网关列出 `delegate` 组时等待其他设备的首次目录（`conditionalGroups`），因为该组只在启用了委托的设备上存在；`05-tools.md` 的缺省值说明更正。
- **待决定（安全）**：（1）OAuth 客户端的授权范围：`delegate.*` 现在需要 `exec:<设备>`（或 `exec:*`），与 `exec.run` 同级，`backend:*:*` 不再授权委托工具。（2）`agent.delegate.allow_sessions` 现在缺省为 `false`，只有显式设为 `true` 才注入活会话。两项都已按推荐方案在分支上实现，待用户确认；确认前 PR 不合并，若选择其他方案再调整。

## 2026-11-17 Agent 委托桌面视图（API 2.7）

- **契约**：API 2.7。新增能力 `delegate` 与 `GET /v2/delegate`（[control-delegate.schema.json](contracts/schemas/control-delegate.schema.json)），说明见 [control.md](contracts/control.md) 的「Agent 委托视图」；[delegate.md](contracts/delegate.md) 补一段本机视角的说明。
- **实现**：`internal/delegate/overview.go` 汇总运行器、活会话与各调用方的任务，不含提示词、输出和答复；`internal/role/agent/control.go` 的 `DelegateState` 映射为控制类型；`internal/control/delegate.go` 只在节点有 Agent 角色时声明能力。桌面端「Agent 委托」页位于「运行」组，开关经 `PATCH /v2/config` 写入 `/agent/delegate/enabled`，`allow_write` 与 `allow_sessions` 只读展示。
- **未做**：控制通道取消单个任务；桌面端修改 `allow_write` 与 `allow_sessions`（已在 #213 补齐，见下节）。
- **验证**（2026-11-17，开发容器）：`go vet ./...` 通过；改动包的 `go test -race` 与全量 `go test ./...` 通过；`check_examples.py`、`check_control.py`、`conformance_check.py` 通过；UI 的 `check-types`、`typecheck` 通过，`npm test` 为 669 通过、7 跳过、0 失败；端到端 `panel-delegate.spec.ts` 与 `panel-computer.spec.ts` 共 7 个用例通过。

## 2026-11-27 Agent 委托控制通道取消与桌面端开关（#213，API 2.8）

- **契约**：API 2.8。在 [control-delegate.schema.json](contracts/schemas/control-delegate.schema.json) 与 [control-routes.json](contracts/schemas/control-routes.json) 新增 `POST /v2/delegate/tasks/{task_id}/cancel`（`DelegateTaskCancelResponse`），同步更新 [control.md](contracts/control.md)（含 `weakens_security` 对 `allow_write` / `allow_sessions` 的标记）与 [delegate.md](contracts/delegate.md)，并补充契约正反例与 TS 生成物。
- **实现**：`internal/delegate/task.go` 新增 `Manager.CancelTask`（不按调用方过滤、对已结束任务幂等），`internal/role/agent/control.go` 新增 `Agent.CancelDelegateTask`，`internal/control/delegate.go` 与 `internal/control/server.go` 接入路由与参数/错误码处理，`internal/control/config.go` 将开启 `allow_write` 与 `allow_sessions` 纳入 `weakens_security`。UI 侧同步 IPC/preload/`PanelService`/假内核，在「Agent 委托」页（`ui/src/renderer/pages/Delegate.tsx`）新增单条运行中任务的「取消任务」操作与 `allow_write`、`allow_sessions` 开关，修改前弹出明确风险说明与确认弹窗，确认后经 `PATCH /v2/config` 持久化并即时刷新页面状态。
- **验证**（2026-11-27，本地 Linux 环境）：
  - 契约与生成物：`check_examples.py`、`check_control.py`（132 正例、78 反例）、`scripts/conformance_check.py`（153/153）、`scripts/gen-control-ts/generate.mjs --check` 及 strict `tsc` 通过。
  - Go：`go vet ./...` 通过；`go test -race` 覆盖 `./api/...`、`./internal/delegate/...`、`./internal/role/agent/...`、`./internal/control/...` 均通过（`TMPDIR` 与 `GOTMPDIR` 指向 `/dev/shm` 以绕过本机 `/tmp` 的 `usrquota` 限制及避免 Unix socket 路径超过 `sun_path` 上限）。
  - UI 与端到端：`npm --prefix ui run check-types`、`npm --prefix ui run typecheck` 通过；`npm --prefix ui test`（隔离 `HOME` 与短 `TMPDIR`）669 通过、7 跳过（Windows 专属）、0 失败；`build-web.mjs` 通过；Electron Playwright 端到端 `panel-delegate.spec.ts` 3 个用例通过。
  - **未验证**：Windows 命名管道与 macOS 平台上的端到端运行留待 GitHub Actions CI（`ui` 矩阵及 `go.yml`）验证。

## 2026-11-27 规范化 MCP 工具名去除点号并满足 64 字符限制（#226）

- **目标**：全部暴露给 MCP 客户端的工具名统一满足 `^[a-zA-Z0-9_-]{1,64}$`（`.` 改为 `_`，Gateway `full` 模式设备分隔 `/` 改为 `__`，并限制暴露长度 `<= 48` 字符以预留至少 16 字符的客户端前缀如 `mcp_xmesh_`，超长时带 8 位确定性哈希截断），避免 Antigravity 等客户端整 server 拒绝加载。
- **兼容性**：`tools/list` 仅暴露合法新名称；`tools/call`、`tools_call`、`tools_search`、`agent.authz`、`agent.disabled_tools`、`gateway.pinned_tools` 与 `config.Parse` 对旧点号名称与 `/` 设备前缀保留调用侧/配置侧向后兼容（注意混合新旧节点时建议两端协同升级，或经新 Gateway 聚合与兼容重写）。
- **验证状态**：待本次收尾全量检查与 CI 确认；Antigravity / Orca 真机 OAuth MCP 联调与 Windows/macOS 原生 CI 表现待 PR CI 与联调确认，标为「未验证」。

## 2026-12-02 后端重启后的工具调用先重读设备目录（#249）

- **问题**：`scripts/smoke_backend.py:167` 偶发返回 `unauthorized`（本机 master 连续 200 次中 7 次失败；CI 的 Windows 与 macOS 有记录）。后端崩溃时 Agent 移除工具，Gateway 的设备目录与后端映射（`view.setBackends`）只在 `list_changed` 送达或刷新完成后更新。`backend_acquire` 返回后（CTR-BE-02）立即调用同名工具，若映射尚未更新，`oauth.Allows` 因查不到后端拒绝。
- **实现**：`internal/role/gateway/gateway.go` 的 `view.refreshMissingBackend`，在转发与接收中间件鉴权前调用。仅对非本机主体、非点号写法、非内置工具且设备目录缺该工具名的调用，取消在途读取、重读设备目录并等待完成。映射仍只来自声明 `backend_meta` 的 Agent，#239 的信任边界不变。
- **代价**：只有持有覆盖该设备的后端 scope（设备段为 `*` 或该设备名，后端段任意）的调用方，调用目录中不存在的后端工具名时才多一次 `tools/list` 与 `sys.info` 远端调用；其余调用不读取设备，直接拒绝。已知限制：每次此类调用都重读，无冷却；同设备并发时新调用取消在途读取，持续并发下等待可能延长；`Tools()` 或 `sys.info` 失败后 5 秒内同设备的此类调用不再重读，直接拒绝（沿用刷新退避，未改）。持有同设备其他后端 scope 的调用方也会重读一次（缺失工具属于哪个后端，读完目录才知道），再按真实后端拒绝。
- **验证状态**：`go test -race ./internal/role/gateway/` 通过；回归测试 `Test_BackendToolCallRefreshesCatalogueBeforeRefusing` 在未修复的 `gateway.go` 上失败、修复后 `-count=20 -race` 通过；`Test_MissingBackendToolReadsDeviceOnlyForDeviceScope` 覆盖 scope 预剪枝；本机 smoke 在最终树（含预剪枝）上连续 200 次 0 失败。Windows 与 macOS 未验证，以 CI 为准。

## 2026-11-30 后端 scope 按真实后端名判定，不再从对外工具名反推（#239）

- **问题**：`oauth.Allows` 默认分支用 `Cut(tool, "_")` 取后端名，但对外工具名超长时后端前缀会被截断并附哈希（`FormatExposedName`），完整后端名的 scope 因此失配，也可能和恰好叫截断名的另一个后端串用 scope。
- **实现**：Agent 在每个后端工具的 `_meta["xmesh/backend"]` 记录真实后端名（`mcpmux.WithBackend`，覆盖后端自带的同名键）；Gateway 为每台设备维护「对外工具名 → 后端名」映射（`view.setBackends`，随目录刷新、过期、设备移除同步清理），`view.allowed` 查到真实后端名再交给 `oauth.Allows`。`oauth.Allows` 对下划线写法且后端未解析的工具拒绝（fail closed）；点号旧写法点号前就是后端名，行为不变。
- **顺带修复**：`FormatExposedName` 在「后端名很长、工具名很短」时（如 45 字符后端加 `echo`）会切片越界 panic，现按工具名实际长度取。同时删除 Gateway 里解冲突残留的重复 `Delegated && isDelegateTool` 判断。
- **信任边界**：旧 Agent 会原样透传后端自带的 `_meta`，后端可冒充别的后端名；因此 Agent 在 `sys_info` 里声明 `backend_meta: true`，Gateway 只信任声明了的 Agent 给出的后端名，其余按缺失处理并拒绝，拒绝提示写明需要升级 Agent。新 Agent 对后端工具无条件覆盖 `xmesh/backend`。
- **兼容性**：旧 Agent 不声明 `backend_meta`，经新 Gateway 的 OAuth 受限客户端调用其后端工具会被拒绝，需要升级 Agent（本机 `Local` 主体不受 scope 限制）。
- **验证状态**：`go vet` 与相关包单测通过；真机多节点联调未验证。

## 2026-11-27 委托禁止再委托硬性保证（#214）

- **契约与符合性**：更新 [delegate.md](contracts/delegate.md)（`policy_denied` 新增 `delegate.redelegate_denied`，补齐硬性机制说明、防绕过威胁模型及 L1 残余边界，移除「一期不做」中的遗留条目）与 [conformance.md](conformance.md) 的 `CTR-DLG-06`。
- **实现**：
  - 新增 `internal/delegateguard`：内核级活跃委托进程树追踪、回环 TCP/Unix socket/命名管道对端 PID 识别（Linux `/proc` + `SO_PEERCRED`、macOS `lsof`/`sysctl` + `LOCAL_PEERPID`、Windows Job Object `IsProcessInJob` + `GetNamedPipeClientProcessId` + `GetExtendedTcpTable`），以及 Linux `PR_SET_CHILD_SUBREAPER` 包装入口（`__delegate-reaper`，接入 `cmd/xmesh` 与 `delegatetest`），捕获 `double-fork + setsid` 重挂孙进程并连同 `start-status` 握手与死亡管道一并清理。
  - 接入 `internal/identity`、`internal/exec`、`internal/pty`（含 `pty.transfer` 防跨委托边界移交）、`internal/delegate`、`internal/role/agent`、`internal/role/gateway`（本地 `exec:*` PAT、OAuth 与 `tools.search`/`tools.call` 均拒 `delegate.*`）、`internal/control`（委托进程树访问 `/v2/*` 返回 HTTP 403 `forbidden`）与 `internal/app`。
- **残余边界（如实记录）**：`isolation: L1` 下同用户直连**远端**节点绕过本机入口需由 L2 隔离收口；macOS L1 下极快退出的 `double-fork + setsid` 孙进程存在超越 15ms 树采样的理论竞态窗口（Linux/Windows 不存在，全平台 L2 可封闭）。
- **验证状态**：本机（Linux）完成三平台 `go vet ./...`（linux/windows/darwin）、改动相关的 12 个 Go 包 `go test -race`（760 passed）与 `conformance_check.py`（153/153）；`check_examples.py` 因本机缺少 `rfc3339-validator` 交由 CI 验证，Windows 与 macOS 原生运行时验证交由 GitHub Actions CI。

## 2026-11-27 活会话显式回信与本机预览确认（#215，API 2.9）

- **契约**：在 [delegate.md](contracts/delegate.md) 新增 CTR-DLG-07，同步 [config.md](contracts/config.md)、`schemas/config.schema.json`、`schemas/control-delegate.schema.json`、`schemas/control-routes.json`（API 2.9）、[control.md](contracts/control.md)、[05-tools.md](design/05-tools.md) 与 [符合性矩阵](conformance.md)。明确禁止被动读取本地会话记录；新增 `agent.delegate.allow_session_replies`（默认 `false`）、8 KiB（8192 字节）UTF-8 正文硬上限，以及未预览禁止批准（`preview_required`）、拒绝/超时/过期/热关断立即清空草稿正文与审计脱敏边界。
- **实现**：
  - `internal/config/delegate.go` 新增 `allow_session_replies`（`SessionRepliesAllowed()`）。
  - `internal/delegate/reply.go` 与 `session.go`/`task.go`/`manager.go`/`overview.go` 实现 `delegate.send` 回信任务登记、显式回信草稿提交、待确认队列（上限 64 条）、逐条预览门禁、批准释放至 `delegate.output` 长轮询、拒绝/超时/过期/取消与开关热关断立即清空正文，以及跨调用方 `not_found` 隔离。
  - `internal/control/delegate.go`、`internal/role/agent/control.go` 与 `api/control/v2/delegate.go` 新增 `/v2/delegate/replies` 列表、提交、逐条预览、批准与拒绝端点（API 2.9）。
  - `cmd/xmesh/delegate.go` 与 `cmd/xmesh/control.go` 新增活会话显式回信适配器 `xmesh delegate reply` 与本机预览确认入口 `xmesh control delegate`。
  - `ui/` 同步 TS 控制类型并在「Agent 委托」页新增待确认回信列表、逐条预览正文与批准/拒绝操作。
- **未验证**：真实运行中的 Claude Code 会话通过 `xmesh delegate reply` 回信及 Windows / macOS 真机流程未在本机执行（待真机验证）。
- **验证**（2026-11-27，开发容器）：待合入 `master` 后随 CI 与本地回归记录。

## 2026-11-29 Linux 用户服务开机自启（#235）

- **问题**：`install` 经 `kardianos/service` 生成 systemd 用户单元，库内置模板写死 `WantedBy=multi-user.target`。用户级 systemd 没有该目标，`systemctl --user enable` 后开机或登录都不会拉起内核。
- **实现**：`cmd/xmesh/user_systemd_script.go` 提供自定义单元模板，除安装目标改为 `default.target` 外与库模板一致；`install` 在 Linux 上通过 `SystemdScript` 选项使用它。安装成功且启用自启时，若 `loginctl show-user` 报告未启用 linger，则提示 `loginctl enable-linger <用户>`：没有 linger 时，用户管理器要等用户登录才存在，退出登录后服务也会停止。桌面服务 `xmesh-computer` 仍用自己的模板（`graphical-session.target`），不受影响。
- **验证**（2026-11-29，开发容器）：`cmd/xmesh/user_systemd_script_linux_test.go` 用假的 `systemctl` 走一遍库的真实 `Install`，断言单元落在 `default.target`、命令与工作目录不变、已 `enable --user`；该用例在库不选 systemd 的主机上跳过，GitHub Actions 的 ubuntu 运行器会执行。linger 提示的启用、未启用、`loginctl` 失败与非 Linux 四种情况有单测。
- **已安装的旧单元不会被自动改写**：需卸载后重新 `install`，或手工把单元的 `WantedBy` 改为 `default.target` 后 `systemctl --user daemon-reload` 并重新 `enable`。
- **未验证**：真机重启后的自启效果（需在设备上重装后重启）。

## 2026-11-29 Windows 生产 L2（AppContainer）启动链补齐与文档同步（#207）

- **现状核对**：`agent.policy.windows_appcontainer`（默认关闭 `false`，需重启生效）已在 T1（#7）、T2（#5）、T3（#4）、T9（#31）、T10（#30）中将 `winbox.Runner`、`NewWorkspaceCoordinator`（guard keeper + 内核写入围栏）、启动期 journal 恢复、非提权账户拒绝与 `exec.run` / `exec.RunStream` / `pty.open` 托管执行接入生产启动链；当前 PR 补齐以下细节与文档漂移：
  - `internal/exec/managed.go`（`managed_windows.go` / `managed_other.go`）：在托管 L2 命令解析 `managedCommand` 中补上 Windows Store 应用执行别名检查（`winjob.IsAppExecLink` → `invalid_args` / `app_execution_alias`），与 L1 及 `pty.open` 保持一致（`Test_WindowsManagedExecRefusesAppExecAlias`）。
  - `internal/policy/sandbox.go`：Windows 未安装托管运行器（例如默认关闭 `windows_appcontainer`）时，L2 拒绝仍返回 `policy_denied` / `sandbox.unavailable`，并将 `reason` 更正为明确的 Windows 启用说明，而非沿用 Linux `bubblewrap` 提示（`Test_WindowsL2SandboxUnavailableWithoutRunner`）。
  - `cmd/xmesh/windows_l2_serve_windows_test.go`：新增 `Test_WindowsL2ServeDefaultOffRefusesL2`（默认开关关闭时 `exec.run` 与 `pty.open` 均返回 `sandbox.unavailable` 且不创建 `state/sandbox`）、`Test_WindowsL2ServeExecStdinEnvTimeout`（真实 `serve` 下的 stdin、环境变量传递与超时回收）、`Test_WindowsL2ServePTYDefaultShell`（省略 `shell` 时默认 `auto` shell 的 ConPTY、resize、工作区外拒绝与 `pty.close` 回收）。
  - 文档同步：更新 [08-security.md](design/08-security.md)、本文件实现状态总表、[real-environment-runbook.md](validation/real-environment-runbook.md) 与 [recovery.md](agent/recovery.md)；**默认开关保持关闭，待 `#201` 真机验收通过后放开**。

## 2026-12-02 委托注入的真实 Claude Code 进程测试（#209）

- **测试**：`internal/delegate/claude_code_integration_test.go` 的 `Test_CTRDLG04_InjectsIntoRunningClaudeCodeSession` 启动真实 Claude Code 进程（`-p` 非交互模式），模型端点指向本机 mock Messages API，无需认证。流程：回合 1 挂起期间 `delegate.list` 报告 `status: busy`；`allow_sessions` 为假时 `sessions` 为空、`send` 返回 `policy_denied`（`rule: delegate.sessions_disabled`）；开启后注入，回执为 `delivered`、`tier: push`、`status: busy`；框定文本在回合 1 结束后的请求中出现，且全部请求体中恰好一次；进程退出后会话不再列出。
- **CI**：`.github/workflows/go.yml` 的 `test` 作业在 Linux 上用 npm 安装固定版本 `@anthropic-ai/claude-code@2.1.332`，经 `XMESH_TEST_CLAUDE_CODE_BIN` 传给测试；Windows 与 macOS 上该测试跳过。
- **验证**（本机 Linux，Claude Code 2.1.332）：`go test -race ./internal/delegate/` 通过，固定版本的 npm 安装件连续两次运行均通过。
- **已知限制（未自动化）**：交互式 TUI（非 `-p`）的忙碌回合排队未覆盖；Windows、macOS 上的真实进程注入未运行。Claude Code 的收件协议是其内部接口，升级版本后须重跑该测试。

## 2026-12-02 ingress 授权登录后跳回本机回调（#251）

- **问题**：登录页的 CSP `form-action 'self'` 让浏览器拒绝跟随提交口令后的 302 到 `http://127.0.0.1:<端口>/callback`，页面停在登录页，用户只能手动打开响应头里的 Location。Chromium 控制台记录为 `violates the following Content Security Policy directive: "form-action 'self'"`。此前的 Python 模拟客户端与 Go 测试只校验 302 与 Location，不执行 CSP，因此未暴露。
- **修复**：`internal/oauth/server.go` 的 `loginCSP` 在 `redirect_uri` 为 `http://127.0.0.1`（任意端口）时把回调 origin 追加到 `form-action`；`https` 回调不追加。
- **测试**：`Test_CTROAUTH01_BrowserFollowsCallbackAfterLogin`（`internal/oauth/browser_login_test.go`）用真实 Chromium 走完登录页、口令提交、302 到本机回调、token 交换；未设置 `XMESH_TEST_BROWSER` 时跳过。`Test_CTROAUTH01_LoginCSPAllowsOnlyLoopbackCallback` 与 `Test_CTROAUTH01_LoginRedirectAllowedByCSP` 在任何平台运行。去掉修复后，E2E 失败于同一条 `form-action` 违规。
- **CI**：`.github/workflows/go.yml` 的 `test` 作业在 Linux 上以 `XMESH_TEST_BROWSER=google-chrome` 运行 E2E；其他平台跳过。
- **未验证**：E2E 把 issuer 映射到回环地址。issuer 为公网或局域网地址时，Chrome 的 Private Network Access / Local Network Access 是否额外拦截回环跳转，未在真实部署环境验证。

## 2026-12-03 登录页显示回调域名（#259）

- **问题**：登录页没有说明授权码将发往哪里，外部 `https` 回调（如 claude.ai）的 `form-action` 不放行，用户无从判断回调去向。自动跳转留待回调域名可见后再决定。
- **修复**：`internal/oauth/server.go` 的 `callbackOrigin` 取 `redirect_uri` 的 scheme、host、port，渲染到 `<code id="callback">`。登录页加 `<style>`（`code{overflow-wrap:anywhere}`），CSP 增加 `style-src` 的该段 sha256 hash。`loginCSP` 的 `form-action` 放行范围不变，`https` 回调不追加。
- **测试**：`Test_CTROAUTH01_LoginPageShowsCallbackOrigin`（`internal/oauth/login_page_test.go`）覆盖回环、`https`、端口缺省、IPv6 字面量、长 host 与 HTML 转义，任何平台运行；`Test_CTROAUTH01_CallbackOriginNeedsSchemeAndHost` 直接校验缺 scheme 或 host 时返回空串。`Test_CTROAUTH01_LoginStyleAllowedByCSP` 校验 `<style>` 与 CSP hash 一致。`Test_CTROAUTH01_BrowserFollowsCallbackAfterLogin` 在真实 Chromium 中对外部 `https` 与回环两个登录页各检查一次：`#callback` 文本正确，360px 视口下 `scrollWidth` 不超过 `innerWidth`；设 `XMESH_E2E_SHOT_DIR` 时输出截图。本地验证：清空 `loginStyle` 后 E2E 失败于宽度检查。
- **未验证**：Windows、macOS 上的真实浏览器未运行（本机只有 Linux 的 Chrome）。punycode 域名（`xn--`）按原样显示，未转换为 Unicode。

## 2026-12-03 ref 动作策略拒绝的原因与替代建议（#261）

- **问题**：agent-desktop 1.4.0 起 Windows 上 ref 的 expand 与 scroll_to 仅限有头模式，xmesh 的 ref_act 不传 `--headed`，于是被拒。此前 `ActionResult` 只返回 `error: "policy_denied"`，丢弃了引擎的报错，也无法与密码框的拒绝区分。
- **修复**：`ActionResult` 增加 `reason`、`message`、`suggestion`。引擎的 `POLICY_DENIED` 报 `headed_required`，`message` 原样保留，`suggestion` 指向坐标点击、滚动或键盘路径，不转发引擎自带的建议（它可能推荐 `--headed`）。密码类控件的 set_value 与 type 报 `sensitive_field`，建议由用户自行输入。`POLICY_DENIED` 一律报 failed（未投递），不论 disposition 如何，`computer_act` 的同类拒绝也一样。`--headed` 的使用范围与密码框的拒绝范围均未改动。
- **测试**：`internal/computer/refact_test.go`：两类拒绝的原因、建议与原文；`--headed` 不出现在派发参数中；敏感字段在派发前拒绝，同一元素的点击仍执行；其他失败的分类不变；`POLICY_DENIED` 无 disposition 时仍为 failed；`ActionResult` 字段的线上省略规则；经 Manager 透传到 `action_status`。
- **未验证**：Windows 真机上 1.4.0 对 expand 与 scroll_to 的实际报错与 disposition 未运行。上游文档未给出这两个动作的 disposition，测试分别覆盖无 disposition、`not_delivered` 与 `delivered_unverified` 三种情况。

## 2026-12-07 登录页放行 localhost 回调（#266）

- **问题**：Orca 登录 xmesh MCP 时，授权提交后 302 到 `http://127.0.0.1:<端口>/callback`，Chrome 停在授权页。这与 #251 是同一条 `form-action` 路径。主干已含 #251 修复（#255，2026-12-02 合并），升级前线上 ingress 运行的是 beta.37（2026-11-18 发布，早于 #255 的合并），其登录页 CSP 只有 `form-action 'self'`，与 issue 所报现象一致；已于 2026-12-07 升级到 beta.38。RFC 8252 的 `localhost` 回调在主干上同样被拦：`loopbackOrigin` 只放行 `127.0.0.1`。
- **修复**：`internal/oauth/server.go` 的 `loopbackOrigin` 同时放行 `127.0.0.1` 与 `localhost`（主机名大小写不敏感，origin 由解析后的值重建）；`redirectValid` 对 http 回调改用 `loopbackOrigin` 判定，两处规则一致。`[::1]` 不放行：用真实 Chromium 试过 `http://[::1]:<端口>`、带尾斜杠、不加方括号、展开写法，以及与 `localhost` 混写，`form-action` 中含 IPv6 地址时 302 都不跳转，控制台报 `form-action 'self'`。副作用：http 回环回调的端口为 0 或超过 65535 时，注册与授权现在都返回 `invalid_redirect_uri`（此前注册接受，登录后停在登录页）。`redirect_uri` 的其他校验与其他页面的 CSP 未改动。
- **测试**：`Test_CTROAUTH01_LoginCSPAllowsOnlyLoopbackCallback` 增加 `localhost`、大小写、`[::1]`、端口 0 与注入用例；`Test_CTROAUTH01_RedirectValidLoopbackHosts` 固定合法与非法回调列表；`Test_CTROAUTH01_LocalhostCallbackAuthorize` 走 HTTP：注册 `localhost` 回调后授权页 CSP 为 `form-action 'self' http://localhost:1234`，注册 `[::1]` 与 `localhost.example.com` 回调返回 400，授权时 `[::1]` 返回 400 且不带 CSP。`Test_CTROAUTH01_BrowserFollowsCallbackAfterLogin` 在真实 Chromium 中对 `127.0.0.1` 与 `localhost` 各走一遍登录、302 与 token 交换。去掉 `localhost` 放行后，E2E 失败于 `form-action 'self'` 违规（已验证）。
- **线上核实（2026-12-07）**：`ingress.xs2api.com` 从 beta.37 升级到 beta.38，用离线归档（经 manifest 校验）执行 `install-linux.sh --update`。升级前只等 `Runner.Worker` 归零，未先排空（排空步骤见 `docs/operations.md` 的「发布后升级线上入口」）。核实结果：`xmesh version` 为 beta.38；内核进程的 `/proc/<MainPID>/exe` 指向已安装的二进制，没有 `(deleted)`；内核与面板两个服务为 `active`；`/.well-known/oauth-authorization-server` 返回 200；不带令牌的 `/mcp` 返回 401 并带 `WWW-Authenticate`；登录页对 `127.0.0.1` 回调的 CSP 为 `form-action 'self' http://127.0.0.1:<端口>`；`localhost` 回调用临时客户端核实为 `form-action 'self' http://localhost:<端口>`，核实后已撤销。升级前 beta.37 的登录页 CSP 为 `default-src 'none'; form-action 'self'; frame-ancestors 'none'`。
- **未验证**：线上排空（`xmesh control drain`）与回滚未演练，备份恢复也未验证；核实期间对 `ingress.xs2api.com` 共发出 25 次请求，其中 8 次在 TLS 握手阶段失败（curl 退出码 35 或 HTTP 000），成功返回的请求均与预期一致。内核日志里的 `TLS handshake error` 在升级前已有（2026-12-06 00:00 至 12-07 16:17 约 7300 条，升级后至核实时约 515 条）；失败发生在边缘还是源站未定位，cloudflared 日志未检查。Chrome 有头模式、Windows、macOS 上的浏览器未运行；无头 Chrome 下公网页面跳转到回环地址未被拦，有头模式下 Private/Local Network Access 的行为未验证。`[::1]` 回调不受支持；若要支持，需要非 302 的回调方式（例如 HTML 中跳转），涉及响应契约变更，未实现。

## 2026-12-14 agent-desktop P3：macOS 默认引擎切到 agent-desktop（#288）

- **实现**：`internal/computer/engine.go` 新增 `defaultEngine(goos string) Engine`，macOS 返回 `agent-desktop`，其余平台返回 `native`。`ParseEngine("")`、引擎文件缺失时的 `ReadEngine`、`EngineOptions.Resolve` 的缺省值都使用它。引擎文件中显式写入的选择（包括 `native`）优先于平台默认。未安装、未验收（darwin-x64）或校验失败时仍回退 native，原因写入 `info.engine_status` 与 `info.engine_reason`。
- **未做（P4）**：Windows 与 Linux 仍为 native；`computer-native/` 与 `.github/workflows/computer.yml` 保留。门槛与待业主决定的事项见 #288 的 PR 描述。
- **测试**：`internal/computer/engine_test.go` 覆盖三个平台的默认值与显式覆盖；`TestResolveDefaultsToPlatformEngine` 替代原 `TestResolveDefaultsToNative`。
- **验证**（2026-12-14，开发容器）：`gofmt` 无输出；`go vet ./internal/computer/ ./cmd/xmesh/` 在 linux、`GOOS=darwin GOARCH=arm64` 与 `GOOS=windows` 下通过；`go test ./internal/computer/...` 150 通过；`go test ./cmd/xmesh -run 'Computer|Engine|Desktop'` 21 通过。
- **未验证**：macOS 上 agent-desktop 的实际运行与真机验收（owner 排除真机冒烟；`computer.yml` 的 agent-desktop 作业只跑 ubuntu-24.04 与 windows-latest）；面板权限引导改版（plan 第 7 节 P3）未做；发版包尚未随包分发 agent-desktop（`scripts/package_computer.py` 只打包 native，plan 5.5），因此默认切换在未安装受管副本时只会以 `not_installed` 回退 native。
