import { expect, test, type Page } from "@playwright/test";
import * as fs from "node:fs";
import * as path from "node:path";
import { type Harness, launch, navigate } from "./helpers";

let h: Harness;
test.afterEach(async () => { await h?.close(); });

const link = `xmesh://bind?v=1&server=https%3A%2F%2Fxn--bcher-kva.example&token=xmb1_${Buffer.alloc(32, 7).toString("base64url")}&fp=${"c".repeat(64)}`;

async function setup(lang: "zh" | "en" = "zh"): Promise<string> {
  h = await launch({ lang, kernel: { capabilities: ["status", "events", "peers", "config.read", "pair"], status: { workspaces: [] } } });
  const stateDir = path.join(h.root, "node-a");
  h.kernel.panel.setContent(JSON.stringify({ agent: { default_cwd: h.root, cwd_policy: { allow: [h.root] } } }));
  h.kernel.setStatus({ paths: { state_dir: stateDir, config_file: path.join(stateDir, "xmesh.yaml"), log_dir: null, audit_dir: null } });
  return stateDir;
}

async function capture(page: Page, name: string): Promise<void> {
  if (!process.env.XMESH_UI_QA_DIR) return;
  fs.mkdirSync(process.env.XMESH_UI_QA_DIR, { recursive: true });
  await page.screenshot({ path: path.join(process.env.XMESH_UI_QA_DIR, name), animations: "disabled" });
}

async function answers(values: { bindingClipboard?: string; confirm?: boolean; cliFails?: boolean }): Promise<void> {
  await h.app.evaluate((_electron, patch) => {
    const hook = (globalThis as unknown as { __xmeshUiTest: { answers: object } }).__xmeshUiTest;
    Object.assign(hook.answers, patch);
  }, values);
}

test("Devices reviews pasted links, supports cancellation and unbind, and only surfaces safe messages", async () => {
  const stateDir = await setup();
  const page = await h.openPanel();
  await navigate(page, "devices");
  const card = page.getByTestId("server-binding");
  const paste = card.getByTestId("binding-paste");
  await expect(paste).toBeVisible();
  await capture(page, "binding.png");
  await answers({ bindingClipboard: link, confirm: false });
  await paste.click();
  await expect.poll(async () => (await h.calls()).some(c => c.op === "confirm")).toBe(true);
  await expect(card).toHaveAttribute("aria-busy", "false");
  expect((await h.calls()).some(c => c.op === "bind")).toBe(false);
  await answers({ confirm: true });
  await paste.click();
  await expect(page.getByText(/已绑定到服务器/)).toBeVisible();
  expect((await h.calls()).find(c => c.op === "bind")?.arg).toBe(stateDir);
  await card.getByTestId("binding-remove").click();
  await expect(page.getByText(/已解除服务器绑定/)).toBeVisible();
  expect((await h.calls()).find(c => c.op === "unbind")?.arg).toBe(stateDir);
  await answers({ cliFails: true });
  await paste.click();
  await expect(page.getByText(/绑定未完成/)).toBeVisible();
  expect(await page.content()).not.toMatch(/xmesh:\/\/bind|xmb1_/);
  expect(JSON.stringify(await h.calls())).not.toMatch(/xmesh:\/\/bind|xmb1_/);
});

test("a narrow English panel offers binding and explains the prerequisite for a missing setup", async () => {
  await setup("en");
  h.kernel.panel.setContent("{}");
  const page = await h.openPanel();
  await page.setViewportSize({ width: 640, height: 800 });
  await navigate(page, "devices");
  const card = page.getByTestId("server-binding");
  await expect(card).toBeVisible();
  expect(await card.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
  await capture(page, "binding-en.png");
  await answers({ bindingClipboard: link });
  await card.getByRole("button", { name: "Paste binding link" }).click();
  await expect(page.getByText(/Complete local setup/)).toBeVisible();
  expect((await h.calls()).some(c => ["confirm", "bind"].includes(c.op))).toBe(false);
});

test("a protocol activation opens the panel and rejects invalid links before any review", async () => {
  const stateDir = await setup();
  await h.app.evaluate(({ app }, raw) => {
    app.emit("open-url", { preventDefault() {} }, raw);
  }, `${link}&extra=1`);
  await expect.poll(async () => (await h.calls()).some(c => c.op === "binding-result" && String(c.arg).includes("链接无效"))).toBe(true);
  expect((await h.calls()).some(c => c.op === "confirm")).toBe(false);
  await expect.poll(() => h.app.windows().some(w => w.url().startsWith("app://panel/"))).toBe(true);
  await h.app.evaluate(({ app }, raw) => {
    app.emit("second-instance", {}, ["xmesh.exe", "--", raw, "--original-process-start-time=1"]);
  }, link);
  await expect.poll(async () => (await h.calls()).find(c => c.op === "bind")?.arg).toBe(stateDir);
  expect((await h.calls()).filter(c => c.op === "confirm")).toHaveLength(1);
  expect(JSON.stringify(await h.calls())).not.toMatch(/xmesh:\/\/bind|xmb1_/);
});

test("an activation before local setup prompts for setup and does not run later when a node appears", async () => {
  h = await launch({ publish: false });
  await h.app.evaluate(({ app }, raw) => { app.emit("open-url", { preventDefault() {} }, raw); }, link);
  await expect.poll(async () => (await h.calls()).some(c => c.op === "binding-result" && String(c.arg).includes("完成本机设置"))).toBe(true);
  h.publish();
  await expect.poll(() => h.kernel.connectedStreams).toBe(1);
  expect((await h.calls()).some(c => ["confirm", "bind"].includes(c.op))).toBe(false);
});
