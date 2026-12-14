# agent-desktop 1.0.2 自动化动作验收记录（linux-x64 与 win32-x64）

日期：2026-12-02
设备：GitHub Actions 托管的 runner，不是真机。Linux 为 `ubuntu-24.04`，在 Xvfb 与 dbus 会话下运行（`scripts/agent_desktop_fixtures/linux-session.sh`）；Windows 为 `windows-latest`。
测试对象：agent-desktop 1.0.2，即 `internal/computer/adengine/manifest.json` 钉住的版本，未改动。`validation.validated_versions` 同时列出 1.0.2 与 1.2.0；1.2.0 只在 darwin-arm64 上验收（见 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`），本记录不覆盖 1.2.0 在 linux-x64 与 win32-x64 上的行为。
证据：CI 运行 46824229812（PR #245，head 0d53ed9）。Job `computer / agent-desktop (ubuntu-24.04)` 143265405475，`computer / agent-desktop (windows-latest)` 143265405291。产物 `agent-desktop-ubuntu-24.04`、`agent-desktop-windows-latest` 中的 `report.json`，两份报告的 `ok` 均为 true。
测试窗口：Linux 为 GTK 夹具 `xmesh-ad-gtk` 与 Electron 夹具 `xmesh-ad-electron`；Windows 为 Notepad、WinForms 夹具 `xmesh-ad-winforms` 与 Electron 夹具 `xmesh-ad-electron`。所有动作只针对这些窗口。

## 结论

linux-x64 与 win32-x64 上，1.0.2 的动作验收由 CI 自动完成，结果为通过。范围限于本记录列出的夹具与动作，没有做真机复测。

- 滚轮方向已测得：正值 `dy` 使视图向上移动（朝内容开头），两个平台一致。xmesh 契约原先写的「正值向右或向下」对纵向滚轮不成立，已在 `docs/contracts/computer.md` 更正。横向 `delta_x` 未测。
- 文字输入：Linux 的 GTK 为语义写入。Linux 的 Electron 与 Windows 的 Notepad 在语义 `type` 被拒绝（POLICY_DENIED）后，经 `focus-window` 再用 `type --headed` 写入。Windows 的 WinForms 与 Electron 在 `type --headed` 返回 ACTION_FAILED 后改用 `set-value`。四种情况的 type effect 步骤都通过。

## 滚轮方向

验收脚本在可滚动夹具上依次发送 `dy=-15` 与 `dy=+15`，读回滚动位置。判定由 `WHEEL_POSITIVE_DY = "up"`（`scripts/agent_desktop_validate.py:42`）决定：正值让偏移量减小，即视图向上。

| 平台 | 夹具 | 起点 | dy=-15 后 | dy=+15 后 | 运行 |
|---|---|---|---|---|---|
| linux-x64 | GTK | 0.0 | 814.3252849784715 | 0.0 | 46824229812 |
| linux-x64 | Electron | 0 | 1740 | 0 | 46824229812 |
| win32-x64 | WinForms | 0 | 45 | 0 | 46824229812 |
| win32-x64 | WinForms | 0 | 45 | 15 | 46815145258、46822100210 |
| win32-x64 | Electron | 0 | 1500 | 0 | 46824229812、46815145258 |
| win32-x64 | Electron | 0 | 1500 | 500 | 46822100210 |

- 方向在每次运行中都一致：`dy=+15` 后的偏移量比 `dy=-15` 后小，视图向上。
- `dy=+15` 后的具体数值在运行之间不同（WinForms 为 0 或 15，Electron 为 0 或 500）。原因未查。
- Linux 的滚轮数据只来自运行 46824229812。更早的 Linux 运行在 Electron 查找步骤失败（见「安全与环境」），没有完整数据。

## 结果

| 平台 | 夹具 | 步骤 | 方式 | 结果 | 说明 |
|---|---|---|---|---|---|
| linux-x64 | GTK | snapshot、find controls | 观察 | 成功 | 窗口 `xmesh-ad-gtk` |
| linux-x64 | GTK | click、type | 语义 | 成功 | click effect 与 type effect 通过 |
| linux-x64 | GTK | hover、滚轮 | 指针（滚轮需要 `--headed`） | 成功 | 滚轮数值见上 |
| linux-x64 | Electron | snapshot、find controls | 观察 | 成功 | 窗口 `xmesh-ad-electron` |
| linux-x64 | Electron | click | 语义 | 成功 | click effect 通过 |
| linux-x64 | Electron | type | 语义被拒绝，再 `focus-window`、`type --headed` | 成功 | POLICY_DENIED → focus-window ok → focus POLICY_DENIED → type --headed ok；type effect 通过 |
| linux-x64 | Electron | hover、滚轮 | 指针（滚轮需要 `--headed`） | 成功 | 滚轮数值见上 |
| win32-x64 | Notepad | snapshot、find maximize、find editor | 观察 | 成功 | 窗口 `Notepad` |
| win32-x64 | Notepad | click 最大化按钮 | 语义 | 成功 | 窗口面积 398592.0 → 765440.0，maximize effect 通过 |
| win32-x64 | Notepad | type、read value | 同 Linux Electron 的 type 链路 | 成功 | 读回 value 为 `agent-desktop` |
| win32-x64 | WinForms | snapshot、find controls | 观察 | 成功 | 窗口 `xmesh-ad-winforms` |
| win32-x64 | WinForms | click | 语义 | 成功 | click effect 通过 |
| win32-x64 | WinForms | type | `set-value` | 成功 | POLICY_DENIED → focus-window ok → focus POLICY_DENIED → type --headed ACTION_FAILED → set-value ok；type effect 通过 |
| win32-x64 | WinForms | hover、滚轮 | 指针（滚轮需要 `--headed`） | 成功 | 滚轮数值见上 |
| win32-x64 | Electron | snapshot、find controls | 观察 | 成功 | 窗口 `xmesh-ad-electron` |
| win32-x64 | Electron | click | 语义 | 成功 | click effect 通过 |
| win32-x64 | Electron | type | `set-value` | 成功 | 同 WinForms 的链路；type effect 通过 |
| win32-x64 | Electron | hover、滚轮 | 指针（滚轮需要 `--headed`） | 成功 | 滚轮数值见上 |

## 安全与环境

- 所有输入只发给 CI 临时启动的夹具窗口。Linux 在 `xvfb-run` 提供的私有 X 服务上运行，`linux-session.sh` 拒绝 `DISPLAY=:0` 与 `:0.*`。
- Linux 只在 X11 下测试：`linux-session.sh` 取消 `WAYLAND_DISPLAY`，并设置 `XDG_SESSION_TYPE=x11`、`GDK_BACKEND=x11`。Wayland 下未测。
- Linux 的 Electron 夹具需要环境变量 `ACCESSIBILITY_ENABLED=1` 才会出现在窗口列表中。`scripts/agent_desktop_validate.py` 的 `electron_env` 只在 Linux 上设置它。运行 46815145258 与 46822100210 都没有设置这个变量，两次都在 Electron 查找步骤失败；46822100210 的诊断显示列出的窗口为空、应用列表为空，46815145258 当时还没有这项诊断。设置该变量后 CI 通过（46824229812）。为什么这个 CI 环境需要它，上游原因未确认。
- 本记录的数据来自 CI，不是真机。按任务要求没有做真机复测。`发版前冒烟` 标签保留在 #217 上，未改动。

## 未完成

- 1.2.0 未在 linux-x64、win32-x64 上验收。`validated_platforms` 不分版本（见 `docs/contracts/agent-desktop-manifest.md`），所以门控对 1.2.0 在这两个平台上也会放行。这是已知限制。
- 横向 `delta_x` 未测。
- Wayland 下未测。
- `dy=+15` 后的滚动数值在运行之间不稳定，原因未查。方向在所有运行中一致。
- 智能体可见的工具描述仍写「正值向右或向下」：`internal/role/agent/computer.go:161`，`internal/computer/agentdesktop.go:615` 的注释也一样。这与本记录的测量不一致。本次只改了契约，没有改代码，另开 #246 跟踪。**2026-12-14 更正**：#246 已关闭；代码中已不再有「正值向右或向下」的描述。`internal/role/agent/computer.go:161` 的 `delta_y` 现为 "Positive moves the view up toward the start of the content; negative moves it down."；`internal/computer/agentdesktop.go:615` 现为 `}`。以上为 2026-12-02 当时的记录，未改写。
- macOS 的滚轮方向：见 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`，未在无反向滚动插件的 Mac 上测。
- 固定版本仍为 1.0.2。升级固定版本需要另外的 PR。
