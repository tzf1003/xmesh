import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import test from "node:test";
import { execFileSync } from "node:child_process";
import { pathToFileURL } from "node:url";
import { bundledXmesh, xmeshBinary } from "../../src/main/cli";

const UI = path.resolve(__dirname, "..", "..", "..");

interface BuilderConfig {
  appId: string;
  protocols: { name: string; schemes: string[] }[];
  asar: boolean;
  files: string[];
  electronFuses: Record<string, boolean>;
  win: { extraResources: { from: string; to: string }[] };
  mac: { extraResources: { from: string; to: string }[]; identity?: null; notarize: boolean; hardenedRuntime: boolean };
}

/** The config reads signing and kernel settings from the environment at import time, so each variant gets its own module URL. */
async function loadConfig(env: Record<string, string | undefined>): Promise<{ default: BuilderConfig; builderFuses: (p: Record<number, boolean>) => Record<string, boolean> }> {
  const keys = ["XMESH_KERNEL_BIN", "XMESH_COMPUTER_BIN", "CSC_LINK", "CSC_KEY_PASSWORD", "CSC_NAME", "APPLE_KEYCHAIN_PROFILE", "APPLE_ID", "APPLE_APP_SPECIFIC_PASSWORD", "APPLE_TEAM_ID"];
  const saved = keys.map((k) => [k, process.env[k]] as const);
  for (const k of keys) delete process.env[k];
  Object.assign(process.env, Object.fromEntries(Object.entries(env).filter(([, v]) => v !== undefined)));
  try {
    const url = pathToFileURL(path.join(UI, "electron-builder.config.mjs")).href;
    return (await import(`${url}?${Math.random()}`)) as never;
  } finally {
    for (const [k, v] of saved) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  }
}

test("package.json names the repository, or electron-builder fails after packaging when the git root is not ui/", () => {
  const pkg = JSON.parse(fs.readFileSync(path.join(UI, "package.json"), "utf8")) as { repository?: unknown };
  assert.equal(typeof pkg.repository === "string" && pkg.repository.startsWith("https://github.com/"), true);
});

test("desktop installers associate xmesh with the shell and uninstall only their own Windows handler", async () => {
  const { default: cfg } = await loadConfig({});
  assert.deepEqual(cfg.protocols.flatMap(protocol => protocol.schemes), ["xmesh"]);
  const nsis = fs.readFileSync(path.join(UI, "build/installer.nsh"), "utf8");
  const handler = '"$INSTDIR\\${APP_EXECUTABLE_FILENAME}" -- "%1"';
  assert.ok(nsis.includes('WriteRegStr HKCU "Software\\Classes\\xmesh" "URL Protocol" ""'));
  assert.ok(nsis.includes(`WriteRegStr HKCU "Software\\Classes\\xmesh\\shell\\open\\command" "" '${handler}'`));
  assert.ok(nsis.includes(`\${if} $0 == '${handler}'`));
  assert.ok(nsis.includes('DeleteRegKey HKCU "Software\\Classes\\xmesh"'));
});

test("package config: release fuses come from scripts/fuses.config.mjs", async () => {
  const { default: cfg } = await loadConfig({});
  const profiles = (await import(pathToFileURL(path.join(UI, "scripts", "fuses.config.mjs")).href)) as {
    profiles: { release: Record<number, boolean> };
  };
  const { FuseV1Options: O } = await import("@electron/fuses");
  const f = cfg.electronFuses;
  assert.equal(f.runAsNode, false);
  assert.equal(f.enableNodeOptionsEnvironmentVariable, false);
  assert.equal(f.enableNodeCliInspectArguments, false);
  assert.equal(f.grantFileProtocolExtraPrivileges, false);
  assert.equal(f.enableEmbeddedAsarIntegrityValidation, true);
  assert.equal(f.onlyLoadAppFromAsar, true);
  assert.equal(f.enableCookieEncryption, true);
  for (const [id, want] of Object.entries(profiles.profiles.release)) {
    const name = O[Number(id)];
    if (name === undefined) continue;
    assert.equal(f[name[0]!.toLowerCase() + name.slice(1)], want, name);
  }
  assert.equal(cfg.asar, true);
});

test("package config: appId is the AppUserModelID the main process registers (notifications, Start menu shortcut)", async () => {
  const { default: cfg } = await loadConfig({});
  const main = fs.readFileSync(path.join(UI, "src", "main", "main.ts"), "utf8");
  assert.ok(main.includes(`app.setAppUserModelId("${cfg.appId}")`), "main.ts must call setAppUserModelId with the packaged appId");
  assert.equal(cfg.appId, "app.xmesh.ui");
});

test("package config: only the compiled app is packaged, never tests or the fake kernel", async () => {
  const { default: cfg } = await loadConfig({});
  assert.deepEqual(cfg.files.filter((p) => !p.startsWith("!")).sort(), ["assets/**", "dist/renderer/**", "dist/src/**", "package.json", "static/**"]);
  for (const forbidden of ["dist/test", "dist/testserver", "testserver", "test/"]) {
    assert.ok(!cfg.files.some((p) => p.includes(forbidden) && !p.startsWith("!")), forbidden);
  }
  // main must be inside what is packaged
  const pkg = JSON.parse(fs.readFileSync(path.join(UI, "package.json"), "utf8")) as { main: string };
  assert.ok(pkg.main.startsWith("dist/src/"));
});

test("package config: kernel is bundled per platform when XMESH_KERNEL_BIN is set", async () => {
  const { default: cfg } = await loadConfig({ XMESH_KERNEL_BIN: "/k/xmesh" });
  assert.deepEqual(cfg.win.extraResources, [{ from: "/k/xmesh", to: "bin/xmesh.exe" },
    { from: path.join("/k", "xmesh-background.exe"), to: "bin/xmesh-background.exe" }]);
  assert.deepEqual(cfg.mac.extraResources, [{ from: "/k/xmesh", to: "bin/xmesh" }]);
  const none = await loadConfig({});
  assert.deepEqual(none.default.win.extraResources, []);
});

test("package config: native executor is bundled with its platform identity", async () => {
  const { default: cfg } = await loadConfig({ XMESH_COMPUTER_BIN: "/native/helper" });
  assert.deepEqual(cfg.win.extraResources, [{ from: "/native/helper", to: "bin/xmesh-computer.exe" }]);
  assert.deepEqual(cfg.mac.extraResources, [{ from: "/native/helper", to: "bin/xmesh-computer.app" }]);
});

test("package config: macOS signing and notarization are enabled only by secrets, never by default", async () => {
  const unsigned = (await loadConfig({})).default.mac;
  assert.equal(unsigned.identity, null);
  assert.equal(unsigned.notarize, false);
  assert.equal(unsigned.hardenedRuntime, true);

  // a certificate alone signs but does not notarize
  const signed = (await loadConfig({ CSC_LINK: "x", CSC_KEY_PASSWORD: "y" })).default.mac;
  assert.equal("identity" in signed, false);
  assert.equal(signed.notarize, false);

  const notarized = (await loadConfig({ CSC_LINK: "x", CSC_KEY_PASSWORD: "y", APPLE_ID: "a", APPLE_APP_SPECIFIC_PASSWORD: "b", APPLE_TEAM_ID: "c" })).default.mac;
  assert.equal(notarized.notarize, true);

  // whitespace-only secrets (an unset repository secret expands to "") do not count
  const blank = (await loadConfig({ CSC_LINK: " ", CSC_KEY_PASSWORD: "" })).default.mac;
  assert.equal(blank.identity, null);
});

test("package config: local keychain signing and notarization require explicit selection", async () => {
  const profileOnly = (await loadConfig({ APPLE_KEYCHAIN_PROFILE: "xmesh-notary" })).default.mac;
  assert.equal(profileOnly.identity, null);
  assert.equal(profileOnly.notarize, false);
  const identityOnly = (await loadConfig({ CSC_NAME: "certificate-sha1" })).default.mac;
  assert.equal("identity" in identityOnly, false);
  assert.equal(identityOnly.notarize, false);
  const ready = (await loadConfig({ CSC_NAME: "certificate-sha1", APPLE_KEYCHAIN_PROFILE: "xmesh-notary" })).default.mac;
  assert.equal("identity" in ready, false);
  assert.equal(ready.notarize, true);
  const blank = (await loadConfig({ CSC_NAME: " ", APPLE_KEYCHAIN_PROFILE: " " })).default.mac;
  assert.equal(blank.identity, null);
  assert.equal(blank.notarize, false);
});

test("xmeshBinary prefers XMESH_BIN, then the bundled kernel, then PATH", () => {
  const res = fs.mkdtempSync(path.join(os.tmpdir(), "xmesh-res-"));
  try {
    assert.equal(xmeshBinary({}, res, "linux"), "xmesh");
    assert.equal(bundledXmesh(undefined), undefined);
    fs.mkdirSync(path.join(res, "bin"));
    fs.writeFileSync(path.join(res, "bin", "xmesh"), "");
    assert.equal(xmeshBinary({}, res, "darwin"), path.join(res, "bin", "xmesh"));
    assert.equal(xmeshBinary({ XMESH_BIN: "/custom/xmesh" }, res, "darwin"), "/custom/xmesh");
    // Windows looks for the .exe, which is absent here
    assert.equal(xmeshBinary({}, res, "win32"), "xmesh");
    fs.writeFileSync(path.join(res, "bin", "xmesh.exe"), "");
    assert.equal(xmeshBinary({}, res, "win32"), path.join(res, "bin", "xmesh.exe"));
  } finally {
    fs.rmSync(res, { recursive: true, force: true });
  }
});

test("no runtime dependencies: the renderer is bundled, so app.asar must not carry node_modules", () => {
  const pkg = JSON.parse(fs.readFileSync(path.join(UI, "package.json"), "utf8")) as { dependencies?: Record<string, string> };
  assert.deepEqual(Object.keys(pkg.dependencies ?? {}), []);
});

test("kernel configuration parser runs outside the source tree without YAML runtime dependencies", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "xmesh-bundled-config-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const module = path.join(root, "kernel-install-options.cjs");
  fs.copyFileSync(path.join(UI, "dist/src/main/kernel-install-options.js"), module);
  const configFile = path.join(root, "xmesh.yaml");
  for (const [config, expected] of [
    ["mesh:\n  lan:\n    enabled: false\n  tailnet:\n    enabled: false\n", ["--local-only"]],
    ["mesh:\n  lan:\n    enabled: false\n  tailnet:\n    enabled: true\n", []],
    [JSON.stringify({ mesh: { lan: { enabled: true } } }), []],
  ] as const) {
    fs.writeFileSync(configFile, config);
    const output = execFileSync(process.execPath, ["-e", "console.log(JSON.stringify(require(process.argv[1]).kernelInstallOptions({configFile:process.argv[2]})))", module, configFile],
      { encoding: "utf8", env: { ...process.env, NODE_PATH: "" } });
    assert.deepEqual(JSON.parse(output), expected);
  }
});

test("panel service loads outside the source tree with its bundled runtime dependencies", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "xmesh-bundled-panel-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  fs.cpSync(path.join(UI, "dist/src"), path.join(root, "src"), { recursive: true });
  const module = path.join(root, "src/main/panel-service.js");
  const output = execFileSync(process.execPath, ["-e", "console.log(typeof require(process.argv[1]).PanelService)", module],
    { encoding: "utf8", env: { ...process.env, NODE_PATH: "" } });
  assert.equal(output.trim(), "function");
});
