# 在飞工作快照（HANDOFF.md）

规则见 [AGENTS.md](AGENTS.md)。本文件只记录**正在进行**的工作，结束后删掉对应行。与 issue 冲突时以 issue 为准。

快照时间：2026-12-16，基线 `master` 在 `9f64661`。

## 在飞

| issue | 执行方 | 分支 | 状态 | 卡在哪 / 下一步 |
| --- | --- | --- | --- | --- |
| #207 接通 Windows 生产 L2 启动链（目前 `sandbox.unavailable`） | claude | `antigravity/windows-l2-production-chain`（PR #237 已合并，远端分支仍在；前缀与 `执行/claude` 不一致，业主已接受，见 PR #286） | 等用户 | 等用户在 Windows 真机上验收 |
| #205 补完控制通道 pair、PAT、ingress 的使用端 | claude | `antigravity/control-pair-pat-ingress-client`（远端已不存在，内容已在 master） | 等用户 | 等用户真机冒烟（`发版前冒烟`） |
| #285 文档审计 2026-12-14 跟进（#284 正文「需要协调者判断」9 项） | claude | `claude/285-docs-audit-followup`，PR #286（已转 Ready） | 待评审 | 等协调者派交叉评审；结论以 PR #286 当前 head 为准；不合并 |
| #292 热禁用的内置工具在工具表同步前返回 unknown tool（竞态） | claude | `claude/fix-292-switched-off-builtin`，PR #294（Closes #292） | 待评审 | 已 rebase 到 master（a9687ed）并已转 Ready；验收、CI 与 Codex 结论以 PR #294 正文和当前 head 为准；交叉评审人待协调者指定 |
| #299 热禁用与重新启用交错时，过期配置快照撤销较新的桌面会话 | claude | `claude/299-computer-config-generation`，草稿 PR（正文含 Closes #299） | 待评审 | 配置代际与 `Manager.Configure` 丢弃过期快照已提交；`-race -count=50` 结果以 PR 正文为准；等协调者指定交叉评审人；Codex 结论以 PR 当前 head 为准；不合并 |
| #295、#296、#297 后端并发与失败分支（一个 PR） | claude | `claude/fix-295-297-backend-races`，PR #298 | 待评审 | 已合并 master `9f64661`，冲突已解决；CI 与 Codex 门禁以 PR #298 当前 head 为准；交叉评审人待协调者指定（AGENTS.md 第 4 节，作者不自评）；全量 CI 未手动触发（见 PR 正文）；合并后删除本行 |

## 业主决定与看板状态

- 业主决定暂不开启看板自动化。

## 需要用户做的事

- #218 等用户：Windows 代码签名与 Apple 开发者证书。
- `发版前冒烟` 标签仍 open 的 issue 只有 #205，需要用户在真机上执行；真机结果不得在 PR 中声称已通过。

## 待办概览

- `状态/待办`：#216 Computer：macOS 非控制台会话第三步（不在后台渲染的应用的回退路径）。
- `状态/待办`：#288 agent-desktop P4（删除 `computer-native/`）。P3 已由 PR #290 合并入 master `e4a2108`；P4 门槛见 PR #290 正文「P4 删除门槛」。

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
