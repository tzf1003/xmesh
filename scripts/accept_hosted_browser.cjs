'use strict';

// rtk node scripts/accept_hosted_browser.cjs
// Optional overrides: SERVER_BIN, CLIENT_BIN, PROOF_DIR. All services, account
// data and Chrome profiles are private to this run. Only the evidence survives.
const fs = require('node:fs');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { createHash, randomBytes } = require('node:crypto');
const { setTimeout: delay } = require('node:timers/promises');
const { createInterface } = require('node:readline');

process.umask(0o077);
const repo = path.resolve(__dirname, '..');
const tmp = require('node:os').tmpdir();
const serverBin = path.resolve(process.env.SERVER_BIN || path.join(repo, 'bin/xmesh-server'));
const clientBin = path.resolve(process.env.CLIENT_BIN || path.join(repo, 'bin/xmesh'));
const output = path.resolve(process.env.PROOF_DIR || path.join(repo, 'bin', 'hosted-proof'));
const email = 'demo@example.test';
const password = randomBytes(30).toString('base64url');
const marker = randomBytes(24).toString('hex');
const digest = data => createHash('sha256').update(data).digest('hex');
const proof = { result: 'FAIL', started: new Date().toISOString(), email, screenshots: {}, checks: {}, cleanup: {} };
const images = new Map();
const children = new Set();
let browser, root, env, origin, stage = 'setup', interrupted = false;
let browserErrors = 0, otherOrigins = 0;

function check(ok, label) {
  if (!ok || interrupted) {
    proof.reason = interrupted ? 'interrupted' : label;
    throw new Error('check failed');
  }
}
function step(label) {
  stage = label;
  check(!interrupted, 'interrupted');
  console.log(`[browser-proof] ${stage}`);
}

// Child output never inherits the console. Only parse the assigned port or a
// small, explicitly selected JSON result. Credentials never appear in argv.
function launch(file, args, name) {
  const proc = spawn(file, args, { cwd: root, env, shell: false, stdio: ['pipe', 'pipe', 'pipe'] });
  proc.stdin.on('error', () => {});
  proc.on('error', () => {});
  const item = { name, proc, done: new Promise(resolve => proc.once('close', resolve)) };
  children.add(item);
  item.done.then(() => children.delete(item));
  return item;
}

async function listen(file, args, name, pattern) {
  const item = launch(file, args, name);
  const { proc } = item;
  proc.stdin.end();
  const stream = name === 'server' ? proc.stdout : proc.stderr;
  (name === 'server' ? proc.stderr : proc.stdout).resume();
  const lines = createInterface({ input: stream });
  const port = await new Promise(resolve => {
    const timeout = setTimeout(() => resolve(0), 18000);
    lines.on('line', line => {
      const match = pattern.exec(line);
      if (match) { clearTimeout(timeout); resolve(Number(match[1])); }
    });
    item.done.then(() => { clearTimeout(timeout); resolve(0); });
  });
  check(port > 0 && port < 65536, `${name}_listener`);
  proof[`${name}_port`] = port;
  return item;
}

async function runJSON(file, args, input, name) {
  const item = launch(file, args, name);
  const { proc } = item;
  let data = '';
  proc.stderr.resume();
  proc.stdout.setEncoding('utf8').on('data', chunk => { if (data.length < 8192) data += chunk; });
  const timeout = setTimeout(() => proc.kill('SIGKILL'), 45000);
  proc.stdin.end(input + '\n');
  const code = await item.done;
  clearTimeout(timeout);
  check(code === 0 && data.length < 8192 && !data.includes('xmb1_') && !data.includes(password), `${name}_failed`);
  return JSON.parse(data);
}

async function stop(item) {
  const { proc, name } = item;
  if (proc.exitCode === null && !proc.signalCode) proc.kill('SIGTERM');
  const kill = setTimeout(() => proc.kill('SIGKILL'), 10000);
  const code = await item.done;
  clearTimeout(kill);
  proof.cleanup[name] = { exited: true, code, signal: proc.signalCode };
}

function interrupt() {
  interrupted = true;
  for (const { proc } of children) proc.kill('SIGTERM');
  browser?.close().catch(() => {});
}
for (const signal of ['SIGTERM', 'SIGINT', 'SIGHUP']) process.on(signal, interrupt);

// The CLI probe uses the grant obtained in the same browser as signup.
// check_data verifies the device ID, read-only tool list, and exact marker read.
const readProbe = String.raw`
import sys, json, hashlib
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from accept_hosted import Client
data = json.load(sys.stdin)
c = Client(sys.argv[2], Path('edge/loopback.pem'))
c.device = data['device']
c.marker = data['marker']
if not __debug__: raise RuntimeError('assertions required')
c.path = '/t/' + data['tenant'] + '/mcp'
c.initialize(data['bearer'])
tools = c.check_data()
print(json.dumps({'tools': tools, 'marker_sha256': hashlib.sha256(c.marker.encode()).hexdigest()}))
`;

// The callback is handled inside this browser context. It cannot be sent to
// a process already listening on the test machine's loopback interface.
async function authorize(page, workspace) {
  const auth = await page.context().newPage();
  auth.setDefaultTimeout(12000);
  const issuer = `${origin}/t/${workspace.tenant_id}`;
  const callback = 'http://127.0.0.1:4242/callback';
  const verifier = randomBytes(48).toString('base64url');
  const state = randomBytes(24).toString('hex');
  const client = await auth.request.post(issuer + '/oauth/register', { data: {
    client_name: 'xmesh desktop preview', redirect_uris: [callback], token_endpoint_auth_method: 'none',
  } });
  check(client.status() === 201, 'register');
  const {client_id} = await client.json();
  const common = { client_id, redirect_uri: callback, resource: workspace.mcp_url };
  const query = new URLSearchParams({ ...common, response_type: 'code', state,
    code_challenge_method: 'S256', code_challenge: createHash('sha256').update(verifier).digest('base64url') });
  const login = issuer + '/oauth/authorize?' + query;
  await auth.goto(login);
  await auth.route(callback + '**', route => route.fulfill({body:'OK'}));
  check(await auth.locator('#resource').textContent() === workspace.mcp_url, 'consent_resource');
  const scopes = await auth.locator('#scopes').textContent();
  check(scopes === 'devices:read sys:* fs:read:* exec:*', 'consent_scope');
  check(!await auth.locator('[name=consent]').isChecked(), 'explicit_consent');
  await shot(auth, 'consent', login);
  await auth.locator('[name=email]').fill(email);
  await auth.locator('[type=password]').fill(password);
  await auth.locator('[name=consent]').check();
  const [res] = await Promise.all([
    auth.waitForResponse(r => r.request().method() === 'POST' && r.url().startsWith(issuer + '/oauth/authorize?')),
    auth.locator('button[type=submit]').click({noWaitAfter: true}),
  ]);
  check(res.status() === 302, 'authorization');
  const location = new URL((await res.allHeaders()).location);
  check(location.origin + location.pathname === callback && location.searchParams.get('state') === state &&
    location.searchParams.get('iss') === issuer, 'authorization_callback');
  const token = await auth.request.post(issuer + '/oauth/token', {form: {...common,
    grant_type: 'authorization_code', code: location.searchParams.get('code'), code_verifier: verifier}});
  check(token.ok(), 'exchange');
  const grant = await token.json();
  check(grant.scope === scopes && grant.access_token, 'grant');
  proof.checks.consent_scopes = scopes;
  await auth.close();
  return grant.access_token;
}

async function newPage(mobile = false) {
  const context = await browser.newContext({
    ignoreHTTPSErrors: true, serviceWorkers: 'block', locale: 'zh-CN', timezoneId: 'Asia/Shanghai',
    viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    isMobile: mobile, hasTouch: mobile, deviceScaleFactor: 1, reducedMotion: 'reduce',
  });
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === origin) return route.continue();
    otherOrigins++;
    return route.abort();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  page.on('pageerror', () => browserErrors++);
  const response = await page.goto(origin + '/', { waitUntil: 'domcontentloaded' });
  const csp = response.headers()['content-security-policy'] || '';
  check(response.ok() && csp.includes("default-src 'none'") && !csp.includes('unsafe-'), 'document_csp');
  await page.locator('#email').waitFor();
  return page;
}

async function shot(page, name, expectedURL = origin + '/') {
  const safe = await page.evaluate(() => {
    const visibleSecret = Array.from(document.querySelectorAll('input')).some(i => i.type === 'password' && i.value);
    return !visibleSecret && !/(?:xmb1_|xmesh:\/\/bind|\/bind#|[?&]token=|bearer\s)/i.test(document.body.innerText)
      && document.documentElement.scrollWidth <= innerWidth;
  });
  check(safe && page.url() === expectedURL, 'screenshot_guard');
  const png = await page.screenshot({ fullPage: true, animations: 'disabled', caret: 'hide' });
  const file = `${name}.png`;
  images.set(file, png);
  proof.screenshots[file] = { width: png.readUInt32BE(16), height: png.readUInt32BE(20), sha256: digest(png) };
}

function response(page, endpoint) {
  return page.waitForResponse(r => r.url() === `${origin}/v1/${endpoint}`);
}
async function action(page, selector, endpoint, refresh = false) {
  const [res, next] = await Promise.all([
    response(page, endpoint), refresh ? response(page, 'overview') : null, page.locator(selector).click(),
  ]);
  check(res.ok() && (!next || next.ok()), `${endpoint}_http_${res.status()}`);
  return [res, next];
}

async function authenticate(page, signup) {
  if (signup) await page.locator('#switch').click();
  await page.locator('#email').fill(email);
  await page.locator('#password').fill(password);
  const [res, next] = await action(page, '#signin', signup ? 'signup' : 'login', true);
  const data = await next.json();
  check(data.email === email && data.tenant_id === (await res.json()).tenant_id, 'account_mismatch');
  check(data.mcp_url === `${origin}/t/${data.tenant_id}/mcp`, 'mcp_endpoint');
  await page.locator('#overview').waitFor();
  check((await page.locator('#mcp-url').innerText()) === data.mcp_url, 'displayed_endpoint');
  return data;
}

async function logout(page) {
  await action(page, '#logout', 'logout');
  await page.locator('#email').waitFor();
  const [me] = await Promise.all([response(page, 'me'), page.reload({ waitUntil: 'domcontentloaded' })]);
  check(me.status() === 401, 'logout_session');
  await page.locator('#email').waitFor();
  return me.status();
}

async function refreshUntil(page, predicate) {
  const until = Date.now() + 30000;
  while (Date.now() < until && !interrupted) {
    const [res] = await action(page, '#refresh', 'overview');
    const data = await res.json();
    await page.locator('#refresh:enabled').waitFor();
    if (predicate(data)) return data;
    await delay(350);
  }
  check(false, 'overview_timeout');
}

async function online(page, data, device) {
  check(data.devices.length === 1 && data.devices[0].online && data.devices[0].device_id === device, 'online_device');
  await page.locator('#devices .online').waitFor();
  await page.waitForFunction(n => document.querySelector('#request-meter').value === n, data.usage.requests);
  const traffic = await page.locator('.traffic strong').allTextContents();
  check(traffic.length === 2 && traffic.every(x => x && x !== '0 B'), 'traffic_display');
}

async function main() {
  for (const file of [serverBin, clientBin]) fs.accessSync(file, fs.constants.X_OK);
  fs.mkdirSync(output, { recursive: true });
  fs.mkdirSync(tmp, { recursive: true });
  root = fs.mkdtempSync(path.join(tmp, 'bp-'));
  env = {
    PATH: process.env.PATH, HOME: root, TMPDIR: root, TMP: root, TEMP: root, LANG: 'en_US.UTF-8',
    XDG_CONFIG_HOME: path.join(root, 'config'), XDG_CACHE_HOME: path.join(root, 'cache'),
    XDG_DATA_HOME: path.join(root, 'data'), NO_PROXY: '127.0.0.1,localhost',
  };
  Object.assign(process.env, env);
  for (const key of ['DEBUG', 'PWDEBUG', 'NODE_DEBUG', 'PLAYWRIGHT_DEBUG', 'PW_TEST_HTML_REPORT_OPEN']) delete process.env[key];
  const { chromium } = require(path.join(repo, 'ui/node_modules/playwright'));
  proof.server_sha256 = digest(fs.readFileSync(serverBin));
  proof.client_sha256 = digest(fs.readFileSync(clientBin));
  step('server');
  const edge = await listen(serverBin, ['--local', '--state-dir', path.join(root, 'edge'), '--listen', '127.0.0.1:0'],
    'server', /listening https:\/\/127\.0\.0\.1:(\d+)$/);
  origin = `https://127.0.0.1:${proof.server_port}`;
  step('chrome');
  browser = await chromium.launch({ channel: 'chrome', headless: true, env, args: ['--no-proxy-server'],
    handleSIGINT: false, handleSIGTERM: false, handleSIGHUP: false });
  proof.browser = { channel: 'chrome', version: browser.version(), headless: true };
  step('login_page');
  const page = await newPage();
  await shot(page, 'login');
  step('signup');
  const first = await authenticate(page, true);
  check(first.devices.length === 0, 'initial_devices');
  proof.checks.signup = true;
  proof.checks.tenant_mcp = true;
  await page.locator('#empty').waitFor();
  await shot(page, 'empty');

  step('local_node');
  const data = path.join(root, 'state');
  const workspace = path.join(root, 'workspace');
  fs.mkdirSync(workspace);
  fs.writeFileSync(path.join(workspace, 'marker.txt'), marker);
  const config = path.join(root, 'xmesh.yaml');
  fs.writeFileSync(config, JSON.stringify({
    schema_version: 2, node: { name: 'workstation', roles: ['agent'] },
    mesh: { lan: { enabled: true, mdns: false }, tailnet: { enabled: false } },
    agent: { default_cwd: workspace, cwd_policy: { allow: [workspace] },
      authz: { 'tag:ingress': { tools: ['fs.read', 'sys.info'], backends: [] } } },
  }));
  const node = await listen(clientBin, ['serve', '--local', '--listen', '127.0.0.1:0', '--state-dir', data, '--config', config],
    'node', /Agent MCP: 127\.0\.0\.1:(\d+)\/mcp/);
  check(proof.server_port !== proof.node_port, 'distinct_ports');
  for (let i = 0; i < 100 && !fs.existsSync(path.join(data, 'control.sock')); i++) await delay(80);
  check(fs.existsSync(path.join(data, 'control.sock')), 'node_startup');
  step('bootstrap');
  let [bootstrap] = await action(page, '#add', 'bootstrap');
  let link = (await bootstrap.json()).url;
  bootstrap = null;
  check(link.startsWith(`xmesh://bind?v=1&server=${encodeURIComponent(origin)}&token=xmb1_`), 'bootstrap_origin');
  await page.locator('#binding[open] #open-bind:enabled').waitFor();
  await shot(page, 'bind');
  step('bind_stdin');
  const bound = await runJSON(clientBin, ['bind', '--state-dir', data, '--name', 'workstation', '--stdin', '--yes', '--json'], link, 'bind');
  link = null;
  check(bound.ok && bound.tenant_id === first.tenant_id && bound.device_id, 'binding_identity');
  proof.checks.bind_stdin = true;
  proof.device_sha256 = digest(bound.device_id);
  const connected = d => d.devices.length === 1 && d.devices[0].device_id === bound.device_id && d.devices[0].online;
  const [initial] = await action(page, '#check-bind', 'overview');
  if (!connected(await initial.json())) await refreshUntil(page, connected);
  await page.locator('#devices .online').waitFor();

  step('oauth_read');
  const bearer = await authorize(page, first);
  const report = await runJSON('python3', ['-IB', '-c', readProbe, path.join(repo, 'scripts'), origin],
    JSON.stringify({ bearer, tenant: first.tenant_id, device: bound.device_id, marker }), 'oauth_read');
  check(report.marker_sha256 === digest(marker) && Number.isInteger(report.tools) && report.tools > 0, 'read_back');
  proof.checks.oauth = true;
  proof.checks.read_sha256 = digest(marker);
  proof.checks.tools = report.tools;
  step('online_desktop');
  const metered = await refreshUntil(page, d => connected(d) && d.usage.requests > first.usage.requests && d.usage.rx_bytes > 0 && d.usage.tx_bytes > 0);
  await online(page, metered, bound.device_id);
  const { requests, rx_bytes, tx_bytes } = metered.usage;
  proof.usage = { requests, rx_bytes, tx_bytes };
  proof.checks.online = true;
  await shot(page, 'online');
  await page.locator('#guide').click();
  await shot(page, 'oauth');
  await page.locator('#oauth .close').click();

  step('online_mobile');
  const mobile = await newPage(true);
  const account = await authenticate(mobile, false);
  check(account.tenant_id === first.tenant_id && account.usage.requests >= requests, 'mobile_account');
  await online(mobile, account, bound.device_id);
  await shot(mobile, 'online-mobile');
  proof.checks.mobile_logged_out = await logout(mobile);
  await mobile.context().close();

  step('revoke');
  await page.locator('#devices .revoke').click();
  check(await page.locator('#revoke-id').innerText() === bound.device_id, 'confirm_device');
  await shot(page, 'revoke');
  const [, next] = await action(page, '#confirm-revoke', 'revoke', true);
  check((await next.json()).devices.length === 0, 'revoked_device');
  await page.locator('#empty').waitFor();
  await shot(page, 'revoked');
  proof.checks.devices_after_revoke = 0;
  step('logout');
  proof.checks.desktop_logged_out = await logout(page);
  await shot(page, 'logout');
  check(children.has(edge) && children.has(node), 'dedicated_processes');
  check(!browserErrors && !otherOrigins, 'browser_errors');
  proof.result = 'PASS';
}

async function run() {
  const timeout = setTimeout(interrupt, 180000);
  try { await main(); }
  catch { proof.reason ||= 'step_failed'; }
  finally {
    clearTimeout(timeout);
    if (browser) await browser.close().catch(() => { proof.result = 'FAIL'; });
    proof.cleanup.chrome_closed = !browser?.isConnected();
    for (const item of [...children].reverse()) await stop(item);
    if (root) fs.rmSync(root, { recursive: true, force: true, maxRetries: 3 });
    proof.cleanup.home_removed = !!root && !fs.existsSync(root);
    if (interrupted || !proof.cleanup.chrome_closed || !proof.cleanup.home_removed ||
      proof.cleanup.server?.code !== 0 || proof.cleanup.node?.code !== 0) proof.result = 'FAIL';
  }
  proof.finished = new Date().toISOString();
  proof.stage = proof.result === 'PASS' ? 'complete' : stage;
  proof.checks.page_errors = browserErrors;
  proof.checks.external_requests = otherOrigins;
  for (const [file, image] of images) fs.writeFileSync(path.join(output, file), image);
  fs.writeFileSync(path.join(output, 'browser.json'), JSON.stringify(proof, null, 2) + '\n');
  console.log(`[browser-proof] ${proof.result} ${proof.stage} ${proof.reason || ''}`);
  if (proof.result !== 'PASS') process.exitCode = 1;
}
run().catch(() => { console.error(`[browser-proof] error during cleanup or evidence export at ${stage}`); process.exitCode = 1; });
