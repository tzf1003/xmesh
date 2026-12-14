# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-15，基线 `master` 在 `9f85ff8`（#289）。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #207 接通 Windows 生产 L2 启动链（目前 `sandbox.unavailable`） | claude | `antigravity/windows-l2-production-chain`（PR #237 已合并，远端分支仍在；前缀与 `执行/claude` 不一致，业主已接受，见 PR #286） | 等用户 | 等用户在 Windows 真机上验收 |
| #205 补完控制通道 pair、PAT、ingress 的使用端 | claude | `antigravity/control-pair-pat-ingress-client`（远端已不存在，内容已在 master） | 等用户 | 等用户真机冒烟（`发版前冒烟`） |
| #285 文档审计 2026-12-14 跟进（#284 正文「需要协调者判断」9 项） | claude | `claude/285-docs-audit-followup`，PR #286（已转 Ready） | 待评审 | 等协调者派交叉评审；结论以 PR #286 当前 head 为准；不合并 |
| #288 agent-desktop P3/P4：默认切到 adengine 并删除 computer-native | claude | `claude/agent-desktop-p3`，PR #290（Refs #288，非草稿） | 待评审 | 等另一会话交叉评审 PR #290 |
| #291 `Test_Gate2_TwoMCPClients` 在 macOS 偶发 unknown tool `ida_echo` | claude | 未核实（远端无名称含 291 的分支） | 进行中 | 偶发失败原因未查明；记录于 PR #290（head `2f906b2`）的 CI run 49312604671 第 1 次尝试（见 #291 正文） |

## 业主决定与看板状态

- 业主决定暂不开启看板自动化：*Item closed* 与 *Pull request merged* 保持未开启（目标「完成」）。核对（2026-12-15，GraphQL）：*Auto-add to project* 已开启，但筛选条件无法读取；看板中仅 PR #286，其 item 创建者为用户账号；#289 未入板；Auto-add 对 PR 是否生效未验证。已关闭的 item（如 #283）「状态」为空。设置步骤见 [AGENTS.md](AGENTS.md) 第 7 节。
- #207 分支前缀 `antigravity/` 与 `执行/claude` 不一致：业主已接受，分支不改名。

## 需要用户做的事

- #218 等用户：Windows 代码签名与 Apple 开发者证书。
- `发版前冒烟` 标签仍 open 的 issue 只有 #205，需要用户在真机上执行；真机结果不得在 PR 中声称已通过。

## 待办概览

- `状态/待办`：#216 Computer：macOS 非控制台会话第三步（不在后台渲染的应用的回退路径）。

## 需要确认的遗留分支

`origin` 上以下 `claude/` 分支（2026-12-14 核对）。计数为 `git rev-list --left-right --count origin/master...origin/<分支>`，左侧为 master 独有，右侧为分支独有；分支独有为 0 表示提交已全部被 `master` 包含：

- `claude/project-thread-5twmvo`（684 / 0）
- `claude/project-thread-mhu1cs`（685 / 0）
- `claude/project-thread-6ksusx`（41 / 9）
- `claude/project-thread-uynj1g`（551 / 3）
- `claude/project-thread-pv94oy`（158 / 1）
- `claude/project-thread-v7w6ed`（158 / 1）
- `claude/control-panel-polish-j15p5z`（490 / 0）

`claude/project-thread-xh88rj` 与 `claude/project-thread-59hi6m` 已不在 origin。确认前不要删除，也不要往这些分支推送。
