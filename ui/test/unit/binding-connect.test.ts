import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import type { RequestOptions } from "node:https";
import { Readable } from "node:stream";
import { test, type TestContext } from "node:test";
import { postConnect } from "../../src/main/binding-connect";

const origin = "https://example.org:9443";
const device = Buffer.alloc(32, 7).toString("base64url");

function transport(context: TestContext) {
  const requests: { url: URL; options: RequestOptions; body: string }[] = [];
  const responses: Readable[] = [];
  const https = require("node:https") as typeof import("node:https");
  context.mock.method(https, "request", (url: URL, options: RequestOptions, respond: (response: Readable) => void) => {
    return Object.assign(new EventEmitter(), {
      end(body: string) {
        requests.push({ url, options, body });
        respond(responses.shift()!);
      },
    });
  });
  const reply = (statusCode: number, ...chunks: Buffer[]) => {
    const stream = Object.assign(Readable.from(chunks), { statusCode, headers: { location: "https://other.example/" } });
    responses.push(stream);
    return stream;
  };
  return { requests, reply };
}

test("anonymous pairing uses fixed HTTPS POST paths, a fresh agent, verified TLS and a deadline", async context => {
  const { reply, requests } = transport(context);
  reply(201, Buffer.from('{"code":'), Buffer.from('"ABCDEF2345"}'));
  reply(202, Buffer.from('{"pending":true}'));
  assert.deepEqual(await postConnect(origin), { status: 201, body: { code: "ABCDEF2345" } });
  assert.deepEqual(await postConnect(origin, device), { status: 202, body: { pending: true } });
  assert.deepEqual(requests.map(r => [r.url.href, r.body]), [
    [`${origin}/v1/connect/start`, "{}"], [`${origin}/v1/connect/poll`, JSON.stringify({ device_code: device })],
  ]);
  for (const { options, body } of requests) {
    assert.equal(options.method, "POST");
    assert.equal(options.agent, false);
    assert.equal(options.rejectUnauthorized, true);
    assert.ok(options.signal instanceof AbortSignal);
    assert.equal(options.maxHeaderSize, 8192);
    assert.equal(options.auth, undefined);
    assert.deepEqual(options.headers, { "Content-Type": "application/json", Accept: "application/json", "Content-Length": Buffer.byteLength(body) });
  }
});

test("redirects and error bodies are discarded and oversized or malformed JSON fails closed", async context => {
  const { requests, reply } = transport(context);
  for (const bad of ["http://example.org", "https://user@example.org", `${origin}/path`, `${origin}?query`]) {
    assert.equal((await postConnect(bad)).status, 400);
  }
  assert.equal(requests.length, 0);
  for (const status of [301, 302, 303, 307, 308, 410, 503]) {
    const response = reply(status, Buffer.from('{"error":"server diagnostic"}'));
    const before: number = requests.length;
    assert.deepEqual(await postConnect(origin, device), { status });
    assert.equal(requests.length, before + 1);
    assert.ok(response.destroyed);
  }
  const large = reply(201, Buffer.alloc(4096, 32), Buffer.alloc(4096, 32), Buffer.from("{}"));
  assert.deepEqual(await postConnect(origin), { status: 201 });
  assert.ok(large.destroyed);
  for (const data of [Buffer.from("{}{}"), Buffer.from([34, 0xff, 34])]) {
    reply(200, data);
    assert.deepEqual(await postConnect(origin, device), { status: 200 });
  }
});
