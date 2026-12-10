# agent-desktop 1.4.1 自动化动作验收记录（linux-x64 与 win32-x64）

状态：**通过（CI 自动验收）**。验收由 CI 作业 `computer / agent-desktop` 自动完成，不做人工或真机验收。`1.4.1` 已加入 `validation.validated_versions`，依据见下方「证据」。本文件最初由 `scripts/agent_desktop_upstream.py` 生成为待验收记录，结论与证据由本 PR 补写。

日期：2026-12-10（CI 运行，UTC）
设备：GitHub Actions 托管的 runner，不是真机。Linux 为 `ubuntu-24.04`，在 Xvfb 与 dbus 会话下运行（`scripts/agent_desktop_fixtures/linux-session.sh`）；Windows 为 `windows-latest`。
测试对象：agent-desktop 1.4.1，即 `internal/computer/adengine/manifest.json` 钉住的版本。钉住版本由 1.4.0 改为 1.4.1（本 PR）。
测试窗口：Linux 为 GTK 夹具 `xmesh-ad-gtk` 与 Electron 夹具 `xmesh-ad-electron`；Windows 为 Notepad、WinForms 夹具 `xmesh-ad-winforms` 与 Electron 夹具 `xmesh-ad-electron`。

## 证据

- CI 运行 [48597401041](https://github.com/tzf1003/xmesh/actions/runs/48597401041)，`workflow_dispatch`（全量），head `5f84c5e6ff3f51e8f3c4d8b5fc42010f715ea726`，即机器人提议的提交。验收作业在该提交上运行，而该提交的 `validated_versions` 为 `["1.0.2", "1.2.0", "1.3.1", "1.4.0"]`，不含 `1.4.1`；`1.4.1` 是在验收通过后才加入的。
- 作业 `computer / agent-desktop (ubuntu-24.04)` 149334086864 与 `computer / agent-desktop (windows-latest)` 149334086757 均通过。
- 产物 `agent-desktop-ubuntu-24.04`（16428258349）与 `agent-desktop-windows-latest`（16429714012）中的 `report.json`：两份的 `ok` 均为 true，`engine.version` 均为 `1.4.1`，平台分别为 `linux-x64` 与 `win32-x64`。
- 同一运行的失败：`test (ubuntu-latest)` 149334086128 与 `test (windows-latest)` 149334086131 只在 `TestEmbeddedManifestMatchesValidationRecord` 失败（`validation record does not name validated version 1.0.2`），`CI result` 149345364262 因此失败。这是生成器缺陷（#278），不是 1.4.1 的验收失败；本 PR 修复了它。
- `report.json` 中出现的 `attempts` 字段均为 1（没有重试）。

## 已验收版本

`validation.validated_versions` 在本次变更前为 `1.0.2`、`1.2.0`、`1.3.1` 与 `1.4.0`。依据：`1.0.2` 为 `docs/validation/2026-12-02-agent-desktop-automated.md`（linux-x64 与 win32-x64 的 CI 自动验收）；`1.2.0` 为 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`（只在 darwin-arm64 上验收）；`1.3.1` 为 `docs/validation/agent-desktop-1.3.1.md`，`1.4.0` 为 `docs/validation/agent-desktop-1.4.0.md`（二者均为 linux-x64 与 win32-x64 的 CI 自动验收）。本文件覆盖 1.4.1。

## 结论

linux-x64 与 win32-x64 上，1.4.1 的动作验收由 CI 自动完成，结果为通过。两个平台的全部步骤（linux-x64 的 GTK 与 Electron 各 8 步；win32-x64 的 Notepad 9 步、WinForms 与 Electron 各 8 步）均通过，没有未通过的步骤。范围限于本记录列出的夹具与动作，没有做真机复测。

验收依赖有头输入：语义动作被拒（`POLICY_DENIED`）时，验收脚本回退到 `focus-window`，再以 `--headed` 重试 `click` 或 `type`；滚轮步骤使用 `mouse-move` 与 `mouse-wheel`，同样以 `--headed` 运行。这些有头调用会在 CI runner 上抢占焦点并移动物理指针。上游 skill 规定智能体不得自行添加 `--headed`（`skill-desktop.md`：「Never add `--headed` on your own」）；本验收是运维者发起的验收程序，对需要焦点或物理输入的步骤显式声明。

- 文字输入：linux-x64 GTK、win32-x64 Notepad、WinForms 与 Electron 的语义 `type` 直接成功（模式 `semantic`）。只有 linux-x64 Electron 走回退：语义 `type` 返回 POLICY_DENIED，经 `focus-window` 后以 `type --headed` 写入（模式 `headed_focus`，trail 为 `type POLICY_DENIED`、`focus-window ok`、`focus POLICY_DENIED`、`type --headed ok`）。五个应用的 `type effect` 或 `read value` 步骤都读回 `agent-desktop`。

## 结果

| 平台 | 夹具 | 步骤数 | 结果 | 文字输入 | 滚轮：起点 → dy=-15 → dy=+15 |
| --- | --- | --- | --- | --- | --- |
| linux-x64 | GTK（`xmesh-ad-gtk`） | 8 | 全部通过 | semantic | 0.0 → 814.3252849784715 → 0.0 |
| linux-x64 | Electron（`xmesh-ad-electron`） | 8 | 全部通过 | headed_focus | 0 → 1800 → 0 |
| win32-x64 | Notepad | 9 | 全部通过 | semantic | 无滚轮步骤 |
| win32-x64 | WinForms（`xmesh-ad-winforms`） | 8 | 全部通过 | semantic | 0 → 30 → 0 |
| win32-x64 | Electron（`xmesh-ad-electron`） | 8 | 全部通过 | semantic | 0 → 1500 → 0 |

- 滚轮定位点（`point_source: scroll_target`）：GTK `[800, 547]`，Linux Electron `[800, 475]`，WinForms `[800, 543]`，Windows Electron `[512, 365]`。
- Notepad：最大化前后窗口面积 398592.0 → 765440.0（maximize effect 通过），读回 value 为 `agent-desktop`。

## 滚轮方向

验收脚本在可滚动夹具上依次发送 `dy=-15` 与 `dy=+15`，读回滚动位置。判定由 `WHEEL_POSITIVE_DY = "up"`（`scripts/agent_desktop_validate.py:42`）与 `wheel_moves_as_documented`（`scripts/agent_desktop_validate.py:320`–`324`）决定：正的 `dy` 必须让视图向上移动，且偏移量发生变化。四个滚动夹具的 `positive_dy_moves_view` 都是 `up`。横向 `delta_x` 未测（验收脚本只发送 `--dy`）。

## 1.4.1 相对 1.4.0 的变化

- 文字输入模式：Notepad 由 `headed_focus` 变为 `semantic`；WinForms 与 Windows Electron 由 `set_value` 变为 `semantic`（1.4.0 中二者都是 `type --headed` 返回 ACTION_FAILED 后改用 `set-value`）。Linux GTK（semantic）与 Linux Electron（headed_focus）不变。原因未查明：它与上游 1.4.1 发布说明中的「Headless typing on Windows」（无头写入原生编辑框并读回校验）相符，但没有对照实验（同一夹具在 1.4.0 与 1.4.1 下各跑一次）证明这一点。
- 滚轮数值：Linux Electron 1380 → 1800，WinForms 45 → 30；GTK、Windows Electron 与最大化数值不变。方向都是 `up`，`dy=+15` 都回到 0。数值跨版本会变；判定只看方向（`wheel_moves_as_documented`），数值本身不判定。
- Notepad 最大化：398592.0 → 765440.0，与 1.4.0 相同。

## 上游变更（命令名级，附发布说明）

- 发布说明：已读 GitHub Release `v1.4.1`（发布时间 2026-12-09T23:20:01Z）。`v1.4.0...v1.4.1` 的比较共 78 个提交、300 个文件改动。发布说明的条目包括：回显式文字输入（`type` 的 `details.typing` 与 `TEXT_DROPPED`）、Wayland 原生输入与窗口/截屏/剪贴板、无头窗口相对点击（`mouse-click --window-id --window-xy`）、Windows 无头文字输入、作用域实例命令（`wait`、`list-surfaces`、`close-app` 的 `--window-id`，`get`/`is` 的 `--timeout-ms`）、macOS 通知中心，以及大量修复。CI 只覆盖其中与文字输入、滚轮、最大化相关的子集，发布说明的其它条目未验证。
- `--help` 命令名：两版各 63 个（逐行统计 `Commands` 块），名字完全一致，新增命令 0 个。1.4.0 记录写的是 68，本次按同一方法无法复现该数字（疑为计数方法不同），以本次的 63 为准。
- `--help` 说明的两处变化：`mouse-click`（新增无头窗口相对点击）与 `open-system-surface`（macOS 通知中心）。映射清单 `internal/computer/agentdesktop_catalog.json` 无需改动：没有新命令，产品仍只用既有的 `mouse-click --headed --xy` 形式。
- 参数级变化（如 `wait --window-id`、`get --timeout-ms`）不在名字级比对范围内。README 相对 1.4.0 只改了第 124 行，新增一句 `--session` 未给出时的会话说明。
- 内置 skill 文档（`skills get desktop`、`skills get platform`）相对 1.4.0 的差异中，影响产品的有：`type`、`set-value` 与 `clear` 的 `write_ignored`（`ACTION_FAILED`，delivery `delivered_unverified`）；回显式分段输入与 `TEXT_DROPPED`；无头 `focus` 与 `focus-window` 的 `POLICY_DENIED`；Qt 组合框的 `pointer_required`；GTK4 列表的 `selection_index_unproven`；`wait` 的 `APP_NOT_FOUND`（作为 `TIMEOUT` 的 `details.last_error.code`）与 `AMBIGUOUS_TARGET`。这些新错误码与行为在产品侧的处理未验证（见已知限制 6）。

## 未映射的上游文件

- 无

## 六个平台的 SHA-256

| 平台 | 二进制 | sha256 | helper | helper sha256 |
| --- | --- | --- | --- | --- |
| darwin-arm64 | `bin/agent-desktop-darwin-arm64` | `be27bc095b059e6214b17eb81f0caac1547ff6a523a805dd6c98117b273696ca` | `bin/agent-desktop-macos-helper-darwin-arm64` | `e140f59473406a56dda02a81921171df4b8b7cd49bb1b983f38e95eeae32d30d` |
| darwin-x64 | `bin/agent-desktop-darwin-x64` | `76649153d05146e70ba6237b1ead598a94a8901b34b4ea5a140cd74d01a10ea8` | `bin/agent-desktop-macos-helper-darwin-x64` | `44179e85d401e902031bc316e0d11711ab7bc7273f4f8e3b63235d73e799c140` |
| linux-arm64 | `bin/agent-desktop-linux-arm64` | `95559a1c18bd18a6b7474e057c90182eef3bc69ab623f21b8642e324751a7f7a` | `bin/agent-desktop-linux-clipboard-owner-linux-arm64` | `b21bcff8474dc74861ce8f66aecbc8c5b6b8b9b7639fa21a2e462fff6ed2df5e` |
| linux-x64 | `bin/agent-desktop-linux-x64` | `61f4dd15c39f6532d4ae3eba46b36d8d98b3c910f9d0343533283697691180fb` | `bin/agent-desktop-linux-clipboard-owner-linux-x64` | `0c4fc0496ecd38701068edc269b4438e64611ca60316f006006b048aa4057da3` |
| win32-arm64 | `bin/agent-desktop-win32-arm64.exe` | `20c929c511868b163767cc45fa8f7ba4a4bcf4ca5b30f0fcb985b304f1959c33` | — | — |
| win32-x64 | `bin/agent-desktop-win32-x64.exe` | `48a53a92809ea506985ae67d3961327474670964899307e0657ca65ae811192c` | — | — |

## 来源

- 上游包：`agent-desktop@1.4.1`
- npm dist-tag `latest`：1.4.1
- 发布时间：2026-12-09T23:22:24.257Z
- tarball：https://registry.npmjs.org/agent-desktop/-/agent-desktop-1.4.1.tgz
- integrity：`sha512-LgqsrBxJlaSb7cFoBL1O5zKJLeCCUJ9h7geFGKCAAAlSKINBwvHy41aZGlTLJiKB2D9igg1T3PbbKt/TPa7Yaw==`（已与 registry 比对）
- 钉住版本：1.4.0 → 1.4.1
- 校验范围：tarball 的 sha512；六个平台的二进制与 helper 逐一比对 `.sha256` 侧车。没有运行 postinstall。本机在隔离环境中（HOME 与 PATH 限定，超时 20 秒）运行了 linux-x64 二进制的 `--help`、`skills get desktop` 与 `skills get platform`，均退出码 0；没有运行 Windows 与 macOS 二进制。CI 实际运行的二进制见「证据」。
- 发布说明：已读（见「上游变更」）；代码差异未逐行审阅。

## 已知限制（未覆盖，不做人工验收）

1. **macOS 未在 CI 中验收**。`.github/workflows/computer.yml` 的 `agent-desktop` 作业只跑 `ubuntu-24.04` 与 `windows-latest`。`darwin-arm64` 在 `validated_platforms` 中，因此 1.4.1 也会在 darwin-arm64 上通过门控，但没有任何 macOS 上 1.4.1 的证据（与 1.4.0 相同）。
2. **Wayland 未测**：CI 在 Xvfb 下以 X11 运行（`linux-session.sh` 取消 `WAYLAND_DISPLAY`）。1.4.1 新增的原生 Wayland 输入、Wayland 窗口与截屏、门户授权均未验证。
3. **横向 `delta_x` 未测**；滚轮只验证了纵向 `dy` 的方向。
4. **滚轮像素数值跨版本与跨运行会变**（Linux Electron 1380 → 1800，WinForms 45 → 30），判定只看方向，数值本身不判定；`dy=+15` 回位数值不稳定的已知情况见 `docs/validation/agent-desktop-1.3.1.md` 的已知限制 5。本次四个滚动夹具的 `dy=+15` 都回到 0。
5. **有头输入**：验收脚本的 `focus-window`、`type` 回退、`mouse-move` 与 `mouse-wheel` 以 `--headed` 运行，会抢占焦点并移动物理指针。这是运维者发起的验收，不是智能体行为。
6. **产品的 ref 动作未在 1.4.1 下验收**：CI 不调用产品的 `computer` 角色。1.4.1 的回显式输入（分段与 `TEXT_DROPPED`）、`write_ignored`、无头 `focus` 与 `select` 的拒绝、`APP_NOT_FOUND`、`AMBIGUOUS_TARGET` 在产品侧的处理未验证；产品影响见 PR 描述。
7. **Windows 文字输入模式变化的原因未查明**（见「1.4.1 相对 1.4.0 的变化」）。
8. **发布说明只读未逐条验证**：本记录只覆盖 CI 的夹具与动作子集；发布说明中的其它修复（包括 Linux 与 macOS 的各项修复）未验证。

## 验收清单

- [x] `computer / agent-desktop` 自动验收通过（ubuntu-24.04、windows-latest），运行 48597401041，见「证据」
- [x] 对照上游变更：README（第 124 行）、`--help` 命令名（新增 0 个）、内置 skill 策略文档与发布说明（v1.4.1）已读；未逐条验证的项见已知限制 8
- [x] 未被 CI 覆盖的项写为已知限制（见上）
- [x] 验收结论与证据补在本文件；`1.4.1` 已加入 `validation.validated_versions`（本 PR）
