# agent-desktop 1.4.1 验收记录

状态：**待验收（pending）**。由 `scripts/agent_desktop_upstream.py` 生成。`computer / agent-desktop` 自动验收通过之前，不要把 `1.4.1` 加入 `validation.validated_versions`。

## 来源

- 上游包：`agent-desktop@1.4.1`
- npm dist-tag `latest`：1.4.1
- 发布时间：2026-12-09T23:22:24.257Z
- tarball：https://registry.npmjs.org/agent-desktop/-/agent-desktop-1.4.1.tgz
- integrity：`sha512-LgqsrBxJlaSb7cFoBL1O5zKJLeCCUJ9h7geFGKCAAAlSKINBwvHy41aZGlTLJiKB2D9igg1T3PbbKt/TPa7Yaw==`（已与 registry 比对）
- 钉住版本：1.4.0 → 1.4.1
- 校验范围：tarball 的 sha512；六个平台的二进制与 helper 逐一比对 `.sha256` 侧车。没有运行任何上游二进制，也没有运行 postinstall。

## 已验收版本

沿用清单中的 `validation.validated_versions`，本提议不增删。

- `1.0.2`
- `1.2.0`
- `1.3.1`
- `1.4.0`

## 六个平台的 SHA-256

| 平台 | 二进制 | sha256 | helper | helper sha256 |
| --- | --- | --- | --- | --- |
| darwin-arm64 | `bin/agent-desktop-darwin-arm64` | `be27bc095b059e6214b17eb81f0caac1547ff6a523a805dd6c98117b273696ca` | `bin/agent-desktop-macos-helper-darwin-arm64` | `e140f59473406a56dda02a81921171df4b8b7cd49bb1b983f38e95eeae32d30d` |
| darwin-x64 | `bin/agent-desktop-darwin-x64` | `76649153d05146e70ba6237b1ead598a94a8901b34b4ea5a140cd74d01a10ea8` | `bin/agent-desktop-macos-helper-darwin-x64` | `44179e85d401e902031bc316e0d11711ab7bc7273f4f8e3b63235d73e799c140` |
| linux-arm64 | `bin/agent-desktop-linux-arm64` | `95559a1c18bd18a6b7474e057c90182eef3bc69ab623f21b8642e324751a7f7a` | `bin/agent-desktop-linux-clipboard-owner-linux-arm64` | `b21bcff8474dc74861ce8f66aecbc8c5b6b8b9b7639fa21a2e462fff6ed2df5e` |
| linux-x64 | `bin/agent-desktop-linux-x64` | `61f4dd15c39f6532d4ae3eba46b36d8d98b3c910f9d0343533283697691180fb` | `bin/agent-desktop-linux-clipboard-owner-linux-x64` | `0c4fc0496ecd38701068edc269b4438e64611ca60316f006006b048aa4057da3` |
| win32-arm64 | `bin/agent-desktop-win32-arm64.exe` | `20c929c511868b163767cc45fa8f7ba4a4bcf4ca5b30f0fcb985b304f1959c33` | — | — |
| win32-x64 | `bin/agent-desktop-win32-x64.exe` | `48a53a92809ea506985ae67d3961327474670964899307e0657ca65ae811192c` | — | — |

## 未映射的上游文件

- 无

## 验收清单

- [ ] `computer / agent-desktop` 自动验收通过，记录运行链接（当前 CI 覆盖 Ubuntu 与 Windows）
- [ ] 对照上游变更（README、发布说明）；新命令保持未映射、不暴露
- [ ] 未被 CI 覆盖的项（如 macOS、Wayland）写为已知限制，不做人工验收
- [ ] 验收结论与证据补在本文件；通过后再把版本加入 `validation.validated_versions`
