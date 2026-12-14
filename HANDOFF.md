# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-14，基线 `master` 在 `127fd26`（#284）。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #207 接通 Windows 生产 L2 启动链（目前 `sandbox.unavailable`） | claude | `antigravity/windows-l2-production-chain`（PR #237 已合并，远端分支仍在）。分支名由来：2026-11-29 由 Antigravity 会话创建（#207 评论）；该会话额度耗尽后，Claude 会话按协调者指示沿用此分支接手 PR #237，未另开新分支。前缀与 `执行/claude` 标签不一致，未改分支 | 等用户 | 等用户在 Windows 真机上验收 |
| #205 补完控制通道 pair、PAT、ingress 的使用端 | claude | `antigravity/control-pair-pat-ingress-client`，远端已不存在；内容已由 PR #234 合入 master（见下） | 等用户 | 等用户真机冒烟（`发版前冒烟`） |
| #285 文档审计 2026-12-14 跟进（#284 正文「需要协调者判断」9 项） | claude | `claude/285-docs-audit-followup`，PR #286（已转 Ready） | 待评审 | 交叉评审（ffcac8c）的 5 项阻塞已在新 head 修复（见 PR #286）；等协调者派复审；新 head 的全量 CI 与 Codex 结论；不合并 |

#205 的分支：issue 评论提到的 `antigravity/control-pair-pat-ingress-client` 远端不存在（2026-12-14 `git ls-remote` 核对）。其内容由 PR #234（feat(control,ui): complete LAN pairing/mDNS, ingress, and restart status tests，2026-11-29 合并，merge commit `78f0dd3`）合入 master。已合并的 PR #36（CLI 子命令 pair、pats、ingress，分支 `claude/control-cli-pair-pats-ingress-rsmy4e`，merge commit `4f95718`）与 PR #234 没有共同文件，是两组独立改动。#36 的远端分支 `claude/control-cli-pair-pats-ingress-rsmy4e` 已不存在（2026-12-14 核对：`git ls-remote` 无输出，GitHub API 返回 404），其补丁已在 master（`git cherry` 核对）。

## 需要用户做的事

- 看板 https://github.com/users/tzf1003/projects/1 的自动化需用户核对（2026-12-14 经 GraphQL 核对）：*Auto-add to project* 已开启，但筛选条件未能核对；*Item closed* 与 *Pull request merged* 未开启，因此已关闭的 issue（如 #283）的 Status 仍为空。核对时看板中的 xmesh issue 全部在内；PR 是否被自动收录未验证。设置步骤见 [AGENTS.md](AGENTS.md) 第 7 节。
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
