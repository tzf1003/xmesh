# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-14，基线 `master` 在 `d82d024`（#282）。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #207 接通 Windows 生产 L2 启动链（目前 `sandbox.unavailable`） | claude | `antigravity/windows-l2-production-chain`（PR #237 已合并，远端分支仍在；前缀与 `执行/claude` 标签不一致，未改名，待协调者确认） | 等用户 | 等用户在 Windows 真机上验收 |
| #205 补完控制通道 pair、PAT、ingress 的使用端 | claude | 未记录（见下） | 等用户 | 等用户真机冒烟（`发版前冒烟`） |
| #283 文档审计 2026-12-14 | claude | `claude/docs-audit-2026-12-14`，草稿 PR #284 | 待评审 | 等协调者指定交叉评审人；Codex 对当前 head 的结论；全量 CI 通过后再转 Ready，不合并 |
| #288 agent-desktop P3（macOS 默认切到 agent-desktop） | claude | `claude/agent-desktop-p3`，PR #290（Refs #288） | 待评审 | 交叉评审人待协调者指定；P4（删除 computer-native/）等业主决定，见 PR 描述 |
| #287 coexist_ci.py 的 HOME=/tmp 改为 ~/.cache 下目录 | claude | `claude/coexist-home-cache`，草稿 PR（Closes #287） | 待评审 | 本地两种模式 PASS 且运行目录已清理；等全量 CI（`gh workflow run CI --ref claude/coexist-home-cache`）后转 Ready；交叉评审人待协调者指定；Codex 对当前 head 的结论 |
| #295、#296、#297 后端并发与失败分支（一个 PR） | claude | `claude/fix-295-297-backend-races`，草稿 PR（`gh pr list --head claude/fix-295-297-backend-races`） | 进行中 | 三处修复与回归测试本地已过（含 `-race -count=50`）；待推送、全量 CI（`gh workflow run CI --ref claude/fix-295-297-backend-races`）、Codex 对当前 head 的结论、转 Ready；交叉评审人待协调者指定（AGENTS.md 第 4 节）；与 PR #293 改同一段代码，注意冲突 |

#205 的分支未记录：issue 评论提到的 `antigravity/control-pair-pat-ingress-client` 远端不存在；已合并的 PR #36（分支 `claude/control-cli-pair-pats-ingress-rsmy4e`）与 #205 的关系未核对。

## 需要用户做的事

- 看板的 *Item closed* 与 *Pull request merged* 两个自动化（目标状态都设为「完成」）：2026-12-07 核对时两者都未开启；2026-12-14 无法经 `gh` 读取看板自动化设置，未重新核对。看板为 https://github.com/users/tzf1003/projects/1，设置步骤见 [AGENTS.md](AGENTS.md) 第 7 节。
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
