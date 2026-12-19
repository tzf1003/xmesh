import * as https from "node:https";
import { setTimeout as delay } from "node:timers/promises";
import type { Translate } from "../shared/i18n";
import type { DataResult } from "../shared/ipc";
import type { Platform } from "./actions";
import { parseBindingLink, type BindingPreview } from "./binding-link";

const MAX_BYTES = 8192;
const INTERVAL = 2;
interface Reply { status: number; body?: unknown }
type ConnectPost = (origin: string, deviceCode?: string) => Promise<Reply>;

/** Direct, single-use HTTPS. No Electron session, global proxy agent or redirect handling. */
export const postConnect: ConnectPost = async (origin, deviceCode) => {
  const start = deviceCode === undefined;
  const url = new URL(start ? "/v1/connect/start" : "/v1/connect/poll", origin);
  if (url.protocol !== "https:" || url.origin !== origin) return { status: 400 };
  const body = JSON.stringify(start ? {} : { device_code: deviceCode });
  return new Promise<Reply>((resolve, reject) => {
    const request = https.request(url, {
      method: "POST", agent: false, rejectUnauthorized: true, signal: AbortSignal.timeout(10_000),
      maxHeaderSize: MAX_BYTES,
      headers: { "Content-Type": "application/json", Accept: "application/json", "Content-Length": Buffer.byteLength(body) },
    }, response => {
      const status = response.statusCode ?? 0;
      response.on("error", reject);
      if (start ? status !== 201 : status !== 200 && status !== 202) {
        resolve({ status });
        response.destroy();
        return;
      }
      let size = 0;
      const chunks: Buffer[] = [];
      response.on("data", (chunk: Buffer) => {
        size += chunk.length;
        if (size > MAX_BYTES) {
          resolve({ status });
          response.destroy();
        } else chunks.push(chunk);
      });
      response.on("end", () => {
        try {
          const text = new TextDecoder("utf-8", { fatal: true }).decode(Buffer.concat(chunks));
          resolve({ status, body: JSON.parse(text) });
        } catch { resolve({ status }); }
      });
    });
    request.on("error", reject);
    request.end(body);
  });
};

function fields(value: unknown, keys: string[]): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && Object.keys(value).length === keys.length &&
    keys.every(key => Object.hasOwn(value, key));
}

function expiry(value: unknown): number {
  if (typeof value !== "string" || !/^\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/i.test(value)) return NaN;
  // Date.parse normalizes impossible calendar dates such as February 30.
  const date = new Date(value.slice(0, 10));
  if (!Number.isFinite(date.getTime()) || !date.toISOString().startsWith(value.slice(0, 10))) return NaN;
  return Date.parse(value);
}

function parsePairing(body: unknown) {
  if (!fields(body, ["code", "device_code", "expires_at", "interval"])) return;
  const { code, device_code: deviceCode, interval } = body;
  const expires = expiry(body.expires_at);
  if (typeof code !== "string" || !/^[A-Z0-9]{10}$/.test(code) || interval !== INTERVAL || !Number.isFinite(expires) ||
      typeof deviceCode !== "string" || !/^[A-Za-z0-9_-]{43}$/.test(deviceCode) ||
      Buffer.from(deviceCode, "base64url").toString("base64url") !== deviceCode) return;
  return { code, deviceCode, expires };
}

/** Only a single, printable account address belongs in the native review. */
function isEmail(value: unknown): value is string {
  if (typeof value !== "string" || Buffer.byteLength(value) > 254 || /xmb1_[A-Za-z0-9_-]{43}/.test(value)) return false;
  const [local, domain, ...extra] = value.split("@");
  return !!local && !!domain && !extra.length && Buffer.byteLength(local) <= 64 &&
    local.split(".").every(part => /^[\p{L}\p{N}\p{M}!#$%&'*+/=?^_`{|}~-]+$/u.test(part)) &&
    domain.split(".").every(part => /^[\p{L}\p{N}](?:[\p{L}\p{N}\p{M}-]{0,61}[\p{L}\p{N}\p{M}])?$/u.test(part));
}

export interface ConnectDeps {
  t: Translate;
  confirm: Platform["confirm"];
  postConnect: ConnectPost;
}

interface Approval { link: string; email: string; preview: BindingPreview }

/** Each retry needs a local click. The device code stays in the main process. */
export async function requestPairing(origin: string, node: string, { t, confirm, postConnect }: ConnectDeps): Promise<DataResult<Approval | null>> {
  const cancelled = { ok: true as const, data: null };
  const invalid = () => ({ ok: false as const, error: { code: "invalid_response", message: t("connect.invalid") } });
  const ask = (title: string, detail: string, confirmLabel: string) => confirm({
    title, detail: [t("binding.server", { origin }), t("binding.device", { node }), "", detail].join("\n"),
    confirmLabel, cancelLabel: t("dialog.cancel"),
  });
  const send = async (deviceCode?: string): Promise<Reply> => {
    try { return await postConnect(origin, deviceCode); }
    catch { return { status: 0 }; }
  };
  const retryable = (status: number) => status === 0 || status === 429 || status >= 500;

  let startNote = t("connect.consent");
  while (await ask(t("connect.title"), startNote, t("connect.start"))) {
    const start = await send();
    if (retryable(start.status)) { startNote = t("connect.failed"); continue; }
    if (start.status === 410) { startNote = t("connect.expired"); continue; }
    const pairing = start.status === 201 && parsePairing(start.body);
    if (!pairing) return invalid();
    const instructions = t("connect.guide", { code: pairing.code });
    let note = "";
    let nextPoll = 0;
    while (Date.now() < pairing.expires) {
      if (!await ask(t("connect.enter"), note + instructions, t(note ? "connect.retry" : "connect.entered"))) return cancelled;
      const wait = Math.min(nextPoll, pairing.expires) - Date.now();
      if (wait > 0) await delay(wait);
      if (Date.now() >= pairing.expires) break;
      const { status, body } = await send(pairing.deviceCode);
      if (status === 410 || Date.now() >= pairing.expires) break;
      if (status === 200) {
        if (!fields(body, ["url", "email"]) || typeof body.url !== "string" || !isEmail(body.email) ||
            body.email.includes(pairing.deviceCode) || body.url.includes(pairing.deviceCode)) return invalid();
        const preview = parseBindingLink(body.url);
        if (preview?.origin !== origin) return invalid();
        return { ok: true, data: { link: body.url, email: body.email, preview } };
      }
      if (status === 202 && fields(body, ["pending"]) && body.pending === true) note = t("connect.pending") + "\n\n";
      else if (retryable(status)) note = t("connect.failed") + "\n\n";
      else return invalid();
      nextPoll = Date.now() + INTERVAL * 1000;
    }
    startNote = t("connect.expired");
  }
  return cancelled;
}
