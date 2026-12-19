import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { test } from "node:test";
import { listenForBindings, parseBindingLink, parseConnectLink } from "../../src/main/binding-link";

const token = `xmb1_${Buffer.alloc(32, 251).toString("base64url")}`;
const fp = "abcdef01".repeat(8);
const origin = "https://xn--bcher-kva.example:8443";
const link = (server = origin) => `xmesh://bind?v=1&server=${encodeURIComponent(server)}&token=${token}&fp=${fp}`;
const connect = (server = origin) => `xmesh://connect?server=${encodeURIComponent(server)}`;

test("binding review exposes the ASCII origin and full SPKI digest only", () => {
  const expected = { origin, fingerprint: fp };
  assert.deepEqual(parseBindingLink(link()), expected);
  assert.deepEqual(parseBindingLink(`xmesh://bind?fp=${fp}&token=${token}&v=1&server=${encodeURIComponent(origin)}`), expected);
  for (const server of ["https://example.org", "https://10.20.30.40:9443", "https://[2001:db8::1]:8443"]) {
    assert.deepEqual(parseBindingLink(link(server)), { origin: server, fingerprint: fp });
  }
});

test("only an exact v1 bind authority and four unique literal fields are accepted", () => {
  const raw = link();
  const invalid = ["", ` ${raw}`, `${raw}\n`, `${raw}#`, `${raw}#text`, `${raw}&`, `${raw}&next=1`, `${raw}&__proto__=1`,
    ...["https://bind", "xmesh://Bind", "xmesh://bind/", "xmesh://bind:443", "xmesh://@bind", "xmesh://other/../bind", "xmesh:bind"].map(s => raw.replace("xmesh://bind", s)),
    ...["v=2", "v=01", "v=%31", "v=1&v=1", "%76=1", "extra=1", "v=1;unknown=1", "v=1&&"].map(s => raw.replace("v=1", s)),
    ...raw.split("?")[1]!.split("&").flatMap(pair => [raw.replace(pair, ""), `${raw}&${pair}`]),
    raw.replace("&fp=", "&token="), raw.replace("&fp=", "&f%70="), raw.replace("&fp=", "&fp=="),
    ...[fp.toUpperCase(), fp.slice(1), fp + "0", "g".repeat(64), "%61" + fp.slice(1)].map(value => raw.replace(fp, value)),
    ...[token + "=", token + "A", token.slice(0, -1), "xmb1_" + "A".repeat(32), "xmb1_" + "A".repeat(42) + "B",
      token.replace("_", "+"), token.replace("xmb1_", "xmb2_"), token.replace("-", "/"), "A".repeat(2049)].map(value => raw.replace(token, value)),
  ];
  invalid.forEach((input, index) => assert.equal(parseBindingLink(input), undefined, `invalid envelope ${index}`));
});

test("server must be an encoded HTTPS origin with an unambiguous host and port", () => {
  const invalid = ["http://example.org", "https://", "https:example.org", "https://user@host", "https://@host",
    "https://host/", "https://host/../", "https://host/a/..", "https://host?", "https://host?q=1", "https://host#", "https://host\\evil",
    "https://host%2F", "https://host%00", "https://host\t", "https://host\r\n", "https://host\0", "https://ho st", "https://bücher.example",
    "https://host:0", "https://host:", "https://host:65536", "https://host:0443", "https://[::1", "https://[]", "https://a..b",
    "https://example.org.", "https://-example.org", "https://example_.org", "https://xn--.org", "https://127.1", "https://0x7f000001",
    "https://0177.0.0.1", `https://${"x".repeat(64)}.org`];
  invalid.forEach((server, index) => {
    assert.equal(parseBindingLink(link(server)), undefined, `invalid origin ${index}`);
    assert.equal(parseConnectLink(connect(server)), undefined, `invalid connect origin ${index}`);
  });
  for (const encoded of [origin, "%", "%F0", "https%253A%252F%252Fhost", "https%3A%2F%2Fhost+", "https%3A%2F%2Fhost%EF%BC%8Fevil"]) {
    assert.equal(parseBindingLink(link().replace(encodeURIComponent(origin), encoded)), undefined);
    assert.equal(parseConnectLink(connect().replace(encodeURIComponent(origin), encoded)), undefined);
  }
});

test("connect accepts a single literal server field containing an encoded HTTPS origin", () => {
  const raw = "xmesh://connect?server=https%3A%2F%2Fxs2api.com";
  assert.equal(parseConnectLink(raw), "https://xs2api.com");
  assert.equal(parseConnectLink(connect("https://EXAMPLE.org:443")), "https://example.org");
  for (const server of [origin, "https://10.0.0.1:9443", "https://[2001:db8::1]:8443"]) {
    assert.equal(parseConnectLink(connect(server)), server);
  }
  const invalid = ["", link(), ` ${raw}`, `${raw}\n`, `${raw}#`, `${raw}&`, `${raw}&server=`, `${raw}&token=1`,
    `${raw}&server=${encodeURIComponent(origin)}`, `${raw}%26server%3Dexample.org`, `${raw}?server=x`, `${raw}=`,
    ...["Connect", "connect/", "@connect", "prefix/../connect", "connect:443"].map(value => raw.replace("connect", value)),
    ...["Server", "%73erver", "v=1&server", "server=&server", "next"].map(value => raw.replace("server", value)),
    "xmesh://connect?server=", `xmesh://connect?server=${"a".repeat(2049)}`];
  invalid.forEach((input, index) => assert.equal(parseConnectLink(input), undefined, `invalid connect envelope ${index}`));
});

test("connect and bind share one queued activation on macOS and Windows and receive subsequent launches", () => {
  for (const platform of ["darwin", "win32"] as const) {
    const app = new EventEmitter();
    const argv = platform === "win32" ? ["app", "--", connect()] : ["app"];
    const ready = listenForBindings(app, argv, platform);
    const seen: (string | undefined)[] = [];
    const emit = (value: string) => platform === "darwin" ? app.emit("open-url", { preventDefault() {} }, value) :
      app.emit("second-instance", {}, ["app", value, "--original-process-start-time=2"]);
    if (platform === "darwin") emit(connect());
    assert.ok(!argv.includes(connect()));
    emit(link());
    ready(value => seen.push(value));
    emit(connect("https://second.example"));
    emit(link());
    assert.deepEqual(seen, [connect(), connect("https://second.example"), link()]);
    if (platform === "win32") {
      app.emit("second-instance", {}, ["app", connect(), link()]);
      assert.equal(seen.at(-1), "");
    }
  }
});

test("macOS open-url before ready is consumed once and later activations reach the existing window", () => {
  const app = new EventEmitter();
  const ready = listenForBindings(app, ["app"], "darwin");
  const seen: (string | undefined)[] = [];
  let prevented = false;
  app.emit("open-url", { preventDefault: () => { prevented = true; } }, link());
  assert.ok(prevented);
  ready(value => seen.push(value));
  app.emit("open-url", { preventDefault() {} }, "xmesh://invalid");
  app.emit("second-instance", {}, ["app"]);
  assert.deepEqual(seen, [link(), "xmesh://invalid", undefined]);
});

test("Windows consumes one cold or second-instance link among Chromium switches and rejects ambiguity", () => {
  const app = new EventEmitter();
  const argv = ["xmesh.exe", "--", link()];
  const ready = listenForBindings(app, argv, "win32");
  assert.deepEqual(argv, ["xmesh.exe", "--"]);
  const seen: (string | undefined)[] = [];
  ready(value => seen.push(value));
  const args = ["xmesh.exe", "--", link(), "--original-process-start-time=1"];
  app.emit("second-instance", {}, args);
  assert.deepEqual(args, ["xmesh.exe", "--", "--original-process-start-time=1"]);
  app.emit("second-instance", {}, ["xmesh.exe", link(), link()]);
  app.emit("second-instance", {}, ["xmesh.exe"]);
  assert.deepEqual(seen, [link(), link(), "", undefined]);
});
