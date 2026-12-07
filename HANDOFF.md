# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-07，基线 `master` 在 `24b3033`（#265）。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #266 OAuth 授权提交后回调不跳转（PR #267） | claude | `claude/oauth-loopback-localhost` | 待评审 | PR #267 等另一会话交叉评审（AGENTS §4）；2026-12-07 核对时 GitHub 报 mergeStateStatus 为 DIRTY（无法与 master 干净合并）。 |
| #207 接通 Windows 生产 L2 启动链 | claude | `antigravity/windows-l2-production-chain`（远端已有） | 等用户 | 等用户在 Windows 真机上验收；已决定：执行方标签为 `执行/claude`（标签一致），分支 `antigravity/windows-l2-production-chain` 对应已合并的 PR #237，无需改名（本 PR 未改标签或分支） |
| #205 补完控制通道 pair/PAT/ingress 使用端 | claude | 不记录（见下） | 等用户 | 等用户真机冒烟（`发版前冒烟`）；已决定：执行方标签为 `执行/claude`（标签一致），分支不记录（本 PR 未改标签或分支） |
| #210 委托 Windows/macOS 实测 | antigravity | issue 未指定 | 等用户 | 等用户真机实测（`发版前冒烟`） |
| #266 OAuth 授权后 302 到回环回调不跳转（PR #267） | claude | `claude/oauth-loopback-localhost` | 待交叉评审 | 放行 localhost 与 127.0.0.1；`[::1]` 不支持（见 PR），待协调方确认是否保留 #266 开放；线上版本待核实；不合并 |
| #271 发版 v0.1.0-beta.38 并升级线上 ingress（PR #272） | claude | `claude/beta38-release-docs` | 进行中 | release 已发布（release.yml 47758872070 全绿；资产 25 个与 beta.37 同名；install-linux.sh 与 97021d1 字节一致，checksum 已核对）；线上 ingress 升级等本机 CI Runner.Worker 归零（内核重启会中断 xsec-labs 任务）；升级后核实版本、CSP、/mcp；PR #272 等交叉评审，不合并。 |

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
