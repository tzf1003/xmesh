# agent-desktop 1.4.0 验收记录

状态：**待验收（pending）**。由 `scripts/agent_desktop_upstream.py` 生成。`computer / agent-desktop` 自动验收通过之前，不要把 `1.4.0` 加入 `validation.validated_versions`。

## 来源

- 上游包：`agent-desktop@1.4.0`
- npm dist-tag `latest`：1.4.0
- 发布时间：2026-12-01T01:33:07.591Z
- tarball：https://registry.npmjs.org/agent-desktop/-/agent-desktop-1.4.0.tgz
- integrity：`sha512-Etg1Djy8Ii+oSebkFtuGPi4IQpgpuI/KJYffl/un4pMJVo79NqEZ+wIzYudQGHyzUjLfzkSUbl/LSnbQpmYKlg==`（已与 registry 比对）
- 钉住版本：1.3.1 → 1.4.0
- 校验范围：tarball 的 sha512；六个平台的二进制与 helper 逐一比对 `.sha256` 侧车。没有运行任何上游二进制，也没有运行 postinstall。

## 已验收版本

`validation.validated_versions` 在本次变更前为 `1.0.2`、`1.2.0`、`1.3.1`，各版本的依据如下：

- `1.0.2`：linux-x64 与 win32-x64 的 CI 自动验收，见 `docs/validation/2026-12-02-agent-desktop-automated.md`。
- `1.2.0`：darwin-arm64 上的验收，见 `docs/validation/2026-11-09-agent-desktop-1.2.0.md`。
- `1.3.1`：linux-x64 与 win32-x64 的 CI 自动验收，见 `docs/validation/agent-desktop-1.3.1.md`。

## 六个平台的 SHA-256

| 平台 | 二进制 | sha256 | helper | helper sha256 |
| --- | --- | --- | --- | --- |
| darwin-arm64 | `bin/agent-desktop-darwin-arm64` | `66bd2ee63fcf7a8dfe489ee001aeb44e6b1b75831412038daa7dfa0011c8ee0b` | `bin/agent-desktop-macos-helper-darwin-arm64` | `e0b0bfdc0d6ed061ffc6566debd5cf8fadb5ab1deed5e6f450fd94698c8eff80` |
| darwin-x64 | `bin/agent-desktop-darwin-x64` | `72778add97bb73854656ff19f8df4640c06d9b60eb998dcb20727c1cd4f76b6a` | `bin/agent-desktop-macos-helper-darwin-x64` | `cd1693591ab41da08a8b9101fd2490ebe3aa992964956f5652316014edcd8301` |
| linux-arm64 | `bin/agent-desktop-linux-arm64` | `6d3a2c5057cdcd16b8e3087f791df7e7d9e58bb0e7f2fcf68d5e0581c9cd9d31` | `bin/agent-desktop-linux-clipboard-owner-linux-arm64` | `e6acd6eef44326edf1ff25032ae1d004a9052cb8d3b155c84a24b47147a5dff3` |
| linux-x64 | `bin/agent-desktop-linux-x64` | `08faed0c1d4fc770c51bacc99fe4190d9ca842e1a0deeee0acdd662e67c81542` | `bin/agent-desktop-linux-clipboard-owner-linux-x64` | `8d8f63fe7f5eb54c2b91cb2f4e1ab18470dbf705a37672c6c851c8f82e140f9b` |
| win32-arm64 | `bin/agent-desktop-win32-arm64.exe` | `c2e8870c4a29e51ce9b631ef122c7c610b742d826a0ede1a099bd4ea0c8f6ccb` | — | — |
| win32-x64 | `bin/agent-desktop-win32-x64.exe` | `0a07be6eb122c0a27e3a21e559fe060feedf78178facb98ea8d55db7d2a9f8ff` | — | — |

## 未映射的上游文件

- 无

## 验收清单

- [ ] `computer / agent-desktop` 自动验收通过，记录运行链接（当前 CI 覆盖 Ubuntu 与 Windows）
- [ ] 对照上游变更（README、发布说明）；新命令保持未映射、不暴露
- [ ] 未被 CI 覆盖的项（如 macOS、Wayland）写为已知限制，不做人工验收
- [ ] 验收结论与证据补在本文件；通过后再把版本加入 `validation.validated_versions`
