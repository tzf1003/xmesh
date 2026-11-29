import { DEFAULT_DISPLAY } from "../../src/shared/display";
import assert from "node:assert/strict";
import { test } from "node:test";
import { translator } from "../../src/shared/i18n";
import { EMPTY_SNAPSHOT, type Snapshot } from "../../src/shared/state";
import { buildMenu, findItem, menuIds } from "../../src/main/menu";
import type { CiBinding, StatusResponse } from "../../src/shared/control";
import { fixture, peersFixture, statusFixture, statusWith, warningOf } from "../../testserver/fixtures";

const t = translator("zh");

function connected(patch: Partial<StatusResponse> = {}, extra: Partial<Snapshot> = {}): Snapshot {
  return {
    ...EMPTY_SNAPSHOT,
    connection: { kind: "connected", status: statusWith(patch), peers: peersFixture() },
    ...extra,
  };
}

const withPaths = { paths: { config_file: "/c.yaml", state_dir: "/s", log_dir: "/l", audit_dir: "/a" } };

test("connected menu shows header, activity and every action", () => {
  const m = buildMenu(connected(withPaths), t);
  assert.equal(findItem(m, "header.node")?.label, "节点：win-dev-01");
  assert.equal(findItem(m, "header.state")?.label, "状态：正常");
  assert.equal(findItem(m, "header.network")?.label, "网络模式：tailnet");
  assert.equal(findItem(m, "header.peers")?.label, "在线对端：1");
  assert.equal(findItem(m, "activity.pty")?.label, "终端 1/20");
  assert.equal(findItem(m, "activity.exec")?.label, "执行 0/4");
  for (const id of [
    "action.openPanel",
    "action.drain",
    "action.copyGateway",
    "action.copyClaude",
    "action.copyCodex",
    "action.openConfig",
    "action.openLogs",
    "action.openAudit",
    "settings.loginItem",
    "settings.restartKernel",
    "settings.help",
    "action.quit",
    "action.stopKernel",
  ]) {
    assert.equal(findItem(m, id)?.enabled, true, id);
  }
  assert.equal(findItem(m, "action.resume"), undefined);
});

test("items the kernel gives no data for are disabled: no gateway role, no log or audit directory", () => {
  const base = statusFixture();
  const noGateway: Partial<StatusResponse> = { roles: ["agent"], paths: { ...base.paths, log_dir: null, audit_dir: null } };
  const status = { ...statusWith(noGateway) };
  delete status.gateway;
  const m = buildMenu({ ...EMPTY_SNAPSHOT, connection: { kind: "connected", status, peers: [] } }, t);
  for (const id of ["action.copyGateway", "action.copyClaude", "action.copyCodex", "action.openLogs", "action.openAudit"]) {
    assert.equal(findItem(m, id)?.enabled, false, id);
  }
  assert.equal(findItem(m, "action.openConfig")?.enabled, true);
});

test("an offline UI offers to start each node that has a config but no running kernel", () => {
  const offline = (stoppedNodes: string[]): Snapshot => ({ ...EMPTY_SNAPSHOT, stoppedNodes });
  const one = buildMenu(offline(["beta2-mac"]), t);
  assert.equal(findItem(one, "action.startKernel.beta2-mac")?.label, "启动内核");
  assert.deepEqual(findItem(one, "action.startKernel.beta2-mac")?.action, { type: "start-kernel", node: "beta2-mac" });
  const two = buildMenu(offline(["a", "b"]), t);
  assert.equal(findItem(two, "action.startKernel.a")?.label, "启动内核 a");
  assert.equal(findItem(two, "action.startKernel.b")?.label, "启动内核 b");
  assert.ok(!menuIds(buildMenu(offline([]), t)).some((id) => id.startsWith("action.startKernel")), "no config, nothing to start");
  assert.equal(findItem(buildMenu(connected({}, { stoppedNodes: ["beta2-mac"] }), t), "action.startKernel.beta2-mac"), undefined, "connected: no start entry");
});

test("an offline UI whose kernel does not answer says so and offers to restart that node", () => {
  const snap = (unresponsiveNodes: string[]): Snapshot => ({ ...EMPTY_SNAPSHOT, instances: [{ id: "n1", label: "n1" }], unresponsiveNodes });
  const m = buildMenu(snap(["n1"]), t);
  assert.equal(findItem(m, "header.state")?.label, "状态：内核无响应");
  assert.equal(findItem(m, "hint.unresponsive")?.label, "内核进程还在，但没有回应。可以重启内核。");
  assert.equal(findItem(m, "hint.offline"), undefined);
  assert.equal(findItem(m, "action.restartUnresponsive.n1")?.label, "重启内核");
  assert.deepEqual(findItem(m, "action.restartUnresponsive.n1")?.action, { type: "restart-unresponsive", node: "n1" });
  const two = buildMenu(snap(["a", "b"]), t);
  assert.equal(findItem(two, "action.restartUnresponsive.b")?.label, "重启内核 b");
  assert.equal(findItem(buildMenu({ ...EMPTY_SNAPSHOT, stoppedNodes: ["x"] }, t), "action.restartUnresponsive.x"), undefined, "a stopped node is started, not restarted");
});

test("a leftover state file is named as such and offers cleanup, not a restart", () => {
  const snap: Snapshot = { ...EMPTY_SNAPSHOT, instances: [{ id: "n1", label: "n1" }], staleNodes: ["n1"] };
  const m = buildMenu(snap, t);
  assert.equal(findItem(m, "hint.stale")?.label, "状态文件还在，但记录的内核进程已经退出。");
  assert.equal(findItem(m, "hint.unresponsive"), undefined, "nothing is listening: this is not the restart case");
  assert.equal(findItem(m, "action.cleanupStale.n1")?.label, "清理残留状态：n1");
  assert.deepEqual(findItem(m, "action.cleanupStale.n1")?.action, { type: "cleanup-stale", node: "n1" });
  assert.equal(findItem(m, "action.restartUnresponsive.n1"), undefined);
});

test("stale cleanup remains available while another node is connected; system state names the administrator", () => {
  const m = buildMenu(connected({}, { staleNodes: ["old", "system"], protectedStaleNodes: ["system"] }), t);
  assert.deepEqual(findItem(m, "action.cleanupStale.old")?.action, { type: "cleanup-stale", node: "old" });
  assert.equal(findItem(m, "action.cleanupStale.system"), undefined);
  assert.equal(findItem(m, "hint.staleAdmin.system")?.enabled, false);
});

test("draining swaps drain for resume; every warning is listed with its own entry", () => {
  const m = buildMenu(
    connected({
      drain: { draining: true, mode: "keep", since: "2026-10-16T15:30:00.000Z" },
      warnings: [warningOf("peer_offline", "warning", "对端 a 离线"), warningOf("peer_offline", "warning", "对端 b 离线")],
    }),
    t,
  );
  assert.equal(findItem(m, "action.drain"), undefined);
  assert.deepEqual(findItem(m, "action.resume")?.action, { type: "resume" });
  assert.equal(findItem(m, "warning.0.peer_offline")?.label, "对端 a 离线");
  assert.equal(findItem(m, "warning.1.peer_offline")?.label, "对端 b 离线");
  assert.equal(findItem(m, "header.state")?.label, "状态：排空中");
});

test("a kernel that does not advertise drain gets the entry disabled, not missing", () => {
  const base = statusFixture();
  const m = buildMenu(connected({ control: { ...base.control, capabilities: ["status", "events"] } }), t);
  assert.equal(findItem(m, "action.drain")?.enabled, false);
});

test("offline menu offers only the panel, settings and quit", () => {
  const ids = menuIds(buildMenu(EMPTY_SNAPSHOT, t)).filter((i) => !i.startsWith("sep."));
  assert.deepEqual(ids, ["header.state", "hint.offline", "action.openPanel", "settings", "settings.loginItem", "settings.restartKernel", "settings.help", "action.quit", "action.stopKernel"]);
  const m = buildMenu(EMPTY_SNAPSHOT, t);
  assert.equal(findItem(m, "settings.restartKernel")?.enabled, false);
  assert.equal(findItem(m, "action.stopKernel")?.enabled, false);
});

test("version mismatch keeps only the upgrade entry, settings and quit", () => {
  const m = buildMenu({ ...EMPTY_SNAPSHOT, connection: { kind: "mismatch", kernelVersion: "9.0.0", apiVersion: "2.0" } }, t);
  assert.equal(findItem(m, "action.openPanel"), undefined);
  assert.equal(findItem(m, "action.drain"), undefined);
  assert.deepEqual(findItem(m, "action.upgrade")?.action, { type: "open-external", key: "docs" });
  assert.match(findItem(m, "hint.mismatch")?.label ?? "", /9\.0\.0/);
});

test("a second instance adds a switcher with the selection checked", () => {
  const snap = connected({}, {
    instances: [
      { id: "a", label: "laptop" },
      { id: "b", label: "server" },
    ],
    selectedInstance: "b",
  });
  const m = buildMenu(snap, t);
  assert.equal(findItem(m, "instance.a")?.checked, false);
  assert.equal(findItem(m, "instance.b")?.checked, true);
  assert.deepEqual(findItem(m, "instance.a")?.action, { type: "select-instance", id: "a" });
  assert.equal(findItem(buildMenu(connected(), t), "instances"), undefined);
});

test("the login item checkbox toggles to the opposite value", () => {
  const on = buildMenu(connected({}, { settings: { loginItem: true, locale: "zh", display: DEFAULT_DISPLAY } }), t);
  assert.equal(findItem(on, "settings.loginItem")?.checked, true);
  assert.deepEqual(findItem(on, "settings.loginItem")?.action, { type: "set-login-item", enabled: false });
});

test("stopping the kernel is separate from quitting the tray", () => {
  const m = buildMenu(connected(), t);
  assert.deepEqual(findItem(m, "action.quit")?.action, { type: "quit" });
  assert.deepEqual(findItem(m, "action.stopKernel")?.action, { type: "stop-kernel" });
});

test("a found update adds one menu entry that opens the panel; nothing before that and nothing while installing", () => {
  const upd = (phase: "idle" | "available" | "installing") => ({
    update: { ...EMPTY_SNAPSHOT.update, phase, ...(phase === "idle" ? {} : { latest: { version: "0.1.0-beta.3", tag: "v0.1.0-beta.3", prerelease: true, publishedAt: "", size: 1, notes: "" } }) },
  });
  assert.equal(findItem(buildMenu(connected(withPaths, upd("idle")), t), "action.update"), undefined);
  const item = findItem(buildMenu(connected(withPaths, upd("available")), t), "action.update");
  assert.equal(item?.label, "发现新版本 0.1.0-beta.3，打开面板更新");
  assert.deepEqual(item?.action, { type: "open-panel" });
  assert.equal(findItem(buildMenu(connected(withPaths, upd("installing")), t), "action.update"), undefined);
});

test("the menu counts CI runners by what they are doing and flags the ones that need the user", () => {
  const bindings = [
    { ...fixture<CiBinding>("CiBinding.busy"), concurrency: 2 },
    fixture<CiBinding>("CiBinding.broken"),
  ];
  const m = buildMenu(connected({ ...withPaths, ci: { bindings } }), t);
  const busy = bindings[0]!.instances.filter((i) => i.state === "busy").length;
  const idle = bindings[0]!.instances.filter((i) => i.state === "idle").length;
  assert.equal(findItem(m, "activity.ci")?.label, `CI：${busy} 个在跑 / ${idle} 个空闲`);
  assert.equal(findItem(m, "activity.ciBroken")?.label, "CI：1 个运行器需要处理");

  const none = buildMenu(connected(withPaths), t);
  assert.equal(findItem(none, "activity.ci"), undefined, "a node without runners shows no CI line");
});

test("restart_required sets header.state to restart ahead of degraded warnings and behind drain (RUL-18)", () => {
  const restart = buildMenu(connected({ restart_required: true, warnings: [warningOf("peer_offline", "warning", "1 个对端离线")] }), t);
  assert.equal(findItem(restart, "header.state")?.label, "状态：需要重启");
  assert.equal(findItem(restart, "warning.0.peer_offline")?.label, "1 个对端离线");
  assert.equal(findItem(restart, "settings.restartKernel")?.enabled, true);

  const draining = buildMenu(connected({
    drain: { draining: true, mode: "keep", since: "2026-10-16T15:30:00.000Z" },
    restart_required: true,
  }), t);
  assert.equal(findItem(draining, "header.state")?.label, "状态：排空中");
});
