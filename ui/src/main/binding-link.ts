import { isIP } from "node:net";

const PREFIX = "xmesh://bind?";
const CONNECT_PREFIX = "xmesh://connect?server=";
const MAX_LINK = 2048;

/** Only these two public fields may appear in the native review dialog. */
export interface BindingPreview {
  origin: string;
  fingerprint: string;
}

function serverOrigin(encoded: string): string | undefined {
  if (!/^(?:[a-zA-Z0-9._~-]|%[0-9a-fA-F]{2})+$/.test(encoded)) return;
  try {
    return httpsOrigin(decodeURIComponent(encoded));
  } catch {
    // URL errors can include their input. Discard them at the parsing boundary.
  }
}

/** Check the authority before URL can discard credentials, whitespace or dot segments. */
function httpsOrigin(value: string): string | undefined {
  // Match hostwire.ValidOrigin. Internationalized domains must already use their ASCII labels.
  const match = /^https:\/\/(\[[0-9a-fA-F:.]+\]|[a-zA-Z0-9.-]+)(?::[1-9][0-9]{0,4})?$/.exec(value);
  if (!match || value.length > 300) return;
  const url = new URL(value);
  const host = url.hostname; // WHATWG serializes internationalized domains as ASCII (Punycode).
  if (host.startsWith("[")) {
    if (isIP(match[1]!.slice(1, -1)) !== 6) return;
  } else {
    if (host.length > 253 || host.split(".").some(label => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))) return;
    // Alternate integer, octal and abbreviated IPv4 forms can resolve differently in the CLI.
    if (isIP(host) && host !== match[1]) return;
  }
  return url.origin;
}

/** The entire suffix must be one encoded origin, including on Windows argv activations. */
export function parseConnectLink(raw: string): string | undefined {
  if (typeof raw !== "string" || raw.length > MAX_LINK || !raw.startsWith(CONNECT_PREFIX)) return;
  return serverOrigin(raw.slice(CONNECT_PREFIX.length));
}

export function parseBindingLink(raw: string): BindingPreview | undefined {
  if (typeof raw !== "string" || raw.length > MAX_LINK || !raw.startsWith(PREFIX) || /[^\x21-\x7e]/.test(raw)) return;
  const fields = new Map<string, string>();
  const pairs = raw.slice(PREFIX.length).split("&");
  if (pairs.length !== 4) return;
  for (const pair of pairs) {
    const [name, value, ...extra] = pair.split("=");
    if (!name || !value || extra.length || !["v", "server", "token", "fp"].includes(name) || fields.has(name)) return;
    fields.set(name, value);
  }
  const fingerprint = fields.get("fp")!;
  const token = fields.get("token")!;
  if (fields.get("v") !== "1" || !/^[0-9a-f]{64}$/.test(fingerprint) || !/^xmb1_[A-Za-z0-9_-]{43}$/.test(token)) return;
  const payload = token.slice(5);
  if (Buffer.from(payload, "base64url").toString("base64url") !== payload) return;
  const origin = serverOrigin(fields.get("server")!);
  if (origin) return { origin, fingerprint };
}

/** Windows supplies a protocol activation in argv. Consume it once, before any other startup work. */
function takeLink(argv: string[]): string | undefined {
  let link: string | undefined;
  for (let i = argv.length - 1; i >= 0; i--) {
    const arg = argv[i]!;
    if (!/^xmesh:/i.test(arg)) continue;
    argv.splice(i, 1);
    link = link === undefined && arg.length <= MAX_LINK ? arg : "";
  }
  return link;
}

interface ActivationEvents {
  on(event: "open-url", listener: (event: { preventDefault(): void }, url: string) => void): void;
  on(event: "second-instance", listener: (event: unknown, args: string[]) => void): void;
}

/** Subscribe synchronously before app.ready. Keep at most one activation while the panel starts. */
export function listenForBindings(app: ActivationEvents, argv: string[], platform: NodeJS.Platform) {
  let pending = platform === "win32" ? takeLink(argv) : undefined;
  let activate: ((link?: string) => void) | undefined;
  let show = false;
  const receive = (link?: string): void => {
    if (activate) return activate(link);
    show = true;
    pending ??= link;
  };
  app.on("open-url", (event, url) => {
    event.preventDefault();
    receive(url.length <= MAX_LINK ? url : "");
  });
  app.on("second-instance", (_event, args) => receive(takeLink(args)));
  return (ready: (link?: string) => void): void => {
    activate = ready;
    if (show || pending !== undefined) ready(pending);
    pending = undefined;
  };
}
