# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-07，基线 `master` 在 `adc4c30`（#263）。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #264 每周文档审计（PR #265） | claude | `claude/weekly-docs-audit-264` | 待评审 | 等协调者对新 head 独立评审（AGENTS §4）；不合并 |
| #207 接通 Windows 生产 L2 启动链 | claude | `antigravity/windows-l2-production-chain`（远端已有） | 等用户 | 等用户在 Windows 真机上验收；待用户决定：执行方标签 `claude` 与分支前缀 `antigravity/` 不一致（本 PR 未改标签或分支） |
| #205 补完控制通道 pair/PAT/ingress 使用端 | claude | 未确认（见下） | 等用户 | 等用户真机冒烟（`发版前冒烟`）；待用户决定：标签与分支不一致，见下（本 PR 未改标签或分支） |
| #210 委托 Windows/macOS 实测 | antigravity | issue 未指定 | 等用户 | 等用户真机实测（`发版前冒烟`） |
| #266 OAuth 授权后 302 到回环回调不跳转（PR #267） | claude | `claude/oauth-loopback-localhost` | 待交叉评审 | 放行 localhost 与 127.0.0.1；`[::1]` 不支持（见 PR），待协调方确认是否保留 #266 开放；线上版本待核实；不合并 |

#205 的分支：issue 评论提到 `antigravity/control-pair-pat-ingress-client`，远端不存在；远端另有 `claude/control-cli-pair-pats-ingress-rsmy4e`、`claude/ui-pair-pat-ingress-pages-hzxswt`，归属未核对。待用户决定：执行方标签为 claude，而评论提示的前缀是 antigravity（本 PR 未改标签或分支）。

## 需要用户做的事

- 待用户决定：开启看板的 *Item closed* 与 *Pull request merged* 两个自动化（本 PR 未改看板设置），目标状态都设为「完成」。看板为 https://github.com/users/tzf1003/projects/1，2026-12-07 核对时两者都未开启。步骤见 [AGENTS.md](AGENTS.md) 第 7 节。
- #218 等用户：Windows 代码签名与 Apple 证书。
- `发版前冒烟` 标签的 issue（#200–#205、#210）需要用户的 Windows、Mac 或其他真机；相关结果不得在 PR 中声称已通过。

## 待办概览

- `状态/待办`：#216。

## 需要确认的遗留分支

`origin` 上共有 102 个 `claude/*` 分支。梳理时没有删除或改动任何分支。下面三个分支在 2026-12-07 仍有独有提交，是否已被 `master` 吸收未逐一核对（计数为 `git rev-list --left-right --count origin/master...origin/<分支>`，左侧为 master 独有，右侧为分支独有）：

- `claude/project-thread-xh88rj`（分支独有 1，master 独有 31）
- `claude/project-thread-6ksusx`（分支独有 9，master 独有 32）
- `claude/project-thread-59hi6m`（分支独有 12，master 独有 35）

确认前不要删除，也不要往这些分支推送。
