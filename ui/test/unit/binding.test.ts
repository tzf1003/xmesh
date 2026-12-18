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
const target = { node: "node-a", boot: "b1", stateDir: path.resolve("state", "node-a"),
  workspace: { cwd: path.resolve("work"), allow: [path.resolve("work"), path.resolve("docs")], etag: "version1" } };
const t = translator("en");
type Deps = ConstructorParameters<typeof DesktopBinding>[0];

function fixture(overrides: Partial<Deps> = {}) {
  const prompts: Parameters<Deps["confirm"]>[0][] = [];
  const commands: Parameters<Deps["run"]>[0][] = [];
  const binding = new DesktopBinding({
    t, clipboard: async () => link, target: async () => target,
    confirm: async prompt => { prompts.push(prompt); return true; },
    run: async command => { commands.push(command); return true; },
    ...overrides,
  });
  return { binding, prompts, commands };
}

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
  for (const overrides of [{ clipboard: fail }, { target: fail }, { confirm: fail }, { run: fail }, { run: async () => false }]) {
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
  assert.equal(await runBindingCli(bind, resources), false);
  fs.mkdirSync(path.dirname(bin));
  const fake = (code: string) => fs.writeFileSync(bin, `#!/usr/bin/env node\n${code}\n`, { mode: 0o700 });
  const digest = createHash("sha256").update(link).digest("hex");
  fake(`const args = process.argv.slice(2), input = require("node:fs").readFileSync(0);
    const bind = args[0] === "bind";
    const expected = [bind ? "bind" : "unbind", "--state-dir", ${JSON.stringify(stateDir)}, ...(bind ? ["--stdin", "--yes"] : []), "--json"];
    if (JSON.stringify(args) !== JSON.stringify(expected)) process.exit(2);
    if (bind ? require("node:crypto").createHash("sha256").update(input).digest("hex") !== "${digest}" : input.length !== 0) process.exit(3);
    console.log(JSON.stringify(bind ? {ok:true, tenant_id:"tenant", device_id:"device"} : {ok:true}));`);
  assert.equal(await runBindingCli(bind, resources), true);
  assert.equal(await runBindingCli({ op: "unbind", stateDir }, resources), true);
  for (const code of ["console.log('{}')", "console.log('not JSON')", "console.log('{\"ok\":true}')", "console.log(' '.repeat(70000))",
    'process.stderr.write(require("node:fs").readFileSync(0)); process.exitCode = 1']) {
    fake(code);
    assert.equal(await runBindingCli(bind, resources), false);
  }
});
