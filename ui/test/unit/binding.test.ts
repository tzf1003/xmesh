import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { test } from "node:test";
import { DesktopBinding, bindingTarget, runBindingCli, waitForBindingNode } from "../../src/main/binding";
import { ShellController } from "../../src/main/controller";
import { discoverInstances } from "../../src/main/discovery";
import { createHandlers, type HandlerDeps } from "../../src/main/handlers";
import { translator } from "../../src/shared/i18n";
import { CHANNELS } from "../../src/shared/ipc";
import { FakeKernel } from "../../testserver/server";

const token = `xmb1_${Buffer.alloc(32, 17).toString("base64url")}`;
const fp = "3a".repeat(32);
const server = "https://xn--bcher-kva.example:444";
const link = `xmesh://bind?v=1&server=${encodeURIComponent(server)}&token=${token}&fp=${fp}`;
const connect = { link: `xmesh://connect?server=${encodeURIComponent(server)}` };
const target = { node: "node-a", boot: "b1", stateDir: path.resolve("state", "node-a"),
  workspace: { cwd: path.resolve("work"), allow: [path.resolve("work"), path.resolve("docs")], etag: "version1" } };
const t = translator("en");
type Deps = ConstructorParameters<typeof DesktopBinding>[0];

function fixture(overrides: Partial<Deps> = {}) {
  const prompts: Parameters<Deps["confirm"]>[0][] = [];
  const commands: Parameters<Deps["run"]>[0][] = [];
  const binding = new DesktopBinding({
    t, clipboard: async () => link, target: async () => target,
    postConnect: async () => assert.fail("direct binding must stay local until CLI confirmation"),
    confirm: async prompt => { prompts.push(prompt); return true; },
    run: async command => { commands.push(command); return { ok: true }; },
    ...overrides,
  });
  return { binding, prompts, commands };
}

const code = "ABCD2345XY";
const device = Buffer.alloc(32, 251).toString("base64url");
const email = "owner+desktop@example.test";
const start = () => ({ status: 201, body: {
  code, device_code: device, expires_at: new Date(Date.now() + 600_000).toISOString(), interval: 2,
} });
const approved = { status: 200, body: { url: link, email } };
type Reply = Awaited<ReturnType<Deps["postConnect"]>>;

function pairing(replies: (Reply | Error)[], choices: boolean[], overrides: Partial<Deps> = {}) {
  const requests: Parameters<Deps["postConnect"]>[] = [];
  const prompts: Parameters<Deps["confirm"]>[0][] = [];
  const order: string[] = [];
  const { binding, commands } = fixture({
    confirm: async prompt => {
      prompts.push(prompt);
      order.push(prompt.confirmLabel);
      return choices.shift() ?? false;
    },
    postConnect: async (origin, secret) => {
      requests.push([origin, secret]);
      order.push(secret ? "poll" : "start");
      const reply = replies.shift();
      if (reply instanceof Error) throw reply;
      return reply ?? { status: 400 };
    },
    ...overrides,
  });
  return { binding, commands, prompts, requests, order };
}

test("connect gates both requests and reviews the authorizing account with the pinned local binding", async () => {
  for (const locale of ["zh", "en"] as const) {
    const t = translator(locale);
    const { binding, prompts, commands, requests, order } = pairing([start(), approved], [true, true, true], { t });
    const result = await binding.request(connect);
    assert.deepEqual(result, { ok: true, data: t("binding.bound", { node: target.node }) });
    assert.deepEqual(order, [t("connect.start"), "start", t("connect.entered"), "poll", t("binding.confirm")]);
    assert.deepEqual(requests, [[server, undefined], [server, device]]);
    assert.ok(prompts.every(p => p.detail.includes(server) && p.detail.includes(target.node) && p.cancelLabel === t("dialog.cancel")));
    assert.ok(prompts[0]!.detail.includes(t("connect.consent")));
    assert.match(prompts[1]!.detail, /命令启动/);
    assert.ok(prompts[1]!.detail.includes(code));
    for (const value of [email, fp, target.stateDir, target.workspace.cwd, ...target.workspace.allow]) {
      assert.ok(prompts[2]!.detail.includes(value));
    }
    assert.deepEqual(commands, [{ op: "bind", stateDir: target.stateDir, link }]);
    assert.ok(!JSON.stringify([prompts, result]).includes(device));
    assert.doesNotMatch(JSON.stringify([prompts, result]), /xmesh:\/\/|xmb1_/);
    assert.ok(!JSON.stringify(result).includes(email));
  }
});

test("connect requires local setup and allows cancellation at every prompt", async () => {
  const setup = pairing([], [true], { target: async () => undefined });
  assert.deepEqual(await setup.binding.request(connect), { ok: false, error: { code: "not_ready", message: t("connect.setup") } });
  assert.deepEqual([setup.requests, setup.prompts, setup.commands], [[], [], []]);
  const invalid = pairing([], [true], { clipboard: async () => connect.link });
  for (const action of ["paste", { link: `${connect.link}&v=1` }] as const) assert.equal((await invalid.binding.request(action)).ok, false);
  assert.deepEqual([invalid.requests, invalid.prompts, invalid.commands], [[], [], []]);
  for (let accepted = 0; accepted <= 2; accepted++) {
    const f = pairing([start(), approved], [...Array<boolean>(accepted).fill(true), false]);
    assert.deepEqual(await f.binding.request(connect), { ok: true, data: null });
    assert.equal(f.requests.length, accepted);
    assert.equal(f.prompts.length, accepted + 1);
    assert.equal(f.commands.length, 0);
  }
});

test("pending and network errors reuse the code on manual retries at least two seconds apart", async context => {
  context.mock.timers.enable({ apis: ["Date", "setTimeout"], now: Date.now() });
  const flush = () => new Promise<void>(resolve => setImmediate(resolve));
  const f = pairing([new Error(link), start(), { status: 202, body: { pending: true } }, new Error(device), approved],
    [true, true, true, true, true, true]);
  const pending = f.binding.request(connect);
  await flush();
  assert.equal(f.requests.length, 3);
  assert.ok(f.prompts[1]!.detail.includes(t("connect.failed")));
  assert.ok(f.prompts[3]!.detail.includes(t("connect.pending")));
  for (let attempt = 0; attempt < 2; attempt++) {
    context.mock.timers.tick(1999);
    await flush();
    assert.equal(f.requests.length, 3 + attempt);
    context.mock.timers.tick(1);
    await flush();
  }
  assert.ok((await pending).ok);
  assert.deepEqual(f.requests.slice(2), [[server, device], [server, device], [server, device]]);
  for (const prompt of f.prompts.slice(3, 5)) {
    assert.equal(prompt.confirmLabel, t("connect.retry"));
    assert.ok(prompt.detail.includes(code));
  }
  assert.ok(!JSON.stringify(f.prompts).includes(device));
  assert.ok(!JSON.stringify(f.prompts).includes(token));
  assert.equal(f.commands.length, 1);
});

test("expiry while entering the code or HTTP 410 requires a new user-approved start", async context => {
  context.mock.timers.enable({ apis: ["Date"], now: Date.now() });
  const stale = pairing([start(), approved], [], { confirm: async prompt => {
    if (prompt.detail.includes(t("connect.expired"))) return false;
    if (prompt.detail.includes(code)) context.mock.timers.tick(600_000);
    return true;
  } });
  assert.deepEqual(await stale.binding.request(connect), { ok: true, data: null });
  assert.equal(stale.requests.length, 1);
  assert.equal(stale.commands.length, 0);
  const renewed = start();
  renewed.body.code = "6789XYZABC";
  renewed.body.device_code = Buffer.alloc(32, 23).toString("base64url");
  const f = pairing([start(), { status: 410 }, renewed, approved], [true, true, true, true, true]);
  assert.ok((await f.binding.request(connect)).ok);
  assert.ok(f.prompts[2]!.detail.includes(t("connect.expired")));
  assert.ok(f.prompts[3]!.detail.includes(renewed.body.code));
  assert.deepEqual(f.requests, [[server, undefined], [server, device], [server, undefined], [server, renewed.body.device_code]]);
  assert.equal(f.commands.length, 1);
});

test("malformed challenges cannot trigger polling or show server diagnostics", async () => {
  const invalid = [null, [], {}, ...[
    { code: code.toLowerCase() }, { code: "ABCDE-12345" }, { code: "123456789" }, { code: 1234567890 },
    { device_code: device + "=" }, { device_code: device.slice(1) }, { device_code: device.slice(0, -1) + "B" },
    { interval: 0 }, { interval: "2" }, { expires_at: "2099-02-30T00:00:00Z" }, { expires_at: "2099-01-01" }, { extra: link },
  ].map(change => ({ ...start().body, ...change }))];
  for (const body of invalid) {
    const f = pairing([{ status: 201, body }], [true]);
    assert.deepEqual(await f.binding.request(connect), { ok: false, error: { code: "invalid_response", message: t("connect.invalid") } });
    assert.equal(f.prompts.length, 1);
    assert.equal(f.requests.length, 1);
    assert.equal(f.commands.length, 0);
  }
});

test("approval requires a same-origin bind link and one displayable account email", async () => {
  for (const reply of [
    { status: 202, body: { pending: false } }, { status: 202, body: { pending: true, url: link } },
    { status: 307, body: approved.body }, { status: 200, body: null }, { status: 200, body: { url: link } },
    ...[link.replace("%3A444", "%3A445"), link.replace(".example", ".other"), connect.link, link + "&extra=1",
      link.replace(token, `xmb1_${device}`), link.replace(fp, "bad")].map(url => ({ status: 200, body: { url, email } })),
    ...["", "a@b@c", "not an email", `${email}\nadmin`, `user\u202e@example.org`, `${device}@example.org`, `${token}@example.org`,
      "x".repeat(65) + "@example.org", null].map(email => ({ status: 200, body: { url: link, email } })),
  ]) {
    const f = pairing([start(), reply], [true, true, true]);
    assert.deepEqual(await f.binding.request(connect), { ok: false, error: { code: "invalid_response", message: t("connect.invalid") } });
    assert.equal(f.prompts.length, 2);
    assert.equal(f.commands.length, 0);
  }
});

test("pairing holds the binding lock through poll and checks the original node before and after review", async () => {
  let release!: (value: Reply) => void;
  const poll = new Promise<Reply>(resolve => { release = resolve; });
  const f = pairing([], [true, true, true], { postConnect: async (_origin, secret) => secret ? poll : start() });
  const pending = f.binding.request(connect);
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.equal(f.prompts.length, 2);
  for (const action of [connect, { link }, "paste", "unbind"] as const) {
    const result = await f.binding.request(action);
    assert.ok(!result.ok && result.error.code === "busy");
  }
  release(approved);
  assert.ok((await pending).ok);
  assert.equal(f.commands.length, 1);
  assert.deepEqual(await f.binding.request(connect), { ok: true, data: null });
  for (const changeAt of [2, 3]) {
    let reads = 0;
    const changed = pairing([start(), approved], [true, true, true], {
      target: async () => ++reads === changeAt ? { ...target, boot: "restarted" } : target,
    });
    const result = await changed.binding.request(connect);
    assert.ok(!result.ok && result.error.code === "changed");
    assert.equal(changed.prompts.length, changeAt);
    assert.equal(changed.commands.length, 0);
  }
});

test("native review shows server, SPKI, node, state and working directories for both link sources", async () => {
  const { binding, prompts, commands } = fixture();
  for (const action of ["paste", { link }] as const) {
    const result = await binding.request(action);
    assert.ok(result.ok && result.data?.includes(target.node));
    const detail = prompts.at(-1)!.detail;
    for (const part of [server, fp, "SPKI SHA-256", target.node, target.stateDir, target.workspace.cwd, ...target.workspace.allow]) {
      assert.ok(detail.includes(part));
    }
    assert.doesNotMatch(JSON.stringify([prompts, result]), /xmb1_|xmesh:\/\//);
    assert.deepEqual(commands.at(-1), { op: "bind", link, stateDir: target.stateDir });
  }
});

test("invalid links, missing setup and cancellation never invoke the CLI", async () => {
  const invalid = fixture({ clipboard: async () => `${link}&cmd=run` });
  assert.equal((await invalid.binding.request("paste")).ok, false);
  assert.equal(invalid.prompts.length, 0);
  assert.equal(invalid.commands.length, 0);
  const offline = fixture({ target: async () => undefined });
  assert.deepEqual(await offline.binding.request({ link }), { ok: false, error: { code: "not_ready", message: t("binding.setup") } });
  assert.equal(offline.prompts.length, 0);
  assert.equal(offline.commands.length, 0);
  const cancelled = fixture({ confirm: async () => false });
  for (const action of ["paste", "unbind", { link }] as const) {
    assert.deepEqual(await cancelled.binding.request(action), { ok: true, data: null });
  }
  assert.equal(cancelled.commands.length, 0);
});

test("a second activation cannot replace a pending review and a stale review cannot run", async () => {
  let approve!: (accepted: boolean) => void;
  const { binding, commands } = fixture({ confirm: () => new Promise(resolve => { approve = resolve; }) });
  const first = binding.request({ link });
  const other = await binding.request({ link: link.replace(fp, "0".repeat(64)) });
  assert.ok(!other.ok && other.error.code === "busy");
  assert.equal(commands.length, 0);
  approve(true);
  assert.equal((await first).ok, true);
  assert.deepEqual(commands, [{ op: "bind", link, stateDir: target.stateDir }]);

  for (const next of [undefined, { ...target, boot: "b2" }, { ...target, stateDir: "/other" },
    { ...target, workspace: { ...target.workspace, etag: "version2" } }]) {
    let read = 0;
    const changed = fixture({ target: async () => ++read === 1 ? target : next });
    const result = await changed.binding.request("paste");
    assert.ok(!result.ok && result.error.code === "changed");
    assert.equal(changed.commands.length, 0);
  }
});

test("unbind confirms the selected state directory without accessing the clipboard", async () => {
  const { binding, commands, prompts } = fixture({ clipboard: async () => { throw new Error(); } });
  const result = await binding.request("unbind");
  assert.ok(result.ok && result.data?.includes(target.node));
  assert.ok(prompts[0]!.detail.includes(target.stateDir));
  assert.deepEqual(commands, [{ op: "unbind", stateDir: target.stateDir }]);
});

test("clipboard, control, prompt and CLI failures expose only static messages", async () => {
  const fail = async (): Promise<never> => { throw new Error(link); };
  for (const overrides of [{ clipboard: fail }, { target: fail }, { confirm: fail }, { run: fail }, { run: async () => ({ ok: false as const }) }]) {
    const result = await fixture(overrides).binding.request("paste");
    assert.ok(!result.ok);
    assert.ok([t("binding.unavailable"), t("binding.failed")].includes(result.error.message));
    assert.doesNotMatch(JSON.stringify(result), /xmesh:\/\/|xmb1_/);
  }
});

test("binding IPC accepts two fixed actions and cannot supply a URL, confirmation, or path", async () => {
  const seen: string[] = [];
  const handle = createHandlers({ binding: async action => { seen.push(action); return { ok: true, data: null }; } } as HandlerDeps).get(CHANNELS.binding)!;
  for (const args of [[], ["bind"], [link], [{ link }], ["unbind", target.stateDir], ["paste", true], [null]]) {
    assert.equal((await handle(...args) as { ok: boolean }).ok, false);
  }
  await handle("paste");
  await handle("unbind");
  assert.deepEqual(seen, ["paste", "unbind"]);
  const web = createHandlers({} as HandlerDeps).get(CHANNELS.binding)!;
  assert.equal((await web("paste") as { ok: boolean }).ok, false);
});

test("cold activation waits for its running local node, requires an effective setup and matches the manifest", async context => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "binding-"));
  const stateDir = path.join(root, "local");
  const paths = { state_dir: stateDir, config_file: path.join(stateDir, "xmesh.yaml"), log_dir: null, audit_dir: null };
  const kernel = await FakeKernel.start({ capabilities: ["status", "events", "config.read"], status: { paths, workspaces: [] } });
  const controller = new ShellController({ discover: () => discoverInstances(root), getLoginItem: () => false, setLoginItem() {} });
  context.after(async () => {
    await controller.stop();
    await kernel.stop();
    fs.rmSync(root, { recursive: true, force: true });
  });
  assert.equal(await bindingTarget(controller, root, true), undefined);
  const manifest = kernel.writeManifest(root, "local");
  controller.start();
  await waitForBindingNode(controller);
  assert.equal(controller.snapshot.connection.kind, "connected");
  assert.equal(await bindingTarget(controller, root, true), undefined);
  const config = JSON.stringify({ agent: { default_cwd: root, cwd_policy: { allow: [root] } } });
  kernel.panel.setContent(config, false);
  assert.equal(await bindingTarget(controller, root, true), undefined);
  kernel.panel.setContent(config);
  const current = await bindingTarget(controller, root, true);
  assert.equal(current?.stateDir, stateDir);
  assert.equal(current?.workspace?.cwd, root);
  assert.deepEqual(current?.workspace?.allow, [root]);
  kernel.setStatus({ lifecycle: "stopping" });
  assert.equal(await bindingTarget(controller, root, true), undefined);
  kernel.setStatus({ lifecycle: "running", paths: { ...paths, config_file: "" } });
  kernel.panel.setContent("BROKEN");
  assert.equal((await bindingTarget(controller, root, false))?.stateDir, stateDir);
  for (const other of ["", "relative", root, path.join(root, "another")]) {
    kernel.setStatus({ paths: { ...paths, state_dir: other } });
    assert.equal(await bindingTarget(controller, root, false), undefined);
  }
  kernel.setStatus({ paths });
  fs.unlinkSync(manifest);
  assert.equal(await bindingTarget(controller, root, false), undefined);
});

test("bundled CLI receives exact argv and the complete link on stdin, with bounded JSON results", { skip: process.platform === "win32" }, async context => {
  const resources = fs.mkdtempSync(path.join(os.tmpdir(), "binding-cli-"));
  context.after(() => fs.rmSync(resources, { recursive: true, force: true }));
  const bin = path.join(resources, "bin", "xmesh");
  const stateDir = path.join(resources, "state with spaces");
  const bind = { op: "bind" as const, stateDir, link };
  assert.deepEqual(await runBindingCli(bind, resources), { ok: false });
  fs.mkdirSync(path.dirname(bin));
  const fake = (code: string) => fs.writeFileSync(bin, `#!/usr/bin/env node\n${code}\n`, { mode: 0o700 });
  const digest = createHash("sha256").update(link).digest("hex");
  fake(`const args = process.argv.slice(2), input = require("node:fs").readFileSync(0);
    const bind = args[0] === "bind";
    const expected = [bind ? "bind" : "unbind", "--state-dir", ${JSON.stringify(stateDir)}, ...(bind ? ["--stdin", "--yes"] : []), "--json"];
    if (JSON.stringify(args) !== JSON.stringify(expected)) process.exit(2);
    if (bind ? require("node:crypto").createHash("sha256").update(input).digest("hex") !== "${digest}" : input.length !== 0) process.exit(3);
    console.log(JSON.stringify(bind ? {ok:true, tenant_id:"tenant", device_id:"device"} : {ok:true}));`);
  assert.deepEqual(await runBindingCli(bind, resources), { ok: true });
  assert.deepEqual(await runBindingCli({ op: "unbind", stateDir }, resources), { ok: true });
  for (const code of ["console.log('{}')", "console.log('not JSON')", "console.log('{\"ok\":true}')", "console.log(' '.repeat(70000))",
    'process.stderr.write(require("node:fs").readFileSync(0)); process.exitCode = 1']) {
    fake(code);
    assert.deepEqual(await runBindingCli(bind, resources), { ok: false });
  }
});

test("nonzero packaged CLI codes map to local bilingual messages and never expose stdout", { skip: process.platform === "win32" }, async context => {
  const resources = fs.mkdtempSync(path.join(os.tmpdir(), "binding-cli-code-"));
  context.after(() => fs.rmSync(resources, { recursive: true, force: true }));
  const bin = path.join(resources, "bin", "xmesh");
  const bind = { op: "bind" as const, stateDir: target.stateDir, link };
  fs.mkdirSync(path.dirname(bin));
  const codes = [
    ["bind_timeout", "binding.timeout"], ["bind_network", "binding.network"],
    ["bind_certificate", "binding.certificate"], ["bind_link", "binding.linkExpired"],
    ["bind_rejected", "binding.rejected"], ["bind_busy", "binding.inProgress"],
    ["bind_state", "binding.stateFailed"], ["bind_pending", "binding.pending"],
    ["bind_changed", "binding.stateChanged"],
  ] as const;
  for (const [code, messageKey] of codes) {
    fs.writeFileSync(bin, `#!/usr/bin/env node\nprocess.stdout.write(JSON.stringify({ok:false,code:${JSON.stringify(code)},error:${JSON.stringify(link)}})); process.exitCode=7;\n`, { mode: 0o700 });
    const direct = await runBindingCli({ op: "bind", stateDir: target.stateDir, link }, resources);
    assert.deepEqual(direct, { ok: false, messageKey });
    for (const locale of ["zh", "en"] as const) {
      const local = translator(locale);
      const result = await fixture({ t: local, run: command => runBindingCli(command, resources) }).binding.request("paste");
      assert.deepEqual(result, { ok: false, error: { code: "cli_failed", message: local(messageKey) } });
      assert.doesNotMatch(JSON.stringify(result), /bind_|xmesh:\/\/|xmb1_/);
      assert.ok(!JSON.stringify(result).includes(link));
      assert.doesNotMatch(local(messageKey), /bind_|xmesh:\/\/|xmb1_/);
    }
  }
  fs.writeFileSync(bin, `#!/usr/bin/env node\nprocess.stdout.write(JSON.stringify({ok:false,code:"future_code",error:${JSON.stringify(link)}})); process.exitCode=7;\n`, { mode: 0o700 });
  assert.deepEqual(await runBindingCli(bind, resources), { ok: false });
  fs.writeFileSync(bin, `#!/usr/bin/env node\nprocess.stdout.write(JSON.stringify({ok:false,error:${JSON.stringify(link)}})); process.exitCode=7;\n`, { mode: 0o700 });
  assert.deepEqual(await runBindingCli(bind, resources), { ok: false });
  fs.writeFileSync(bin, `#!/usr/bin/env node\nprocess.stdout.write(JSON.stringify({ok:false,code:"bind_network",error:${JSON.stringify(link)}}));\n`, { mode: 0o700 });
  assert.deepEqual(await runBindingCli(bind, resources), { ok: false });
});
