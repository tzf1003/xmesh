# agent-desktop 1.3.1 验收记录

状态：**待验收（pending）**。由 `scripts/agent_desktop_upstream.py` 生成。验收由 CI 自动完成（`computer / agent-desktop`），不做人工验收。CI 通过后把 `1.3.1` 加入 `validation.validated_versions`，并在本文件写明依据（CI 作业与运行链接）。

## 已验收版本

`validation.validated_versions` 当前为 `1.0.2` 与 `1.2.0`。`1.0.2` 的依据是 `docs/validation/2026-12-02-agent-desktop-automated.md`（linux-x64 与 win32-x64 的 CI 自动验收）；`1.2.0` 的依据是 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`（只在 darwin-arm64 上验收）。本文件只覆盖 1.3.1。

## 来源

- 上游包：`agent-desktop@1.3.1`
- npm dist-tag `latest`：1.3.1
- 发布时间：2026-11-13T21:15:43.979Z
- tarball：https://registry.npmjs.org/agent-desktop/-/agent-desktop-1.3.1.tgz
- integrity：`sha512-5pBKkFkdB/VIAWRfqoA8lYp5/fenfxUHI15Pc4k8Nn2LmLxxo1PkAb0WLypknyOCczuIwuzFp/rZHGGawEV+hw==`（已与 registry 比对）
- 钉住版本：1.0.2 → 1.3.1
- 校验范围：tarball 的 sha512；六个平台的二进制与 helper 逐一比对 `.sha256` 侧车。没有运行任何上游二进制，也没有运行 postinstall。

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

## 验收清单

- [ ] macOS arm64 与 x64：P0 矩阵（snapshot、ref_act、中文输入、拖拽），核对 ref 的 stale 语义
- [ ] macOS：替换二进制后，辅助功能与屏幕录制授权是否需要重新授予
- [ ] Windows：P0 矩阵，确认 Notepad 快照超时是否复现
- [ ] Linux：参数语义与映射清单一致
- [ ] 对照上游变更（README、发布说明）；新命令保持未映射、不暴露
- [ ] 验收结论与证据补在本文件；通过后再把版本加入 `validation.validated_versions`
