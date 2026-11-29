# Installation and setup recovery

The bootstrap emits stable phases: `arguments`, `platform`, `resolve`, `manifest`, `download`, `checksum`, `trust`, `install`, `verify`, `launch`, `complete`. A failure has `ok: false`, the current phase and `next_action`; the process exits nonzero.

| Phase | Check and next action |
| --- | --- |
| platform | Check OS/architecture. Choose amd64 or arm64 manually when automatic detection is insufficient. |
| resolve | Check HTTPS/network and repository access; pin an existing release version or use an extracted offline bundle. |
| manifest | Keep script, manifest and package from one version. Check channel and explicit testing trust consent. |
| download | Retry with the same cache. Incomplete files use `.part`; complete verified packages are reused. |
| checksum | Delete the `.part` file and fetch again. An offline mismatch requires a correct copy from the same release. |
| trust | Read system verification output. Use an accepted signed release or your organization's approved authorization procedure. |
| install | Close xmesh, check user directory permissions and free space, rerun the same version. Windows reports the native installer's exit code. |
| verify | Check the returned CLI location and version. macOS keeps the previous app beside the new app; restore it after quitting the application if needed. |
| launch | Open the installed application manually, then run setup inspect from the returned CLI. |

Setup failures identify a step and next action in their JSON result. Preserve the job ID, inspect status, resolve its reported prerequisite, resume the same job, and verify. Run `xmesh doctor --json` for local diagnostics. Share diagnostic codes and relevant redacted output; keep browser sessions, auth keys and private workspace content local.

By default (`agent.policy.windows_appcontainer: false`), Windows L2 isolation stays disabled in production and refuses exec and PTY with `sandbox.unavailable`; the default stays off pending real-machine standard-user acceptance (`#201`). When `agent.policy.windows_appcontainer` is explicitly enabled and the node runs as an elevated Administrator or LocalSystem service, L2 exec and ConPTY use the AppContainer runner (non-elevated accounts still fail closed with `sandbox.unavailable`). See the release's real-environment validation runbook and [Windows L2 acceptance](../validation/windows-l2-acceptance.md) for platform acceptance.
