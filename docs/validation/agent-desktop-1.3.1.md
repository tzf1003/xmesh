# agent-desktop 1.3.1 自动化动作验收记录（linux-x64 与 win32-x64）

状态：**通过（CI 自动验收）**。验收由 CI 作业 `computer / agent-desktop` 自动完成，不做人工或真机验收。`1.3.1` 已加入 `validation.validated_versions`，依据见下方「证据」。本文件最初由 `scripts/agent_desktop_upstream.py` 生成为待验收记录，结论与证据由本 PR 补写。

日期：2026-12-02（CI 运行，UTC）
设备：GitHub Actions 托管的 runner，不是真机。Linux 为 `ubuntu-24.04`，在 Xvfb 与 dbus 会话下运行（`scripts/agent_desktop_fixtures/linux-session.sh`）；Windows 为 `windows-latest`。
测试对象：agent-desktop 1.3.1，即 `internal/computer/adengine/manifest.json` 钉住的版本。钉住版本由上游 CI 设为 1.3.1，本 PR 没有改动它。
测试窗口：Linux 为 GTK 夹具 `xmesh-ad-gtk` 与 Electron 夹具 `xmesh-ad-electron`；Windows 为 Notepad、WinForms 夹具 `xmesh-ad-winforms` 与 Electron 夹具 `xmesh-ad-electron`。

## 证据

- CI 运行 [46901582472](https://github.com/tzf1003/xmesh/actions/runs/46901582472)，PR #241，head `59e0f457e32556465f0a09e3503d75d31b2600a0`，事件 `pull_request`。
- 作业 `computer / agent-desktop (ubuntu-24.04)` 143532635333 与 `computer / agent-desktop (windows-latest)` 143532635340 在第一次尝试中通过。同一运行的第二次尝试（重跑）中，对应作业 143544944132 与 143544944503 也通过。
- 产物 `agent-desktop-ubuntu-24.04`（15614624047）与 `agent-desktop-windows-latest`（15616525742）中的 `report.json`：两份的 `ok` 均为 true，`engine.version` 均为 `1.3.1`。
- 同一运行的 `CI result` 在第一次尝试中失败，原因是 `test (macos-latest)` 143532635059 与 `computer / native (macos-15)` 143532635384 两个作业在分配 runner 之前被取消。它们不属于 agent-desktop 验收。

## 已验收版本

`validation.validated_versions` 为 `1.0.2`、`1.2.0` 与 `1.3.1`。`1.0.2` 的依据是 `docs/validation/2026-12-02-agent-desktop-automated.md`（linux-x64 与 win32-x64 的 CI 自动验收）；`1.2.0` 的依据是 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`（只在 darwin-arm64 上验收）。本文件覆盖 1.3.1。

## 结论

linux-x64 与 win32-x64 上，1.3.1 的动作验收由 CI 自动完成，结果为通过。两个平台的全部步骤（linux-x64 16 步，win32-x64 25 步）均通过，没有未通过的步骤。验收运行所在的提交上 `validated_versions` 为 `["1.0.2", "1.2.0"]`，1.3.1 是在验收通过后才加入的。范围限于本记录列出的夹具与动作，没有做真机复测。

- 文字输入：Linux GTK 的 `type` 为语义写入，直接成功。Linux Electron 与 Windows Notepad 的语义 `type` 返回 POLICY_DENIED，经 `focus-window` 后以 `type --headed` 写入（模式 `headed_focus`）。Windows WinForms 与 Electron 在 `type --headed` 返回 ACTION_FAILED 后改用 `set-value`（模式 `set_value`）。四种情况下 type effect 都读回 `agent-desktop`。

## 结果

| 平台 | 夹具 | 步骤数 | 结果 | 文字输入 | 滚轮：起点 → dy=-15 → dy=+15 |
| --- | --- | --- | --- | --- | --- |
| linux-x64 | GTK（`xmesh-ad-gtk`） | 8 | 全部通过 | semantic | 0.0 → 814.3252849784715 → 0.0 |
| linux-x64 | Electron（`xmesh-ad-electron`） | 8 | 全部通过 | headed_focus | 0 → 1740 → 0 |
| win32-x64 | Notepad | 9 | 全部通过 | headed_focus | 无滚轮步骤 |
| win32-x64 | WinForms（`xmesh-ad-winforms`） | 8 | 全部通过 | set_value | 0 → 45 → 0 |
| win32-x64 | Electron（`xmesh-ad-electron`） | 8 | 全部通过 | set_value | 0 → 1500 → 0 |

- 所有快照都在第一次尝试中成功（`attempts: 1`）。
- Notepad：最大化前后窗口面积 398592.0 → 765440.0（maximize effect 通过），读回 value 为 `agent-desktop`。

## 滚轮方向

验收脚本在可滚动夹具上依次发送 `dy=-15` 与 `dy=+15`，读回滚动位置。判定由 `WHEEL_POSITIVE_DY = "up"`（`scripts/agent_desktop_validate.py:42`）决定：正值让偏移量减小，即视图向上。四个夹具的 `positive_dy_moves_view` 都是 `up`。横向 `delta_x` 未测。

## 上游变更（命令名级）

- 与映射清单逐名比对：1.3.1 README 的 Commands 表相对映射清单只新增了 `sandbox`（新分组 Sandboxes），映射清单中的名字都仍在 README 中。`sandbox` 已加入映射清单 `internal/computer/agentdesktop_catalog.json`，但没有映射 tool，因此不暴露，并列在 `computer_info` 的 `unmapped_commands` 中。
- README 说明 `key-down`、`key-up`、`mouse-down`、`mouse-up` 在守护进程能释放按住的键或按钮之前拒绝运行。它们在映射清单中本来就未映射，未变。
- 命令的语义与参数只由上面的 CI 子集覆盖。发布说明未读。

## 来源

- 上游包：`agent-desktop@1.3.1`
- npm dist-tag `latest`：1.3.1
- 发布时间：2026-11-13T21:15:43.979Z
- tarball：https://registry.npmjs.org/agent-desktop/-/agent-desktop-1.3.1.tgz
- integrity：`sha512-5pBKkFkdB/VIAWRfqoA8lYp5/fenfxUHI15Pc4k8Nn2LmLxxo1PkAb0WLypknyOCczuIwuzFp/rZHGGawEV+hw==`（下载的 tarball 复算 sha512 与此相符）
- 钉住版本：1.0.2 → 1.3.1
- 校验范围：tarball 的 sha512；六个平台的二进制与 helper 逐一比对 `.sha256` 侧车。这是上游 CI 生成记录时的校验，生成时没有运行任何上游二进制，也没有运行 postinstall。CI 验收时运行的二进制见「证据」。

## 六个平台的 SHA-256

| 平台 | 二进制 | sha256 | helper | helper sha256 |
| --- | --- | --- | --- | --- |
| darwin-arm64 | `bin/agent-desktop-darwin-arm64` | `9a6b0829736a486da532a9d1ceed1e07192fa8967326c7b27125646adab6baf7` | `bin/agent-desktop-macos-helper-darwin-arm64` | `87348178e546974ee0f96b74dd03410f61f4972cae5eb5fbd36bf04d2cb50a42` |
| darwin-x64 | `bin/agent-desktop-darwin-x64` | `f762f8ed6a14b114f8a50b902205d3ecb6bcf554d8031f67abd7938af88663cb` | `bin/agent-desktop-macos-helper-darwin-x64` | `95eb80c7a18119319e3345a0ab6587c508e5999985cb7f1bdf1fb887553ea072` |
| linux-arm64 | `bin/agent-desktop-linux-arm64` | `60b3898739534bb3106bcd81a2ca0114b76b27b884b30915dbc8755a69802463` | `bin/agent-desktop-linux-clipboard-owner-linux-arm64` | `56b132d7e45891fca7f6b67380b47dd01fdd284bf83c26ae3c2a52d5c83ed89a` |
| linux-x64 | `bin/agent-desktop-linux-x64` | `21cd3a0c28d76a6f5999970b2bd1c11fd843b8b95147832d33e60a1128240452` | `bin/agent-desktop-linux-clipboard-owner-linux-x64` | `e55214da7bc28559fb383331dfa4ad6c7e33178c23aea67597a07d883b45ee60` |
| win32-arm64 | `bin/agent-desktop-win32-arm64.exe` | `d3c93ca08a335b1b3bb1854200e17b639f8c914fabb1f721c8df6814a5cce087` | — | — |
| win32-x64 | `bin/agent-desktop-win32-x64.exe` | `a7ef5e539fb97287a35eb9ed49d3803b4d6bd705bc4106eb28617229f9be679e` | — | — |

## 未映射的上游文件

- 无

## 已知限制（未覆盖，不做人工验收）

1. **macOS 未在 CI 中验收**。`.github/workflows/computer.yml` 的 `agent-desktop` 作业只跑 `ubuntu-24.04` 与 `windows-latest`。macOS 的滚轮方向（未在无反向滚动插件的 Mac 上测，同 1.0.2 记录）、辅助功能与屏幕录制授权、P0 矩阵均未测。
2. **门控会在 darwin-arm64 上放行 1.3.1**：`validated_platforms` 不分版本（见 `docs/contracts/agent-desktop-manifest.md` 门控语义），而它包含 `darwin-arm64`。因此 1.3.1 在 darwin-arm64 上也会通过门控，但没有任何 macOS 上 1.3.1 的证据。这与 1.2.0 在 linux-x64、win32-x64 上的情况相同。
3. **Wayland 未测**：CI 在 Xvfb 下以 X11 运行（`linux-session.sh` 取消 `WAYLAND_DISPLAY`）。
4. **横向 `delta_x` 未测**；滚轮只验证了纵向 `dy` 的方向。
5. **`dy=+15` 的回位数值跨运行不稳定**：1.0.2 记录中已观察到（WinForms 为 0 或 15，Electron 为 0 或 500），原因未查。本次运行中四个夹具的 `dy=+15` 都回到 0。
6. **Notepad 快照超时**：原待验收记录（`72ec930`）列出「确认 Notepad 快照超时是否复现」。本次一次运行中 Notepad 快照第一次即成功（`attempts: 1`）；只有一次运行，不足以判断超时已消失。
7. **命令语义与参数**：只由上面的 CI 子集覆盖；发布说明未读。

## 验收清单

- [x] `computer / agent-desktop` 自动验收通过（ubuntu-24.04、windows-latest），见「证据」
- [x] 对照上游变更（README 命令名级）；新命令 `sandbox` 保持未映射、不暴露
- [x] 未被 CI 覆盖的项写为已知限制（见上）
- [x] 验收结论与证据补在本文件；`1.3.1` 已加入 `validation.validated_versions`
