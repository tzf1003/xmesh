// Connection-password pairing on the Devices page, against the fake kernel: setting and clearing the
// password, connecting to a device found on the LAN, and adding one by hand, through the real
// Electron app with main-process IPC in between.

import { type Page, expect, test } from "@playwright/test";
import type { Capability } from "../../src/shared/control";
import { PEER_PASSWORD } from "../../testserver/panel-routes";
import { FakeKernel } from "../../testserver/server";
import { type Harness, launch } from "./helpers";

const ALL: Capability[] = ["status", "events", "peers", "sessions", "drain", "config.read", "config.write", "pair", "pats", "ingress", "audit"];
const LAN_STATUS = { network: { mode: "lan" as const, node_id: "win-dev-01", tags: ["tag:device"] } };

let h: Harness;
test.afterEach(async () => {
  await h?.close();
});

async function openDevices(): Promise<Page> {
  h = await launch({ kernel: { capabilities: ALL, status: LAN_STATUS } });
  const page = await h.openPanel();
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", /ok|degraded/);
  await page.getByTestId("nav-devices").click();
  await expect(page.getByTestId("page-devices")).toBeVisible();
  return page;
}

for (const lang of ["zh", "en"] as const) {
  test(`pairing: local mode explains device setup and keeps document pairing (${lang})`, async () => {
    h = await launch({ lang, kernel: { capabilities: ALL, status: { network: { mode: "local", node_id: "local", tags: ["tag:peer"] } } } });
    h.kernel.failNext("/v2/pair/password", 503, "unavailable", "设备配对服务尚未就绪");
    h.kernel.failNext("/v2/pair/discovered", 503, "unavailable", "设备配对服务尚未就绪");
    const page = await h.openPanel();
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    page.on("console", (message) => { if (["error", "warning"].includes(message.type())) errors.push(message.text()); });
    await expect(page).toHaveTitle("xmesh");
    await expect(page).toHaveURL(/^app:\/\/panel/);
    await page.getByTestId("nav-devices").click();
    await expect(page.getByTestId("pair-local-mode")).toContainText(lang === "zh" ? "本机模式" : "local mode");
    await expect(page.getByTestId("pair-password")).toHaveCount(0);
    await expect(page.getByTestId("pair-discovered")).toHaveCount(0);
    await expect(page.getByTestId("pair-manual-form")).toHaveCount(0);
    expect(h.kernel.requests.filter((request) => ["/v2/pair/password", "/v2/pair/discovered", "/v2/pair/connect"].includes(request.path))).toEqual([]);
    await page.getByTestId("device-method-documents").click();
    await page.getByTestId("pair-export").click();
    await expect(page.getByTestId("pair-my-fingerprint")).toBeVisible();
    await page.keyboard.press("Escape");
    await page.screenshot({ path: test.info().outputPath(`local-devices-${lang}.png`) });
    await page.getByTestId("pair-local-setup").click();
    await expect(page.getByTestId("module-settings-dialog")).toBeVisible();
    await expect(page.getByTestId("settings-mode-lan")).toBeVisible();
    await page.getByTestId("settings-mode-lan").check();
    await expect(page.getByTestId("settings-mode-lan")).toBeChecked();
    expect(h.kernel.panel.writes).toEqual([]);
    expect(errors).toEqual([]);
  });
}

for (const mode of ["tailnet", "coexist"] as const) {
  test(`pairing: ${mode} offers connection passwords`, async () => {
    h = await launch({ kernel: { capabilities: ALL, status: { network: { ...LAN_STATUS.network, mode } } } });
    const page = await h.openPanel();
    await page.getByTestId("nav-devices").click();
    await page.getByTestId("device-password").click();
    await expect(page.getByTestId("pair-password-state")).toContainText("尚未设置");
    await expect(page.getByTestId("pair-local-mode")).toHaveCount(0);
  });
}

test("pairing: service unavailability reports the pairing state", async () => {
  h = await launch({ kernel: { capabilities: ALL, status: LAN_STATUS } });
  const page = await h.openPanel();
  await page.getByTestId("nav-devices").click();
  await expect(page.getByTestId("device-password")).toContainText("未设置");
  h.kernel.failNext("/v2/pair/password", 503, "unavailable", "设备配对服务尚未就绪");
  await page.getByTestId("device-password").click();
  await expect(page.getByTestId("pair-password-error")).toHaveText("设备配对暂不可用，请稍后重试。");
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", /ok|degraded/);
});

test("pairing: set the connection password, change it, then clear it after confirming", async () => {
  const page = await openDevices();
  await page.getByTestId("device-password").click();
  await expect(page.getByTestId("pair-password")).toContainText("尚未设置");
  // The password remains masked until the user chooses to reveal it.
  await page.getByTestId("pair-pw-new").fill("short");
  await expect(page.getByTestId("pair-pw-submit")).toBeDisabled();
  await page.getByTestId("pair-pw-new").fill("my local password");
  await expect(page.getByTestId("pair-pw-new")).toHaveAttribute("type", "password");
  await page.getByTestId("pair-pw-new-toggle").click();
  await expect(page.getByTestId("pair-pw-new")).toHaveAttribute("type", "text");
  await expect(page.getByTestId("pair-pw-new")).toHaveValue("my local password");
  await page.getByTestId("pair-pw-new-toggle").click();
  await expect(page.getByTestId("pair-pw-new")).toHaveAttribute("type", "password");
  await page.getByTestId("pair-pw-submit").click();
  await expect(page.getByTestId("pair-password-state")).toContainText("已设置");
  expect(h.kernel.panel.pairPassword.set).toBe(true);
  // The value itself is never shown again.
  await expect(page.getByTestId("pair-password")).not.toContainText("my local password");
  await expect(page.getByTestId("pair-pw-new")).toHaveValue("");
  await page.getByTestId("pair-pw-new").fill("my changed password");
  await page.getByTestId("pair-pw-submit").click();
  await expect(page.getByTestId("pair-pw-new")).toHaveValue("");
  expect(h.kernel.requests.filter((request) => request.path === "/v2/pair/password" && request.method === "PUT").map((request) => request.body)).toEqual([{ password: "my local password" }, { password: "my changed password" }]);

  await page.getByTestId("pair-pw-clear").click();
  await page.getByTestId("confirm-cancel").click();
  expect(h.kernel.panel.pairPassword.set).toBe(true);
  await page.getByTestId("pair-pw-clear").click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("pair-password-state")).toContainText("尚未设置");
  expect(h.kernel.panel.pairPassword.set).toBe(false);
});

test("pairing: a device found on the LAN is offered for connection; a wrong password is refused, the right one pairs", async () => {
  const page = await openDevices();
  await expect(page.getByTestId("pair-discovered")).toContainText("win-lan");
  await expect(page.getByTestId("pair-discovered")).toContainText("mac-lan");

  await page.getByTestId("pair-open-win-lan").click();
  await page.getByTestId("pair-connect-win-lan-password").fill("not the password at all");
  await page.getByTestId("pair-connect-win-lan-submit").click();
  await expect(page.getByTestId("pair-connect-win-lan-error")).toContainText("连接密码不正确");
  // The password field is cleared once the kernel has it, so a retry types it again.
  await expect(page.getByTestId("pair-connect-win-lan-password")).toHaveValue("");
  expect(h.kernel.panel.imported).toEqual([]);

  await page.getByTestId("pair-connect-win-lan-password").fill(PEER_PASSWORD);
  await page.getByTestId("pair-connect-win-lan-submit").click();
  await expect(page.getByTestId("pair-device-win-lan")).toHaveCount(0);
  expect(h.kernel.panel.imported.map((i) => i.name)).toEqual(["win-lan"]);
});

test("pairing: a device added by hand reports unreachable and rate-limited peers in words", async () => {
  const page = await openDevices();
  await page.getByTestId("device-method-manual").click();
  await page.getByTestId("pair-manual-form-address").fill("10.0.0.9.unreachable");
  await page.getByTestId("pair-manual-form-password").fill(PEER_PASSWORD);
  await page.getByTestId("pair-manual-form-submit").click();
  await expect(page.getByTestId("pair-manual-form-error")).toContainText("无法连接到对方设备");

  await page.getByTestId("pair-manual-form-address").fill("10.0.0.9.limited");
  await page.getByTestId("pair-manual-form-password").fill(PEER_PASSWORD);
  await page.getByTestId("pair-manual-form-submit").click();
  await expect(page.getByTestId("pair-manual-form-error")).toContainText("30 秒后再试");
  expect(h.kernel.panel.imported).toEqual([]);
});

test("pairing: the document drawer exports the device identity", async () => {
  const page = await openDevices();
  await page.getByTestId("device-method-documents").click();
  await expect(page.getByTestId("device-panel-documents")).toBeVisible();
  await page.getByTestId("pair-export").click();
  await expect(page.getByTestId("pair-my-fingerprint")).toBeVisible();
});

for (const lang of ["zh", "en"] as const) {
  test(`pairing: document grants identify local permission groups (${lang})`, async () => {
    h = await launch({ lang, kernel: { capabilities: ALL, status: LAN_STATUS } });
    const page = await h.openPanel();
    await page.getByTestId("nav-devices").click();
    await page.getByTestId("device-method-documents").click();
    await page.getByTestId("pair-paste").fill(JSON.stringify({ pair: h.kernel.panel.localPair }));
    await expect(page.getByTestId("pair-advanced").locator("legend")).toHaveText(lang === "zh" ? "配对权限组" : "Pairing permission groups");
    await expect(page.getByTestId("pair-tags-scope")).toContainText(lang === "zh" ? "由本机授予" : "Granted locally");
    await expect(page.getByTestId("pair-tags-scope")).toContainText("Tailscale");
  });
}

test("pairing: LAN document import accepts legacy null tags, refreshes discovery, and respects restart_required", async () => {
  const page = await openDevices();
  const winLan = h.kernel.panel.discovered.find((d) => d.name === "win-lan")!;
  await expect(page.getByTestId("pair-device-win-lan")).toBeVisible();

  await page.getByTestId("device-method-documents").click();
  await expect(page.getByTestId("device-panel-documents")).toBeVisible();
  const legacyDoc = {
    pair: {
      version: 2,
      name: winLan.name,
      device_id: winLan.device_id,
      fingerprint: winLan.fingerprint,
      public_key: "MCowBQYDK2VwAyEAAAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=",
      tags: null,
    },
  };
  await page.getByTestId("pair-paste").fill(JSON.stringify(legacyDoc));
  await expect(page.getByTestId("pair-peer-name")).toHaveText("win-lan");
  await page.getByTestId("pair-typed").fill(winLan.fingerprint.replace(/(.{2})/g, "$1:").slice(0, -1).toUpperCase());
  await page.getByTestId("pair-import").click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("pair-done")).toBeVisible();
  await expect(page.getByTestId("apply-restart-needed")).toHaveCount(0);
  await page.keyboard.press("Escape");
  // Importing a discovered device clears it from the LAN discovery list immediately.
  await expect(page.getByTestId("pair-device-win-lan")).toHaveCount(0);

  // Refresh button picks up newly announced LAN peers.
  const freshFp = "cd".repeat(32);
  h.kernel.panel.discovered.push({
    name: "linux-lan",
    device_id: `dev-${freshFp}`,
    fingerprint: freshFp,
    address: "https://192.168.1.88:7433",
    path: "lan",
    seen_at: new Date().toISOString(),
  });
  await page.getByTestId("pair-refresh").click();
  await expect(page.getByTestId("pair-device-linux-lan")).toBeVisible();

  // Switching instances reloads LAN discovery for the newly selected node.
  const second = await FakeKernel.start({ pingMs: 300, capabilities: ALL, status: { ...LAN_STATUS, hostname: "node-b" } });
  try {
    const secondFp = "ef".repeat(32);
    second.panel.discovered = [{
      name: "desk-lan",
      device_id: `dev-${secondFp}`,
      fingerprint: secondFp,
      address: "https://192.168.1.99:7433",
      path: "lan",
      seen_at: new Date().toISOString(),
    }];
    second.writeManifest(h.root, "node-b");
    await expect(page.getByTestId("instance-select")).toBeVisible();
    await page.getByTestId("instance-select").selectOption("node-b");
    await expect(page.getByTestId("pair-device-desk-lan")).toBeVisible();
    await expect(page.getByTestId("pair-device-linux-lan")).toHaveCount(0);
  } finally {
    await second.stop();
  }
});

test("pairing: import that reports restart_required shows restart prompts in panel and tray", async () => {
  const page = await openDevices();
  h.kernel.panel.pairImportRestart = true;
  await page.getByTestId("device-method-documents").click();
  const fp = "ab".repeat(32);
  await page.getByTestId("pair-paste").fill(JSON.stringify({
    pair: {
      version: 2,
      name: "legacy-peer",
      device_id: `dev-${fp}`,
      fingerprint: fp,
      public_key: "MCowBQYDK2VwAyEAAAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=",
      tags: ["tag:peer"],
    },
  }));
  await page.getByTestId("pair-typed").fill(fp);
  await page.getByTestId("pair-import").click();
  await page.getByTestId("confirm-ok").click();
  await expect(page.getByTestId("pair-done")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("apply-restart-needed")).toBeVisible();

  h.kernel.setStatus({ restart_required: true });
  await expect(page.getByTestId("state")).toHaveAttribute("data-state", "restart");
  await expect.poll(async () => (await h.tray()).tooltip).toBe("xmesh：需要重启");
  expect((await h.tray()).icon).toBe("ok");
});
