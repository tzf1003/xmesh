# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-07，基线 `master` 在 `24b3033`（#265）。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #207 接通 Windows 生产 L2 启动链 | claude | `antigravity/windows-l2-production-chain`（远端已有） | 等用户 | 等用户在 Windows 真机上验收；已决定：执行方标签为 `执行/claude`（标签一致），分支 `antigravity/windows-l2-production-chain` 对应已合并的 PR #237，无需改名（本 PR 未改标签或分支） |
| #205 补完控制通道 pair/PAT/ingress 使用端 | claude | 不记录（见下） | 等用户 | 等用户真机冒烟（`发版前冒烟`）；已决定：执行方标签为 `执行/claude`（标签一致），分支不记录（本 PR 未改标签或分支） |
| #210 委托 Windows/macOS 实测 | antigravity | issue 未指定 | 等用户 | 等用户真机实测（`发版前冒烟`） |
| #271 发版 v0.1.0-beta.38 并升级线上 ingress（PR #272） | claude | `claude/beta38-release-docs` | 待评审 | 发版与线上升级已完成并核实（结果见 PR #272 正文）；PR #272 等另一会话交叉评审（AGENTS §4），不合并。 |
| #278 修复 1.4.1 提议 PR 的 adengine 门控（关联 #277） | claude | `claude/agent-desktop-proposal-record` | 待评审 | 草稿 PR #279 已开，记录补全，`1.4.1` 已加入 validated_versions。待办：当前 head 的全量 CI 与 Codex 门禁通过后转 Ready；交叉评审人待 coordinator 或用户指定（AGENTS §4）。不合并；#277 是否关闭待用户决定。 |
| #281 统一 Codex 无法运行豁免与 15 分钟规则（AGENTS.md） | claude | `claude/codex-wait-wording` | 待评审 | 草稿 PR 已开（正文含 `Closes #281`），等另一会话交叉评审（AGENTS §4）。不转 Ready、不合并；Codex 门禁与合并由 coordinator 处理。合并后删除本行。 |

#205 的分支不记录：issue 评论提到的 `antigravity/control-pair-pat-ingress-client` 远端不存在；远端另有 `claude/control-cli-pair-pats-ingress-rsmy4e`、`claude/ui-pair-pat-ingress-pages-hzxswt`，两者与 #205 不对应，保持不记录。执行方标签已决定为 `执行/claude`，标签一致（本 PR 未改标签或分支）。

## 需要用户做的事

- 未开启，待定：开启看板的 *Item closed* 与 *Pull request merged* 两个自动化（本 PR 未改看板设置），目标状态都设为「完成」。看板为 https://github.com/users/tzf1003/projects/1，2026-12-07 核对时两者都未开启。步骤见 [AGENTS.md](AGENTS.md) 第 7 节。
- #218 等用户：Windows 代码签名与 Apple 证书。
- `发版前冒烟` 标签的 issue（#200–#205、#210）需要用户的 Windows、Mac 或其他真机；相关结果不得在 PR 中声称已通过。

## 待办概览

- `状态/待办`：#216。

## 需要确认的遗留分支

`origin` 上有多个 `claude/*` 分支。梳理时没有删除或改动任何分支。下面三个分支在 2026-12-07 仍有独有提交，是否已被 `master` 吸收未逐一核对（计数为 `git rev-list --left-right --count origin/master...origin/<分支>`，左侧为 master 独有，右侧为分支独有）：

- `claude/project-thread-xh88rj`（分支独有 1，master 独有 31）
- `claude/project-thread-6ksusx`（分支独有 9，master 独有 32）
- `claude/project-thread-59hi6m`（分支独有 12，master 独有 35）

确认前不要删除，也不要往这些分支推送。
