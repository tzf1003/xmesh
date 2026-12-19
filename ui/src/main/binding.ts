import { execFile } from "node:child_process";
import * as path from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { ConfigResponse } from "../shared/control";
import type { MessageKey } from "../shared/i18n";
import { parseInstanceId, type DataResult } from "../shared/ipc";
import { requestPairing, type ConnectDeps } from "./binding-connect";
import { parseBindingLink, parseConnectLink } from "./binding-link";
import { bundledXmesh, sameKernelPath } from "./cli";
import type { ShellController } from "./controller";
import { discoverInstances } from "./discovery";

type Command = { op: "bind"; stateDir: string; link: string } | { op: "unbind"; stateDir: string };
type CliResult = { ok: true } | { ok: false; messageKey?: MessageKey };

const bindFailures = new Map<string, MessageKey>([
  ["bind_timeout", "binding.timeout"],
  ["bind_network", "binding.network"],
  ["bind_certificate", "binding.certificate"],
  ["bind_link", "binding.linkExpired"],
  ["bind_rejected", "binding.rejected"],
  ["bind_busy", "binding.inProgress"],
  ["bind_state", "binding.stateFailed"],
  ["bind_pending", "binding.pending"],
  ["bind_changed", "binding.stateChanged"],
]);

function bindingFailureKey(value: unknown): MessageKey | undefined {
  if (value === null || typeof value !== "object" || Array.isArray(value) ||
      (value as { ok?: unknown }).ok !== false || typeof (value as { code?: unknown }).code !== "string") return;
  return bindFailures.get((value as { code: string }).code);
}

/** Only the installed binary may receive a link. Discard all subprocess diagnostics and raw JSON. */
export async function runBindingCli(command: Command, resources = process.resourcesPath): Promise<CliResult> {
  const failed = { ok: false } as const;
  const bin = bundledXmesh(resources);
  if (!bin || !path.isAbsolute(bin) || !path.isAbsolute(command.stateDir)) return failed;
  const args = [command.op, "--state-dir", command.stateDir];
  if (command.op === "bind") args.push("--stdin", "--yes");
  args.push("--json");
  return new Promise<CliResult>(resolve => {
    let inputFailed = false;
    const child = execFile(bin, args, { windowsHide: true, timeout: 60_000, maxBuffer: 64 * 1024, encoding: "utf8" }, (error, stdout) => {
      if (inputFailed) return resolve(failed);
      // Only a normal nonzero exit can report a reason. Discard partial output from interrupted processes.
      if (error && (error.killed || error.signal || typeof error.code !== "number" || error.code <= 0)) return resolve(failed);
      try {
        const result = JSON.parse(stdout) as { ok?: unknown; code?: unknown; tenant_id?: unknown; device_id?: unknown };
        if (error) {
          const messageKey = bindingFailureKey(result);
          return resolve(messageKey ? { ok: false, messageKey } : failed);
        }
        const ok = result?.ok === true && (command.op === "unbind" ||
          [result.tenant_id, result.device_id].every(id => typeof id === "string" && id.trim() !== ""));
        resolve({ ok });
      } catch { resolve(failed); }
    });
    // Keep the operation busy until the child exits, including when the input pipe closes early.
    child.stdin?.on("error", () => { inputFailed = true; });
    child.stdin?.end(command.op === "bind" ? command.link : undefined);
  }).catch(() => failed);
}

interface BindingTarget {
  node: string;
  boot: string;
  stateDir: string;
  workspace?: { cwd: string; allow: string[]; etag: string };
}

const displayable = (text: unknown): text is string => typeof text === "string" && text.trim() !== "" &&
  !/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u.test(text);

/** A fresh read ties the selected control connection to this user's manifest and effective setup. */
export async function bindingTarget(controller: ShellController, userRoot: string, bind: boolean): Promise<BindingTarget | undefined> {
  const { selectedInstance: id, connection } = controller.snapshot;
  if (!parseInstanceId(id) || connection.kind !== "connected" || connection.status.lifecycle !== "running") return;
  const client = controller.requireCapable("status");
  const status = await client.getStatus();
  const { state_dir: stateDir, config_file: configFile } = status.paths;
  const boot = status.control.boot_id;
  if (!boot || boot !== connection.status.control.boot_id || status.lifecycle !== "running" || !displayable(status.hostname) ||
      !displayable(stateDir) || !path.isAbsolute(stateDir) ||
      !sameKernelPath(stateDir, path.join(userRoot, id)) || stateDir.split(/[\\/]/).includes("..")) return;

  const target: BindingTarget = { node: status.hostname, boot, stateDir };
  if (bind) {
    // setup writes default_cwd and cwd_policy.allow. Status.workspaces contains optional aliases only.
    if (!path.isAbsolute(configFile) || !status.roles.includes("agent") || controller.requireCapable("config.read") !== client) return;
    const config = await client.call("GET", "/v2/config") as ConfigResponse;
    if (config.valid !== true || !config.etag || config.effective_etag !== config.etag) return;
    const agent = (config.parsed as { agent?: { default_cwd?: unknown; cwd_policy?: { allow?: unknown } } } | null)?.agent;
    const cwd = agent?.default_cwd;
    const allow = agent?.cwd_policy?.allow ?? [];
    if (!displayable(cwd) || !path.isAbsolute(cwd) || !Array.isArray(allow) || !allow.every(displayable)) return;
    target.workspace = { cwd, allow, etag: config.etag };
  }
  const instance = discoverInstances(userRoot).find(i => i.id === id);
  if (!instance || instance.protected || instance.manifest.boot_id !== boot || instance.manifest.node !== target.node ||
      controller.snapshot.selectedInstance !== id || controller.requireCapable("status") !== client) return;
  return target;
}

/** A cold activation can precede the first Control API response. Never wait through a new setup. */
export async function waitForBindingNode(controller: ShellController, timeoutMs = 6000): Promise<void> {
  const waiting = (): boolean => {
    const { connection, instances } = controller.snapshot;
    return connection.kind === "connected" ? connection.status.lifecycle === "starting" : connection.kind === "offline" && instances.length > 0;
  };
  if (!waiting()) return;
  await new Promise<void>(resolve => {
    const changed = (): void => { if (!waiting()) done(); };
    const done = (): void => {
      clearTimeout(timer);
      controller.off("change", changed);
      resolve();
    };
    const timer = setTimeout(done, timeoutMs);
    controller.on("change", changed);
  });
}

interface BindingDeps extends ConnectDeps {
  target(bind: boolean): Promise<BindingTarget | undefined>;
  clipboard(): Promise<string>;
  run(command: Command): Promise<CliResult>;
}

/** One review at a time. A later activation cannot replace the link under a pending confirmation. */
export class DesktopBinding {
  private busy = false;
  constructor(private readonly deps: BindingDeps) {}

  async request(action: "paste" | "unbind" | { link: string }): Promise<DataResult<string | null>> {
    const { t } = this.deps;
    const failure = (code: string, message: string) => ({ ok: false as const, error: { code, message } });
    if (this.busy) return failure("busy", t("binding.busy"));
    this.busy = true;
    const bind = action !== "unbind";
    try {
      const origin = typeof action === "object" ? parseConnectLink(action.link) : undefined;
      let link = action === "paste" ? await this.deps.clipboard() : bind ? action.link : undefined;
      let preview = link && parseBindingLink(link);
      if (bind && !preview && !origin) return failure("invalid_link", t("binding.invalid"));
      const target = await this.deps.target(bind);
      if (!target || (bind && !target.workspace)) {
        return failure("not_ready", t(origin ? "connect.setup" : bind ? "binding.setup" : "binding.unavailable"));
      }
      let email: string | undefined;
      if (origin) {
        const pairing = await requestPairing(origin, target.node, this.deps);
        if (!pairing.ok) return pairing;
        if (!pairing.data) return { ok: true, data: null };
        ({ link, email, preview } = pairing.data);
        if (!isDeepStrictEqual(target, await this.deps.target(true))) return failure("changed", t("binding.changed"));
      }
      const detail = [
        ...(email ? [t("connect.account", { email }), ""] : []),
        ...(preview ? [t("binding.server", { origin: preview.origin }), t("binding.pin", { fp: preview.fingerprint }), ""] : []),
        t("binding.device", { node: target.node }), t("binding.state", { path: target.stateDir }),
        ...(target.workspace ? [t("binding.workspace", { path: target.workspace.cwd }),
          t("binding.allow", { paths: target.workspace.allow.join("\n") || t("binding.unrestricted") })] : []),
        "", t(bind ? "binding.review" : "binding.remove"),
      ].join("\n");
      const accepted = await this.deps.confirm({ title: t(bind ? "binding.title" : "binding.unbindTitle"), detail,
        confirmLabel: t(bind ? "binding.confirm" : "binding.unbind"), cancelLabel: t("dialog.cancel") });
      if (!accepted) return { ok: true, data: null };
      if (!isDeepStrictEqual(target, await this.deps.target(bind))) return failure("changed", t("binding.changed"));
      const result = await this.deps.run(link ? { op: "bind", stateDir: target.stateDir, link } : { op: "unbind", stateDir: target.stateDir });
      if (!result.ok) return failure("cli_failed", t(result.messageKey ?? (bind ? "binding.failed" : "binding.unbindFailed")));
      return { ok: true, data: t(bind ? "binding.bound" : "binding.unbound", { node: target.node }) };
    } catch {
      return failure("unavailable", t("binding.unavailable"));
    } finally {
      this.busy = false;
    }
  }
}
