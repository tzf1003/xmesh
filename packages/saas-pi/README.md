# SaaS Pi device interface

This package bundles the device-side Pi conversation worker used by
`internal/saaspi`. The authenticated owner management channel carries requests,
replies, tool events and approvals. The device sends prompts and tool results
directly to the selected model endpoint.

## Build and verify

Use Node.js 22.19 or later. Build the bundled worker before release builds of
the Go agent.

```sh
rtk npm --prefix packages/saas-pi ci --ignore-scripts --no-audit --no-fund
rtk npm --prefix packages/saas-pi run build
rtk env XMESH_PI_REQUIRE_BUNDLE=1 go test -mod=readonly -count=1 -race ./internal/saaspi ./internal/saaswire
rtk env XMESH_PI_REQUIRE_BUNDLE=1 go test -mod=readonly -count=1 -race -run '^TestPiDevice' ./internal/saasagent ./internal/hosted
```

The build writes a compressed CommonJS worker to
`internal/saaspi/assets/worker.cjs.gz`, which is embedded in the Go binary.
Each invocation extracts it to the private Pi state directory and removes the
temporary file after use. The worker reads the initial request and subsequent
tool results from standard input. It writes tool requests and reply frames to
standard output. Both directions use newline-delimited JSON.

## Management actions

The agent accepts these actions on the authenticated owner channel. Request
objects reject unknown fields. The command `id` is a 32-character hexadecimal
request identifier and is used by `pi.stop` to identify a running turn.

| Action | Input fields | Successful result |
| --- | --- | --- |
| `pi.public_key` | `{}` | `{ "public_key": "base64-encoded 32 bytes" }` |
| `pi.deploy` | `{ "sealed": "base64-encoded sealed bytes" }` | `{ "profile": profile }` |
| `pi.remove` | `profile_id`, `revision` | `{ "ok": true }` |
| `pi.profiles` | `{}` | `profiles`, optional `device_tools`, `device_files` and `supports_full_access` |
| `pi.presets` | `{}` | `{ "presets": [...] }` |
| `pi.runtime` | `{}` | Node and worker availability fields |
| `pi.discover` or `pi.models` | `profile_id` | `models`, `model_names`, `truncated` |
| `pi.test` | `profile_id`, optional `model` | `ok`, `latency_ms`, `model` |
| `pi.send` | `profile_id`, `text`, optional `model` and `session_id`. Device turns use `device_mode` and `profile_revision`. Only `full` also requires `mode_revision`. | `session_id`, `session`, `text`, optional `calls` |
| `pi.send` regeneration | `profile_id`, `session_id`, `regenerate: true`, optional `model` | Updated text and session with original tool receipts |
| `pi.start` | Same as `pi.send`, including `regenerate` | `turn_id`, `session` as soon as the turn is accepted |
| `pi.watch` | `turn_id`, `after` | Event frames, then `state` and `seq` |
| `pi.approve` | `request_id`, `call_id`, boolean `allow` | `{ "ok": true }` |
| `pi.stop` | `request_id` | `{ "stopped": boolean }` |
| `pi.sessions` | optional `query`, `profile_id`, `offset`, `limit` | `sessions`, `total`, optional `next_offset` |
| `pi.history` | `session_id`, optional `before`, `limit` | `session`, `messages`, `total`, `next_before` |
| `pi.rename` | `session_id`, `title` | `{ "session": summary }` |
| `pi.delete` | `session_id` | `{ "ok": true }` |

For `pi.send`, text chat streams `delta` frames using the command ID.
Tool-enabled turns emit tool events as they happen and hold back text until the
final answer. Setting
`stream: false` suppresses text deltas and keeps tool events active. A final
frame carries the result or error.

A profile has the following public shape. `secret` is accepted only inside the
sealed deployment and is never returned. `has_secret` is a status boolean.

```json
{
  "id": "company-gateway",
  "name": "Company gateway",
  "revision": 12,
  "provider": "custom",
  "protocol": "openai-completions",
  "base_url": "https://models.example/v1",
  "models": ["model-a", "model-b"],
  "default_model": "model-a",
  "model_names": {"model-a": "Model A"},
  "temperature": 0.2,
  "max_tokens": 2048,
  "context_window": 32768,
  "reasoning": "medium",
  "timeout_seconds": 60,
  "stream": true,
  "concurrency": 2,
  "has_secret": true
}
```

Optional profile fields can be omitted. Supported protocol values are
`openai-completions`, `openai-responses`, `anthropic-messages`, and
`google-generative-ai`. Models are limited to 32 entries per profile. The
default model must belong to the assigned model list. Provider and model IDs,
addresses, reasoning settings, sampling settings and limits are validated on
the device.

## Device tools

The owner requests `pi.profiles` through `POST /v1/agent` for the selected
device. The result lists the available `device_tools` and the local
`device_files` grant. The platform consumes the agent's `supports_full_access`
flag. When both sides support a saved execution mode, the platform returns
`device_mode` and an opaque string `mode_revision` to the browser.

- `ask` is the default. The owner reviews the exact arguments and decides
  separately for every call, including reads.
- `full` requires explicit confirmation when enabled. Pi then runs any
  authorized Pi tool automatically until the owner switches back to `ask`.

To change the mode, send `POST /v1/control` with `op: "pi_mode"`, `kind: "pi"`,
the device ID in `id`, a unique `request_id` and the desired `data.device_mode`.
Copy the current revision into `data.mode_revision` unchanged. Read the saved
mode and revision from `item.device_mode` and `item.mode_revision`. The platform
stores the selection per account, device and registration generation. It
persists across messages, new conversations, model changes, browser sessions,
page reloads and restarts. Binding the device again restores `ask`.

Send `pi.send` to `POST /v1/pi/chat` with `input.device_mode` and the selected
profile's `input.profile_revision`. Include `input.mode_revision` only for
`full`. A mode conflict returns `pi_mode_changed`. Fetch `pi.profiles` again
before continuing. Switching back to `ask` blocks stale `full` requests and
any subsequent calls awaiting admission on an active `full` turn. Calls
already admitted may have taken effect. A stale profile revision returns
`revision_conflict` before any provider request.

Both modes use the same permissions. File tools can use device paths when
`device_files` is enabled and otherwise stay within the workspace. Writes
require developer access and a platform write grant. A one-shot `exec_run`
requires developer access, local terminal approval and a platform `pty` grant
for the device. Commands run as the current OS user and can access resources
outside the workspace.

The platform supplies `device_tools` for the selected device and rejects
client-supplied lists. The agent intersects that grant with local policy and
the built-in tools available in the active runtime. Calls run sequentially
in a single device session. A runtime reload invalidates that session.
Before execution the agent waits for a per-call platform admission receipt.
The platform checks device eligibility, scopes, admission and quota. Each
admitted call is metered separately from the conversation turn.

The platform forwards each `pi_tool` frame as a `tool` object in the NDJSON
stream. An `approval` event includes `name`, `call_id`, the default
directory `cwd`, remaining `timeout_ms` and the exact `arguments`. Use a new request ID for `pi.approve` on `/v1/agent` for the
same device. Set `input.request_id` to the original send ID, `input.call_id`
to the pending call ID and `input.allow` to the owner's decision. An expired
or reused decision returns `pi_approval_expired`. A declined call ends in
`denied`. An executed call goes through `running` to `done` or `error`.

Each turn accepts up to eight calls, including declined calls. The agent
truncates serialized tool results above 12 KiB and adds a truncation marker
before sending them to the model. Results can contain file contents or command
output. Approval time counts toward the turn timeout.

For compatibility, the console offers only `ask` on `v0.1.0-saas.29` agents.
If `pi.profiles` omits `device_tools`, the console offers text chat and prompts
the owner to update the agent. Older clients can still omit `device_mode` for
a text-only turn or send `read` for automatic system queries and read-only
file operations within the workspace.

## Deployment and credentials

The Go result of `pi.public_key` has a `[]byte` value. JSON on the management
wire serializes byte slices as base64 strings. The platform obtains each
device's 32-byte receive key with `pi.public_key`, decodes that value,
serializes a complete `PiProfile`, seals it with `saaswire.SealPi`, base64
encodes the resulting `sealed` bytes and sends them using `pi.deploy`. The deployment channel must
already authenticate the platform as the owner of that device.

The device stores the receive private key and provider credential in the
operating system credential service. Profile metadata and conversation history
are held under the tenant-private state directory. Credential values are
segmented into bounded credential-service entries and are not included in
profiles, history, logs or error responses.

Every deployment is a complete assigned snapshot. Equal revisions can update
the authorized model subset and default model when the credential and other
profile settings are unchanged. Credential changes require a higher revision.
Removal records the revision high-water mark and clears local credential
entries. A later deployment can restore the profile at the same revision as a
removal, provided it is not below that high-water mark. The platform must
revoke or rotate the corresponding provider credential to prevent use outside
this device.

`pi.profiles` returns profile IDs, revisions, authorized models, defaults and
non-secret profile settings. It never returns API key material. API responses
are bounded to the management message limit.

## Protocols and model discovery

`base_url` is an API root selected by the platform. The device validates its
scheme, host, path and port, disallows URL user information and query strings,
and rejects HTTP except for loopback endpoints. Provider redirects are not
followed. Local endpoints therefore need to be reachable from the device.

| Protocol | Chat route | Credential header | Model discovery |
| --- | --- | --- | --- |
| `openai-completions` | `POST /chat/completions` | `Authorization: Bearer` | `GET /models` |
| `openai-responses` | `POST /responses` | `Authorization: Bearer` | `GET /models` |
| `anthropic-messages` | `POST /v1/messages` | `x-api-key` | `GET /v1/models` |
| `google-generative-ai` | `POST /v1beta/models/{model}:streamGenerateContent` | `x-goog-api-key` | `GET /v1beta/models` |

The SDK adapter handles each protocol's message, sampling, output-token and
reasoning parameters. Discovery is read-only and paginates supported provider
model-list responses. Discovered IDs are returned to the caller and can be
used only after they are included in a deployed assignment.

Available presets include OpenAI, Anthropic, Gemini, DeepSeek, OpenRouter,
Qwen, Moonshot, xAI, Groq, Mistral, local loopback and custom gateways. A
preset supplies defaults for provider, protocol and address. The platform
selects model IDs and can override the address before sealing a profile.

## Device-owned turns

`pi.profiles` reports `live_turns: true` when the agent supports `pi.start` and
`pi.watch`. The device then owns the turn: it keeps running when the browser
leaves, and any number of watchers can replay it from a sequence number. Text
streams immediately, also in tool-enabled turns. Events stay in memory for
about ten minutes after the turn ends, after which `pi.watch` returns
`pi_turn_gone` and clients read `pi.history`.

Every turn is saved with its state (`ok`, `length`, `stopped`, `failed` or
`interrupted`), an error code and its text and tool blocks in order, including
partial text. A draft written while the turn runs lets a restarted agent keep
it as `interrupted`. Sessions holding such turns are stored as `chat-<id>.json`
so that older agents, which decode `thread-<id>.json` strictly, keep working.

A turn lasts at most 30 minutes, not counting time spent waiting for a
confirmation, which expires after 24 hours. It accepts up to 100 tool calls and
96 KiB of text, past which it ends with `length`. A tool call in a reply cut off
by the output limit is not run. The profile timeout bounds one silent model
request (ten minutes by default). Without a configured concurrency a profile
runs three turns at once, turns waiting for a confirmation not counted, and a
device runs at most 16. Without a configured output limit a turn asks for 4096
tokens, bounded by the context window. Changing the model within one profile
and destination continues the session.

The device asks the platform to admit each tool call over the owner channel and
reports how it ended. Both messages carry names, sizes and timings only.

## Conversations and history

Sessions and complete user/assistant turns are persisted on the device. The
history API returns messages in chronological order and supports backwards
pagination. Session listing supports pagination and case-insensitive full-text
search through titles, model IDs and message text.

With `pi.send`, changing the selected profile, model or destination while
continuing an existing session creates a linked session with `parent_id` and retains the
source session. The send result and assistant history can include `calls`.
Each receipt stores only the tool name and final state. An empty array means
the model used zero tools on a device turn. Receipts are stored separately for
compatibility with older agents. The send result can flag `receipt_error: true`
if the separate record could not be read or written. The assistant's text
may quote tool output. Regeneration runs in text-only mode and replaces the
last answer while preserving its receipts. Rename and delete operate on a
selected session. Existing single-session state is imported as session ID
`legacy` when the Pi catalog is first initialized. Deleting the imported
session also clears the legacy copy so it is not imported again.

The full stored history is retained subject to the per-session 128 MiB safety
limit. Before a request, the device selects the most recent complete turns
that fit the configured context window and output allowance. Input is limited
to 16 KiB. `pi.send` limits assistant output to 32 KiB and commits only complete
turns.
If a turn fails or is interrupted, earlier device operations can still have
taken effect. Check the actual files and command outcomes before retrying.
Continuing a conversation sends the selected history text to the provider.

The agent cancels work on `pi.stop`, request cancellation, profile revocation
and profile changes. A stop accepted before the atomic history commit leaves
the turn uncommitted. Once that commit starts, `pi.stop` reports
`stopped: false`. A same-session request is serialized. For `pi.send`,
per-profile concurrency defaults to one and can be configured up to eight. The agent
allows 80 seconds for the `pi.send` management request and up to 75 seconds for Pi.
The profile can set a shorter timeout in whole seconds.

## Verification boundaries

Tests use temporary state directories, a mocked credential service and local
HTTP test servers to verify model discovery, session migration and management
actions. `TestPiToolRoundTrip` exercises tool calls and result
delivery in both streaming and non-streaming modes for all four protocols.
`TestPiDeviceModes`, `TestPiDeviceSession` and `TestPiDevicePaths` check mode
validation, effective grants and directory boundaries. `TestPiDeviceOwnerChannel`
uses a real test agent to verify file reads, approved and declined writes,
single-use decisions, history and regeneration. `TestPiDeviceModePersistence`
checks the saved mode and revision across registrations. The console checks
are in `internal/hostportal/studio.test.mjs`. Production
deployment, the system credential service and live model providers require
separate verification. The platform remains responsible for encrypted cloud
storage, scheduling and dispatch.
