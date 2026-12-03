# agent-desktop 1.4.0 自动化动作验收记录（linux-x64 与 win32-x64）

状态：**通过（CI 自动验收）**。验收由 CI 作业 `computer / agent-desktop` 自动完成，不做人工或真机验收。`1.4.0` 已加入 `validation.validated_versions`，依据见下方「证据」。本文件最初由 `scripts/agent_desktop_upstream.py` 生成为待验收记录，结论与证据由本 PR 补写。

日期：2026-12-03（CI 运行）
设备：GitHub Actions 托管的 runner，不是真机。Linux 为 `ubuntu-24.04`，在 Xvfb 与 dbus 会话下运行（`scripts/agent_desktop_fixtures/linux-session.sh`）；Windows 为 `windows-latest`。
测试对象：agent-desktop 1.4.0，即 `internal/computer/adengine/manifest.json` 钉住的版本。钉住版本由 1.3.1 改为 1.4.0（本 PR）。
测试窗口：Linux 为 GTK 夹具 `xmesh-ad-gtk` 与 Electron 夹具 `xmesh-ad-electron`；Windows 为 Notepad、WinForms 夹具 `xmesh-ad-winforms` 与 Electron 夹具 `xmesh-ad-electron`。

## 证据

- CI 运行 [47006778681](https://github.com/tzf1003/xmesh/actions/runs/47006778681)，`workflow_dispatch`（全量），head `dea47bd2f53f05ae40d228b02e4a29d4e8aca1eb`。这是验收脚本、产品按键路径与钉住清单都已就位的提交。在它之后，只新增 `1.4.0` 到 `validation.validated_versions`、本记录、契约文档与 `HANDOFF.md`，没有改动代码；最终 head 的全量运行见 PR 描述。
- 作业 `computer / agent-desktop (ubuntu-24.04)` 143914149543 与 `computer / agent-desktop (windows-latest)` 143914149453 均通过。
- 产物 `agent-desktop-ubuntu-24.04`（15672127369）与 `agent-desktop-windows-latest`（15673455832）中的 `report.json`：两份的 `ok` 均为 true，`engine.version` 均为 `1.4.0`。
- 同一运行的 `CI result`（143921443126）与运行结论均为 success。
- 两份 `report.json` 中的 `attempts` 字段均为 1（没有重试）。

## 已验收版本

`validation.validated_versions` 在本次变更前为 `1.0.2`、`1.2.0` 与 `1.3.1`。依据：`1.0.2` 为 `docs/validation/2026-12-02-agent-desktop-automated.md`（linux-x64 与 win32-x64 的 CI 自动验收）；`1.2.0` 为 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`（只在 darwin-arm64 上验收）；`1.3.1` 为 `docs/validation/agent-desktop-1.3.1.md`（linux-x64 与 win32-x64 的 CI 自动验收）。本文件覆盖 1.4.0。

## 结论

linux-x64 与 win32-x64 上，1.4.0 的动作验收由 CI 自动完成，结果为通过。两个平台的全部步骤（linux-x64 的 GTK 与 Electron 各 8 步；win32-x64 的 Notepad 9 步、WinForms 与 Electron 各 8 步）均通过，没有未通过的步骤。验收运行所在的提交（`dea47bd`）上 `validated_versions` 为 `["1.0.2", "1.2.0", "1.3.1"]`，1.4.0 是在验收通过后才加入的。范围限于本记录列出的夹具与动作，没有做真机复测。

验收依赖有头输入：`focus-window`、`type` 的回退、`mouse-move` 与 `mouse-wheel` 在 CI runner 上以 `--headed` 运行，会抢占焦点并移动物理指针。上游 skill 规定智能体不得自行添加 `--headed`；本验收是运维者发起的验收程序，对需要焦点或物理输入的步骤显式声明。

- 文字输入：Linux GTK 的语义 `type` 直接成功。Linux Electron 与 Windows Notepad 的语义 `type` 返回 POLICY_DENIED，经 `focus-window` 后以 `type --headed` 写入（模式 `headed_focus`）。Windows WinForms 与 Electron 在 `type --headed` 返回 ACTION_FAILED 后改用 `set-value`（模式 `set_value`）。需要回退的四种情况下，`focus <ref>`（尽力而为的步骤）都返回 POLICY_DENIED，不影响结果。五个应用运行中，`type` 之后的读回值都是 `agent-desktop`。

## 结果

| 平台 | 夹具 | 步骤数 | 结果 | 文字输入 | 滚轮：起点 → dy=-15 → dy=+15 |
| --- | --- | --- | --- | --- | --- |
| linux-x64 | GTK（`xmesh-ad-gtk`） | 8 | 全部通过 | semantic | 0.0 → 814.3252849784715 → 0.0 |
| linux-x64 | Electron（`xmesh-ad-electron`） | 8 | 全部通过 | headed_focus | 0 → 1380 → 0 |
| win32-x64 | Notepad | 9 | 全部通过 | headed_focus | 无滚轮步骤 |
| win32-x64 | WinForms（`xmesh-ad-winforms`） | 8 | 全部通过 | set_value | 0 → 45 → 0 |
| win32-x64 | Electron（`xmesh-ad-electron`） | 8 | 全部通过 | set_value | 0 → 1500 → 0 |

- 滚轮定位点（`point_source: scroll_target`）：GTK `[800, 547]`，Linux Electron `[800, 475]`，WinForms `[800, 543]`，Windows Electron `[512, 365]`。
- Notepad：最大化前后窗口面积 398592.0 → 765440.0（maximize effect 通过），读回 value 为 `agent-desktop`。

## 滚轮方向

验收脚本在可滚动夹具上依次发送 `dy=-15` 与 `dy=+15`，读回滚动位置。判定由 `WHEEL_POSITIVE_DY = "up"`（`scripts/agent_desktop_validate.py:42`）决定：正值让偏移量减小，即视图向上。四个滚动夹具的 `positive_dy_moves_view` 都是 `up`。横向 `delta_x` 未测（验收脚本只发送 `--dy`）。

## 1.4.0 相对 1.3.1 的策略变化

来源：`agent-desktop skills get` 输出的内置文档，以及本次 CI 的实际结果。包内没有 CHANGELOG（已核对 tarball 成员列表）。

- `focus-window`：无头时返回 `POLICY_DENIED`（`details.effect: focus_steal`）。1.3.1 无头可用。验收脚本改为对窗口显式加 `--headed`（`c275a8c`）。
- 无 `--app` 与 `--window-id` 的裸 `press`：无头被拒（POLICY_DENIED）。这是 Linux 本地探测的结果（X11，openbox）；同一命令在 1.3.1 下无头可用。Windows 未在本机探测。
- Windows：1.3.1 文档中 `expand` 与 `scroll-to` 都是无头语义。1.4.0 文档改为：打开弹出层（组合框、菜单）的 `expand`，以及作用于 Win32 树视图项的 `scroll-to`，需要 `--headed`（内置文档）。CI 未覆盖这两个动作。
- Linux：文档称弹出层与对话框的打开操作可能因抢焦点而被无头拒绝；无头 `restore`（恢复最小化窗口）与无头 `minimize` 返回 `POLICY_DENIED`（内置文档）。CI 未覆盖。

## 上游变更（命令名级）

- 与 1.3.1 逐一比对 `--help` 输出的命令名：两版各列出 68 个命令，名字完全一致，没有新增命令。映射清单 `internal/computer/agentdesktop_catalog.json` 无需改动，新命令保持未映射、不暴露。
- README 相对 1.3.1 只改了 JSON 信封示例中的 `version`（`"2.6"` → `"2.7"`）。
- 发布说明未读：包内无 CHANGELOG，也未查询 GitHub 发布页。命令的语义与参数只由上面的 CI 子集覆盖。

## 未映射的上游文件

- 无

## 六个平台的 SHA-256

| 平台 | 二进制 | sha256 | helper | helper sha256 |
| --- | --- | --- | --- | --- |
| darwin-arm64 | `bin/agent-desktop-darwin-arm64` | `66bd2ee63fcf7a8dfe489ee001aeb44e6b1b75831412038daa7dfa0011c8ee0b` | `bin/agent-desktop-macos-helper-darwin-arm64` | `e0b0bfdc0d6ed061ffc6566debd5cf8fadb5ab1deed5e6f450fd94698c8eff80` |
| darwin-x64 | `bin/agent-desktop-darwin-x64` | `72778add97bb73854656ff19f8df4640c06d9b60eb998dcb20727c1cd4f76b6a` | `bin/agent-desktop-macos-helper-darwin-x64` | `cd1693591ab41da08a8b9101fd2490ebe3aa992964956f5652316014edcd8301` |
| linux-arm64 | `bin/agent-desktop-linux-arm64` | `6d3a2c5057cdcd16b8e3087f791df7e7d9e58bb0e7f2fcf68d5e0581c9cd9d31` | `bin/agent-desktop-linux-clipboard-owner-linux-arm64` | `e6acd6eef44326edf1ff25032ae1d004a9052cb8d3b155c84a24b47147a5dff3` |
| linux-x64 | `bin/agent-desktop-linux-x64` | `08faed0c1d4fc770c51bacc99fe4190d9ca842e1a0deeee0acdd662e67c81542` | `bin/agent-desktop-linux-clipboard-owner-linux-x64` | `8d8f63fe7f5eb54c2b91cb2f4e1ab18470dbf705a37672c6c851c8f82e140f9b` |
| win32-arm64 | `bin/agent-desktop-win32-arm64.exe` | `c2e8870c4a29e51ce9b631ef122c7c610b742d826a0ede1a099bd4ea0c8f6ccb` | — | — |
| win32-x64 | `bin/agent-desktop-win32-x64.exe` | `0a07be6eb122c0a27e3a21e559fe060feedf78178facb98ea8d55db7d2a9f8ff` | — | — |

## 来源

- 上游包：`agent-desktop@1.4.0`
- npm dist-tag `latest`：1.4.0
- 发布时间：2026-12-01T01:33:07.591Z
- tarball：https://registry.npmjs.org/agent-desktop/-/agent-desktop-1.4.0.tgz
- integrity：`sha512-Etg1Djy8Ii+oSebkFtuGPi4IQpgpuI/KJYffl/un4pMJVo79NqEZ+wIzYudQGHyzUjLfzkSUbl/LSnbQpmYKlg==`（已与 registry 比对）
- 钉住版本：1.3.1 → 1.4.0
- 校验范围：tarball 的 sha512；六个平台的二进制与 helper 逐一比对 `.sha256` 侧车。没有运行任何上游二进制，也没有运行 postinstall。CI 的安装步骤（`agent_desktop_validate.py install`）按钉住的 sha512 与 sha256 校验，且不调用 npm 或 postinstall；CI 实际运行的二进制见「证据」。

## 已知限制（未覆盖，不做人工验收）

1. **macOS 未在 CI 中验收**。`.github/workflows/computer.yml` 的 `agent-desktop` 作业只跑 `ubuntu-24.04` 与 `windows-latest`。`darwin-arm64` 在 `validated_platforms` 中，因此 1.4.0 也会在 darwin-arm64 上通过门控，但没有任何 macOS 上 1.4.0 的证据（与 1.3.1 相同，见 `docs/contracts/agent-desktop-manifest.md` 的门控语义）。
2. **Wayland 未测**：CI 在 Xvfb 下以 X11 运行（`linux-session.sh` 取消 `WAYLAND_DISPLAY`）。
3. **横向 `delta_x` 未测**；滚轮只验证了纵向 `dy` 的方向。
4. **`dy=+15` 的回位数值跨运行不稳定**：见 `docs/validation/agent-desktop-1.3.1.md` 的已知限制 5。本次运行中四个滚动夹具的 `dy=+15` 都回到 0。
5. **有头输入**：验收脚本的 `focus-window`、`type` 回退、`mouse-move` 与 `mouse-wheel` 以 `--headed` 运行，会抢占焦点并移动物理指针。这是运维者发起的验收，不是智能体行为。
6. **产品的 ref 动作未在 1.4.0 下验收**：CI 不调用产品的 `computer` 角色。`expand`、`scroll-to`、`focus`、`type`、`right-click` 与 Linux 的 `scroll` 在 1.4.0 下的行为未验证（Windows 无本机探测）。产品影响见 PR 描述。
7. **发布说明未读**（见「上游变更」）。策略变化来自内置 skill 文档与 Linux 本地探测；Windows 侧只来自内置文档。

## 验收清单

- [x] `computer / agent-desktop` 自动验收通过（ubuntu-24.04、windows-latest），运行 47006778681，见「证据」
- [x] 对照上游变更：README（命令名级）与内置 skill 策略文档；发布说明未读（见已知限制 7）。新命令 0 个，保持未映射、不暴露
- [x] 未被 CI 覆盖的项写为已知限制（见上）
- [x] 验收结论与证据补在本文件；`1.4.0` 已加入 `validation.validated_versions`
