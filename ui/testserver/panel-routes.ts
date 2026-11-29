import { createHash, randomBytes } from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";
import { parse } from "yaml";
import type {
  AuditEvent,
  AuditResponse,
  Backend,
  ConfigChange,
  ConfigDiagnostic,
  ConfigPutResponse,
  ConfigResponse,
  GatewayAddress,
  GatewayInfo,
  GatewayUpdateResponse,
  IngressClient,
  PairConnectRequest,
  PairDiscoveredDevice,
  PairDocument,
  PairPasswordState,
  PatInfo,
  PatList,
  PatSecret,
  SessionsResponse,
  ComputerState,
  DelegateReplyDetail,
  DelegateReplyState,
  DelegateReplySummary,
  DelegateState,
  DelegateTaskCancelResponse,
} from "../src/shared/control";
import type { ConfigReloadResponse } from "../src/shared/ipc";
import { isAccessEntry, isGatewayHost, isListen, listenPort, listenScope } from "../src/shared/gateway";
import { CiFake } from "./ci-routes";
import { PreferredFake, type FakeCloudflare } from "./preferred-ip";
import { fixture } from "./fixtures";

// The panel's data routes for the fake kernel: config, PATs, ingress, pairing,
// audit and sessions. State lives in memory; the shapes come from the contract
// fixtures. The behaviour that tests rely on is deliberately simple:
//
//   - config content containing "BROKEN" fails validation (422 config_invalid);
//   - content containing "allow_dangerous: true" produces a diff entry with weakens_security;
//   - PUT /v2/config without If-Match answers 428, with a stale one 412 + current_etag;
//   - PATCH /v2/config applies JSON Pointer edits to the parsed document (arrays are
//     replaced whole, missing maps are created, a scalar on the path is 409), all or
//     nothing, then writes the document back as JSON text (JSON is valid YAML). Comments
//     are not kept by the fake; the real kernel keeps them.
//   - PATs keep their token in a file under `tokenDir`, like the kernel's 0600 files: create,
//     rotate and delete rewrite or remove it, and nothing else ever returns the token body;
//   - PUT /v2/gateway validates the reach settings; the addresses follow from listen and access;
//   - PATCH and DELETE /v2/backends/{name}/env keep environment variables write-only, like the kernel's
//     private file: nothing the fake serves ever carries a value, only `envValues` (a test hook) reads one.
//     Loader and shell hijack names (LD_*, XMESH_* ...) answer 400 invalid_args with reason env_denied.

/** Addresses the fake reports for a LAN and a tailnet, so the panel has something to list. */
export const FAKE_LAN_IP = "192.168.1.20";
export const FAKE_TAILNET_IP = "100.101.102.103";
export const FAKE_TAILNET_NAME = "win-dev-01.tail1234.ts.net";

/** The reach settings the gateway answers with (what `gateway.listen`, `access` and `hosts` say). */
export interface GatewayReach {
  listen: string;
  access: string[];
  hosts: string[];
}

/** Names the kernel refuses for a backend whatever the operator says (the fake's copy of the hijack list). */
const HIJACK_ENV = /^(SSH_AUTH_SOCK|TS_AUTHKEY|TAILSCALE_.*|XMESH_.*|LD_.*|DYLD_.*|BASH_ENV|ENV|ZDOTDIR|PYTHONPATH|NODE_OPTIONS)$/i;
const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/;
const BACKEND_NAME = /^[A-Za-z0-9][A-Za-z0-9-]{0,62}$/;
const ENV_MAX_VARS = 64;
const ENV_MAX_VALUE_BYTES = 8192;

export interface RouteResult {
  status: number;
  body?: unknown;
  /** Extra response headers (the config `ETag`). */
  headers?: Record<string, string>;
}

const iso = (): string => new Date().toISOString();
const ok = (body: unknown, status = 200, headers?: Record<string, string>): RouteResult => ({ status, body, ...(headers && { headers }) });
const err = (status: number, error: string, message: string, extra: object = {}): RouteResult => ({ status, body: { error, message, ...extra } });

export function etagOf(content: string): string {
  return `sha256-${createHash("sha256").update(content, "utf8").digest("hex")}`;
}

/** The PAT files the kernel keeps: one token per file, with a trailing newline like a hand-edited file. */
function writeTokenFile(file: string, token: string): void {
  const tmp = `${file}.tmp`;
  fs.writeFileSync(tmp, `${token}\n`, { mode: 0o600 });
  fs.renameSync(tmp, file);
}

export class PanelData {
  readonly preferred = new PreferredFake();
  private cloudflare(): FakeCloudflare {
    try { return ((parse(this.diskContent) as { mesh?: { cloudflare?: FakeCloudflare } } | null)?.mesh?.cloudflare ?? {}); } catch { return {}; }
  }
  computer: ComputerState = { enabled: true, paused: false, info: { protocol_version: 1, available: true, state: "ready", desktop_id: "desktop", desktop_epoch: "epoch", layout_version: "layout", capabilities: ["screenshot", "pointer", "keyboard", "text"], displays: [{ id: "main", name: "Main display", x: 0, y: 0, width: 1920, height: 1080, scale: 1, rotation: 0 }] }, sessions: [] };
  sessions: SessionsResponse = fixture("SessionsResponse.busy");
  /** The delegation view (API 2.7/2.8/2.9). Its toggles follow the configuration on disk; tasks can be cancelled via POST, and replies can be previewed/approved/rejected. */
  delegate: DelegateState = fixture("DelegateState.active");
  delegateReplies: DelegateReplyDetail[] = [fixture("DelegateReplyDetail.pending")];
  private delegateState(): DelegateState {
    let enabled = false;
    let allow_write = this.delegate.allow_write;
    let allow_sessions = this.delegate.allow_sessions;
    let allow_session_replies = this.delegate.allow_session_replies;
    try {
      const cfg = (parse(this.diskContent) as { agent?: { delegate?: { enabled?: unknown; allow_write?: unknown; allow_sessions?: unknown; allow_session_replies?: unknown } } } | null)?.agent?.delegate;
      enabled = cfg?.enabled === true;
      if (typeof cfg?.allow_write === "boolean") allow_write = cfg.allow_write;
      if (typeof cfg?.allow_sessions === "boolean") allow_sessions = cfg.allow_sessions;
      if (typeof cfg?.allow_session_replies === "boolean") allow_session_replies = cfg.allow_session_replies;
    } catch {
      enabled = false;
    }
    const running = this.delegate.tasks.filter((t) => t.state === "running").length;
    const pending_replies = this.delegateReplies.filter((r) => r.state === "pending").length;
    const sessions = allow_sessions ? this.delegate.sessions : [];
    return { ...this.delegate, enabled, allow_write, allow_sessions, allow_session_replies, running, pending_replies, sessions };
  }
  private replySummary(d: DelegateReplyDetail): DelegateReplySummary {
    const out: DelegateReplySummary = {
      reply_id: d.reply_id,
      task_id: d.task_id,
      message_id: d.message_id,
      session_id: d.session_id,
      caller: d.caller,
      state: d.state,
      bytes: d.bytes,
      previewed: d.previewed,
      created_at: d.created_at,
      expires_at: d.expires_at,
    };
    if (d.decided_at !== undefined) out.decided_at = d.decided_at;
    return out;
  }
  private delegateReplyRoute(method: string, p: string, query: URLSearchParams, body: unknown): RouteResult {
    if (p === "/v2/delegate/replies" && method === "GET") {
      const state = query.get("state");
      if (state !== null && !["pending", "approved", "rejected", "expired", "cancelled"].includes(state)) {
        return err(400, "invalid_args", "无效的 state", { field: "state" });
      }
      const replies = this.delegateReplies
        .filter((r) => state === null || r.state === (state as DelegateReplyState))
        .map((r) => this.replySummary(r));
      return ok({ replies });
    }
    if (p === "/v2/delegate/replies" && method === "POST") {
      const req = body as { message_id?: unknown; session_id?: unknown; body?: unknown } | null;
      if (typeof req?.message_id !== "string" || !/^[0-9a-f]{32}$/.test(req.message_id)) {
        return err(400, "invalid_args", "无效的 message_id", { field: "message_id" });
      }
      if (typeof req?.body !== "string" || Buffer.byteLength(req.body, "utf8") === 0 || Buffer.byteLength(req.body, "utf8") > 8192) {
        return err(400, "invalid_args", "无效的回信正文", { field: "body" });
      }
      const now = new Date().toISOString().replace(/(\.\d{3})\d*Z$/, "$1Z");
      const entry: DelegateReplyDetail = {
        reply_id: `r-${randomBytes(16).toString("hex")}`,
        task_id: `sr-${randomBytes(16).toString("hex")}`,
        message_id: req.message_id,
        session_id: typeof req.session_id === "string" && req.session_id !== "" ? req.session_id : "3f1c9a2e-6b7d-4e8f-9a0b-1c2d3e4f5a6b",
        caller: "node-abc/s7f",
        state: "pending",
        bytes: Buffer.byteLength(req.body, "utf8"),
        previewed: false,
        body: req.body,
        body_sha256: createHash("sha256").update(req.body, "utf8").digest("hex"),
        created_at: now,
        expires_at: now,
      };
      this.delegateReplies.unshift(entry);
      return ok(this.replySummary(entry), 201);
    }
    const detail = /^\/v2\/delegate\/replies\/([^/]+)$/.exec(p);
    if (detail && method === "GET") {
      const d = this.delegateReplies.find((r) => r.reply_id === decodeURIComponent(detail[1]!));
      if (!d) return err(404, "not_found", "回信草稿不存在");
      if (d.state === "pending") d.previewed = true;
      return ok({ ...d, body: d.state === "pending" ? d.body : undefined });
    }
    const action = /^\/v2\/delegate\/replies\/([^/]+)\/(approve|reject)$/.exec(p);
    if (action && method === "POST") {
      const id = decodeURIComponent(action[1]!);
      const op = action[2]!;
      const d = this.delegateReplies.find((r) => r.reply_id === id);
      if (!d) return err(404, "not_found", "回信草稿不存在");
      if (d.state !== "pending") return err(409, "conflict", "回信已处理", { reason: `reply_${d.state}` });
      if (op === "approve") {
        if (!d.previewed) return err(409, "conflict", "需先预览正文", { reason: "preview_required" });
        const sha = (body as { body_sha256?: unknown } | null)?.body_sha256;
        if (typeof sha === "string" && sha !== "" && sha !== d.body_sha256) {
          return err(409, "conflict", "摘要不一致", { reason: "body_mismatch" });
        }
        d.state = "approved";
      } else {
        d.state = "rejected";
      }
      delete d.body;
      d.decided_at = new Date().toISOString().replace(/(\.\d{3})\d*Z$/, "$1Z");
      return ok(this.replySummary(d));
    }
    return err(404, "not_found", "未找到接口");
  }
  private diskContent: string;
  /** Settings the kernel has taken a change to but not yet restarted for, as config pointers. */
  restartPaths: string[] = [];
  /** Valid settings the kernel could not put into effect, as the reload reports them (control API 1.5). */
  applyErrors: { section: string; message: string }[] = [];
  private effectiveEtag: string;
  /** The parsed document `GET /v2/config` returns. PATCH edits it; a PUT adopts it only when the text is JSON. */
  private model: Record<string, unknown>;
  pats: PatInfo[];
  gateway: GatewayReach;
  clients: IngressClient[] = fixture<{ clients: IngressClient[] }>("IngressClientsResponse.two").clients;
  issuer: string | null = "https://win-dev-01.tail1234.ts.net";
  localPair: PairDocument = fixture<{ pair: PairDocument }>("PairExportResponse.ok").pair;
  imported: { name: string; tags: string[] }[] = [];
  /** Offers other devices made this node; accepting or rejecting removes one. Summaries only, like the kernel's. */
  offers: { id: string; kind: "cloudflare" | "tailnet"; from_id: string; from_name: string; received_at: string; expires_at: string; cloudflare?: { hostname: string; peer_hostname: string }; tailnet?: { control_url?: string } }[] = [];
  acceptedOffers: string[] = [];
  /** This node's connection password, as far as the panel can tell: the fake keeps only the state. */
  pairPassword: PairPasswordState = { set: false, updated_at: null, failed_attempts: 0, locked_until: null };
  /** Unpaired devices the fake sees on the LAN. Connecting to one removes it from the list. */
  discovered: PairDiscoveredDevice[] = fixture<{ devices: PairDiscoveredDevice[] }>("PairDiscoveredResponse.two").devices;
  audit: AuditEvent[] = fixture<AuditResponse>("AuditResponse.page").events;
  auditEnabled = true;
  /** Config writes that reached the "disk". */
  writes: string[] = [];
  /** Environment variables of stdio backends: backend, then name, then value. Never served back. */
  private backendEnv = new Map<string, Map<string, string>>();
  /** Passwords are write-only; the fake only counts them. */
  passwordRotations = 0;
  /** `lan` makes pairing available; anything else answers unsupported_mode. */
  mode: "lan" | "tailnet" | "local" = "lan";
  hasIngress = true;
  /** Test hook to simulate a kernel whose pair/import still requests a restart. */
  pairImportRestart = false;
  /** `gateway.tool_surface`, which the status shows under `ingress` (control API 2.6). */
  toolSurface = "unified";
  /** GitHub Actions runners (control API 1.8). */
  ci = new CiFake();

  constructor(
    readonly tokenDir: string,
    gateway: GatewayReach,
  ) {
    this.diskContent = fixture<ConfigResponse>("ConfigResponse.valid").content;
    this.effectiveEtag = etagOf(this.diskContent);
    this.model = (fixture<ConfigResponse>("ConfigResponse.valid").parsed ?? {}) as Record<string, unknown>;
    this.gateway = { listen: gateway.listen, access: [...gateway.access], hosts: [...gateway.hosts] };
    // The fixture PAT is kept, with its token file moved under the fake's own directory, and the kernel's
    // "default" PAT (the gateway token that rotation targets) beside it.
    const claude = fixture<{ pats: PatInfo[] }>("PatList.one").pats[0]!;
    this.pats = [
      this.issue(claude.name, claude.scopes),
      this.issue("default", ["devices:read", "exec:*", "fs:read:*"]),
    ];
  }

  /** Creates or replaces a PAT's token file and returns the PAT info for it. */
  private issue(name: string, scopes: string[]): PatInfo {
    const token = randomBytes(32).toString("base64url");
    const file = path.join(this.tokenDir, `${name}.pat`);
    writeTokenFile(file, token);
    return { name, scopes: scopes as PatInfo["scopes"], token_file: file, modified_at: iso() };
  }

  /** The token body of a PAT, for the e2e tests that check what the clipboard received. */
  tokenOf(name: string): string | undefined {
    const pat = this.pats.find((p) => p.name === name);
    return pat ? fs.readFileSync(pat.token_file, "utf8").trim() : undefined;
  }

  get content(): string {
    return this.diskContent;
  }

  setContent(content: string, effective = true): void {
    this.diskContent = content;
    if (effective) this.effectiveEtag = etagOf(content);
    this.adopt(content);
  }

  handle(method: string, url: string, body: unknown, ifMatch: string | undefined): RouteResult | undefined {
    const u = new URL(url, "http://x");
    const p = u.pathname;
    if (p === "/v2/computer" && method === "GET") return ok(this.computer);
    if (p === "/v2/delegate" && method === "GET") return ok(this.delegateState());
    if (p === "/v2/delegate/replies" || p.startsWith("/v2/delegate/replies/")) return this.delegateReplyRoute(method, p, u.searchParams, body);
    const delegateCancel = /^\/v2\/delegate\/tasks\/([^/]+)\/cancel$/.exec(p);
    if (delegateCancel && method === "POST") {
      const taskId = decodeURIComponent(delegateCancel[1]!);
      if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(taskId)) {
        return err(400, "invalid_args", "任务 ID 无效", { field: "task_id" });
      }
      const task = this.delegate.tasks.find((t) => t.task_id === taskId);
      if (!task) return err(404, "not_found", "没有这个委托任务");
      if (task.state === "running") {
        task.state = "cancelled";
        this.delegate.running = this.delegate.tasks.filter((t) => t.state === "running").length;
      }
      const res: DelegateTaskCancelResponse = { task_id: task.task_id, state: task.state };
      return ok(res);
    }
    if (p === "/v2/computer/pause" && method === "POST") {
      const req = body as { paused?: unknown };
      if (typeof req?.paused !== "boolean") return err(400, "invalid_args", "paused required", { field: "paused" });
      this.computer.paused = req.paused;
      if (req.paused) this.computer.sessions = [];
      return ok(this.computer);
    }
    if (p === "/v2/computer/revoke" && method === "POST") {
      const req = body as { session_id?: unknown };
      if (typeof req?.session_id !== "string") return err(400, "invalid_args", "session_id required", { field: "session_id" });
      this.computer.sessions = this.computer.sessions.filter((s) => s.session_id !== req.session_id);
      return ok(this.computer);
    }
    if (p === "/v2/preferred-ip" && method === "GET") return ok(this.preferred.state(this.cloudflare()));
    if (p === "/v2/preferred-ip/run" && method === "POST") {
      const task = (body as { task?: unknown } | null)?.task;
      if (task !== "scan" && task !== "refresh") return err(400, "invalid_args", "task must be scan or refresh", { field: "task" });
      return ok(this.preferred.run(this.cloudflare(), task));
    }
    if (p === "/v2/preferred-ip/inspect" && method === "POST") {
      const text = (body as { text?: unknown } | null)?.text;
      if (typeof text !== "string") return err(400, "invalid_args", "text required", { field: "text" });
      return ok(this.preferred.inspect(this.cloudflare(), text));
    }
    if (method === "GET" && p === "/v2/sessions") return ok(this.sessions);
    if (method === "GET" && p === "/v2/config") return this.getConfig();
    if (method === "PUT" && p === "/v2/config") return this.putConfig(body, ifMatch);
    if (method === "PATCH" && p === "/v2/config") return this.patchConfig(body, ifMatch);
    if (method === "POST" && p === "/v2/config/reload") return ok(this.reload());
    if (p === "/v2/pats" || p.startsWith("/v2/pats/")) return this.pats_(method, p, body);
    if (method === "PUT" && p === "/v2/gateway") return this.putGateway(body);
    const env = /^\/v2\/backends\/([^/]+)\/env$/.exec(p);
    if (env && (method === "PATCH" || method === "DELETE")) return this.backendEnvRoute(method, decodeURIComponent(env[1]!), body);
    if (p.startsWith("/v2/ingress/")) return this.ingress(method, p, body);
    if (p.startsWith("/v2/pair/")) return this.pair(method, p, body);
    if (p === "/v2/offers" || p.startsWith("/v2/offers/")) return this.offerRoute(method, p);
    if (p === "/v2/ci" || p.startsWith("/v2/ci/")) return this.ci.handle(method, p, u.searchParams, body);
    if (method === "GET" && p === "/v2/audit") return this.auditQuery(u.searchParams);
    return undefined;
  }

  private getConfig(): RouteResult {
    const etag = etagOf(this.diskContent);
    const valid = !this.diskContent.includes("BROKEN");
    const res: ConfigResponse = {
      etag,
      content: this.diskContent,
      parsed: valid ? (parse(this.diskContent) as ConfigResponse["parsed"]) : null,
      valid,
      load_error: valid ? null : { message: "yaml: 缩进错误", line: 3, column: 1 },
      effective_etag: this.effectiveEtag,
      restart_required: this.effectiveEtag !== etag,
    };
    return ok(res, 200, { ETag: `"${etag}"` });
  }

  /** The kernel applies what it can in place; what it cannot takes a restart, until one happens. */
  private reload(): ConfigReloadResponse {
    return {
      applied: true,
      valid: true,
      load_error: null,
      changed_paths: [],
      restart_required: this.restartPaths.length > 0,
      restart_paths: [...this.restartPaths],
      apply_errors: this.applyErrors.map((e) => ({ ...e })),
    };
  }

  private putConfig(body: unknown, ifMatch: string | undefined): RouteResult {
    const b = body as { content?: unknown; dry_run?: unknown } | null;
    if (typeof b?.content !== "string") return err(400, "invalid_args", "缺少 content", { field: "content" });
    if (ifMatch === undefined) return err(428, "precondition_required", "必须带 If-Match");
    const current = etagOf(this.diskContent);
    if (ifMatch.replaceAll('"', "") !== current) return err(412, "precondition_failed", "配置已被修改", { current_etag: current });
    if (b.content.includes("BROKEN")) {
      const diagnostics: ConfigDiagnostic[] = [
        { pointer: "/agent/pty/max_sessions", message: "必须是正整数" },
        { line: 3, column: 1, message: "yaml: 缩进错误" },
      ];
      return err(422, "config_invalid", "配置未通过校验", { diagnostics });
    }
    // The generated type says before/after are objects, but the schema allows any JSON value.
    const diff: ConfigChange[] = (
      semantic(b.content) === semantic(this.diskContent)
        ? []
        : [
            {
              pointer: "/agent/allow_dangerous",
              op: "replace",
              before: false,
              after: b.content.includes("allow_dangerous: true"),
              restart_required: false,
              weakens_security: b.content.includes("allow_dangerous: true"),
            },
            ...(b.content.includes("mode: tailnet")
              ? [{ pointer: "/mesh/mode", op: "replace" as const, before: "lan", after: "tailnet", restart_required: true, weakens_security: false }]
              : []),
          ]) as unknown as ConfigChange[];
    const restart = diff.some((d) => d.restart_required);
    // Like the kernel, a change that only touches comments or blank lines has an empty diff but is still written.
    const apply = b.dry_run !== true && b.content !== this.diskContent;
    if (apply) {
      this.restartPaths = [...new Set([...this.restartPaths, ...diff.filter((d) => d.restart_required).map((d) => d.pointer)])];
      this.writes.push(b.content);
      this.diskContent = b.content;
      if (!restart) this.effectiveEtag = etagOf(b.content);
      this.adopt(b.content);
      this.pruneBackendEnv();
    }
    const res: ConfigPutResponse = { applied: apply, etag: etagOf(this.diskContent), diff, restart_required: restart };
    return ok(res);
  }

  /** Same order of checks as PUT: body, then If-Match, then the document. Nothing is written unless every edit applies and the result validates. */
  private patchConfig(body: unknown, ifMatch: string | undefined): RouteResult {
    const b = body as { edits?: unknown; dry_run?: unknown } | null;
    if (!Array.isArray(b?.edits) || b.edits.length < 1 || b.edits.length > 64) {
      return err(400, "invalid_args", "edits 需要 1 到 64 项", { field: "edits" });
    }
    if (ifMatch === undefined) return err(428, "precondition_required", "必须带 If-Match");
    const current = etagOf(this.diskContent);
    if (ifMatch.replaceAll('"', "") !== current) return err(412, "precondition_failed", "配置已被修改", { current_etag: current });

    const doc = structuredClone(this.model);
    const diff: ConfigChange[] = [];
    for (const [i, raw] of b.edits.entries()) {
      const edit = raw as { path?: unknown; value?: unknown; delete?: unknown } | null;
      if (typeof edit?.path !== "string" || !edit.path.startsWith("/") || edit.path.length < 2) {
        return err(400, "invalid_args", `edits[${i}].path 必须是 JSON Pointer`, { field: `edits/${i}/path` });
      }
      const remove = edit.delete === true;
      if (!remove && !("value" in edit)) return err(400, "invalid_args", `edits[${i}] 缺少 value`, { field: `edits/${i}/value` });
      const segments = edit.path.slice(1).split("/").map((s) => s.replaceAll("~1", "/").replaceAll("~0", "~"));
      const before = pointerGet(doc, segments);
      const applied = remove ? pointerRemove(doc, segments) : pointerSet(doc, segments, edit.value);
      if (!applied) return err(409, "conflict", `edits[${i}] 无法应用到当前文件`, { field: `edits/${i}/path` });
      const op = remove ? "remove" : before === undefined ? "add" : "replace";
      diff.push({ pointer: edit.path, op, before: before ?? null, after: remove ? null : edit.value, restart_required: false, weakens_security: false } as unknown as ConfigChange);
    }

    const content = `${JSON.stringify(doc, null, 2)}\n`;
    if (content.includes("BROKEN")) {
      const diagnostics: ConfigDiagnostic[] = [{ pointer: "/agent/backends", message: "配置未通过校验" }];
      return err(422, "config_invalid", "配置未通过校验", { diagnostics });
    }
    const apply = b.dry_run !== true && content !== this.diskContent;
    if (apply) {
      this.writes.push(content);
      this.diskContent = content;
      this.model = doc;
      this.effectiveEtag = etagOf(content);
      this.pruneBackendEnv();
    }
    // Agent settings reload without a restart in the fake, as in the kernel.
    const res: ConfigPutResponse = { applied: apply, etag: etagOf(this.diskContent), diff, restart_required: false };
    return ok(res);
  }

  /** The backends the document defines, as the kernel's status lists them: the state is always running, env_names follow the private file. */
  backendRows(): Backend[] {
    const backends = pointerGet(this.model, ["agent", "backends"]);
    if (!isNode(backends)) return [];
    return Object.keys(backends)
      .sort()
      .map((name) => {
        const b = isNode(backends[name]) ? backends[name] : {};
        const names = b.transport === "stdio" ? this.envNames(name) : [];
        return {
          name,
          policy: b.policy === "exclusive" ? "exclusive" : "shared",
          state: "running" as const,
          favorite: b.favorite === true,
          ...(names.length > 0 && { env_names: names }),
        };
      });
  }

  /** The variable names of one backend, sorted. */
  envNames(name: string): string[] {
    return [...(this.backendEnv.get(name)?.keys() ?? [])].sort();
  }

  /** Test hook: the stored values of one backend. The panel never gets these from any route. */
  envValues(name: string): Record<string, string> {
    return Object.fromEntries(this.backendEnv.get(name) ?? []);
  }

  /** Like the kernel after a config save: a backend that is no longer in the document keeps no variables. */
  private pruneBackendEnv(): void {
    const backends = pointerGet(this.model, ["agent", "backends"]);
    for (const name of [...this.backendEnv.keys()]) {
      if (!isNode(backends) || !(name in backends)) this.backendEnv.delete(name);
    }
  }

  private backendEnvRoute(method: string, name: string, body: unknown): RouteResult {
    if (!BACKEND_NAME.test(name)) return err(400, "invalid_args", "后端名不合法", { field: "name" });
    if (method === "DELETE") {
      this.backendEnv.delete(name);
      return { status: 204 };
    }
    if (!isNode(body)) return err(400, "invalid_args", "请求体必须是对象", { field: "body" });
    const extra = Object.keys(body).find((k) => k !== "set" && k !== "unset");
    if (extra !== undefined) return err(400, "invalid_args", `未知字段 ${extra}`, { field: extra });
    const set = body.set === undefined ? {} : body.set;
    const unset = body.unset === undefined ? [] : body.unset;
    if (!isNode(set) || !Array.isArray(unset) || !unset.every((x) => typeof x === "string")) {
      return err(400, "invalid_args", "set 必须是对象，unset 必须是字符串数组", { field: "body" });
    }
    if (Object.keys(set).length === 0 && unset.length === 0) return err(400, "invalid_args", "set 和 unset 至少要有一项", { field: "body" });
    if (Object.keys(set).length > ENV_MAX_VARS || unset.length > ENV_MAX_VARS) return err(400, "invalid_args", "一次最多改 64 个变量", { field: "body" });
    for (const [k, v] of Object.entries(set).sort(([a], [b]) => a.localeCompare(b))) {
      if (!ENV_NAME.test(k)) return err(400, "invalid_args", "变量名不合法", { field: "set" });
      if (typeof v !== "string" || v.includes("\0") || Buffer.byteLength(v) > ENV_MAX_VALUE_BYTES) return err(400, "invalid_args", "变量值不合法", { field: `set.${k}` });
      if (HIJACK_ENV.test(k)) return err(400, "invalid_args", "节点策略不允许这个变量", { field: `set.${k}`, reason: "env_denied" });
    }
    for (const k of unset as string[]) {
      if (!ENV_NAME.test(k)) return err(400, "invalid_args", "变量名不合法", { field: "unset" });
      if (k in set) return err(400, "invalid_args", "同一个变量不能同时设置和删除", { field: "unset" });
    }
    const vars = new Map(this.backendEnv.get(name) ?? []);
    for (const k of unset as string[]) vars.delete(k);
    for (const [k, v] of Object.entries(set)) vars.set(k, v as string);
    if (vars.size > ENV_MAX_VARS) return err(400, "invalid_args", "一个后端最多 64 个变量", { field: "body" });
    if (vars.size === 0) this.backendEnv.delete(name);
    else this.backendEnv.set(name, vars);
    return ok({ name, names: this.envNames(name) });
  }

  /** A JSON object becomes the parsed document; other text (YAML) leaves the last parsed document in place. */
  private adopt(content: string): void {
    try {
      const v: unknown = JSON.parse(content);
      if (typeof v === "object" && v !== null && !Array.isArray(v)) this.model = v as Record<string, unknown>;
    } catch {
      // Not JSON: keep the model.
    }
  }

  private pats_(method: string, p: string, body: unknown): RouteResult {
    if (method === "GET" && p === "/v2/pats") {
      const list: PatList = { pats: this.pats, enforced: this.pats.length > 0 };
      return ok(list);
    }
    if (method === "POST" && p === "/v2/pats") {
      const b = body as { name?: string; scopes?: string[] } | null;
      if (!b?.name || !Array.isArray(b.scopes)) return err(400, "invalid_args", "name 和 scopes 必填");
      if (this.pats.some((x) => x.name === b.name)) return err(409, "conflict", "名字已存在");
      const info = this.issue(b.name, b.scopes);
      this.pats = [...this.pats, info];
      const secret: PatSecret = { pat: info, token: this.tokenOf(b.name)! };
      return ok(secret, 201);
    }
    const m = /^\/v2\/pats\/([^/]+)(\/rotate)?$/.exec(p);
    if (m) {
      const name = decodeURIComponent(m[1]!);
      const i = this.pats.findIndex((x) => x.name === name);
      if (i === -1) return err(404, "not_found", "没有这个 PAT");
      if (method === "POST" && m[2]) {
        const info = this.issue(name, this.pats[i]!.scopes);
        this.pats = this.pats.map((x, j) => (j === i ? info : x));
        const secret: PatSecret = { pat: info, token: this.tokenOf(name)! };
        return ok(secret);
      }
      if (method === "DELETE" && !m[2]) {
        fs.rmSync(this.pats[i]!.token_file, { force: true });
        this.pats = this.pats.filter((_, j) => j !== i);
        return { status: 204 };
      }
    }
    return err(404, "not_found", "没有这个接口");
  }

  /** The gateway's reach as the kernel reports it: the addresses follow from listen (which interfaces) and access (which sources). */
  gatewayInfo(): GatewayInfo {
    const { listen, access, hosts } = this.gateway;
    const port = listenPort(listen) ?? "8080";
    const url = (host: string): string => `http://${host}:${port}/mcp`;
    const addresses: GatewayAddress[] = [{ kind: "localhost", host: "127.0.0.1", url: url("127.0.0.1") }];
    if (listenScope(listen) === "all") {
      if (access.includes("lan")) addresses.push({ kind: "lan", host: FAKE_LAN_IP, url: url(FAKE_LAN_IP) });
      if (access.includes("tailnet")) {
        addresses.push({ kind: "tailnet_ip", host: FAKE_TAILNET_IP, url: url(FAKE_TAILNET_IP) });
        addresses.push({ kind: "tailnet_name", host: FAKE_TAILNET_NAME, url: url(FAKE_TAILNET_NAME) });
      }
      for (const h of hosts) addresses.push({ kind: "host", host: h, url: url(h) });
    }
    return { listen, url: addresses[0]!.url, auth: "pat", access: [...access], hosts: [...hosts], addresses };
  }

  /** PUT /v2/gateway: whole-replacement validation, then the new reach. Hot fields apply at once; the caller sets restart for listen. */
  putGateway(body: unknown): RouteResult {
    if (typeof body !== "object" || body === null || Array.isArray(body)) return err(400, "invalid_args", "请求体必须是对象");
    const b = body as Record<string, unknown>;
    const extra = Object.keys(b).find((k) => !["listen", "access", "hosts"].includes(k));
    if (extra !== undefined) return err(400, "invalid_args", `未知字段 ${extra}`, { field: extra });
    const diagnostics: ConfigDiagnostic[] = [];
    if (typeof b.listen !== "string" || !isListen(b.listen)) diagnostics.push({ pointer: "/gateway/listen", message: "监听地址只能是 :端口、127.0.0.1:端口 或 [::1]:端口 等形式" });
    const list = (value: unknown, pointer: string, valid: (s: string) => boolean, message: string): string[] => {
      if (!Array.isArray(value)) {
        diagnostics.push({ pointer, message: "必须是数组" });
        return [];
      }
      const out: string[] = [];
      value.forEach((x, i) => {
        if (typeof x !== "string" || !valid(x)) diagnostics.push({ pointer: `${pointer}/${i}`, message });
        else if (out.includes(x)) diagnostics.push({ pointer: `${pointer}/${i}`, message: "重复的条目" });
        else out.push(x);
      });
      return out;
    };
    const access = list(b.access, "/gateway/access", isAccessEntry, "只能是 localhost、lan、tailnet、单个 IP 或 CIDR");
    const hosts = list(b.hosts, "/gateway/hosts", isGatewayHost, "必须是域名，不能是 IP 地址");
    if (diagnostics.length > 0) return err(422, "config_invalid", "配置未通过校验", { diagnostics });
    const listen = b.listen as string;
    this.gateway = { listen, access, hosts };
    const res: GatewayUpdateResponse = { listen, access, hosts, restart_required: false, apply_errors: this.applyErrors.map((e) => ({ ...e })) };
    return ok(res);
  }

  private ingress(method: string, p: string, body: unknown): RouteResult {
    if (!this.hasIngress) return err(409, "role_disabled", "本机没有启用 ingress 角色");
    if (method === "GET" && p === "/v2/ingress/clients") return ok({ issuer: this.issuer, clients: this.clients });
    const m = /^\/v2\/ingress\/clients\/([^/]+)$/.exec(p);
    if (method === "DELETE" && m) {
      const id = decodeURIComponent(m[1]!);
      if (!this.clients.some((c) => c.client_id === id)) return err(404, "not_found", "没有这个客户端");
      this.clients = this.clients.filter((c) => c.client_id !== id);
      return { status: 204 };
    }
    if (method === "PUT" && p === "/v2/ingress/password") {
      const pw = (body as { password?: unknown } | null)?.password;
      if (typeof pw !== "string" || pw.length < 12 || pw.length > 256) return err(400, "invalid_args", "口令长度需为 12 到 256", { field: "password" });
      this.passwordRotations++;
      return ok({ rotated_at: iso() });
    }
    if (method === "PUT" && p === "/v2/ingress/tool-surface") {
      const v = (body as { tool_surface?: unknown } | null)?.tool_surface;
      if (v !== "unified" && v !== "compact" && v !== "full") return err(400, "invalid_args", "tool_surface 须为 unified、compact 或 full", { field: "tool_surface" });
      this.toolSurface = v;
      return ok({ tool_surface: v, restart_required: false, apply_errors: this.applyErrors.map((e) => ({ ...e })) });
    }
    return err(404, "not_found", "没有这个接口");
  }

  private offerRoute(method: string, p: string): RouteResult {
    if (method === "GET" && p === "/v2/offers") return ok({ offers: this.offers });
    const m = /^\/v2\/offers\/([0-9a-f]{32})(\/accept)?$/.exec(p);
    const offer = m && this.offers.find((o) => o.id === m[1]);
    if (!m || !offer) return err(404, "not_found", "没有这个提议");
    this.offers = this.offers.filter((o) => o !== offer);
    if (method === "POST" && m[2]) {
      this.acceptedOffers.push(offer.id);
      return ok({ kind: offer.kind, restart_required: true, changed_paths: ["/mesh"] });
    }
    if (method === "DELETE" && !m[2]) return { status: 204 };
    return err(404, "not_found", "没有这个接口");
  }

  private pair(method: string, p: string, body: unknown): RouteResult {
    if (p === "/v2/pair/password") return this.pairPasswordRoute(method, body);
    if (method === "GET" && p === "/v2/pair/discovered") return ok({ devices: this.discovered });
    if (method === "POST" && p === "/v2/pair/connect") return this.connectPair(body);
    if (method === "POST" && p === "/v2/pair/export") return ok({ pair: this.localPair });
    if (method === "POST" && p === "/v2/pair/import") {
      const b = body as { pair?: PairDocument; fingerprint?: string; tags?: string[] } | null;
      if (!b?.pair || typeof b.fingerprint !== "string") return err(400, "invalid_args", "缺少 pair 或 fingerprint");
      const norm = (s: string): string => s.replaceAll(":", "").toLowerCase();
      if (norm(b.fingerprint) !== norm(b.pair.fingerprint)) return err(422, "fingerprint_mismatch", "指纹与证书不符");
      const tags = b.tags ?? ["tag:peer", "tag:device"];
      this.imported.push({ name: b.pair.name, tags });
      this.discovered = this.discovered.filter((d) => d.device_id !== b.pair!.device_id);
      return ok({ name: b.pair.name, fingerprint: b.pair.fingerprint, tags, restart_required: this.pairImportRestart });
    }
    if (method === "PATCH" && p.startsWith("/v2/pair/trust/")) {
      const tags = (body as { tags?: string[] } | null)?.tags;
      if (!Array.isArray(tags) || tags.length === 0) return err(400, "invalid_args", "至少保留一个设备角色");
      return ok({ device_id: p.slice("/v2/pair/trust/".length), tags });
    }
    return err(404, "not_found", "没有这个接口");
  }

  /**
   * The connection password. The peer password the fake accepts is PEER_PASSWORD; addresses ending in
   * ".limited" answer rate_limited and ".unreachable" answer unreachable, so tests can reach each error.
   */
  private pairPasswordRoute(method: string, body: unknown): RouteResult {
    if (method === "GET") return ok(this.pairPassword);
    if (method === "DELETE") {
      this.pairPassword = { set: false, updated_at: null, failed_attempts: 0, locked_until: null };
      return { status: 204 };
    }
    if (method === "PUT") {
      const pw = (body as { password?: unknown } | null)?.password;
      if (typeof pw !== "string" || [...pw].length < 10 || [...pw].length > 128 || pw.trim() !== pw) {
        return err(400, "invalid_args", "连接密码长度须为 10 到 128 个字符，首尾不能有空白", { field: "password" });
      }
      this.pairPassword = { set: true, updated_at: iso(), failed_attempts: 0, locked_until: null };
      return ok(this.pairPassword);
    }
    return err(404, "not_found", "没有这个接口");
  }

  private connectPair(body: unknown): RouteResult {
    const b = body as PairConnectRequest | null;
    if (!b || typeof b.password !== "string") return err(400, "invalid_args", "缺少 password", { field: "password" });
    if (b.address === undefined && b.fingerprint === undefined) return err(400, "invalid_args", "需要 address 或 fingerprint", { field: "address" });
    const device = b.fingerprint === undefined ? undefined : this.discovered.find((d) => d.fingerprint === b.fingerprint);
    const address = b.address ?? device?.address;
    if (address === undefined) return err(404, "not_found", "内网中没有发现这台设备");
    if (address.endsWith(".unreachable")) return err(422, "pair_rejected", "无法连接到对端", { reason: "unreachable" });
    if (address.endsWith(".limited")) return err(429, "rate_limited", "对端正在限制配对尝试，请稍后再试", { retry_after_ms: 30000 });
    if (b.password !== PEER_PASSWORD) return err(422, "pair_rejected", "连接密码不正确，或对端不是待配对的 xmesh 设备", { reason: "wrong_password" });
    const name = device?.name ?? "peer-typed";
    this.discovered = this.discovered.filter((d) => d.name !== name);
    this.imported.push({ name, tags: ["tag:peer", "tag:device"] });
    const fingerprint = device?.fingerprint ?? "9408457aefd071cec127c1f98539930861ad1ba94c940db975c972c09fc68b68";
    return ok({ name, device_id: `dev-${fingerprint}`, path: b.path ?? "lan", fingerprint, address, tags: ["tag:peer", "tag:device"] });
  }

  private auditQuery(q: URLSearchParams): RouteResult {
    if (!this.auditEnabled) return ok({ enabled: false, events: [], next_cursor: null } satisfies AuditResponse);
    let events = this.audit;
    const tool = q.get("tool");
    const status = q.get("status");
    const event = q.get("event");
    if (tool) events = events.filter((e) => e.tool === tool);
    if (status) events = events.filter((e) => e.status === status);
    if (event) events = events.filter((e) => e.event === event);
    const limit = Number(q.get("limit") ?? 100);
    const start = Number(q.get("cursor") ?? 0);
    const page = events.slice(start, start + limit);
    return ok({ enabled: true, events: page, next_cursor: start + page.length < events.length ? String(start + page.length) : null } satisfies AuditResponse);
  }
}

/** The connection password the fake's peers accept. */
export const PEER_PASSWORD = "correct horse battery staple";

type Node = Record<string, unknown>;

const isNode = (v: unknown): v is Node => typeof v === "object" && v !== null && !Array.isArray(v);

/** The value at a pointer, or undefined. Only maps are walked. */
function pointerGet(doc: Node, segments: string[]): unknown {
  let node: unknown = doc;
  for (const seg of segments) {
    if (!isNode(node)) return undefined;
    node = node[seg];
  }
  return node;
}

/** Sets the value at a pointer. Missing maps are created; a scalar or an array on the way is a conflict (false). */
function pointerSet(doc: Node, segments: string[], value: unknown): boolean {
  let node: Node = doc;
  for (const seg of segments.slice(0, -1)) {
    if (node[seg] === undefined) node[seg] = {};
    const next = node[seg];
    if (!isNode(next)) return false;
    node = next;
  }
  node[segments[segments.length - 1]!] = structuredClone(value);
  return true;
}

/** Deletes the key at a pointer. A missing path is a no-op here; a scalar on the way is a conflict (false). */
function pointerRemove(doc: Node, segments: string[]): boolean {
  let node: Node = doc;
  for (const seg of segments.slice(0, -1)) {
    const next = node[seg];
    if (next === undefined) return true;
    if (!isNode(next)) return false;
    node = next;
  }
  delete node[segments[segments.length - 1]!];
  return true;
}

/** Compare parsed values so YAML layout and comments do not become configuration changes. */
function semantic(content: string): string {
  try { return JSON.stringify(parse(content)); } catch { /* Invalid source is handled by the route. */ }
  return content
    .split("\n")
    .filter((line) => line.trim() !== "" && !line.trim().startsWith("#"))
    .join("\n");
}
