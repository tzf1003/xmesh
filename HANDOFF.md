# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

主干基线以 [master 最新提交](https://github.com/tzf1003/xmesh/commits/master/) 为准。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #324 控制台浅色监控 Dashboard（`codex/saas`） | claude | `claude/project-thread-qbv3oh` | 待评审 | 等交叉评审和业主确认。合并部署后设备需更新 Agent 才有资源指标，Windows 与 macOS 实机指标未验证 |
| #333 Pi 对话平台第二期：PDF 和设备文件（`codex/saas`） | claude | `claude/project-thread-hhhbzw` | 待评审 | 等交叉评审和方案线程验收。合并部署后设备需更新 Agent 才有文件卡，真实厂商模型和真机未验证 |
| #207 接通 Windows 生产 L2 启动链（目前 `sandbox.unavailable`） | claude | `antigravity/windows-l2-production-chain`（PR #237 已合并，远端分支仍在；前缀与 `执行/claude` 不一致，业主已接受，见 PR #286） | 等用户 | 等用户在 Windows 真机上验收 |
| #205 补完控制通道 pair、PAT、ingress 的使用端 | claude | `antigravity/control-pair-pat-ingress-client`（远端已不存在，内容已在 master） | 等用户 | 等用户真机冒烟（`发版前冒烟`） |

## 业主决定与看板状态

- 看板已启用 Auto-add，收录范围和状态同步见 [协作规则第 7 节](AGENTS.md#7-看板)。

## 需要用户做的事

- #218 等用户：Windows 安装包签名需要配置 `WIN_CSC_LINK` 和 `WIN_CSC_KEY_PASSWORD`。macOS 两种架构的签名、公证与装订已通过 [beta.38 发布验证](https://github.com/tzf1003/xmesh/actions/runs/47758872070)。
- #205 的多机发现、入口联调和安装包界面待真机验收。其他项目见[开放的发版前冒烟任务](https://github.com/tzf1003/xmesh/issues?q=is%3Aopen+label%3A发版前冒烟)。

## 待验收的桌面功能

- #216 需在隔离 macOS 账户中验证 AppKit 和 Electron 遮挡窗口的渲染与回退。
- #288 的 macOS 默认引擎切换已在 #290 合入。移除 `computer-native/` 前的跨平台验收及发版观察要求见 [P4 删除门槛](https://github.com/tzf1003/xmesh/pull/290)。

## 需要确认的遗留分支

以下远端分支待确认归属。先执行 `git fetch origin --prune`，再用 `git rev-list --left-right --count origin/master...origin/<分支>` 核对主干和分支各自独有的提交数。分支独有提交数为零表示主干已包含该分支的全部提交。确认前保留原分支及其历史。

- `claude/project-thread-5twmvo`
- `claude/project-thread-mhu1cs`
- `claude/project-thread-6ksusx`
- `claude/project-thread-uynj1g`
- `claude/project-thread-pv94oy`
- `claude/project-thread-v7w6ed`
- `claude/control-panel-polish-j15p5z`
