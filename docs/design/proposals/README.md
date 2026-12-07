# 设计提案与笔记

本目录收录开发过程中形成的方案草稿、代码梳理和笔记。它们是**提案与过程记录**，不是规范：以 [`docs/design/`](../) 下的编号方案、[约束](../../constraints/README.md) 和 [契约](../../contracts/README.md) 为准。提案与已落地行为不一致时，以契约和代码为准；文中的提交号、分支名是写作时的基线。

方案落地后即从本目录删除，行为以契约为准（例如 Agent 委托见 [delegate 契约](../../contracts/delegate.md)；删除规则见 [AGENTS.md](../../../AGENTS.md) §8）。

## 方案（`plans/`）

| 文档 | 内容 |
| --- | --- |
| [agent-browser-desktop-integration.html](plans/agent-browser-desktop-integration.html) | 接入 agent-browser 与 agent-desktop 的方案（P0 实测见 [2026-11-01 P0 验证记录](../../validation/2026-11-01-agent-browser-desktop-p0.md)） |

## 笔记（`notes/`）

| 文档 | 内容 |
| --- | --- |
| [cloud-to-mac-auth-chain.md](notes/cloud-to-mac-auth-chain.md) | 云端 Claude → ingress → Mac 的鉴权四道关卡梳理，每条标「代码确认」或「推断」 |

## 参考与原型

| 路径 | 内容 |
| --- | --- |
| [mac-background-session/probe.swift](mac-background-session/probe.swift) | macOS 后台会话输入探针原型（实验代码，不参与构建） |
