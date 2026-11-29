import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { afterEach, beforeEach, test } from "node:test";
import { ShellController } from "../../src/main/controller";
import { discoverInstances } from "../../src/main/discovery";
import { GatewayCredentials } from "../../src/main/gateway-token";
import { PanelService } from "../../src/main/panel-service";
import { ControlRequestError } from "../../src/shared/control";
import { parse, stringify } from "yaml";
import type { Capability, StatusResponse } from "../../src/shared/control";
import { statusFixture } from "../../testserver/fixtures";
import { PEER_PASSWORD, etagOf } from "../../testserver/panel-routes";
import { FakeKernel } from "../../testserver/server";

const ALL: Capability[] = ["status", "events", "peers", "sessions", "drain", "config.read", "config.write", "pair", "pats", "gateway", "ingress", "audit"];
const FP = "ab".repeat(32);
const PEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n";

let root: string;
let kernels: FakeKernel[] = [];
let controllers: ShellController[] = [];

beforeEach(() => {
  root = fs.mkdtempSync(path.join(os.tmpdir(), "xmesh-ui-panel-"));
});

afterEach(async () => {
  for (const c of controllers) await c.stop();
  for (const k of kernels) await k.stop();
  kernels = [];
  controllers = [];
  fs.rmSync(root, { recursive: true, force: true });
});

async function setup(capabilities: Capability[] = ALL, status: Partial<StatusResponse> = {}) {
  const k = await FakeKernel.start({ pingMs: 100, capabilities, status });
  kernels.push(k);
  k.writeManifest(root, "n1");
  const c = new ShellController({
    discover: () => discoverInstances(root),
    getLoginItem: () => false,
    setLoginItem: () => {},
    pollMs: 30,
    reconnectMs: 20,
    maxBackoffMs: 100,
    statusPollMs: 30,
    refreshDelayMs: 5,
    streamIdleMs: 1000,
  });
  controllers.push(c);
  c.start();
  await new Promise<void>((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("not connected")), 5000);
    const check = (): void => {
      if (c.snapshot.connection.kind === "connected" && k.connectedStreams > 0) {
        clearTimeout(timer);
        resolve();
      } else setTimeout(check, 10);
    };
    check();
  });
  return { k, c, service: new PanelService(c) };
}

const last = (k: FakeKernel, method: string, p: string) => k.requests.filter((r) => r.method === method && r.path.startsWith(p)).at(-1);

test("desktop setup and resume use the selected kernel's effective Host endpoint", async () => {
  const fixture = statusFixture();
  const endpoint = "/tmp/selected-computer.sock";
  const { c } = await setup([...ALL, "computer"], { paths: { ...fixture.paths, computer_endpoint: endpoint } });
  const calls: { operation: string; endpoint?: string }[] = [];
  const service = new PanelService(c,
    async endpoint => { calls.push({ operation: "setup", endpoint }); },
    async endpoint => { calls.push({ operation: "resume", endpoint }); });
  assert.equal((await service.computer({ op: "setup" })).ok, true);
  assert.equal((await service.computer({ op: "pause", paused: false })).ok, true);
  assert.deepEqual(calls, [{ operation: "setup", endpoint }, { operation: "resume", endpoint }]);
});

test("resuming desktop control clears Agent pause even when the user Host is unavailable", async () => {
  const { k, c } = await setup([...ALL, "computer"]);
  const order: string[] = [];
  const service = new PanelService(c, undefined, async () => { order.push("host-resume"); });
  k.panel.computer.paused = true;
  assert.equal((await service.computer({ op: "pause", paused: false })).ok, true);
  assert.deepEqual(order, ["host-resume"]);
  assert.equal(k.panel.computer.paused, false);
  k.panel.computer.paused = true;
  k.panel.computer.info.available = false;
  k.panel.computer.info.state = "desktop_unavailable";
  const denied = new PanelService(c, undefined, async () => { throw new Error("Host resume denied"); });
  const result = await denied.computer({ op: "pause", paused: false });
  assert.equal(result.ok, true);
  assert.equal(k.panel.computer.paused, false);
  assert.ok(result.ok && !result.data.info.available);
  assert.ok(last(k, "POST", "/v2/computer/pause"));
});

test("sessions and config reads return the kernel's documents", async () => {
  const { k, service } = await setup();
  const s = await service.getSessions();
  assert.ok(s.ok);
  assert.ok(Array.isArray(s.data.pty));
  const c = await service.getConfig();
  assert.ok(c.ok);
  assert.equal(c.data.etag, etagOf(k.panel.content));
});

test("the deny list file goes beside the config the kernel reports, and an existing file with other text is kept", async () => {
  const node = path.join(root, "n1");
  const { service } = await setup(ALL, { paths: { ...statusFixture().paths, config_file: path.join(node, "xmesh.yaml") } });
  const text = '- "~/.ssh"\n';
  const made = await service.createDenyFile({ text });
  assert.ok(made.ok);
  assert.equal(made.data.path, path.join(node, "cwd-deny.yaml"));
  assert.equal(fs.readFileSync(made.data.path, "utf8"), text);
  if (process.platform !== "win32") assert.equal(fs.statSync(made.data.path).mode & 0o777, 0o600);

  assert.ok((await service.createDenyFile({ text })).ok, "the same text is the same file");
  const other = await service.createDenyFile({ text: '- "/x"\n' });
  assert.ok(!other.ok);
  assert.equal(other.error.code, "exists");
  assert.equal(fs.readFileSync(made.data.path, "utf8"), text);
});

test("a reload goes to the kernel's reload route; a kernel without it answers with an error", async () => {
  const { k, service } = await setup();
  const r = await service.reloadConfig();
  assert.ok(r.ok);
  assert.equal(r.data.restart_required, false);
  assert.deepEqual(r.data.restart_paths, []);
  assert.equal(last(k, "POST", "/v2/config/reload")?.path, "/v2/config/reload");

  k.failNext("/v2/config/reload", 404, "not_found", "没有这个接口");
  assert.ok(!(await service.reloadConfig()).ok);
});

test("config save sends If-Match and dry_run; a stale etag comes back with the current one", async () => {
  const { k, service } = await setup();
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  const content = `${cfg.data.content}# edit\n`;
  const dry = await service.putConfig({ content, etag: cfg.data.etag, dryRun: true });
  assert.ok(dry.ok);
  assert.equal(k.panel.writes.length, 0, "a dry run writes nothing");
  assert.deepEqual(last(k, "PUT", "/v2/config")?.body, { content, dry_run: true });

  const stale = await service.putConfig({ content, etag: `sha256-${"0".repeat(64)}`, dryRun: false });
  assert.ok(!stale.ok);
  assert.equal(stale.error.code, "precondition_failed");
  assert.equal(stale.error.current_etag, cfg.data.etag);

  const saved = await service.putConfig({ content, etag: cfg.data.etag, dryRun: false });
  assert.ok(saved.ok);
  assert.equal(k.panel.writes.length, 1);
});

test("config diagnostics reach the caller", async () => {
  const { service } = await setup();
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  const r = await service.putConfig({ content: "BROKEN: [", etag: cfg.data.etag, dryRun: true });
  assert.ok(!r.ok);
  assert.equal(r.error.code, "config_invalid");
  assert.ok((r.error.diagnostics?.length ?? 0) >= 1);
});

async function admissionSetup() {
  const node = path.join(root, "n1");
  const fixture = await setup(ALL, { paths: { ...statusFixture().paths, config_file: path.join(node, "xmesh.yaml"), state_dir: node } });
  const cfg = await fixture.service.getConfig();
  assert.ok(cfg.ok);
  const parsed = parse(cfg.data.content);
  parsed.schema_version = 2;
  parsed.mesh = { lan: { enabled: true }, tailnet: { enabled: true, control_url: "https://controlplane.tailscale.com", authkey_file: "" } };
  return { ...fixture, node, request: { content: stringify(parsed), etag: cfg.data.etag, dryRun: true, authkey: "tskey-auth-panel-test" } };
}

test("admission key preview is read-only; confirmation stores a private credential with the reviewed config", async () => {
  const { k, service, node, request } = await admissionSetup();
  const before = fs.readdirSync(node);
  const preview = await service.putConfig(request);
  assert.ok(preview.ok);
  assert.ok(preview.data.content);
  const file = parse(preview.data.content).mesh.tailnet.authkey_file as string;
  assert.equal(path.dirname(file), path.join(node, "authkeys"));
  assert.deepEqual(fs.readdirSync(node), before);
  assert.equal(k.panel.writes.length, 0);
  assert.equal(JSON.stringify(preview).includes(request.authkey), false);

  const saved = await service.putConfig({ ...request, content: preview.data.content, dryRun: false });
  assert.ok(saved.ok);
  assert.equal(k.panel.content, preview.data.content);
  assert.equal(fs.readFileSync(file, "utf8"), `${request.authkey}\n`);
  if (process.platform !== "win32") assert.equal(fs.statSync(file).mode & 0o777, 0o600);
  assert.equal(JSON.stringify(saved).includes(request.authkey), false);
  assert.equal(JSON.stringify(k.requests).includes(request.authkey), false);
  const readback = await service.getConfig();
  assert.ok(readback.ok);
  assert.equal(JSON.stringify(readback).includes(request.authkey), false);
});

test("admission key saves preserve the previous credential and reject stale edits before creating a secret", async () => {
  const { k, service, node, request } = await admissionSetup();
  const original = path.join(node, "existing-key");
  fs.writeFileSync(original, "old-admission-key\n", { mode: 0o600 });
  const parsed = parse(request.content);
  parsed.mesh.tailnet.authkey_file = original;
  k.panel.setContent(stringify(parsed));
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  const input = { ...request, content: cfg.data.content, etag: cfg.data.etag };
  const preview = await service.putConfig(input);
  assert.ok(preview.ok && preview.data.content);
  const nextFile = parse(preview.data.content).mesh.tailnet.authkey_file as string;
  const before = fs.readdirSync(node);
  k.panel.setContent(`${k.panel.content}# concurrent edit\n`);
  const stale = await service.putConfig({ ...input, content: preview.data.content, dryRun: false });
  assert.ok(!stale.ok);
  assert.equal(stale.error.code, "precondition_failed");
  assert.deepEqual(fs.readdirSync(node), before);
  assert.equal(fs.existsSync(nextFile), false);
  assert.equal(fs.readFileSync(original, "utf8"), "old-admission-key\n");

  const current = await service.getConfig();
  assert.ok(current.ok);
  const saved = await service.putConfig({ ...input, content: preview.data.content, etag: current.data.etag, dryRun: false });
  assert.ok(saved.ok);
  assert.equal(fs.readFileSync(nextFile, "utf8"), `${request.authkey}\n`);
  assert.equal(fs.readFileSync(original, "utf8"), "old-admission-key\n");
});

test("admission key storage is confined to a fresh managed location", async () => {
  const { service, node, request } = await admissionSetup();
  const preview = await service.putConfig(request);
  assert.ok(preview.ok && preview.data.content);
  const parsed = parse(preview.data.content);
  const file = parsed.mesh.tailnet.authkey_file as string;
  fs.mkdirSync(path.dirname(file), { mode: 0o700 });
  fs.writeFileSync(file, "existing-credential\n", { mode: 0o600 });
  assert.equal((await service.putConfig({ ...request, content: preview.data.content, dryRun: false })).ok, false);
  assert.equal(fs.readFileSync(file, "utf8"), "existing-credential\n");
  for (const target of [path.join(root, path.basename(file)), path.join(node, "xmesh.yaml")]) {
    parsed.mesh.tailnet.authkey_file = target;
    const result = await service.putConfig({ ...request, content: stringify(parsed), dryRun: false });
    assert.ok(!result.ok);
    assert.equal(result.error.code, "invalid_args");
  }
});

test("admission key persistence belongs to the kernel and commit errors reach the UI", async () => {
  const { service, c, node, request } = await admissionSetup();
  const client = c.requireCapable("config.write");
  const call = client.call.bind(client);
  let failure = "internal";
  client.call = async (method, route, options) => {
    if (method === "PUT" && route === "/v2/config" && (options?.body as { dry_run?: boolean })?.dry_run === false) {
      throw new ControlRequestError(failure, "test response");
    }
    return call(method, route, options);
  };
  for (const code of ["internal", "precondition_failed", "unavailable"]) {
    failure = code;
    const preview = await service.putConfig(request);
    assert.ok(preview.ok && preview.data.content);
    const file = parse(preview.data.content).mesh.tailnet.authkey_file as string;
    const result = await service.putConfig({ ...request, content: preview.data.content, dryRun: false });
    assert.ok(!result.ok);
    assert.equal(result.error.code, failure);
    assert.equal(fs.existsSync(file), false);
  }
  assert.equal(fs.existsSync(path.join(node, "authkeys")), false);
});

test("config requests enforce the encoded body limit before sending a preview", async () => {
  const { k, service, request } = await admissionSetup();
  const count = k.requests.filter(r => r.path === "/v2/config" && r.method === "PUT").length;
  const oversized = await service.putConfig({ ...request, content: `${request.content}\n#${"a".repeat(1046000)}`, authkey: "x".repeat(4096) });
  assert.ok(!oversized.ok);
  assert.equal(oversized.error.code, "payload_too_large");
  assert.match(oversized.error.message, /1 MiB/);
  assert.equal(k.requests.filter(r => r.path === "/v2/config" && r.method === "PUT").length, count);
  const escaped = await service.putConfig({ ...request, authkey: undefined, content: "\n".repeat(600000) });
  assert.ok(!escaped.ok);
  assert.equal(escaped.error.code, "payload_too_large");
});

test("PAT create, rotate and delete use fixed routes and the secret comes from the kernel", async () => {
  const { k, service } = await setup();
  const made = await service.createPat({ name: "ci", scopes: ["devices:read"] });
  assert.ok(made.ok);
  assert.ok(made.data.token.length > 0);
  assert.deepEqual(last(k, "POST", "/v2/pats")?.body, { name: "ci", scopes: ["devices:read"] });
  const rot = await service.rotatePat("claude-code");
  assert.ok(rot.ok);
  assert.ok(last(k, "POST", "/v2/pats/claude-code/rotate"));
  const del = await service.deletePat("claude-code");
  assert.deepEqual(del, { ok: true });
  assert.ok(last(k, "DELETE", "/v2/pats/claude-code"));
  const list = await service.listPats();
  assert.ok(list.ok);
});

test("ingress: revoke a client, rotate the password (write-only)", async () => {
  const { k, service } = await setup();
  const before = await service.listIngressClients();
  assert.ok(before.ok);
  const id = before.data.clients[0]!.client_id;
  assert.deepEqual(await service.revokeIngressClient(id), { ok: true });
  assert.ok(last(k, "DELETE", `/v2/ingress/clients/${id}`));
  const r = await service.rotateIngressPassword("correct horse battery");
  assert.ok(r.ok);
  assert.equal(k.panel.passwordRotations, 1);
  assert.deepEqual(last(k, "PUT", "/v2/ingress/password")?.body, { password: "correct horse battery" });
});

test("ingress: the tool list shape is a hot write to /v2/ingress/tool-surface", async () => {
  const { k, service } = await setup();
  const r = await service.setToolSurface("compact");
  assert.ok(r.ok);
  assert.equal(r.data.tool_surface, "compact");
  assert.equal(r.data.restart_required, false);
  assert.equal(k.panel.toolSurface, "compact");
  assert.deepEqual(last(k, "PUT", "/v2/ingress/tool-surface")?.body, { tool_surface: "compact" });
  const bad = await service.setToolSurface("bogus" as never);
  assert.ok(!bad.ok);
  assert.equal(k.panel.toolSurface, "compact");
});

test("ingress: routes report role_disabled when the kernel lacks the ingress role", async () => {
  const { k, service } = await setup();
  k.panel.hasIngress = false;
  for (const r of [
    await service.listIngressClients(),
    await service.revokeIngressClient("c_7f1a"),
    await service.rotateIngressPassword("correct horse battery"),
    await service.setToolSurface("compact"),
  ]) {
    assert.ok(!r.ok);
    assert.equal(r.error.code, "role_disabled");
  }
});

test("pair export, and import only with a matching fingerprint", async () => {
  const { k, service } = await setup();
  const exp = await service.exportPair();
  assert.ok(exp.ok);
  const pair = { name: "peer-2", version: 2 as const, device_id: `dev-${FP}`, fingerprint: FP, public_key: "MCowBQYDK2VwAyEAAAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=", tags: ["tag:peer"] };
  const bad = await service.importPair({ pair, fingerprint: "cd".repeat(32) });
  assert.ok(!bad.ok);
  assert.equal(bad.error.code, "fingerprint_mismatch");
  assert.equal(k.panel.imported.length, 0);
  const good = await service.importPair({ pair, fingerprint: FP, tags: ["tag:device"] });
  assert.ok(good.ok);
  assert.deepEqual(k.panel.imported, [{ name: "peer-2", tags: ["tag:device"] }]);

  const discovered = await service.discoverPairs();
  assert.ok(discovered.ok && discovered.data.devices.length > 0);
  const candidate = discovered.data.devices[0]!;
  const importedFound = await service.importPair({
    pair: { name: candidate.name, version: 2, device_id: candidate.device_id, fingerprint: candidate.fingerprint, public_key: pair.public_key, tags: [] },
    fingerprint: candidate.fingerprint,
  });
  assert.ok(importedFound.ok);
  const after = await service.discoverPairs();
  assert.ok(after.ok && !after.data.devices.some((d) => d.device_id === candidate.device_id), "imported candidate leaves discovery");
});

test("offers: list holds no credentials, accept and reject reach their routes", async () => {
  const { k, service } = await setup();
  const id = "ab".repeat(16);
  const other = "cd".repeat(16);
  const base = { from_id: `dev-${FP}`, from_name: "laptop", received_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-02T00:00:00Z" };
  k.panel.offers.push({ id, kind: "cloudflare", ...base, cloudflare: { hostname: "a.example.com", peer_hostname: "b.example.com" } }, { id: other, kind: "tailnet", ...base, tailnet: {} });
  const list = await service.listOffers();
  assert.ok(list.ok);
  assert.equal(list.data.offers.length, 2);
  const accepted = await service.acceptOffer(id);
  assert.ok(accepted.ok);
  assert.equal(accepted.data.kind, "cloudflare");
  assert.ok(last(k, "POST", `/v2/offers/${id}/accept`));
  assert.deepEqual(await service.rejectOffer(other), { ok: true });
  assert.ok(last(k, "DELETE", `/v2/offers/${other}`));
  const gone = await service.acceptOffer(id);
  assert.ok(!gone.ok);
});

test("connection password: set, read back without the value, clear; connect to a discovered device", async () => {
  const { k, service } = await setup();
  const before = await service.getPairPassword();
  assert.ok(before.ok);
  assert.equal(before.data.set, false);
  const set = await service.setPairPassword("correct horse battery");
  assert.ok(set.ok);
  assert.equal(set.data.set, true);
  assert.equal(JSON.stringify(set).includes("correct horse"), false, "the password is never echoed back");
  assert.deepEqual(last(k, "PUT", "/v2/pair/password")?.body, { password: "correct horse battery" });

  const found = await service.discoverPairs();
  assert.ok(found.ok);
  const device = found.data.devices[0]!;
  const wrong = await service.connectPair({ address: device.address, fingerprint: device.fingerprint, password: "wrong password here" });
  assert.ok(!wrong.ok);
  assert.equal(wrong.error.code, "pair_rejected");
  assert.equal(wrong.error.reason, "wrong_password");
  const limited = await service.connectPair({ address: "10.0.0.9.limited", password: PEER_PASSWORD });
  assert.ok(!limited.ok);
  assert.equal(limited.error.code, "rate_limited");
  assert.equal(limited.error.retry_after_ms, 30000);

  const good = await service.connectPair({ fingerprint: device.fingerprint, password: PEER_PASSWORD });
  assert.ok(good.ok, JSON.stringify(good));
  assert.equal(good.data.name, device.name);
  assert.ok(last(k, "POST", "/v2/pair/connect"));
  const after = await service.discoverPairs();
  assert.ok(after.ok);
  assert.equal(after.data.devices.some((d) => d.name === device.name), false, "a paired device leaves the discovery list");

  assert.deepEqual(await service.clearPairPassword(), { ok: true });
  assert.equal(k.panel.pairPassword.set, false);
});

test("device pairing works independently of the selected network mode", async () => {
  const { k, service } = await setup();
  k.panel.mode = "tailnet";
  const r = await service.exportPair();
  assert.ok(r.ok);
  assert.equal(r.data.pair.version, 2);
});

test("audit filters go in the query string and nothing else does", async () => {
  const { k, service } = await setup();
  const r = await service.queryAudit({ limit: "5", status: "error", tool: "exec_run" });
  assert.ok(r.ok);
  const req = last(k, "GET", "/v2/audit")!;
  const q = new URL(req.path, "http://x").searchParams;
  assert.equal(q.get("status"), "error");
  assert.equal(q.get("tool"), "exec_run");
  assert.equal(q.get("limit"), "5");
});

test("a capability the kernel lacks is refused locally without a request", async () => {
  const { k, service } = await setup(["status", "events", "peers", "sessions", "drain"]);
  const before = k.requests.length;
  for (const r of [await service.getConfig(), await service.listPats(), await service.queryAudit({}), await service.exportPair(), await service.listIngressClients()]) {
    assert.ok(!r.ok);
    assert.equal(r.error.code, "not_implemented");
  }
  assert.equal(k.requests.slice(before).filter((x) => x.path.startsWith("/v2/config") || x.path.startsWith("/v2/pats") || x.path.startsWith("/v2/audit")).length, 0);
});

test("delegation: the view is the kernel's document, and cancelling a task calls the cancel route", async () => {
  const { k, service } = await setup([...ALL, "delegate"]);
  const view = await service.delegate();
  assert.ok(view.ok);
  assert.equal(view.data.max_concurrent, 2);
  assert.ok(Array.isArray(view.data.runners) && Array.isArray(view.data.sessions) && Array.isArray(view.data.tasks));
  assert.ok(last(k, "GET", "/v2/delegate"));

  const listed = await service.delegateReply({ op: "list" });
  assert.ok(listed.ok);
  assert.equal(listed.data.replies.length, 1);
  const id = listed.data.replies[0]!.reply_id;
  const preview = await service.delegateReply({ op: "preview", reply_id: id });
  assert.ok(preview.ok);
  assert.ok(typeof preview.data.body === "string" && preview.data.body.length > 0);
  const approved = await service.delegateReply({ op: "approve", reply_id: id, body_sha256: preview.data.body_sha256 });
  assert.ok(approved.ok);
  assert.equal(approved.data.state, "approved");

  const cancelled = await service.cancelDelegateTask("t-5e0a7c41b9d24f6e8a13c0d7f2e4b916");
  assert.deepEqual(cancelled, { ok: true, data: { task_id: "t-5e0a7c41b9d24f6e8a13c0d7f2e4b916", state: "cancelled" } });
  assert.ok(last(k, "POST", "/v2/delegate/tasks/t-5e0a7c41b9d24f6e8a13c0d7f2e4b916/cancel"));

  const missing = await service.cancelDelegateTask("t-missing");
  assert.ok(!missing.ok);
  assert.equal(missing.error.code, "not_found");
});

test("delegation: a kernel that declares no delegate capability is refused locally", async () => {
  const { k, service } = await setup(ALL);
  const before = k.requests.length;
  const refused = await service.delegate();
  assert.ok(!refused.ok);
  assert.equal(refused.error.code, "not_implemented");
  const cancelRefused = await service.cancelDelegateTask("t-5e0a7c41b9d24f6e8a13c0d7f2e4b916");
  assert.ok(!cancelRefused.ok);
  assert.equal(cancelRefused.error.code, "not_implemented");
  const replyRefused = await service.delegateReply({ op: "list" });
  assert.ok(!replyRefused.ok);
  assert.equal(replyRefused.error.code, "not_implemented");
  assert.equal(k.requests.slice(before).filter((r) => r.path.startsWith("/v2/delegate")).length, 0);
});

test("call events feed the recent-calls ring, newest last", async () => {
  const { k, c, service } = await setup();
  const seen: number[] = [];
  c.on("calls", (calls: unknown[]) => seen.push(calls.length));
  const call = (n: number) => ({ tool: "exec_run", device: "d1", caller: "u", oauth_client: null, status: "ok", error: null, duration_ms: n });
  for (let i = 1; i <= 3; i++) k.emit("call", call(i));
  const deadline = Date.now() + 3000;
  while (service.recentCalls().length < 3 && Date.now() < deadline) await new Promise((r) => setTimeout(r, 10));
  assert.deepEqual(service.recentCalls().map((x) => x.duration_ms), [1, 2, 3]);
  assert.ok(seen.length >= 1);
});

test("PATCH /v2/config: edits apply to the document, If-Match is sent, and a stale, invalid or unappliable patch writes nothing", async () => {
  const { k, service } = await setup();
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  const edits = [
    { path: "/agent/backends/git-tools", value: { transport: "stdio", command: ["git", "mcp-server"], policy: "shared" } },
    { path: "/agent/authz/tag:ops", value: { backends: ["git-tools"], tools: ["fs_read"] } },
  ];
  const stale = await service.patchConfig({ edits, etag: `sha256-${"0".repeat(64)}`, dryRun: false });
  assert.ok(!stale.ok);
  assert.equal(stale.error.code, "precondition_failed");
  assert.equal(stale.error.current_etag, cfg.data.etag);

  const dry = await service.patchConfig({ edits, etag: cfg.data.etag, dryRun: true });
  assert.ok(dry.ok);
  assert.equal(dry.data.applied, false);
  assert.equal(k.panel.writes.length, 0, "a dry run writes nothing");
  const sent = last(k, "PATCH", "/v2/config");
  assert.deepEqual(sent?.body, { edits, dry_run: true });
  assert.equal(sent?.ifMatch, `"${cfg.data.etag}"`);

  const saved = await service.patchConfig({ edits, etag: cfg.data.etag, dryRun: false });
  assert.ok(saved.ok);
  assert.equal(saved.data.applied, true);
  assert.equal(saved.data.restart_required, false, "agent settings reload without a restart");
  assert.equal(k.panel.writes.length, 1);
  const after = await service.getConfig();
  assert.ok(after.ok);
  const agent = (after.data.parsed as { agent: { backends: Record<string, unknown>; authz: Record<string, unknown> } }).agent;
  assert.deepEqual(agent.backends["git-tools"], { transport: "stdio", command: ["git", "mcp-server"], policy: "shared" });
  assert.deepEqual(agent.authz["tag:ops"], { backends: ["git-tools"], tools: ["fs_read"] });

  // An edit that goes through a list is refused whole, and nothing from the batch is written.
  const through = await service.patchConfig({
    edits: [{ path: "/agent/disabled_tools", value: ["exec_run"] }, { path: "/agent/backends/git-tools/command/0", value: "x" }],
    etag: after.data.etag,
    dryRun: false,
  });
  assert.ok(!through.ok);
  assert.equal(through.error.code, "conflict");
  assert.equal(k.panel.writes.length, 1);

  // A document the kernel would reject answers config_invalid with nothing written.
  const broken = await service.patchConfig({ edits: [{ path: "/agent/backends/BROKEN", value: { transport: "stdio", command: ["x"], policy: "shared" } }], etag: after.data.etag, dryRun: false });
  assert.ok(!broken.ok);
  assert.equal(broken.error.code, "config_invalid");
  assert.equal(k.panel.writes.length, 1);
});

test("backend env: values go to the kernel's private store and come back as names only", async () => {
  const { k, service } = await setup();
  const secret = "sk-test-secret-value";
  const first = await service.patchBackendEnv({ name: "github", set: { GITHUB_TOKEN: secret, DEBUG: "1" }, unset: [] });
  assert.deepEqual(first, { ok: true, data: { name: "github", names: ["DEBUG", "GITHUB_TOKEN"] } });
  const sent = last(k, "PATCH", "/v2/backends/github/env");
  assert.deepEqual(sent?.body, { set: { GITHUB_TOKEN: secret, DEBUG: "1" } }, "an empty unset is left out of the body");
  assert.deepEqual(k.panel.envValues("github"), { GITHUB_TOKEN: secret, DEBUG: "1" });
  assert.ok(!JSON.stringify(first).includes(secret));

  const second = await service.patchBackendEnv({ name: "github", set: {}, unset: ["DEBUG"] });
  assert.deepEqual(second, { ok: true, data: { name: "github", names: ["GITHUB_TOKEN"] } });
  assert.deepEqual(last(k, "PATCH", "/v2/backends/github/env")?.body, { unset: ["DEBUG"] });
  assert.deepEqual(k.panel.envValues("github"), { GITHUB_TOKEN: secret });

  // Neither the status nor the config the panel reads ever carries a value.
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  assert.ok(!JSON.stringify(cfg.data).includes(secret));
  assert.ok(!JSON.stringify(k.currentStatus).includes(secret));
});

test("backend env: a name the policy refuses answers env_denied with the variable named, and nothing is stored", async () => {
  const { k, service } = await setup();
  const r = await service.patchBackendEnv({ name: "github", set: { LD_PRELOAD: "/tmp/x.so" }, unset: [] });
  assert.ok(!r.ok);
  assert.equal(r.error.code, "invalid_args");
  assert.equal(r.error.reason, "env_denied");
  assert.equal(r.error.field, "set.LD_PRELOAD");
  assert.deepEqual(k.panel.envValues("github"), {});
});

test("backend env: clearing a backend removes every variable and is not an error when there were none", async () => {
  const { k, service } = await setup();
  assert.ok((await service.patchBackendEnv({ name: "git-tools", set: { A: "1" }, unset: [] })).ok);
  assert.deepEqual(await service.clearBackendEnv("git-tools"), { ok: true });
  assert.equal(last(k, "DELETE", "/v2/backends/git-tools/env")?.path, "/v2/backends/git-tools/env");
  assert.deepEqual(k.panel.envValues("git-tools"), {});
  assert.deepEqual(await service.clearBackendEnv("git-tools"), { ok: true });
});

test("backend env needs config.write", async () => {
  const { service } = await setup(ALL.filter((c) => c !== "config.write"));
  const r = await service.patchBackendEnv({ name: "github", set: { A: "1" }, unset: [] });
  assert.ok(!r.ok);
  assert.ok(!(await service.clearBackendEnv("github")).ok);
});

test("the status lists the configured backends with their variable names, and a removed backend loses its variables", async () => {
  const { k, c, service } = await setup();
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  const stdio = { transport: "stdio", command: ["npx", "srv"], policy: "shared" };
  assert.ok((await service.patchBackendEnv({ name: "github", set: { GITHUB_TOKEN: "t" }, unset: [] })).ok);
  const added = await service.patchConfig({ edits: [{ path: "/agent/backends/github", value: stdio }, { path: "/agent/backends/remote", value: { transport: "http", url: "http://localhost:9/mcp", policy: "shared" } }], etag: cfg.data.etag, dryRun: false });
  assert.ok(added.ok);
  const names = (): string[][] => {
    const s = c.snapshot.connection;
    return s.kind === "connected" ? s.status.backends.map((b) => [b.name, ...(b.env_names ?? [])]) : [];
  };
  const wait = async (want: string[][]): Promise<void> => {
    const deadline = Date.now() + 3000;
    while (JSON.stringify(names()) !== JSON.stringify(want) && Date.now() < deadline) await new Promise((r) => setTimeout(r, 10));
    assert.deepEqual(names(), want);
  };
  await wait([["github", "GITHUB_TOKEN"], ["remote"]]);

  const mid = await service.getConfig();
  assert.ok(mid.ok);
  assert.ok((await service.patchConfig({ edits: [{ path: "/agent/backends/github", delete: true }], etag: mid.data.etag, dryRun: false })).ok);
  assert.deepEqual(k.panel.envValues("github"), {}, "deleting the backend drops its variables");
  await wait([["remote"]]);
});

test("PATCH /v2/config delete removes a key and leaves the rest of the document alone", async () => {
  const { k, service } = await setup();
  const cfg = await service.getConfig();
  assert.ok(cfg.ok);
  const first = await service.patchConfig({ edits: [{ path: "/agent/disabled_tools", value: ["exec_run"] }], etag: cfg.data.etag, dryRun: false });
  assert.ok(first.ok);
  const mid = await service.getConfig();
  assert.ok(mid.ok);
  const gone = await service.patchConfig({ edits: [{ path: "/agent/disabled_tools", delete: true }], etag: mid.data.etag, dryRun: false });
  assert.ok(gone.ok);
  assert.equal(gone.data.diff[0]?.op, "remove");
  const end = JSON.parse(k.panel.content) as Record<string, unknown>;
  assert.equal("disabled_tools" in ((end.agent as Record<string, unknown>) ?? {}), false);
  assert.deepEqual(end.node, { name: "win-dev-01", roles: ["agent"] });
});
test("the gateway reach is replaced as a whole: access, hosts and the listen scope all apply now", async () => {
  const { k, service } = await setup();
  const hot = await service.updateGateway({ listen: ":8080", access: ["localhost", "lan", "10.0.0.0/8"], hosts: ["xmesh.home.example"] });
  assert.deepEqual(hot, {
    ok: true,
    data: { listen: ":8080", access: ["localhost", "lan", "10.0.0.0/8"], hosts: ["xmesh.home.example"], restart_required: false, apply_errors: [] },
  });
  assert.deepEqual(last(k, "PUT", "/v2/gateway")?.body, { listen: ":8080", access: ["localhost", "lan", "10.0.0.0/8"], hosts: ["xmesh.home.example"] });
  assert.ok(k.currentStatus.gateway?.addresses.some((a) => a.url === "http://xmesh.home.example:8080/mcp"), "the status follows the new reach");

  const cold = await service.updateGateway({ listen: "127.0.0.1:8080", access: ["localhost"], hosts: [] });
  assert.ok(cold.ok);
  assert.equal(cold.data.restart_required, false);
  assert.equal(k.currentStatus.restart_required, false);
  assert.deepEqual(k.currentStatus.gateway?.addresses.map((a) => a.kind), ["localhost"], "loopback only: one address");

  const bad = await service.updateGateway({ listen: ":8080", access: ["192.168.1.999"], hosts: [] });
  assert.ok(!bad.ok);
  assert.equal(bad.error.code, "config_invalid");
  assert.ok((bad.error.diagnostics?.length ?? 0) >= 1);
});

test("rotating the gateway token rewrites its file; the page only learns the name and the time", async () => {
  const { k, service } = await setup();
  const file = path.join(k.tokenDir, "default.pat");
  const before = fs.readFileSync(file, "utf8").trim();
  const r = await service.rotateGatewayPat();
  assert.ok(r.ok);
  assert.deepEqual(Object.keys(r.data).sort(), ["modified_at", "name"]);
  assert.equal(r.data.name, "default");
  const after = fs.readFileSync(file, "utf8").trim();
  assert.notEqual(after, before, "the token file has the new token");
  assert.equal(JSON.stringify(r).includes(after), false, "the new token is not in what the page receives");
  assert.ok(last(k, "POST", "/v2/pats/default/rotate"));
});

test("without a default PAT, rotation is refused and nothing is rotated", async () => {
  const { k, service } = await setup();
  assert.deepEqual(await service.deletePat("default"), { ok: true });
  const r = await service.rotateGatewayPat();
  assert.ok(!r.ok);
  assert.equal(r.error.code, "not_found");
  assert.equal(last(k, "POST", "/v2/pats/default/rotate"), undefined);
});

test("the copy path reads the default PAT's token from its file, the same one the kernel stores", async () => {
  const { k, c } = await setup();
  const token = await new GatewayCredentials(c).read();
  assert.equal(token, k.panel.tokenOf("default"));
  assert.ok(token.length >= 32, "the kernel's tokens are long");
});


test("deny edits ignore a planted predictable temporary symlink", { skip: process.platform === "win32" }, async () => {
  const { service } = await setup();
  const file = path.join(root,"deny.yaml"), victim = path.join(root,"victim");
  fs.writeFileSync(file,"[]\n"); fs.writeFileSync(victim,"keep");
  fs.symlinkSync(victim,`${file}.${process.pid}.tmp`);
  const config = await service.getConfig();
  assert.ok(config.ok);
  service.getConfig = async () => ({ ok: true, data: { ...config.data, parsed: { agent: { cwd_policy: { deny_file:file } } } } });
  const saved = await service.writeDenyFile({text:'- "/private"\n',etag:etagOf("[]\n")});
  assert.ok(saved.ok,JSON.stringify(saved));
  assert.equal(fs.readFileSync(victim,"utf8"),"keep");
  assert.equal(fs.readFileSync(file,"utf8"),'- "/private"\n');
  assert.equal(fs.readdirSync(root).some(x => x.startsWith(".xmesh-deny-")),false);
});
