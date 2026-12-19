// Run with node --test internal/hostportal/portal.test.mjs using ui's Playwright.
// Each context intercepts every request, including the top-level document.
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { after, before, test } from 'node:test';

const { chromium, expect } = createRequire(new URL('../../ui/package.json', import.meta.url))('@playwright/test');
const origin = 'https://console.example.invalid';
const payment = 'https://billing.example.invalid';
const identity = { email: 'member@example.invalid', tenant_id: 't-1234567890abcdef' };
const mcp = `${origin}/t/${identity.tenant_id}/mcp`;
const device = {
  device_id: `dev-${'2'.repeat(64)}`, name: '开发机 <b>01</b>', online: true,
  bound_at: '2026-01-17T02:00:00Z', last_seen: '2026-01-17T03:00:00Z',
};
const usage = {
  plan: 'pro', device_limit: 3, request_limit: 9000, requests: 1200,
  rx_bytes: 2048, tx_bytes: 1024 ** 2, period: '2026-01', checkout_enabled: true, portal_enabled: false,
};
const unlimited = {
  ...usage, plan: 'unlimited', device_limit: -1, request_limit: -1, requests: 1_000_001,
  checkout_enabled: false, portal_enabled: true,
};
const overview = { ...identity, mcp_url: mcp, devices: [device], usage };
const anonymous = { status: 401, json: { error: 'unauthenticated' } };
const fields = `token=xmb1_${randomBytes(32).toString('base64url')}&fp=${'a'.repeat(64)}`;
const deepLink = `xmesh://bind?v=1&server=${encodeURIComponent(origin)}&${fields}`;
const fragment = `#v=1&${fields}`;
let browser;

before(async () => {
  browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH });
});
after(async () => browser?.close());

async function fixture(t, responses = {}) {
  const context = await browser.newContext({ serviceWorkers: 'block', locale: 'zh-CN' });
  const page = await context.newPage();
  page.setDefaultTimeout(4000);
  const calls = [], faults = [];
  page.on('pageerror', error => faults.push(error.name));
  await page.addInitScript(() => {
    window.violations = [];
    document.addEventListener('securitypolicyviolation', event => window.violations.push(event.violatedDirective));
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copied = text; } } });
  });
  const routes = { me: { json: identity }, overview: { json: overview }, ...responses };
  await context.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname;
    if (url.origin === payment && request.isNavigationRequest()) {
      if (request.headers().referer) faults.push('referrer on billing navigation');
      calls.push(`navigation${path}`);
      return route.fulfill({ contentType: 'text/html', body: '<!doctype html><title>Billing</title>' });
    }
    if (url.origin !== origin || url.search || url.hash) {
      faults.push('unexpected request destination');
      return route.abort();
    }
    if (path === '/client/manifest.json') {
      return route.fulfill(routes.manifest || { status: 404 });
    }
    if (path.startsWith('/v1/')) {
      const name = path.slice(4);
      calls.push(name);
      const post = !['me', 'overview'].includes(name);
      const headers = request.headers();
      if (request.method() !== (post ? 'POST' : 'GET') || (post &&
        (headers.origin !== origin || headers['content-type'] !== 'application/json'))) faults.push(`bad headers for ${name}`);
      const response = routes[name];
      if (post && !['signup', 'login', 'revoke', 'connect/approve'].includes(name) && request.postData() !== '{}') faults.push(`bad payload for ${name}`);
      if (response === 'offline') return route.abort('failed');
      if (typeof response === 'function') return response(route, request.postDataJSON());
      if (response) return route.fulfill(response);
      faults.push(`unexpected API ${name}`);
      return route.abort();
    }
    const file = path === '/' ? 'index.html' : path === '/bind' ? 'bind.html' : path.match(/^\/portal\/([a-z]+\.(?:svg|js|css))$/)?.[1];
    if (!file) {
      faults.push('unexpected asset');
      return route.abort();
    }
    const contentType = { html: 'text/html', js: 'text/javascript', css: 'text/css', svg: 'image/svg+xml' }[file.split('.').at(-1)];
    await route.fulfill({
      body: await readFile(new URL(`static/${file}`, import.meta.url)), contentType: `${contentType}; charset=utf-8`,
      headers: {
        'referrer-policy': 'no-referrer', 'x-content-type-options': 'nosniff',
        'content-security-policy': `default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; connect-src '${path === '/' ? 'self' : 'none'}'`,
      },
    });
  });
  t.after(async () => {
    const violations = await page.evaluate(() => window.violations);
    await context.close();
    assert.deepEqual([...faults, ...violations], []);
  });
  return { page, calls, routes };
}

async function checkWidths(page) {
  for (const width of [1440, 1024, 768, 390, 320]) {
    await page.setViewportSize({ width, height: 780 });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth &&
      [...document.querySelectorAll('dialog[open]')].every(d => d.scrollWidth <= d.clientWidth)), `overflow at ${width}`);
  }
}

test('signup, JSON credentials, empty workspace, logout and login errors', async t => {
  let submitted;
  const { page, routes } = await fixture(t, {
    me: anonymous, overview: { json: { ...overview, devices: [] } },
    signup: (route, data) => { submitted = data; return route.fulfill({ json: identity }); },
    logout: { status: 204 }, login: { status: 401, json: { error: 'invalid_credentials' } },
  });
  await page.goto(origin);
  await page.waitForSelector('#credentials');
  await checkWidths(page);
  await page.click('#switch');
  await page.fill('#email', identity.email);
  await page.fill('#password', 'test-only');
  await page.fill('#signup-code', 'demo');
  await page.click('#signin');
  await page.waitForSelector('#empty');
  assert.deepEqual(submitted, { email: identity.email, password: 'test-only', signup_code: 'demo' });
  await page.click('#logout');
  await expect(page.locator('#password')).toHaveValue('');
  await page.fill('#email', identity.email);
  await page.fill('#password', 'test-only');
  await page.click('#signin');
  await expect(page.locator('#auth-error')).toContainText('邮箱或密码');
  routes.login = { json: identity };
  await page.click('#signin');
  await page.waitForSelector('#empty');
});

test('device state, OAuth, metering, safe rendering, cancel and confirm revocation', async t => {
  let revoked;
  const second = { ...device, name: '工作站', device_id: 'dev-2', online: false, last_seen: null };
  const { page, calls, routes } = await fixture(t, {
    overview: { json: { ...overview, devices: [device, second] } },
    revoke: (route, data) => { revoked = data; return route.fulfill({ json: { ok: true } }); },
  });
  await page.goto(origin);
  await page.waitForSelector('#overview');
  await checkWidths(page);
  await expect(page.locator('#device-stats')).toContainText('1 台在线 · 共 2 台');
  await expect(page.locator('#devices h3').first()).toHaveText(device.name);
  await expect(page.locator('#devices time').nth(2)).toHaveText('暂无记录');
  await expect(page.locator('#request-count')).toHaveText('1,200 / 9,000');
  await expect(page.locator('#rx')).toHaveText('2 KiB');
  await expect(page.locator('#portal')).toBeDisabled();
  await page.click('#copy-mcp');
  assert.equal(await page.evaluate(() => window.copied), mcp);
  await page.click('#guide');
  for (const scope of ['devices:read', 'sys:*', 'fs:read:*', 'tag:ingress']) await expect(page.locator('#oauth')).toContainText(scope);
  await page.keyboard.press('Escape');
  await page.locator('.revoke').first().click();
  await page.click('#revoke .close');
  assert.ok(!calls.includes('revoke'));
  await page.locator('.revoke').first().click();
  routes.overview = { json: { ...overview, devices: [second] } };
  await page.click('#confirm-revoke');
  await expect(page.locator('#devices li')).toHaveCount(1);
  assert.deepEqual(revoked, { device_id: device.device_id });
});

test('bootstrap keeps the link out of markup, expires, renews and rejects another origin', async t => {
  const { page, routes } = await fixture(t);
  await page.clock.install();
  await page.goto(origin);
  const expires = await page.evaluate(() => new Date(Date.now() + 60000).toISOString());
  routes.bootstrap = { json: { url: deepLink, expires_at: expires } };
  await page.click('#add');
  await page.waitForSelector('#binding[open]');
  await checkWidths(page);
  await page.click('#copy-bind');
  assert.ok(await page.evaluate(value => window.copied === value, deepLink));
  await page.click('#copy-web');
  assert.ok(await page.evaluate(value => window.copied === value, `${origin}/bind${fragment}`));
  assert.ok(!/xmb1_/.test(await page.content()));
  await page.clock.fastForward(62000);
  await expect(page.locator('#open-bind')).toBeDisabled();
  await expect(page.locator('#copy-bind')).toBeDisabled();
  routes.bootstrap = { json: { url: `${origin}/bind${fragment}`, expires_at: new Date(Date.now() + 180000).toISOString() } };
  await page.click('#renew');
  await expect(page.locator('#open-bind')).toBeEnabled();
  await page.click('#copy-bind');
  await expect(page.locator('#bind-status')).toBeVisible();
  assert.ok(await page.evaluate(value => window.copied === value, deepLink));
  await page.click('#check-bind');
  await expect(page.locator('#copy-bind')).toBeDisabled();
  routes.bootstrap = { json: { url: deepLink.replace('console.', 'wrong.'), expires_at: expires } };
  await page.click('#add');
  await expect(page.locator('#console-error')).toContainText('绑定链接无效');
});

test('fragment handoff strips history, stays local and rejects injected fields', async t => {
  const { page, calls } = await fixture(t);
  await page.goto(`${origin}/bind${fragment}`);
  await page.waitForSelector('#open-bind:enabled');
  assert.ok(page.url() === `${origin}/bind`);
  assert.ok(!/xmb1_/.test(await page.content()));
  await expect(page.locator('#bind-host')).toHaveText(origin);
  await checkWidths(page);
  assert.ok(await page.evaluate(() => !localStorage.length && !sessionStorage.length && !history.state));
  for (const extra of ['&v=1', '&server=other', '&token=bad', '&fp=bad']) {
    await page.evaluate(hash => { location.hash = hash; }, fragment + extra);
    await page.waitForFunction(() => location.hash === '');
    await expect(page.locator('#open-bind')).toBeDisabled();
  }
  assert.deepEqual(calls, []);
});

test('billing follows returned HTTPS destinations and respects updated limits', async t => {
  const { page, routes } = await fixture(t, {
    'billing/checkout': { json: { url: `${payment}/checkout` } },
    'billing/portal': { json: { url: `${payment}/portal` } },
  });
  await page.goto(origin);
  await page.click('#checkout');
  await page.waitForURL(`${payment}/checkout`);
  routes.overview = { json: {
    ...overview, usage: { ...usage, device_limit: 1, checkout_enabled: false, portal_enabled: true },
  } };
  await page.goto(origin);
  await expect(page.locator('#add')).toBeDisabled();
  await expect(page.locator('#limit-hint')).toBeVisible();
  await expect(page.locator('#checkout')).toBeDisabled();
  await page.click('#portal');
  await page.waitForURL(`${payment}/portal`);
});

test('unlimited keeps usage, binding, pairing and subscription management available beyond Pro limits', async t => {
  const snapshot = length => ({ json: {
    ...overview, usage: unlimited, devices: Array.from({ length }, (_, i) => ({
      ...device, name: `设备 ${i + 1}`, device_id: `dev-${(i + 1).toString(16).padStart(64, '0')}`,
    })),
  } });
  const { page, calls, routes } = await fixture(t, {
    overview: snapshot(21),
    bootstrap: { status: 201, json: { url: deepLink, expires_at: new Date(Date.now() + 60000).toISOString() } },
    'connect/approve': { json: { ok: true } },
    'billing/portal': { json: { url: `${payment}/portal` } },
  });
  await page.goto(origin);
  await expect(page.locator('#plan')).toHaveText('unlimited');
  await expect(page.locator('#period')).toHaveText(unlimited.period);
  await expect(page.locator('#devices li')).toHaveCount(21);
  await expect(page.locator('#device-count')).toHaveText('21 / 不限额');
  await expect(page.locator('#request-count')).toHaveText('1,000,001 / 不限额');
  await expect(page.locator('#traffic-hint')).toBeVisible();
  await expect(page.locator('#traffic-hint')).toHaveText('流量不限额');
  await expect(page.locator('#rx')).toHaveText('2 KiB');
  await expect(page.locator('#tx')).toHaveText('1 MiB');
  await expect(page.locator('progress:visible')).toHaveCount(0);
  await expect(page.locator('#limit-hint')).toBeHidden();
  await expect(page.locator('#checkout')).toBeHidden();
  await expect(page.locator('#checkout')).toBeDisabled();
  await expect(page.locator('#billing-hint')).toBeHidden();
  await checkWidths(page);

  await page.click('#add');
  await expect(page.locator('#binding')).toBeVisible();
  await expect(page.locator('#copy-bind')).toBeEnabled();
  routes.overview = snapshot(22);
  await page.click('#check-bind');
  await expect(page.locator('#device-count')).toHaveText('22 / 不限额');
  await page.click('#launch');
  await expect(page.locator('#connect-full')).toBeHidden();
  await expect(page.locator('#connect-guide')).toBeVisible();
  await page.fill('#device-code', 'ABCDE-FGHJK');
  await page.click('#approve-code');
  await expect(page.locator('#launch-done')).toBeVisible();
  routes.overview = snapshot(23);
  await page.click('#launch-refresh');
  await expect(page.locator('#device-count')).toHaveText('23 / 不限额');
  await page.click('#portal');
  await page.waitForURL(`${payment}/portal`);
  assert.ok(calls.includes('bootstrap') && calls.includes('connect/approve') && calls.includes('billing/portal'));
});

test('refresh switches between full, unlimited and ordinary plans in the same console', async t => {
  const full = { ...usage, plan: 'free', device_limit: 1, request_limit: 1000 };
  const { page, routes } = await fixture(t, { overview: { json: { ...overview, usage: full } } });
  await page.goto(origin);
  await expect(page.locator('progress.full')).toHaveCount(2);
  await expect(page.locator('#limit-hint')).toBeVisible();
  routes.overview = { json: { ...overview, usage: { ...unlimited, portal_enabled: false } } };
  await page.click('#refresh');
  await expect(page.locator('#device-count')).toHaveText('1 / 不限额');
  await expect(page.locator('progress.full, progress[value], progress[max], progress:visible')).toHaveCount(0);
  await expect(page.locator('#limit-hint')).toBeHidden();
  await expect(page.locator('#add')).toBeEnabled();
  await expect(page.locator('#add')).toHaveAttribute('title', '');
  await expect(page.locator('.billing button:visible, #billing-hint:visible')).toHaveCount(0);
  await page.click('#launch');
  await expect(page.locator('#approve-form')).toBeVisible();
  await expect(page.locator('#connect-full')).toBeHidden();
  await page.click('#connect .close');

  routes.overview = { json: { ...overview, usage: full } };
  await page.click('#refresh');
  await expect(page.locator('#plan')).toHaveText('free');
  await expect(page.locator('#device-count')).toHaveText('1 / 1');
  await expect(page.locator('#request-count')).toHaveText('1,200 / 1,000');
  await expect(page.locator('progress.full:visible')).toHaveCount(2);
  await expect(page.locator('#request-meter')).toHaveAttribute('value', '1000');
  await expect(page.locator('#traffic-hint')).toBeHidden();
  await expect(page.locator('#limit-hint')).toBeVisible();
  await expect(page.locator('#add')).toBeDisabled();
  await expect(page.locator('#checkout')).toBeVisible();
  await expect(page.locator('#checkout')).toBeEnabled();
  await expect(page.locator('#portal')).toBeVisible();
  await expect(page.locator('#portal')).toBeDisabled();
  await page.click('#launch');
  await expect(page.locator('#connect-full')).toBeVisible();
  await expect(page.locator('#approve-form')).toBeHidden();
  await page.click('#connect .close');

  routes.overview = { json: overview };
  await page.click('#refresh');
  await expect(page.locator('#device-meter')).toHaveAttribute('max', '3');
  await expect(page.locator('#request-meter')).toHaveAttribute('value', '1200');
  await expect(page.locator('progress.full')).toHaveCount(0);
  await expect(page.locator('#add')).toBeEnabled();
});

test('overview rejects inconsistent plans, limits, counters and billing flags', async t => {
  const { page, routes } = await fixture(t);
  for (const invalid of [
    { ...unlimited, device_limit: 20, request_limit: 1_000_000 },
    { ...unlimited, device_limit: 20 }, { ...unlimited, request_limit: 1_000_000 },
    { ...unlimited, device_limit: 0, request_limit: 0 }, { ...unlimited, device_limit: '-1' },
    { ...unlimited, request_limit: -2 }, { ...unlimited, plan: 'pro' }, { ...unlimited, plan: 'free' },
    { ...unlimited, checkout_enabled: true }, { ...unlimited, checkout_enabled: 'false' },
    { ...unlimited, checkout_enabled: undefined }, { ...unlimited, portal_enabled: 1 },
    { ...unlimited, requests: -1 }, { ...unlimited, rx_bytes: -1 }, { ...unlimited, tx_bytes: -1 },
    { ...usage, plan: 'unknown' }, { ...usage, period: '2026-13' }, { ...usage, checkout_enabled: null },
    ...['free', 'pro'].flatMap(plan => ['device_limit', 'request_limit'].flatMap(key =>
      [-1, 0, 1.5].map(value => ({ ...usage, plan, [key]: value })))),
  ]) {
    routes.overview = { json: { ...overview, usage: invalid } };
    await page.goto(origin);
    await expect(page.locator('#console-error'), JSON.stringify(invalid)).toContainText('设备或用量数据');
    await expect(page.locator('#overview')).toBeHidden();
    await expect(page.locator('#add')).toBeDisabled();
    await expect(page.locator('#launch')).toBeDisabled();
  }
});

test('invalid refresh locks previous device and billing actions until a valid overview arrives', async t => {
  const { page, routes } = await fixture(t, { overview: { json: { ...overview, devices: [], usage: unlimited } } });
  await page.goto(origin);
  await expect(page.locator('#portal')).toBeEnabled();
  await expect(page.locator('#first-device')).toBeEnabled();
  for (const invalid of [
    { ...unlimited, checkout_enabled: true }, { ...usage, request_limit: 0 },
    { plan: '', period: '', device_limit: 0, request_limit: 0, requests: 0, rx_bytes: 0, tx_bytes: 0,
      checkout_enabled: false, portal_enabled: false },
  ]) {
    routes.overview = { json: { ...overview, usage: invalid } };
    await page.click('#refresh');
    await expect(page.locator('#console-error')).toContainText('设备或用量数据');
    await expect(page.locator('#overview')).toBeHidden();
    for (const id of ['add', 'first-device', 'renew', 'launch', 'approve-code', 'checkout', 'portal']) {
      await expect(page.locator(`#${id}`)).toBeDisabled();
    }
    routes.overview = { json: overview };
    await page.click('#refresh');
    await expect(page.locator('#overview')).toBeVisible();
    await expect(page.locator('#add')).toBeEnabled();
    await expect(page.locator('#launch')).toBeEnabled();
    await expect(page.locator('#approve-code')).toBeEnabled();
    await expect(page.locator('#checkout')).toBeEnabled();
  }
});

test('invalid usage during pairing polling closes an active binding link', async t => {
  const { page, routes } = await fixture(t, {
    overview: { json: { ...overview, usage: unlimited } },
    'connect/approve': { json: { ok: true } },
    bootstrap: { status: 201, json: { url: deepLink, expires_at: new Date(Date.now() + 60000).toISOString() } },
  });
  await page.clock.install();
  await page.goto(origin);
  await page.click('#launch');
  await page.fill('#device-code', 'ABCDE-FGHJK');
  await page.click('#approve-code');
  await expect(page.locator('#launch-done')).toBeVisible();
  await page.click('#connect .close');
  await page.click('#add');
  await expect(page.locator('#copy-bind')).toBeEnabled();
  routes.overview = { json: { ...overview, usage: { ...unlimited, request_limit: 0 } } };
  await page.clock.fastForward(2600);
  await expect(page.locator('#console-error')).toContainText('设备或用量数据');
  await expect(page.locator('#binding')).toBeHidden();
  await expect(page.locator('#copy-bind')).toBeDisabled();
  await expect(page.locator('#add')).toBeDisabled();
});

test('unreachable API, timeout, recovery, billing guard and expired session', async t => {
  const { page, routes } = await fixture(t, { me: 'offline' });
  await page.clock.install();
  await page.goto(origin);
  await expect(page.locator('#startup-message')).toContainText('无法连接 API');
  routes.me = { json: identity };
  routes.overview = { status: 502, body: '<html>gateway</html>' };
  await page.click('#retry');
  await expect(page.locator('#console-error')).toContainText('502');
  routes.overview = { json: overview };
  await page.click('#refresh');
  await page.waitForSelector('#overview');
  routes['billing/checkout'] = { json: { url: 'http://insecure.invalid/checkout' } };
  await page.click('#checkout');
  await expect(page.locator('#billing-error')).toContainText('HTTPS');
  routes.overview = () => {};
  const request = page.waitForRequest('**/v1/overview');
  await page.click('#refresh');
  await request;
  await page.clock.fastForward(13000);
  await expect(page.locator('#console-error')).toContainText('API 响应超时');
  await expect(page.locator('#console-error')).toContainText('上次更新的数据');
  await expect(page.locator('#overview')).toBeVisible();
  await expect(page.locator('#add')).toBeDisabled();
  await expect(page.locator('#checkout')).toBeDisabled();
  routes.overview = anonymous;
  await page.click('#refresh');
  await expect(page.locator('#auth-error')).toContainText('登录已过期');
  await expect(page.locator('#devices li')).toHaveCount(0);
});

test('launch commands, platform selection, confirmation, retry and refresh', async t => {
  const sha = 'f'.repeat(64);
  let submitted;
  const { page, calls, routes } = await fixture(t, {
    manifest: { json: { version: '1.2.3-beta.4', sha256: {
      'linux-amd64': sha, 'windows-arm64': sha, 'mac-dmg': sha, 'darwin-arm64': 'invalid', other: sha,
    } } },
    'connect/approve': { status: 409, json: { error: 'invalid_connect_code' } },
  });
  await page.goto(origin);
  await page.click('#launch');
  await expect(page.locator('#portable option')).toHaveCount(2);
  for (const [target, command] of [
    ['mac', `open -a /Applications/xmesh.app 'xmesh://connect?server=${encodeURIComponent(origin)}'`],
    ['cli', `xmesh connect --server '${origin}'`],
    ['linux-amd64', null], ['windows-arm64', null],
  ]) {
    await page.selectOption('#client-target', target);
    await page.click('#copy-command');
    await expect(page.locator('#command-feedback')).toContainText('已复制');
    const copied = await page.evaluate(() => window.copied);
    if (command) assert.equal(copied, command);
    else {
      assert.ok(copied.includes(`${origin}/client/1.2.3-beta.4/xmesh-${target}${target.startsWith('windows') ? '.exe' : ''}`));
      assert.ok(copied.includes(sha) && copied.includes(`connect --server '${origin}'`));
    }
    assert.ok(!copied.includes('--forget'));
    if (target !== 'mac') {
      await page.check('#forget');
      await expect(page.locator('#launch-command')).toContainText('--forget');
    }
    if (target === 'mac') await expect(page.locator('#download-mac')).toHaveAttribute('href', '/client/1.2.3-beta.4/xmesh-mac-arm64.dmg');
    else await expect(page.locator('#download-mac')).toBeHidden();
    assert.ok(!/xmb1_|[\r\n]|@|device_code|token=/.test(copied));
    await checkWidths(page);
  }
  await page.fill('#device-code', 'abc');
  await page.click('#approve-code');
  await expect(page.locator('#connect-error')).toContainText('10 位');
  assert.ok(!calls.includes('connect/approve'));
  await page.fill('#device-code', 'abcde-fghjk');
  await page.click('#approve-code');
  await expect(page.locator('#connect-error')).toContainText('已过期');
  routes['connect/approve'] = (route, body) => { submitted = body; return route.fulfill({ json: { ok: true } }); };
  await page.click('#approve-code');
  await expect(page.locator('#launch-done')).toBeVisible();
  assert.deepEqual(submitted, { code: 'ABCDEFGHJK' });
  await expect(page.locator('#device-code')).toHaveValue('');
  const refreshed = page.waitForResponse('**/v1/overview');
  await page.click('#launch-refresh');
  await refreshed;
  await page.click('#launch');
  await expect(page.locator('#launch-form')).toBeVisible();
  await expect(page.locator('#connect-error')).toBeHidden();
  await page.keyboard.press('Escape');
  await expect(page.locator('#connect')).toBeHidden();
});

test('full plan can resume a client, missing or invalid releases leave installed options available', async t => {
  const { page, routes } = await fixture(t, { overview: { json: { ...overview, usage: { ...usage, device_limit: 1 } } } });
  await page.goto(origin);
  await page.click('#launch');
  await expect(page.locator('#connect-full')).toBeVisible();
  await expect(page.locator('#approve-form')).toBeHidden();
  await expect(page.locator('#download-hint')).toBeVisible();
  await page.click('#connect .close');
  routes.manifest = { json: { version: "1.2.3'", sha256: { 'linux-arm64': 'a'.repeat(64) } } };
  await page.click('#launch');
  await expect(page.locator('#copy-command')).toBeEnabled();
  await expect(page.locator('#portable option')).toHaveCount(0);
});

test('approval follows local consent until a new device is online', async t => {
  const { page, routes } = await fixture(t, {
    overview: { json: { ...overview, devices: [] } }, 'connect/approve': { json: { ok: true } },
  });
  await page.clock.install();
  await page.goto(origin);
  await page.click('#launch');
  await page.fill('#device-code', 'ABCDE FGHJK');
  await page.click('#approve-code');
  await expect(page.locator('#launch-done')).toBeVisible();
  routes.overview = { json: overview };
  await page.clock.fastForward(2600);
  await expect(page.locator('#connect')).toBeHidden();
  await expect(page.locator('#devices .online')).toHaveCount(1);
});
