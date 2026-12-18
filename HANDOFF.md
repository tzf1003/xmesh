# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

主干基线以 [master 最新提交](https://github.com/tzf1003/xmesh/commits/master/) 为准。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #207 接通 Windows 生产 L2 启动链（目前 `sandbox.unavailable`） | claude | `antigravity/windows-l2-production-chain`（PR #237 已合并，远端分支仍在；前缀与 `执行/claude` 不一致，业主已接受，见 PR #286） | 等用户 | 等用户在 Windows 真机上验收 |
| #205 补完控制通道 pair、PAT、ingress 的使用端 | claude | `antigravity/control-pair-pat-ingress-client`（远端已不存在，内容已在 master） | 等用户 | 等用户真机冒烟（`发版前冒烟`） |
| #299 热禁用与重新启用交错时，过期配置快照撤销较新的桌面会话 | claude | `claude/299-computer-config-generation`，草稿 PR（正文含 Closes #299） | 待评审 | 配置代际与 `Manager.Configure` 丢弃过期快照已提交；`-race -count=50` 结果以 PR 正文为准；等协调者指定交叉评审人；Codex 结论以 PR 当前 head 为准；不合并 |

## 业主决定与看板状态

- 看板已启用 Auto-add，收录范围和状态同步见 [协作规则第 7 节](AGENTS.md#7-看板)。

## 需要用户做的事

- #218 等用户：Windows 安装包签名需要配置 `WIN_CSC_LINK` 和 `WIN_CSC_KEY_PASSWORD`。macOS 两种架构的签名、公证与装订已通过 [beta.38 发布验证](https://github.com/tzf1003/xmesh/actions/runs/47758872070)。
- #205 的多机发现、入口联调和安装包界面待真机验收。其他项目见[开放的发版前冒烟任务](https://github.com/tzf1003/xmesh/issues?q=is%3Aopen+label%3A发版前冒烟)。

## 待办概览

- `状态/待办`：#216 Computer：macOS 非控制台会话第三步（不在后台渲染的应用的回退路径）。
- `状态/待办`：#288 agent-desktop P4（删除 `computer-native/`）。P3 已由 PR #290 合并入 master `e4a2108`；P4 门槛见 PR #290 正文「P4 删除门槛」。

## 需要确认的遗留分支

以下远端分支待确认归属。先执行 `git fetch origin --prune`，再用 `git rev-list --left-right --count origin/master...origin/<分支>` 核对主干和分支各自独有的提交数。分支独有提交数为零表示主干已包含该分支的全部提交。确认前保留原分支及其历史。

- `claude/project-thread-5twmvo`
- `claude/project-thread-mhu1cs`
- `claude/project-thread-6ksusx`
- `claude/project-thread-uynj1g`
- `claude/project-thread-pv94oy`
- `claude/project-thread-v7w6ed`
- `claude/control-panel-polish-j15p5z`
