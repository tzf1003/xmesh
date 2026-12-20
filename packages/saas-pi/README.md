# SaaS Pi device interface

This package bundles the device-side Pi conversation worker used by
`internal/saaspi`. The authenticated owner management channel carries requests
and streamed text. Provider traffic goes directly from the device to the
configured model endpoint.

## Build and verify

Use Node.js 22.19 or later. Build the bundled worker before release builds of
the Go agent.

```sh
rtk npm --prefix packages/saas-pi ci --ignore-scripts --no-audit --no-fund
rtk npm --prefix packages/saas-pi run build
rtk env XMESH_PI_REQUIRE_BUNDLE=1 go test -mod=readonly -count=1 -race ./internal/saaspi ./internal/saaswire
```

The build writes a compressed CommonJS worker to
`internal/saaspi/assets/worker.cjs.gz`, which is embedded in the Go binary.
Each invocation extracts it to the private Pi state directory and removes the
temporary file after use. The worker receives its request through standard
input and returns newline-delimited JSON frames through standard output.

## Management actions

The agent accepts these actions on the authenticated owner channel. Request
objects reject unknown fields. The command `id` is a 32-character hexadecimal
request identifier and is used by `pi.stop` to identify a running `pi.send`.

| Action | Input fields | Successful result |
| --- | --- | --- |
| `pi.public_key` | `{}` | `{ "public_key": "base64-encoded 32 bytes" }` |
| `pi.deploy` | `{ "sealed": "base64-encoded sealed bytes" }` | `{ "profile": profile }` |
| `pi.remove` | `profile_id`, `revision` | `{ "ok": true }` |
| `pi.profiles` | `{}` | `{ "profiles": [profile, ...] }` |
| `pi.presets` | `{}` | `{ "presets": [...] }` |
| `pi.runtime` | `{}` | Node and worker availability fields |
| `pi.discover` or `pi.models` | `profile_id` | `models`, `model_names`, `truncated` |
| `pi.test` | `profile_id`, optional `model` | `ok`, `latency_ms`, `model` |
| `pi.send` | `profile_id`, optional `model`, optional `session_id`, `text` | `session_id`, `session`, `text` |
| `pi.send` regeneration | `profile_id`, `session_id`, `regenerate: true` | New assistant text and updated session |
| `pi.stop` | `request_id` | `{ "stopped": boolean }` |
| `pi.sessions` | optional `query`, `profile_id`, `offset`, `limit` | `sessions`, `total`, optional `next_offset` |
| `pi.history` | `session_id`, optional `before`, `limit` | `session`, `messages`, `total`, `next_before` |
| `pi.rename` | `session_id`, `title` | `{ "session": summary }` |
| `pi.delete` | `session_id` | `{ "ok": true }` |

An active streamed `pi.send` emits `delta` frames using its command ID and ends
with a result frame. A configured `stream: false` suppresses intermediate
deltas. The request remains cancellable while provider output is being read.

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

## Conversations and history

Sessions and complete user/assistant turns are persisted on the device. The
history API returns messages in chronological order and supports backwards
pagination. Session listing supports pagination and case-insensitive full-text
search through titles, model IDs and message text.

Changing the selected profile, model or destination while continuing an
existing session creates a linked session with `parent_id`; the source session
is retained. Regeneration replaces the most recent assistant response in the
same session. Rename and delete operate on a selected session. Existing
single-session state is imported as session ID `legacy` when the Pi catalog is
first initialized. Deleting the imported session also clears the legacy copy
so it is not imported again.

The full stored history is retained subject to the per-session 128 MiB safety
limit. Before a request, the device selects the most recent complete turns
that fit the configured context window and output allowance. Input is limited
to 16 KiB and assistant output to 32 KiB. Failed, cancelled, tool-call,
truncated or over-limit responses are not committed as turns. Text is stored
on the device and is sent to the configured provider when continuing a
conversation.

The agent cancels work on `pi.stop`, request cancellation, profile revocation
and profile changes. A stop accepted before the atomic history commit leaves
the turn uncommitted. Once that commit starts, `pi.stop` reports
`stopped: false`. A same-session request is serialized. Per-profile
concurrency defaults to one and can be configured up to eight. The outer
management request deadline is 80 seconds; profile timeout can be set from one
to 75 seconds.

## Verification boundaries

Tests use temporary state directories, a mocked credential service and local
HTTP test servers. They verify protocol requests, streaming and non-streaming
responses, model discovery, session migration and management actions. These
checks do not establish operation against an installed device runtime, a real
operating-system credential service, a live provider, or a cloud-to-device
deployment path. The platform remains responsible for encrypted cloud storage,
scheduling and dispatch.
