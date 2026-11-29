// The panel pages against the fake kernel: each page's main path through the
// real Electron app, with main-process IPC in between.

import { type Page, expect, test } from "@playwright/test";
import * as fs from "node:fs";
import * as path from "node:path";
import { spawnSync } from "node:child_process";
import type { Capability } from "../../src/shared/control";
import { type Harness, launch, navigate } from "./helpers";

const ALL: Capability[] = ["status", "events", "peers", "sessions", "drain", "config.read", "config.write", "pair", "pats", "ingress", "audit", "gateway"];
const LAN_STATUS = { network: { mode: "lan" as const, node_id: "win-dev-01", tags: ["tag:device"] } };
const FP = "ab".repeat(32);
const PEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n";

let h: Harness;
test.afterEach(async () => {
  await h?.close();
});

async function open(opts: Parameters<typeof launch>[0] = {}, nav?: string): Promise<Page> {
  h = await launch({ ...opts, kernel: { capabilities: ALL, ...opts.kernel } });
  const page = await h.openPanel();
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", /ok|degraded/);
  if (nav) {
    if (nav === "config") {
      await navigate(page, "settings");
      await page.getByTestId("settings-tab-diagnostics").click();
      await page.getByRole("button", { name: "修复配置", exact: true }).click();
    } else if (nav === "audit") {
      await navigate(page, "sessions");
      await page.getByTestId("sessions-tab-history").click();
    } else await navigate(page, nav);
    await expect(page.getByTestId(nav === "config" ? "config-source" : `page-${nav === "audit" ? "sessions" : nav}`)).toBeVisible();
  }
  return page;
}

/** Fails the test when the page tripped its own CSP. */
async function watchCsp(page: Page): Promise<() => Promise<string[]>> {
  await page.evaluate(() => {
    const w = window as unknown as { __csp: string[] };
    w.__csp = [];
    document.addEventListener("securitypolicyviolation", (e) => w.__csp.push(`${e.violatedDirective} ${e.blockedURI}`));
  });
  return () => page.evaluate(() => (window as unknown as { __csp: string[] }).__csp);
}

test("every page renders under the CSP without violations", async () => {
  const page = await open({ kernel: { status: LAN_STATUS } });
  const violations = await watchCsp(page);
  for (const id of ["overview", "runtime", "devices", "sessions", "authz", "ingress", "settings", "mesh"]) {
    await navigate(page, id);
    await expect(page.getByTestId(`page-${id}`)).toBeVisible();
  }
  await navigate(page, "sessions");
  await page.getByTestId("sessions-tab-history").click();
  await expect(page.getByTestId("audit-table")).toBeVisible();
  await navigate(page, "settings");
  await page.getByTestId("settings-tab-diagnostics").click();
  await page.getByRole("button", { name: "修复配置", exact: true }).click();
  await expect(page.getByTestId("config-editor")).toBeVisible();
  await navigate(page, "settings");
  await page.getByTestId("settings-tab-about").click();
  await expect(page.getByTestId("page-about")).toBeVisible();
  await page.getByTestId("settings-tab-general").click();
  await page.getByTestId("settings-maintenance").locator("summary").click();
  await page.getByTestId("settings-open-setup").click();
  await expect(page.getByTestId("page-setup")).toBeVisible();
  expect(await violations()).toEqual([]);
});

test("the wizard renders under the CSP without violations when no node has a config", async () => {
  h = await launch({ publish: false });
  const page = await h.openPanel();
  const violations = await watchCsp(page);
  await expect(page.getByTestId("page-setup")).toBeVisible();
  expect(await violations()).toEqual([]);
});

test("runtime: pause from the page, kill needs a confirmation, resume", async () => {
  const page = await open({}, "runtime");
  await expect(page.getByTestId("page-runtime")).toBeVisible();

  await page.getByTestId("drain-kill").click();
  await expect(page.getByTestId("confirm")).toBeVisible();
  await page.getByTestId("confirm-cancel").click();
  expect(h.kernel.requests.some((r) => r.path === "/v2/drain")).toBe(false);

  await page.getByTestId("drain-kill").click();
  await page.getByTestId("confirm-ok").click();
  await expect.poll(() => h.kernel.requests.find((r) => r.path === "/v2/drain")?.body).toEqual({ mode: "kill" });
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", "draining");

  await page.getByTestId("resume").click();
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", "ok");
});

test("overview: an unavailable Windows L2 shows its reason and degrades the state", async () => {
  const reason = "当前账户无法读取 NTFS 变更日志，Windows L2 需要以管理员（提权）或 LocalSystem 服务运行节点";
  const warning = { code: "sandbox_unavailable" as const, severity: "warning" as const, message: `Windows L2 不可用（sandbox.unavailable）：${reason}` };
  const page = await open({ kernel: { status: { warnings: [warning] } } });
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", "degraded");
  await expect(page.getByTestId("warnings")).toContainText(reason);
});

test("overview: device calls arrive over the event stream", async () => {
  const page = await open();
  await page.locator(".graph-node.self").click();
  await page.getByTestId("inspector-tab-calls").click();
  h.kernel.emit("call", { tool: "exec.run", device: "win-dev-01", caller: "claude", oauth_client: null, status: "ok", error: null, duration_ms: 842 });
  const call = page.getByTestId("inspector-call").filter({ hasText: "exec.run" });
  await expect(call).toContainText("842");
  await expect(call.locator(".inspector-call-direction")).toHaveText("执行");
});

test("devices: peers are listed and a typed fingerprint is required to import a pair", async () => {
  const page = await open({ kernel: { status: LAN_STATUS } }, "devices");
  await expect(page.getByTestId("peers-table")).toBeVisible();

  await page.getByTestId("device-method-documents").click();
  await expect(page.getByTestId("device-panel-documents")).toBeVisible();
  await page.getByTestId("pair-export").click();
  await expect(page.getByTestId("pair-my-fingerprint")).toContainText(h.kernel.panel.localPair.fingerprint.slice(0, 2));

  const doc = { pair: { name: "peer-2", version: 2 as const, device_id: `dev-${FP}`, fingerprint: FP, public_key: "MCowBQYDK2VwAyEAAAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=", tags: ["tag:peer"] } };
  await page.getByTestId("pair-paste").fill(JSON.stringify(doc));
  await expect(page.getByTestId("pair-peer-name")).toHaveText("peer-2");
  await expect(page.getByTestId("pair-import")).toBeDisabled();

  await page.getByTestId("pair-typed").fill("cd".repeat(32));
  await expect(page.getByTestId("pair-mismatch")).toBeVisible();
  await expect(page.getByTestId("pair-import")).toBeDisabled();


  const admin = page.getByRole("checkbox", { name: "tag:admin", exact: true });
  await expect(admin).not.toBeChecked();
  await admin.check();
  await page.getByTestId("pair-typed").fill(FP.toUpperCase());
  await expect(page.getByTestId("pair-import")).toBeEnabled();
  await page.getByTestId("pair-import").click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("pair-done")).toBeVisible();
  // The shared trust store applies the import immediately.
  await expect(page.getByTestId("apply-restart-needed")).toHaveCount(0);
  expect(h.kernel.panel.imported.map((i) => i.name)).toEqual(["peer-2"]);
  expect(h.kernel.panel.imported[0]?.tags).toContain("tag:admin");
});

test("devices: pairing is available on a tailnet node", async () => {
  const page = await open({}, "devices");
  await page.getByTestId("device-method-manual").click();
  await expect(page.getByTestId("pair-manual")).toBeVisible();
});

test("sessions: the busy fixture shows ptys and executions", async () => {
  const page = await open({}, "sessions");
  await expect(page.getByTestId("exec-table")).toBeVisible();
  await expect(page.getByTestId("exec-table")).toContainText("exec.run");
  await page.getByTestId("sessions-tab-resources").click();
  const terminal = h.kernel.panel.sessions.pty[0]!;
  await expect(page.getByTestId("session-resources")).toContainText(terminal.name || terminal.id);
  await expect(page.getByTestId("session-resources")).toContainText(h.kernel.panel.sessions.leases[0]!.resource);
});

test("authz: create a PAT, see its secret once, rotate and delete it", async () => {
  const page = await open({}, "authz");
  await expect(page.getByTestId("pat-claude-code")).toBeVisible();

  await page.getByTestId("pat-create").click();
  await page.getByTestId("pat-name").fill("ci");
  await page.getByTestId("pat-scopes").fill("devices:read\nnot a scope");
  await expect(page.getByTestId("pat-submit")).toBeDisabled();
  await page.getByTestId("pat-scopes").fill("devices:read\nexec:*");
  await page.getByTestId("pat-submit").click();
  const secret = page.getByTestId("pat-secret");
  await expect(secret).toBeVisible();
  const token = (await secret.textContent())?.trim() ?? "";
  expect(token.length).toBeGreaterThan(8);
  await page.getByTestId("pat-secret-close").click();
  await expect(page.getByTestId("pat-secret")).toHaveCount(0);
  await expect(page.getByTestId("pat-ci")).toBeVisible();
  // The secret is not left anywhere in the page.
  expect(await page.content()).not.toContain(token);

  await page.getByTestId("pat-ci").getByRole("button").first().click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("pat-secret")).toBeVisible();
  await page.getByTestId("pat-secret-close").click();

  await page.getByTestId("pat-ci").getByRole("button").nth(1).click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("pat-ci")).toHaveCount(0);
  expect(h.kernel.requests.some((r) => r.method === "DELETE" && r.path === "/v2/pats/ci")).toBe(true);
});

test("ingress: disabled node shows role_disabled branch and sends no ingress requests", async () => {
  const page = await open({ kernel: { status: { roles: ["agent", "gateway"] } } }, "ingress");
  await expect(page.getByTestId("ingress-disabled")).toBeVisible();
  await expect(page.getByTestId("ingress-to-settings")).toBeVisible();
  await expect(page.getByTestId("clients")).toHaveCount(0);
  expect(h.kernel.requests.some((r) => r.path.startsWith("/v2/ingress"))).toBe(false);
});

test("ingress: tool surface, revoke a client, rotate the password, and surface role_disabled", async () => {
  const page = await open(
    { kernel: { status: { roles: ["agent", "gateway", "ingress"], ingress: { listen: "tunnel", issuer: "https://win-dev-01.tail1234.ts.net" } } } },
    "ingress",
  );
  await expect(page.getByTestId("ingress-disabled")).toHaveCount(0);
  await expect(page.getByTestId("issuer")).toContainText("tail1234");
  await expect(page.getByTestId("tool-surface-unified")).toBeChecked();
  await page.getByTestId("tool-surface-compact").check();
  await expect(page.getByTestId("tool-surface-compact")).toBeChecked();
  await expect.poll(() => h.kernel.panel.toolSurface).toBe("compact");
  await expect(page.getByTestId("apply-restart-needed")).toHaveCount(0);
  await expect(page.getByTestId("client-c_7f1a")).toBeVisible();

  await page.getByTestId("client-c_7f1a").getByRole("button").click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("client-c_7f1a")).toHaveCount(0);

  await page.getByTestId("pw-new").fill("short");
  await expect(page.getByTestId("pw-submit")).toBeDisabled();
  await page.getByTestId("pw-new").fill(" a-long-enough-password ");
  await page.getByTestId("pw-again").fill(" a-long-enough-password ");
  await expect(page.getByTestId("pw-edge-space")).toBeVisible();
  await expect(page.getByTestId("pw-submit")).toBeDisabled();
  await page.getByTestId("pw-new").fill("a-long-enough-password");
  await expect(page.getByTestId("pw-edge-space")).toHaveCount(0);
  await page.getByTestId("pw-again").fill("something-else-entirely");
  await expect(page.getByTestId("pw-mismatch")).toBeVisible();
  await page.getByTestId("pw-again").fill("a-long-enough-password");
  await page.getByTestId("pw-submit").click();
  await expect.poll(() => h.kernel.panel.passwordRotations).toBe(1);
  // Write-only: the field is cleared afterwards.
  await expect(page.getByTestId("pw-new")).toHaveValue("");

  h.kernel.panel.hasIngress = false;
  await page.getByTestId("tool-surface-full").click();
  await expect(page.getByTestId("tool-surface-error")).toContainText("本机没有启用这个角色");
});

test("config: review shows the diff and the weakening warning, then saves with the etag", async () => {
  const page = await open({}, "config");
  const editor = page.getByTestId("config-editor");
  await expect(editor).not.toHaveValue("");
  const original = await editor.inputValue();
  expect(original.length).toBeGreaterThan(0);

  await editor.fill(`${original}\nallow_dangerous: true\n`);
  await page.getByTestId("config-review").click();
  await expect(page.getByTestId("config-diff")).toBeVisible();
  await expect(page.getByTestId("config-weakens")).toBeVisible();
  expect(h.kernel.panel.writes).toEqual([]);

  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("apply-applied")).toBeVisible();
  expect(h.kernel.panel.writes.length).toBe(1);
  expect(h.kernel.panel.content).toContain("allow_dangerous: true");
});

test("config: a change to comments only can be saved", async () => {
  const page = await open({}, "config");
  const editor = page.getByTestId("config-editor");
  await expect(editor).not.toHaveValue("");
  const original = await editor.inputValue();

  await editor.fill(`# my note\n${original}`);
  await page.getByTestId("config-review").click();
  await expect(page.getByTestId("config-comments-only")).toBeVisible();
  await expect(page.getByTestId("config-weakens")).toHaveCount(0);
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("apply-applied")).toBeVisible();
  expect(h.kernel.panel.writes).toEqual([`# my note\n${original}`]);
});

test("config: a stale etag offers the latest version; an invalid config lists diagnostics", async () => {
  const page = await open({}, "config");
  const editor = page.getByTestId("config-editor");
  await expect(editor).not.toHaveValue("");
  const original = await editor.inputValue();

  h.kernel.panel.setContent(`${original}# changed elsewhere\n`);
  await editor.fill(`${original}# mine\n`);
  await page.getByTestId("config-review").click();
  await expect(page.getByTestId("config-reload-latest")).toBeVisible();
  await page.getByTestId("config-reload-latest").click();
  await expect(editor).toHaveValue(/changed elsewhere/);

  await editor.fill("BROKEN: [");
  await page.getByTestId("config-review").click();
  await expect(page.getByTestId("config-diagnostics")).toBeVisible();
  expect(h.kernel.panel.writes).toEqual([]);
});

test("audit: events are listed and filters narrow them", async () => {
  const page = await open({}, "audit");
  await expect(page.getByTestId("audit-table")).toContainText("control.config.put");
  await expect(page.getByTestId("audit-table")).toContainText("exec.run");

  await page.getByTestId("execution-more-filters").click();
  await page.getByTestId("audit-tool").fill("exec.run");
  await page.getByTestId("audit-search").click();
  await expect(page.getByTestId("audit-table")).not.toContainText("control.config.put");
  await expect(page.getByTestId("audit-table")).toContainText("exec.run");
});

test("pages for capabilities the kernel lacks say so and send no request", async () => {
  const page = await open({ kernel: { capabilities: ["status", "events", "peers", "sessions", "drain"] } });
  await navigate(page, "sessions");
  await page.getByTestId("sessions-tab-history").click();
  await expect(page.getByTestId("not-supported")).toBeVisible();
  expect(h.kernel.requests.some((r) => r.path.startsWith("/v2/audit"))).toBe(false);
});

test("panel IPC refuses malformed data operations", async () => {
  const page = await open();
  // The runtime page's gateway card lists the PATs on mount. The rotate button appears once that read has
  // finished, so the snapshot below counts only what the malformed calls sent.
  await navigate(page, "runtime");
  await expect(page.getByTestId("gateway-rotate")).toBeVisible();
  const before = h.kernel.requests.length;
  const codes = await page.evaluate(async () => {
    const api = (window as unknown as { xmesh: Record<string, (a?: unknown) => Promise<{ error?: { code: string } }>> }).xmesh;
    return [
      await api.putConfig!({ content: "x", etag: "nope", dryRun: false }),
      await api.createPat!({ name: "../x", scopes: ["devices:read"] }),
      await api.deletePat!("a/b"),
      await api.rotateIngressPassword!("short"),
      await api.queryAudit!({ event: "rm" }),
      await api.runSetup!({ nodeName: "x", mode: "lan", roles: ["root"], workspace: "/w" }),
      await api.pickPath!("/etc"),
      await api.cleanupStale!("../x"),
    ].map((r) => r.error?.code);
  });
  expect(codes).toEqual(Array(8).fill("invalid_args"));
  expect(h.kernel.requests.slice(before).some((r) => r.path.startsWith("/v2/pats") || r.path.startsWith("/v2/audit"))).toBe(false);
});

test("leftover kernel state: cleanup removes the manifest and keeps the node configuration", async () => {
  h = await launch({ publish: false });
  const child = spawnSync(process.execPath, ["-e", ""]);
  expect(child.status).toBe(0);
  const dir = path.join(h.root, "old-node");
  fs.mkdirSync(dir);
  const manifest = path.join(dir, "control.json");
  fs.writeFileSync(manifest, JSON.stringify({ ...h.kernel.manifest(), pid: child.pid, endpoint: `${h.kernel.endpoint}-closed` }));
  const config = path.join(dir, "xmesh.yaml");
  fs.writeFileSync(config, "node:\n  name: old-node\n");
  const page = await h.openPanel();
  await navigate(page, "overview");
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await expect(page.getByTestId("state")).toContainText("内核未运行");
  await expect(page.getByTestId("stale-state")).toContainText("内核进程已退出");
  await expect(page.getByTestId("start-kernel-old-node")).toBeVisible();
  await expect(page.getByTestId("restart-unresponsive-old-node")).toHaveCount(0);
  await page.screenshot({ path: test.info().outputPath("stale-state.png") });
  await page.getByTestId("cleanup-stale-old-node").click();
  await expect(page.getByTestId("stale-state")).toHaveCount(0);
  expect(fs.existsSync(manifest)).toBe(false);
  expect(fs.readFileSync(config, "utf8")).toBe("node:\n  name: old-node\n");
  await page.getByTestId("start-kernel-old-node").click();
  await expect.poll(async () => (await h.calls()).filter((c) => c.op === "cli").map((c) => c.arg)).toContain("start");
  expect(errors).toEqual([]);
});

test("leftover kernel state without a config still offers cleanup and setup", async () => {
  h = await launch({ publish: false });
  const child = spawnSync(process.execPath, ["-e", ""]);
  expect(child.status).toBe(0);
  const dir = path.join(h.root, "old-node");
  fs.mkdirSync(dir);
  fs.writeFileSync(path.join(dir, "control.json"), JSON.stringify({ ...h.kernel.manifest(), pid: child.pid, endpoint: `${h.kernel.endpoint}-closed` }));
  const page = await h.openPanel();
  await navigate(page, "overview");
  await expect(page.getByTestId("cleanup-stale-old-node")).toBeVisible();
  await expect(page.getByTestId("goto-settings")).toBeVisible();
  await page.getByTestId("cleanup-stale-old-node").click();
  await expect(page.getByTestId("stale-state")).toHaveCount(0);
  await page.getByTestId("goto-settings").click();
  await expect(page.getByTestId("page-settings")).toBeVisible();
  await page.getByTestId("settings-maintenance").locator("summary").click();
  await page.getByTestId("settings-open-setup").click();
  await expect(page.getByTestId("page-setup")).toBeVisible();
});


test("stale state cleanup stays available alongside a connected node", async () => {
  h = await launch({ publish: false });
  const child = spawnSync(process.execPath, ["-e", ""]);
  expect(child.status).toBe(0);
  const dir = path.join(h.root, "aa-old");
  fs.mkdirSync(dir);
  const manifest = path.join(dir, "control.json");
  fs.writeFileSync(manifest, JSON.stringify({ ...h.kernel.manifest(), pid: child.pid, endpoint: `${h.kernel.endpoint}-closed` }));
  h.publish();
  const page = await h.openPanel();
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", /ok|degraded/);
  await expect(page.getByTestId("cleanup-stale-aa-old")).toBeVisible();
  await h.clickMenu("action.cleanupStale.aa-old");
  await expect(page.getByTestId("stale-state")).toHaveCount(0);
  expect(fs.existsSync(manifest)).toBe(false);
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", /ok|degraded/);
});
