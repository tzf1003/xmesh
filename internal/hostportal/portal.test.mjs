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
const runTotals = { ok: 0, failed: 0, cancelled: 0, running: 0, total: 0, avg_ms: 0, previous_avg_ms: 0 };
// What the platform has recorded. A new account has no history yet.
const dashboardData = (extra = {}) => ({
  range: '24h', start: '2026-01-15T10:00:00Z', step_seconds: 1440, now: '2026-01-16T10:00:00Z', devices: [], projects: [],
  calls: { total: 0, previous: 0, failed: 0, avg_ms: 0, p95_ms: 0, buckets: Array.from({ length: 24 }, () => ({ ok: 0, failed: 0 })), tools: [] },
  recent_calls: [], ci: runTotals, recent_runs: [], events: [], ...extra,
});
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
  const routes = {
    me: { json: identity }, overview: { json: overview },
    dashboard: route => route.fulfill({ json: dashboardData() }),
    'ci/runs': { json: { range: '14d', items: [], slots: [], summary: runTotals } }, calls: { json: { items: [], next: 0 } },
    ...responses,
  };
  const reads = name => ['me', 'overview', 'dashboard', 'calls', 'ci/runs'].includes(name) || /^devices\/[^/]+\/history$/.test(name);
  await context.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname;
    if (url.origin === payment && request.isNavigationRequest()) {
      if (request.headers().referer) faults.push('referrer on billing navigation');
      calls.push(`navigation${path}`);
      return route.fulfill({ contentType: 'text/html', body: '<!doctype html><title>Billing</title>' });
    }
    if (url.origin !== origin || url.hash || url.search && !(url.pathname.startsWith('/v1/') && reads(url.pathname.slice(4)))) {
      faults.push('unexpected request destination');
      return route.abort();
    }
    if (path === '/client/manifest.json' || path === '/saas/manifest.json') {
      if (request.method() !== 'GET' || (await request.allHeaders()).cookie) faults.push('manifest request');
      const response = path.startsWith('/saas/') ? routes.saas : routes.manifest;
      if (typeof response === 'function') return response(route);
      return route.fulfill(response || { status: 404 });
    }
    if (path.startsWith('/v1/')) {
      const name = path.slice(4);
      calls.push(name);
      const post = !reads(name);
      const headers = request.headers();
      if (request.method() !== (post ? 'POST' : 'GET') || (post &&
        (headers.origin !== origin || headers['content-type'] !== 'application/json'))) faults.push(`bad headers for ${name}`);
      const response = routes[name];
      if (post && !['signup', 'login', 'revoke', 'connect/approve', 'agent', 'agent/result', 'control'].includes(name) && request.postData() !== '{}') faults.push(`bad payload for ${name}`);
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
      [...document.querySelectorAll('dialog[open], #agent-body:not([hidden]), #pi-history')].every(d => d.scrollWidth <= d.clientWidth)), `overflow at ${width}`);
  }
}

const studio = { ...device, name: 'Studio-Mac', device_id: `dev-${'a4b8522c'.repeat(8)}` };
const build = { ...device, name: 'build-linux-01', device_id: `dev-${'bf9c35a0'.repeat(8)}` };
const laptop = { ...device, name: 'ThinkPad-X1', online: false, device_id: 'dev-bc7243eaf9e3ac2e' };
const statusInput = (action, input = {}, device_id = build.device_id) => ({ device_id, action, input });

async function managed(t) {
  const status = {
    role: 'agent', version: 'v0.1.0-saas.1', route: 'private-direct', direction: 'outbound', started_at: '2026-01-16T09:14:00Z',
    config: { revision: 7, directory: '.', access: 'readonly', retention_days: 30 }, runners: [],
    pi: { provider: 'openai', model: 'gpt-5' },
  };
  const requests = [], ids = [], lookups = [];
  const responses = {
    status: { json: { result: status } },
    lookup: { json: { state: 'unknown' } },
  };
  const { page, routes } = await fixture(t, {
    overview: { json: { ...overview, devices: [studio, build, laptop], usage: { ...usage, device_limit: 20 } } },
    agent: (route, body) => {
      const { request_id, ...command } = body;
      if (body.action !== 'status') ids.push(request_id);
      requests.push(body.action === 'status' ? body : command);
      const response = responses[body.action];
      if (typeof response === 'function') return response(route, body.input);
      return route.fulfill(response || { json: { result: { ok: true } } });
    },
    'agent/result': (route, body) => {
      lookups.push(body);
      if (typeof responses.lookup === 'function') return responses.lookup(route);
      return route.fulfill(responses.lookup);
    },
  });
  t.after(() => {
    for (const id of ids) assert.match(id, /^[a-f0-9]{32}$/);
    assert.equal(new Set(ids).size, ids.length);
    for (const body of lookups) {
      assert.deepEqual(Object.keys(body).sort(), ['device_id', 'request_id']);
      assert.ok(ids.includes(body.request_id));
    }
  });
  await page.goto(origin);
  await page.waitForSelector('#overview');
  return { page, routes, status, responses, requests, ids, lookups };
}

async function capture(page, view) {
  const dir = process.env.XMESH_PORTAL_SCREENSHOTS;
  if (dir) {
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await page.screenshot({ path: `${dir}/${view}.png` });
  }
}

async function setDirectory(page, path) {
  const input = page.locator('#agent-directory');
  if (!await input.isVisible()) await page.selectOption('#config-form [name=directory_choice]', 'custom');
  await input.fill(path);
}

test('resource series times span the selected range, not the step of the call counts', async t => {
  const { page } = await fixture(t);
  await page.goto(origin);
  const last = await page.evaluate(async () => {
    const { timeline } = await import('/portal/dashboard.js');
    return timeline({ start: '2026-01-15T10:00:00Z', now: '2026-01-16T10:00:00Z', step_seconds: 3600 })(59).toISOString();
  });
  assert.equal(last, '2026-01-16T09:36:00.000Z');
});

test('no stylesheet leaves declarations outside a rule, which would swallow the next one', async () => {
  for (const name of ['portal', 'dashboard', 'workspace', 'agent', 'control', 'studio', 'updates']) {
    const css = (await readFile(new URL(`static/${name}.css`, import.meta.url), 'utf8')).replace(/\/\*[\s\S]*?\*\/|"[^"\n]*"/g, '');
    let depth = 0, prelude = '';
    for (const char of css) {
      if (char === '{') {
        assert.ok(!prelude.includes(';') || prelude.trim().startsWith('@'), `${name}.css: stray declarations before {`);
        depth++; prelude = '';
      } else if (char === '}') {
        assert.ok(--depth >= 0, `${name}.css: unmatched }`);
        prelude = '';
      } else prelude += char;
    }
    assert.equal(depth, 0, `${name}.css: unclosed rule`);
  }
});

test('a poll that finds a device gone rereads the overview, once', async t => {
  let online = true;
  const { page, calls } = await fixture(t, {
    overview: route => route.fulfill({ json: { ...overview, devices: [{ ...device, online }] } }),
    dashboard: route => route.fulfill({ json: dashboardData({ devices: [{ device_id: device.device_id, online,
      metrics: null, spark: [], trend: {}, hours: [], days: [] }] }) }),
  });
  const reads = name => calls.filter(call => call === name).length;
  await page.clock.install();
  await page.goto(origin);
  await expect.poll(() => reads('dashboard')).toBe(1);
  await page.clock.fastForward(31000);
  await expect.poll(() => reads('dashboard')).toBe(2);
  assert.equal(reads('overview'), 1);

  online = false;
  await page.clock.fastForward(31000);
  await expect(page.locator('#alerts')).toContainText(`${device.name} 离线`);
  await expect(page.locator('#devices .status')).toHaveText('离线');
  await expect(page.locator('#stat-online')).toHaveText('0 / 1');
  await expect.poll(() => reads('dashboard')).toBe(4);
  assert.equal(reads('overview'), 2);
});

test('a poll keeps the CI runner warnings current while the overview stays open', async t => {
  let projects = [];
  const { page } = await fixture(t, { dashboard: route => route.fulfill({ json: dashboardData({ projects,
    devices: [{ device_id: device.device_id, online: true, metrics: null, spark: [], trend: {}, hours: [], days: [] }] }) }) });
  await page.clock.install();
  await page.goto(origin);
  const badge = page.locator('#console-nav [data-kind="ci"]');
  await expect(page.locator('#devices li')).toHaveCount(1);
  await expect(badge).not.toHaveAttribute('data-alerts');

  projects = [{ target: 'owner/project', base_url: 'https://github.com', alert: true, ok: 0, total: 1,
    devices: [{ device_id: device.device_id, name: device.name, state: 'missing', runners: [] }] }];
  await page.clock.fastForward(31000);
  await expect(page.locator('#alerts')).toContainText('运行器缺失');
  await expect(badge).toHaveAttribute('data-alerts', '1');

  projects = [];
  await page.clock.fastForward(31000);
  await expect(page.locator('#alerts')).not.toContainText('运行器缺失');
  await expect(badge).not.toHaveAttribute('data-alerts');
});

test('the CI chart keeps the partial day at the start of a rolling range', async t => {
  const { page } = await fixture(t);
  await page.goto(origin);
  const counted = await page.evaluate(async () => {
    const { localDays } = await import('/portal/history.js');
    const now = new Date(2026, 0, 30, 12).getTime();
    const oldest = { at: new Date(2026, 0, 16, 20).getTime() / 1000, ok: 1, failed: 0, cancelled: 0, other: 0 };
    const days = localDays([oldest], 14, now);
    return [days.length, days[0].at.getDate(), days[0].ok];
  });
  assert.deepEqual(counted, [15, 16, 1]);
});

test('an unreachable device opens its recorded history, which the refresh button rereads', async t => {
  const gone = { ...device, online: false };
  let reads = 0;
  const history = { range: '24h', start: '2026-01-15T10:00:00Z', step_seconds: 1440, now: '2026-01-16T10:00:00Z',
    metrics: null, trend: {}, days: Array(30).fill(''), calls: [], runs: [] };
  const { page } = await fixture(t, {
    overview: { json: { ...overview, devices: [gone] } },
    dashboard: route => route.fulfill({ json: dashboardData() }),
    [`devices/${gone.device_id}/history`]: route => { reads++; return route.fulfill({ json: history }); },
  });
  await page.goto(origin);
  await page.locator('#alerts a').click();
  await expect(page.locator('#agent-monitor')).toContainText('这台设备离线');
  await expect(page.locator('#agent-view')).toBeHidden();
  await expect(page.locator('#agent-body')).toBeHidden();
  await page.locator('#agent-refresh').click();
  await expect.poll(() => reads).toBe(2);
});

test('management selects an online device, validates the full config and restarts separately', async t => {
  const { page, requests, status } = await managed(t);
  const controls = page.locator('#devices .manage');
  await expect(controls.last()).toBeDisabled();
  await expect(controls.first()).toBeEnabled();
  assert.deepEqual(requests, []);
  await page.setViewportSize({ width: 1440, height: 920 });
  await capture(page, 'overview');
  await controls.nth(1).click();
  await expect(page.locator('#agent-name')).toHaveText(build.name);
  await expect(page.locator('#agent-version')).toHaveText(status.version);
  await expect(page.locator('#agent-route')).toHaveText('自动连接（推荐）');
  await expect(page.locator('#agent-started')).toHaveAttribute('datetime', status.started_at);
  await expect(page.locator('#config-apply')).toBeDisabled();
  await capture(page, 'workspace');
  await checkWidths(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.locator('#config-apply')).toBeInViewport({ ratio: 1 });
  await capture(page, 'workspace-mobile');
  for (const path of ['/tmp', 'C:\\src', '../src', 'a/../b', 'a//b', './src', '$HOME', '中'.repeat(171), '']) {
    await setDirectory(page, path);
    await page.click('#config-apply');
    await expect(page.locator('#agent-error')).toContainText('相对路径');
  }
  await setDirectory(page, 'src/api');
  await page.selectOption('#config-form [name=retention_days_choice]', 'custom');
  for (const days of ['0', '15.5', '366', '']) {
    await page.fill('#agent-retention', days);
    await page.click('#config-apply');
    await expect(page.locator('#agent-error')).toContainText('整数');
  }
  assert.deepEqual(requests, [statusInput('status')]);
  await page.fill('#agent-retention', '90');
  await page.check('[name=access][value=developer]');
  const input = { directory: 'src/api', access: 'developer', revision: 7, retention_days: 90 };
  status.config = { ...input, revision: 8 };
  await page.click('#config-apply');
  await expect(page.locator('#agent-revision')).toContainText('8');
  await expect(page.locator('#config-apply')).toBeDisabled();
  await setDirectory(page, 'draft');
  await page.click('#agent-restart');
  await page.click('#agent-confirm .close');
  assert.deepEqual(requests, [statusInput('status'), statusInput('config.apply', input), statusInput('status')]);
  status.started_at = '2026-01-16T10:00:00Z';
  await page.click('#agent-restart');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-started')).toHaveAttribute('datetime', status.started_at);
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
  await page.click('#config-revert');
  await expect(page.locator('#agent-directory')).toHaveValue('src/api');
  assert.deepEqual(requests.slice(3), [statusInput('service.restart'), statusInput('status')]);
});

test('GitHub Actions uses repository-only inputs and preserves other unsaved fields', async t => {
  const { page, requests, status, responses } = await managed(t);
  await page.locator('.manage').nth(1).click();
  await setDirectory(page, 'draft');
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=ci]');
  await expect(page.locator('#runner-empty')).toBeVisible();
  await page.fill('#repo', 'https://example.invalid/app');
  await page.click('#repo-form button');
  await expect(page.locator('#agent-error')).toContainText('owner/repo');
  assert.deepEqual(requests, [statusInput('status')]);
  const repo = 'acme/web-app';
  await page.fill('#repo', repo);
  responses['ci.bind'] = { status: 409, json: { error: 'ci_not_allowed' } };
  await page.click('#repo-form button');
  await expect(page.locator('#agent-error')).toContainText('未授权');
  await expect(page.locator('#repo')).toHaveValue(repo);
  delete responses['ci.bind'];
  status.runners = [{ repo, status: 'busy', name: 'linux-01' }, { repo: 'acme/tools', status: 'idle', name: 'linux-02' }];
  await page.click('#repo-form button');
  await expect(page.locator('#runners strong').first()).toHaveText(repo);
  await expect(page.locator('#runners small').first()).toHaveText('linux-01');
  await expect(page.locator('.runner-state').first()).toHaveText('运行中');
  await expect(page.locator('.runner-state').first()).toHaveAttribute('title', 'busy');
  await capture(page, 'actions');
  await checkWidths(page);
  await page.locator('.unbind').first().click();
  await expect(page.locator('#confirm-text')).toContainText(repo);
  await page.keyboard.press('Escape');
  await expect(page.locator('#agent-confirm')).toBeHidden();
  await page.locator('.unbind').first().click();
  status.runners.shift();
  status.runners[0].name = '<b>runner</b>';
  await page.click('#agent-continue');
  await expect(page.locator('#runners li')).toHaveCount(1);
  await expect(page.locator('#runners small')).toHaveText('<b>runner</b>');
  await expect(page.locator('#runners b')).toHaveCount(0);
  await page.goBack();
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
  assert.deepEqual(requests.slice(1), [statusInput('ci.bind', { repo }), statusInput('ci.bind', { repo }), statusInput('status'),
    statusInput('ci.unbind', { repo }), statusInput('status')]);
});

test('Pi config, remote chat and reset keep text literal and private to this dialog', async t => {
  const { page, requests, status, responses } = await managed(t);
  status.pi = { provider: '', model: '' };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await expect(page.locator('#pi-form')).toBeVisible();
  await expect(page.locator('#pi-form input:visible')).toHaveCount(0);
  for (const provider of ['local', 'openai', 'anthropic', 'deepseek']) {
    await expect(page.locator(`#pi-provider option[value="${provider}"]`)).toHaveCount(1);
  }
  await checkWidths(page);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.selectOption('#pi-provider', '');
  await page.click('#pi-form button');
  await expect(page.locator('#agent-error')).toContainText('提供商');
  status.pi = { provider: 'openai', model: 'gpt-5' };
  await page.selectOption('#pi-provider', status.pi.provider);
  await page.selectOption('#pi-model-choice', 'gpt-5.4-mini');
  await expect(page.locator('#pi-model')).toHaveValue('gpt-5.4-mini');
  await page.selectOption('#pi-model-choice', 'custom');
  await page.fill('#pi-model', status.pi.model);
  await page.click('#pi-form button');
  await expect(page.locator('#pi-current')).toHaveText('openai / gpt-5');
  await expect(page.locator('#pi-form')).toBeHidden();
  responses['pi.chat'] = { status: 409, json: { error: 'pi_failed' } };
  const text = '请说明工作区的范围。';
  await page.fill('#pi-text', text);
  await page.click('#pi-send');
  await expect(page.locator('#agent-error')).toContainText('Pi 请求失败');
  await expect(page.locator('#pi-text')).toHaveValue(text);
  responses['pi.chat'] = { json: { result: { text: '当前工作区是设备上授权的目录。访问权限为只读。' } } };
  await page.locator('#pi-text').press('Enter');
  await expect(page.locator('#pi-messages .reply')).toBeVisible();
  await capture(page, 'pi');
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.locator('#pi-send')).toBeInViewport({ ratio: 1 });
  await capture(page, 'pi-mobile');
  const body = '<b>notes</b>\n第二行';
  const answer = '<img src="/extra">\n' + 'A'.repeat(180);
  responses['pi.chat'] = { json: { result: { text: answer } } };
  await page.fill('#pi-text', body);
  await page.click('#pi-send');
  await expect(page.locator('#pi-messages .reply p').last()).toHaveText(answer);
  await expect(page.locator('#pi-messages img, #pi-messages b')).toHaveCount(0);
  await expect(page.locator('#pi-text')).toHaveValue('');
  assert.ok(await page.evaluate(() => !localStorage.length && !sessionStorage.length && !history.state));
  assert.deepEqual(requests, [statusInput('status'), statusInput('pi.configure', status.pi), statusInput('status'),
    statusInput('pi.chat', { text }), statusInput('pi.chat', { text }), statusInput('pi.chat', { text: body })]);
  await checkWidths(page);
  await page.click('#pi-reset');
  await page.click('#agent-confirm .close');
  await expect(page.locator('#pi-messages .reply')).toHaveCount(2);
  await page.click('#pi-reset');
  await page.click('#agent-continue');
  await expect(page.locator('#pi-empty')).toBeVisible();
  await expect(page.locator('#pi-reset')).toBeEnabled();
  assert.deepEqual(requests.slice(6), [statusInput('pi.reset'), statusInput('status')]);
});

test('revision conflicts preserve drafts until reload, and an interrupted readback only retries status', async t => {
  const { page, status, requests, responses } = await managed(t);
  await page.locator('.manage').nth(1).click();
  await setDirectory(page, 'draft');
  responses['config.apply'] = { status: 409, json: { error: 'revision_conflict' } };
  await page.click('#config-apply');
  await expect(page.locator('#agent-error')).toContainText('版本冲突');
  status.config = { ...status.config, directory: 'latest', revision: 8 };
  await page.click('#agent-refresh');
  await expect(page.locator('#config-conflict')).toBeVisible();
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
  await expect(page.locator('#config-apply')).toBeDisabled();
  await page.click('#config-revert');
  await expect(page.locator('#agent-directory')).toHaveValue('latest');
  await page.selectOption('#config-form [name=retention_days_choice]', '365');
  responses['config.apply'] = { json: { result: { ok: false } } };
  responses.lookup = { json: { state: 'complete', error: 'invalid_config' } };
  await page.click('#config-apply');
  await expect(page.locator('#agent-error')).toContainText('拒绝了配置');
  delete responses['config.apply'];
  responses.status = { status: 503, json: { error: 'agent_unavailable' } };
  await page.click('#config-apply');
  await expect(page.locator('#agent-error')).toContainText('设备已接受配置，状态尚未同步');
  await expect(page.locator('#agent-body')).toBeHidden();
  await expect(page.locator('#agent-migrate')).toBeHidden();
  status.config = { ...status.config, revision: 9, retention_days: 365 };
  responses.status = { json: { result: status } };
  await page.click('#agent-refresh');
  await expect(page.locator('#agent-revision')).toHaveText('版本 9');
  await expect(page.locator('#config-apply')).toBeDisabled();
  assert.deepEqual(requests.slice(-3), [statusInput('config.apply', { ...status.config, revision: 8 }), statusInput('status'), statusInput('status')]);
});

test('a lost restart receipt is queried by its original ID until complete, with only one restart', async t => {
  const { page, responses, requests, ids, lookups } = await managed(t);
  responses['service.restart'] = route => route.abort('failed');
  responses.lookup = { json: { state: 'running' } };
  await page.locator('.manage').nth(1).click();
  await page.click('#agent-restart');
  await page.click('#agent-continue');
  await expect(page.locator('#pending-state')).toContainText('「重启 Agent」正在执行');
  await expect(page.locator('#dismiss-result')).toBeHidden();
  await expect(page.locator('#agent-restart')).toBeDisabled();
  await expect(page.locator('#check-result')).toBeEnabled();
  assert.deepEqual(lookups, [{ device_id: build.device_id, request_id: ids[0] }]);
  await page.setViewportSize({ width: 1280, height: 920 });
  await capture(page, 'pending');
  await checkWidths(page);
  responses.lookup = { json: { state: 'unknown' } };
  await page.click('#check-result');
  await expect(page.locator('#pending-state')).toContainText('结果未知');
  await page.click('#agent-refresh');
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await expect(page.locator('#agent-restart')).toBeDisabled();
  await expect(page.locator('#dismiss-result')).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await capture(page, 'pending-mobile');
  responses.lookup = { json: { state: 'complete', result: { ok: true } } };
  await page.click('#check-result');
  await expect(page.locator('#agent-feedback')).toHaveText('重启请求已接受');
  await expect(page.locator('#agent-pending')).toBeHidden();
  await expect(page.locator('#agent-restart')).toBeEnabled();
  assert.deepEqual(requests, [statusInput('status'), statusInput('service.restart'), statusInput('status'), statusInput('status')]);
  assert.deepEqual(lookups, Array(3).fill({ device_id: build.device_id, request_id: ids[0] }));
});

test('the device header shows its state, leads back to the list and opens the workspace for this device', async t => {
  const { page } = await managed(t);
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await expect(page.locator('#agent-state')).toHaveText('在线');
  await expect(page.locator('#agent-links button')).toHaveText(['调用测试', '文件管理', '终端']);
  await expect(page.locator('#agent .agent-header > :first-child')).toHaveAttribute('aria-label', '返回设备列表');
  await page.click('[data-kind=chat]');
  await expect(page.locator('#agent-links')).toBeHidden();
  await page.click('[data-kind=overview]');
  await page.locator('.manage').nth(1).click();
  await page.click('#agent-links [data-open=files]');
  await expect(page).toHaveURL(/#files\/.+/);
  await expect(page.locator('#agent')).toBeHidden();
  await page.goBack();
  await page.click('#agent .close');
  await expect(page.locator('#agent')).toBeHidden();
  await expect(page.locator('#overview-page')).toBeVisible();
});

test('the command launch walks through client, command and pairing code, and the connector keeps only the command', async t => {
  const { page } = await managed(t);
  await page.click('#launch');
  await expect(page.locator('#connect .step:visible')).toHaveText(['1', '2', '3']);
  await expect(page.locator('#connect .step-title')).toContainText('在目标设备的终端运行这条命令');
  await expect(page.locator('#launch-command')).toContainText('xmesh-saas connect');
  await page.selectOption('#client-target', 'connector');
  await expect(page.locator('#connect .step:visible')).toHaveCount(0);
  await expect(page.locator('#connect .step-title')).toBeHidden();
  await expect(page.locator('#copy-command')).toBeVisible();
});

test('interrupted Pi turns recover exactly one literal reply, including after a panel close', async t => {
  const { page, responses, requests, ids, lookups } = await managed(t);
  responses['pi.chat'] = { status: 504, body: '<html>gateway failure</html>' };
  responses.lookup = { json: { state: 'complete', result: { text: '<b>reply</b>' } } };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await page.fill('#pi-text', 'first message');
  await page.click('#pi-send');
  await expect(page.locator('#pi-messages p')).toHaveText(['first message', '<b>reply</b>']);
  await expect(page.locator('#pi-messages b')).toHaveCount(0);
  await expect(page.locator('#pi-text')).toHaveValue('');
  let interrupted;
  responses['pi.chat'] = route => { interrupted = route; };
  await page.fill('#pi-text', 'temporary draft');
  const posted = page.waitForRequest('**/v1/agent');
  await page.click('#pi-send');
  await posted;
  await page.click('#agent .close');
  await expect(page.locator('#pi-text')).toHaveValue('');
  await interrupted.abort();
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#pending-state')).toContainText('发送消息');
  await expect(page.locator('#pi-send')).toBeDisabled();
  responses.lookup = { json: { state: 'complete', result: { text: 'recovered' } } };
  await page.click('#check-result');
  await expect(page.locator('#pi-messages p')).toHaveText(['recovered']);
  await expect(page.locator('#recovered-reply')).toHaveText('recovered');
  await expect(page.locator('#agent-config')).toBeVisible();
  assert.ok(!(await page.content()).includes('temporary draft'));
  assert.ok(await page.evaluate(() => !localStorage.length && !sessionStorage.length));
  assert.deepEqual(requests.map(r => r.action), ['status', 'pi.chat', 'pi.chat', 'status']);
  assert.deepEqual(lookups, ids.map(request_id => ({ device_id: build.device_id, request_id })));
});

test('an offline device can still recover a pending receipt from the platform', async t => {
  const { page, routes, responses, requests, ids, lookups } = await managed(t);
  responses['pi.chat'] = { status: 409, json: { error: 'result_unknown' } };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await page.fill('#pi-text', 'temporary message');
  await page.click('#pi-send');
  await expect(page.locator('#pending-state')).toContainText('结果未知');
  await page.click('#agent .close');
  routes.overview = { json: { ...overview, devices: [{ ...build, online: false }, laptop] } };
  await page.click('#refresh');
  await expect(page.locator('.manage').first()).toHaveText('查询结果');
  await expect(page.locator('.manage').last()).toBeDisabled();
  await page.locator('.manage').first().click();
  await expect(page.locator('#agent-feedback')).toContainText('已离线');
  responses.lookup = { json: { state: 'complete', result: { text: '<i>offline reply</i>' } } };
  await page.click('#check-result');
  await expect(page.locator('#recovered-reply')).toHaveText('<i>offline reply</i>');
  await expect(page.locator('#recovered-reply i')).toHaveCount(0);
  await page.click('#agent .close');
  await expect(page.locator('#recovered-reply')).toBeEmpty();
  await expect(page.locator('.manage:enabled')).toHaveCount(0);
  assert.deepEqual(requests.map(r => r.action), ['status', 'pi.chat']);
  assert.deepEqual(lookups, Array(2).fill({ device_id: build.device_id, request_id: ids[0] }));
});

test('a timed out config update recovers its new revision by lookup and status readback', async t => {
  const { page, status, responses, requests, ids, lookups } = await managed(t);
  await page.clock.install();
  await page.locator('.manage').nth(1).click();
  await setDirectory(page, 'src');
  responses['config.apply'] = () => {};
  responses.lookup = { json: { state: 'complete', result: { ok: true } } };
  const posted = page.waitForRequest('**/v1/agent');
  await page.click('#config-apply');
  await posted;
  status.config = { ...status.config, directory: 'src', revision: 8 };
  await page.clock.fastForward(91000);
  await expect(page.locator('#agent-revision')).toHaveText('版本 8');
  await expect(page.locator('#config-apply')).toBeDisabled();
  await expect(page.locator('#config-conflict')).toBeHidden();
  assert.deepEqual(lookups, [{ device_id: build.device_id, request_id: ids[0] }]);
  assert.deepEqual(requests.map(r => r.action), ['status', 'config.apply', 'status']);
});

test('platform outcome codes trigger lookups while explicit rejections leave the draft editable', async t => {
  const { page, requests, responses, ids, lookups } = await managed(t);
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=ci]');
  await page.fill('#repo', 'acme/tools');
  for (const [error, label] of [['request_id_conflict', '编号冲突'], ['result_cache_full', '更多操作'], ['agent_busy', '正在处理']]) {
    responses['ci.bind'] = { status: error === 'result_cache_full' ? 429 : 409, json: { error } };
    await page.click('#repo-form button');
    await expect(page.locator('#agent-error')).toContainText(label);
    await expect(page.locator('#repo')).toHaveValue('acme/tools');
  }
  assert.deepEqual(lookups, []);
  for (const error of ['request_running', 'result_unknown']) {
    responses['ci.bind'] = { status: 409, json: { error } };
    responses.lookup = { json: { state: 'complete', error: 'ci_not_allowed' } };
    await page.click('#repo-form button');
    await expect(page.locator('#agent-error')).toContainText('未授权');
    await expect(page.locator('#repo-form button')).toBeEnabled();
    assert.deepEqual(lookups.at(-1), { device_id: build.device_id, request_id: ids.at(-1) });
  }
  assert.equal(lookups.length, 2);
  assert.equal(requests.filter(r => r.action === 'ci.bind').length, 5);
});

test('malformed, unavailable and expired result lookups preserve the operation boundary', async t => {
  const { page, responses, requests, lookups } = await managed(t);
  responses['ci.bind'] = route => route.abort('failed');
  responses.lookup = { status: 404 };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=ci]');
  await page.fill('#repo', 'acme/web');
  await page.click('#repo-form button');
  await expect(page.locator('#agent-error')).toContainText('暂不支持查询');
  await expect(page.locator('#repo-form button')).toBeDisabled();
  responses.lookup = { json: { state: 'complete', result: { ok: false }, error: 'untrusted-value' } };
  await page.click('#check-result');
  await expect(page.locator('#agent-error')).toContainText('不完整');
  assert.ok(!(await page.content()).includes('untrusted-value'));
  await page.click('#dismiss-result');
  await page.click('#agent-confirm .close');
  await expect(page.locator('#repo-form button')).toBeDisabled();
  await page.click('#dismiss-result');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-pending')).toBeHidden();
  await expect(page.locator('#repo-form button')).toBeEnabled();
  assert.deepEqual(requests.map(r => r.action), ['status', 'ci.bind']);
  assert.equal(lookups.length, 2);
  responses.lookup = anonymous;
  await page.click('#repo-form button');
  await expect(page.locator('#auth-error')).toContainText('登录已过期');
  await expect(page.locator('#agent')).toBeHidden();
  await expect(page.locator('#pending-state')).toBeEmpty();
  await expect(page.locator('#repo')).toHaveValue('');
});

test('per-device lock rejects duplicate submissions and other tabs until the result lookup settles', async t => {
  const { page, responses, requests, lookups } = await managed(t);
  let waiting;
  responses['pi.chat'] = route => route.abort('failed');
  responses.lookup = route => { waiting = route; };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await page.fill('#pi-text', 'hello');
  const queried = page.waitForRequest('**/v1/agent/result');
  await page.evaluate(() => {
    const form = document.getElementById('chat-form');
    form.requestSubmit();
    form.requestSubmit();
    document.getElementById('agent-refresh').click();
  });
  await queried;
  await expect(page.locator('#pi-send')).toBeDisabled();
  const other = await page.context().newPage();
  await other.goto(origin);
  await other.locator('.manage').nth(1).click();
  await expect(other.locator('#agent-error')).toContainText('其他页面');
  assert.deepEqual(requests.map(r => r.action), ['status', 'pi.chat']);
  await other.click('#agent .close');
  await other.locator('.manage').first().click();
  await expect(other.locator('#agent-body')).toBeVisible();
  assert.deepEqual(requests.at(-1), statusInput('status', {}, studio.device_id));
  await waiting.fulfill({ json: { state: 'complete', result: { text: 'one reply' } } });
  await expect(page.locator('#pi-send')).toBeEnabled();
  await expect(page.locator('#pi-messages .reply p')).toHaveText('one reply');
  await other.click('#agent .close');
  await other.locator('.manage').nth(1).click();
  await expect(other.locator('#agent-body')).toBeVisible();
  assert.deepEqual(requests.map(r => r.action), ['status', 'pi.chat', 'status', 'status']);
  assert.equal(lookups.length, 1);
  await other.close();
});

test('older clients can still use the overview and switch to the SaaS migration command', async t => {
  const { page, responses, requests, routes } = await managed(t);
  responses.status = { status: 404, body: '<html>unsupported</html>' };
  await page.locator('.manage').first().click();
  await expect(page.locator('#agent-error')).toContainText('暂不支持');
  await expect(page.locator('#agent-body')).toBeHidden();
  responses.status = { json: { result: { role: 'agent' } } };
  await page.click('#agent-refresh');
  await expect(page.locator('#agent-error')).toContainText('状态不完整');
  responses.status = { status: 409, json: { error: 'agent_unavailable' } };
  await page.click('#agent-refresh');
  await expect(page.locator('#agent-error')).toContainText('旧版设备');
  await capture(page, 'legacy');
  await page.click('#agent-migrate');
  await expect(page.locator('#migrate')).toBeChecked();
  await expect(page.locator('#agent')).toBeHidden();
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas connect --server '${origin}' --route private-direct --migrate`);
  await page.click('#migration-refresh');
  await expect(page.locator('#connect')).toBeHidden();
  await page.locator('.revoke').first().click();
  await expect(page.locator('#revoke-id')).toHaveText(studio.device_id);
  await page.click('#revoke .close');
  assert.deepEqual(requests, Array(3).fill(statusInput('status', {}, studio.device_id)));
  routes.overview = 'offline';
  await page.click('#refresh');
  await expect(page.locator('#console-error')).toContainText('上次更新的数据');
  await expect(page.locator('.manage:enabled')).toHaveCount(0);
});

test('closing during a pending Pi turn isolates devices and sign-out clears the management UI', async t => {
  const { page, status, requests, responses } = await managed(t);
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  responses['pi.chat'] = { json: { result: { text: 'device-specific reply' } } };
  await page.fill('#pi-text', 'first');
  await page.click('#pi-send');
  await expect(page.locator('.reply p')).toHaveText('device-specific reply');
  let pending;
  responses['pi.chat'] = route => { pending = route; };
  await page.fill('#pi-text', 'second');
  const posted = page.waitForRequest('**/v1/agent');
  await page.click('#pi-send');
  await posted;
  await expect(page.locator('#pi-send')).toBeDisabled();
  await expect(page.locator('#agent-refresh')).toBeDisabled();
  await page.click('#agent .close');
  await expect(page.locator('#pi-messages')).toBeEmpty();
  await expect(page.locator('#pi-text')).toHaveValue('');
  status.route = 'relay';
  delete status.direction;
  await page.locator('.manage').first().click();
  await expect(page.locator('#agent-route')).toHaveText('仅云端中继');
  await expect(page.locator('#agent-pending')).toBeHidden();
  await pending.fulfill({ json: { result: { text: 'late reply' } } });
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await expect(page.locator('#pi-messages')).toBeEmpty();
  await expect(page.locator('#agent-name')).toHaveText(studio.name);
  assert.deepEqual(requests.at(-1), statusInput('status', {}, studio.device_id));
  responses['pi.chat'] = { status: 500, json: { error: 'untrusted diagnostic text' } };
  await page.fill('#pi-text', 'retry me');
  await page.click('#pi-send');
  await expect(page.locator('#pending-state')).toContainText('结果未知');
  await expect(page.locator('#agent-error')).not.toContainText('untrusted');
  responses.status = anonymous;
  await page.click('#agent-refresh');
  await expect(page.locator('#auth-error')).toContainText('登录已过期');
  await expect(page.locator('#agent')).toBeHidden();
  await expect(page.locator('#pi-text')).toHaveValue('');
  await expect(page.locator('#agent-name')).toBeEmpty();
  await expect(page.locator('#devices')).toBeEmpty();
});

async function openLaunchOptions(page) {
  if (!await page.locator('#launch-advanced[open]').count()) await page.click('#launch-advanced summary');
}

test('SaaS connection and quick migration use the current origin, independent of pairing and legacy flags', async t => {
  const { page } = await fixture(t, { manifest: { json: { version: '1.2.3', sha256: { 'linux-arm64': '7'.repeat(64) } } } });
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(origin);
  await page.click('#launch');
  await expect(page.locator('#client-target')).toHaveValue('saas');
  await expect(page.locator('#forget-option')).toBeHidden();
  await expect(page.locator('#saas-route')).toBeHidden();
  await capture(page, 'launch');
  const connect = `xmesh-saas connect --server '${origin}' --route private-direct`;
  await expect(page.locator('#saas-route option')).toHaveText(['自动连接（推荐）', '仅云端中继']);
  await page.click('#copy-command');
  assert.equal(await page.evaluate(() => window.copied), connect);
  await page.check('#migrate');
  await expect(page.locator('#launch-hint')).toContainText('先停止旧版节点');
  await capture(page, 'migration');
  await page.fill('#device-code', 'ABCDE-FGHJK');
  await page.click('#copy-command');
  assert.equal(await page.evaluate(() => window.copied), `${connect} --migrate`);
  await openLaunchOptions(page);
  await page.selectOption('#saas-route', 'relay');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas connect --server '${origin}' --route relay --migrate`);
  await checkWidths(page);
  await page.selectOption('#client-target', 'cli');
  await expect(page.locator('#saas-mode')).toBeHidden();
  await expect(page.locator('#saas-route')).toBeHidden();
  await openLaunchOptions(page);
  await page.check('#forget');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh connect --server '${origin}' --forget`);
  await page.selectOption('#client-target', 'saas');
  await expect(page.locator('#launch-command')).not.toContainText('--forget');
  await page.keyboard.press('Escape');
  await page.click('#launch');
  await expect(page.locator('#launch-command')).toHaveText(connect);
  await expect(page.locator('#device-code')).toHaveValue('');
});

test('connector status separates actual path from policy and copies only the local MCP address and command', async t => {
  const { page, requests, status } = await managed(t);
  const command = `xmesh-saas connector enable --server '${origin}'`;
  await page.click('#connector-open');
  await expect(page.locator('#client-target')).toHaveValue('connector');
  await expect(page.locator('#saas-route')).toHaveValue('private-direct');
  await expect(page.locator('#approve-form')).toBeHidden();
  await expect(page.locator('#saas-mode')).toBeHidden();
  await page.click('#copy-command');
  assert.equal(await page.evaluate(() => window.copied), command);
  await openLaunchOptions(page);
  await page.selectOption('#saas-route', 'relay');
  await expect(page.locator('#launch-command')).toHaveText(`${command} --route relay`);
  await page.click('#connect .close');
  await page.locator('.manage').nth(1).click();
  await page.click('[data-kind=connector]');
  await expect(page.locator('#connector-empty')).toBeVisible();
  await expect(page.locator('#connector-details')).toBeHidden();
  await page.click('#copy-connector');
  assert.equal(await page.evaluate(() => window.copied), command);
  status.connector = {
    url: 'http://127.0.0.1:17689/mcp', path: 'lan', connect_ms: 37, rtt_ms: 2, reconnects: 1, fallbacks: 0,
    direct_bytes: 1048576, relay_bytes: 2048, backup: 'wss',
    rx_bytes: 2048, tx_bytes: 1048576, reason: '', trace_id: 'c21b1ded1c334333b78b6088c3948c31',
  };
  await page.setViewportSize({ width: 1360, height: 920 });
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-path')).toHaveText('直连 · 局域网');
  await expect(page.locator('#device-path')).toHaveText('连接器 · 直连 · 局域网');
  await expect(page.locator('#connector-health')).toBeHidden();
  await expect(page.locator('#connector-usage dt').nth(1)).toHaveText('票据确认耗时');
  await expect(page.locator('#connector-url')).toHaveText(status.connector.url);
  await expect(page.locator('#connector-usage dd')).toHaveText(['37 ms', '2 ms', 'WSS', '1 MB', '2 KB', '1', '0', '2 KB', '1 MB']);
  await expect(page.locator('#connector-trace')).toContainText(status.connector.trace_id);
  await capture(page, 'connector');
  await page.click('#copy-connector-url');
  assert.equal(await page.evaluate(() => window.copied), status.connector.url);
  await checkWidths(page);
  for (const [path, label] of [['ipv6', '直连 · IPv6'], ['udp', '直连 · UDP'], ['relay', '云端中继 · WSS'],
    ['https', '兼容模式 · HTTPS'], ['connecting', '连接中'], ['offline', '目标离线']]) {
    status.connector.path = path;
    status.connector.backup = path === 'https' ? 'https' : 'wss';
    status.connector.reason = path === 'relay' ? 'direct_timeout' : '';
    status.connector.fallbacks = path === 'relay' ? 1 : 0;
    await page.click('#agent-refresh');
    await expect(page.locator('#connector-path')).toHaveText(label);
    await expect(page.locator('#device-path')).toContainText(label);
    await expect(page.locator('#connector-path')).toHaveAttribute('data-state', path);
    await expect(page.locator('#connector-backup')).toHaveText(status.connector.backup.toUpperCase());
    if (['connecting', 'offline'].includes(path)) await expect(page.locator('#connector-rtt')).toHaveText('—');
    if (path === 'relay') {
      await expect(page.locator('#connector-reason')).toContainText('直连超时');
      await page.setViewportSize({ width: 390, height: 844 });
      await capture(page, 'connector-mobile');
    }
  }
  await page.goBack();
  await expect(page.locator('#agent-config')).toBeVisible();
  for (const [route, label] of [['auto', '自动连接（推荐）'], ['relay', '仅云端中继'], ['legacy', '—']]) {
    status.route = route;
    await page.click('#agent-refresh');
    await expect(page.locator('#agent-route')).toHaveText(label);
  }
  assert.ok(requests.every(request => request.action === 'status'));
});

test('connector distinguishes direct samples from ticket timing across path changes', async t => {
  const { page, status } = await managed(t);
  const link = status.connector = {
    path: 'lan', quality: 'healthy', connect_ms: 145, rtt_ms: 91, quic_rtt_ms: 12, jitter_ms: 0,
    sampled_packets: 0, loss_pct: 0, stall_ms: 8144, timeouts: 0, retry_after_ms: 0,
  };
  await page.locator('.manage').nth(1).click();
  await page.click('[data-kind=connector]');
  const details = page.locator('#connector-health dd');
  await expect(page.locator('#device-path')).toHaveText('连接器 · 直连 · 局域网　RTT 12 ms');
  await expect(page.locator('#connector-rtt')).toHaveText('91 ms');
  await expect(details).toHaveText(['良好', '8.144 秒', '0', '12 ms', '<1 ms', '未采样']);
  await expect(page.locator('#connector-retry')).toBeHidden();
  Object.assign(link, { quality: 'degraded', jitter_ms: 34, sampled_packets: 24, loss_pct: 100 / 12 });
  await page.click('#agent-refresh');
  await expect(details).toHaveText(['下降', '8.144 秒', '0', '12 ms', '34 ms', '8.33% · 24 包']);
  await capture(page, 'connector-quality');
  Object.assign(link, { path: 'relay', quality: 'cooldown', reason: 'weak_network', retry_after_ms: 14001, stall_ms: 16000, timeouts: 2 });
  await page.click('#agent-refresh');
  await expect(page.locator('#device-path')).toHaveText('连接器 · 云端中继 · WSS');
  await expect(details).toHaveText(['冷却中', '16 秒', '2', '12 ms', '34 ms', '8.33% · 24 包']);
  await expect(page.locator('#connector-reason')).toContainText('直连网络质量不佳');
  await expect(page.locator('#connector-retry')).toHaveText('上报时冷却剩余 14.001 秒');
  await checkWidths(page);
  await capture(page, 'connector-cooldown-mobile');
  Object.assign(link, { path: 'https', reason: 'setup_timeout', retry_after_ms: 0, quic_rtt_ms: 0, jitter_ms: 0, sampled_packets: 0, loss_pct: 0 });
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-reason')).toContainText('直连票据确认超时');
  await expect(page.locator('#connector-retry')).toBeHidden();
  await expect(details).toHaveText(['待重试', '16 秒', '2', '—', '—', '未采样']);
  Object.assign(link, { quality: 'probing', reason: 'probing' });
  await page.click('#agent-refresh');
  await expect(details).toHaveText(['探测中', '16 秒', '2', '—', '—', '未采样']);
  Object.assign(link, { path: 'udp', quality: 'cooldown', reason: 'stream_stalled', retry_after_ms: 500, sampled_packets: 64 });
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-reason')).toContainText('数据传输停滞超时');
  await expect(page.locator('#connector-retry')).toHaveText('上报时冷却剩余 500 ms');
  await expect(page.locator('#connector-loss')).toHaveText('0% · 64 包');
  await expect(page.locator('#device-path')).toHaveText('连接器 · 直连 · UDP');
  link.path = 'offline';
  await page.click('#agent-refresh');
  await expect(details).toHaveText(['—', '—', '2', '—', '—', '—']);
  await expect(page.locator('#connector-quic-rtt')).toBeHidden();
  await expect(page.locator('#connector-retry')).toBeHidden();
  await expect(page.locator('#connector-connect, #connector-rtt')).toHaveText(['—', '—']);
  status.connector = { path: 'relay', stall_ms: 0, rtt_ms: 0, connect_ms: 0, timeouts: 0 };
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-connect, #connector-rtt')).toHaveText(['—', '—']);
  await expect(page.locator('#connector-reason')).toBeHidden();
});

test('connector discards non-local endpoints, opaque diagnostics, extra fields and stale metrics', async t => {
  const { page, status } = await managed(t);
  const marker = 'untrusted-value';
  status.connector = {
    url: `http://127.0.0.1:17689/mcp?value=${marker}`, path: 'relay', reason: marker, trace_id: marker,
    arguments: { text: marker }, key: marker, rx_bytes: -1, tx_bytes: marker, connect_ms: marker,
    direct_bytes: -1, relay_bytes: marker, backup: marker,
    quality: marker, retry_after_ms: 12000, stall_ms: marker, timeouts: 1.5, quic_rtt_ms: marker, jitter_ms: -1,
    loss_pct: marker, sampled_packets: 64,
  };
  await page.locator('.manage').nth(1).click();
  await page.click('[data-kind=connector]');
  await expect(page.locator('#connector-path')).toHaveText('云端中继 · WSS');
  await expect(page.locator('#copy-connector-url')).toBeHidden();
  await expect(page.locator('#connector-url')).toHaveText('暂不可用');
  await expect(page.locator('#connector-trace')).toBeHidden();
  await expect(page.locator('#connector-rx')).toHaveText('—');
  await expect(page.locator('#connector-backup, #connector-direct, #connector-relay')).toHaveText(['—', '—', '—']);
  await expect(page.locator('#connector-health')).toHaveAttribute('data-state', '');
  await expect(page.locator('#connector-retry')).toBeHidden();
  assert.ok(!(await page.content()).includes(marker));
  Object.assign(status.connector, { quality: 'cooldown', loss_pct: 101, retry_after_ms: -2 });
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-health dd')).toHaveText(['冷却中', '—', '—', '—', '—', '—']);
  await expect(page.locator('#connector-retry')).toBeHidden();
  Object.assign(status.connector, { quality: 'healthy', loss_pct: 0, sampled_packets: Number.MAX_SAFE_INTEGER + 1 });
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-loss')).toHaveText('—');
  status.connector = { path: 'udp', url: `http://${marker}.invalid:17689/mcp` };
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-path')).toHaveText('直连 · UDP');
  await expect(page.locator('#connector-health')).toBeHidden();
  await expect(page.locator('#copy-connector-url')).toBeHidden();
  assert.ok(!(await page.content()).includes(marker));
  delete status.connector;
  await page.click('#agent-refresh');
  await expect(page.locator('#connector-details')).toBeHidden();
  await expect(page.locator('#connector-path')).toBeEmpty();
  await expect(page.locator('#device-path')).toBeHidden();
});

const saasTargets = ['darwin-arm64', 'darwin-amd64', 'linux-amd64', 'linux-arm64', 'windows-amd64', 'windows-arm64'];
const release = {
  version: 'v0.1.0-saas.1', sha256: Object.fromEntries(saasTargets.map((key, i) => [key, String(i + 1).repeat(64)])),
};

test('SaaS download defaults follow the current desktop platform and respect missing builds', async t => {
  const { page, routes } = await fixture(t, { saas: { json: release } });
  for (const [platform, architecture, expected] of [
    ['Windows', 'arm', 'saas-windows-arm64'], ['Windows', 'x86', 'saas-windows-amd64'],
    ['Linux', 'arm', 'saas-linux-arm64'], ['Linux', 'x86', 'saas-linux-amd64'],
    ['macOS', 'x86', 'saas-darwin-amd64'], ['Android', 'arm', 'saas'],
  ]) {
    await page.goto(origin);
    await page.evaluate(({ platform, architecture }) => Object.defineProperty(navigator, 'userAgentData', { value: {
      platform, getHighEntropyValues: async () => ({ architecture, bitness: '64' }),
    } }), { platform, architecture });
    await page.click('#launch');
    await expect(page.locator('#saas-portable option')).toHaveCount(6);
    await expect(page.locator('#client-target')).toHaveValue(expected);
  }
  routes.saas = { json: { version: release.version, sha256: { 'linux-arm64': release.sha256['linux-arm64'] } } };
  await page.goto(origin);
  await page.evaluate(() => Object.defineProperty(navigator, 'userAgentData', { value: {
    platform: 'Linux', getHighEntropyValues: async () => ({ architecture: 'x86', bitness: '64' }),
  } }));
  await page.click('#launch');
  await expect(page.locator('#saas-portable option')).toHaveCount(1);
  await expect(page.locator('#client-target')).toHaveValue('saas');
});

test('ordinary SaaS install detects classic services on all platforms and keeps temporary mode separate', async t => {
  const version = 'v0.1.0-saas.16';
  const installers = { 'install-saas.sh': 'c'.repeat(64), 'install-saas.ps1': 'e'.repeat(64) };
  const { page } = await fixture(t, { saas: { json: { ...release, version, installers, takeover: true, github_fallback: true } } });
  await page.goto(origin);
  await page.click('#launch');
  await expect(page.locator('#saas-portable option')).toHaveCount(saasTargets.length);
  for (const key of saasTargets) {
    await page.selectOption('#client-target', 'saas-' + key);
    const win = key.startsWith('windows');
    const script = win ? 'install-saas.ps1' : 'install-saas.sh';
    await expect(page.locator('#connect-mode-label')).toHaveText('安装 SaaS');
    await expect(page.locator('#launch-hint')).toContainText('接管');
    await page.click('#copy-command');
    const command = await page.evaluate(() => window.copied);
    assert.equal(command, await page.locator('#launch-command').textContent());
    assert.ok(command.includes(origin + '/saas/' + version + '/' + script));
    const fallback = 'https://github.com/tzf1003/xmesh/releases/download/saas-' + version + '/' + script;
    assert.ok(command.indexOf(fallback) > command.indexOf(origin + '/saas/'));
    assert.ok(command.indexOf(installers[script]) > command.indexOf(fallback));
    assert.ok(command.indexOf(win ? '& $p -Server' : 'bash "$f" --server') > command.indexOf(installers[script]));
    assert.ok(command.includes(win ? 'catch { Invoke-WebRequest' : "|| curl -qfsSL --proto '=https' --proto-redir '=https'"));
    assert.doesNotMatch(command, /--switch|-SwitchNode|--migrate|-Migrate|[\r\n]/);
    await page.click('#copy-rollback');
    assert.ok((await page.evaluate(() => window.copied)).includes('rollback --server'));
  }
  await expect(page.locator('#launch-readonly')).toHaveCount(0);
  await expect(page.locator('#launch-hint')).toContainText('新工作区默认只读');
  await openLaunchOptions(page);
  await page.check('#launch-background');
  await openLaunchOptions(page);
  await page.selectOption('#saas-route', 'relay');
  await expect(page.locator('#launch-command')).toContainText(' -Background -Relay');
  await page.selectOption('#client-target', 'saas-linux-arm64');
  await expect(page.locator('#launch-command')).toContainText(' --background --relay');
  await checkWidths(page);
  await page.setViewportSize({ width: 1280, height: 940 });
  await capture(page, 'install-desktop');
  await page.setViewportSize({ width: 390, height: 844 });
  assert.ok(await page.locator('#saas-mode label:visible').evaluateAll(labels => labels.every(label => label.clientHeight < 48)));
  await capture(page, 'install-mobile');
  await page.check('#migrate');
  await expect(page.locator('#launch-hint')).toContainText('后续启动选择「临时运行」');
  await page.selectOption('#client-target', 'saas');
  await expect(page.locator('#launch-hint')).toContainText('后续启动选择「接入设备」');
  await page.selectOption('#client-target', 'saas-linux-arm64');
  await page.check('#temporary');
  await expect(page.locator('#copy-rollback')).toBeHidden();
  await expect(page.locator('#launch-command')).toContainText('xmesh-saas-linux-arm64');
  await expect(page.locator('#launch-command')).not.toContainText('install-saas');
  await page.selectOption('#client-target', 'saas');
  await expect(page.locator('#temporary-option')).toBeHidden();
  await expect(page.locator('#launch-command')).toContainText('xmesh-saas connect');
});

test('classic switch uses a verified persistent install and offers the matching rollback', async t => {
  const version = 'v0.1.0-saas.15';
  const installers = { 'install-saas.sh': 'c'.repeat(64), 'install-saas.ps1': 'e'.repeat(64) };
  const { page } = await fixture(t, { saas: { json: { ...release, version, installers } } });
  await page.goto(origin);
  await page.click('#launch');
  await page.selectOption('#client-target', 'saas-darwin-arm64');
  await page.check('#switch-node');
  await expect(page.locator('#launch-readonly')).toHaveCount(0);
  await expect(page.locator('#launch-hint')).toContainText('新工作区默认只读');
  await openLaunchOptions(page);
  await page.selectOption('#saas-route', 'relay');
  await page.setViewportSize({ width: 1280, height: 940 });
  assert.match(await page.locator('#launch-hint').textContent(), /原用户.*SaaS 管理连接在线/);
  await capture(page, 'switch-desktop');
  for (const key of saasTargets) {
    await page.selectOption('#client-target', `saas-${key}`);
    assert.ok(await page.isHidden('#launch-background-option'));
    const windows = key.startsWith('windows');
    const script = windows ? 'install-saas.ps1' : 'install-saas.sh';
    await page.click('#copy-command');
    const cmd = await page.evaluate(() => window.copied);
    assert.equal(cmd, await page.locator('#launch-command').textContent());
    assert.ok(cmd.includes(`'${origin}/saas/${version}/${script}'`));
    assert.ok(cmd.includes(installers[script]) && cmd.indexOf(installers[script]) < cmd.indexOf(windows ? ' -SwitchNode' : ' --switch'));
    assert.ok(cmd.includes(windows ? ' -SwitchNode -Relay' : ' --switch --relay'));
    assert.doesNotMatch(cmd, /github\.com/);
    assert.ok(!/[\r\n]|--readonly|-ReadOnly|--forget|--migrate|xmb1_|token=|device_code/.test(cmd));
    await page.click('#copy-rollback');
    const undo = await page.evaluate(() => window.copied);
    assert.ok(undo.includes(windows ? 'LOCALAPPDATA' : '$HOME/.local/bin/xmesh-saas'));
    assert.ok(undo.endsWith(`rollback --server '${origin}'`));
  }
  await checkWidths(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await capture(page, 'switch-mobile');
  await page.selectOption('#client-target', 'saas');
  assert.equal(await page.locator('#launch-command').textContent(), `xmesh-saas switch --server '${origin}' --route relay`);
  await page.click('#copy-rollback');
  assert.equal(await page.evaluate(() => window.copied), `xmesh-saas rollback --server '${origin}'`);
  await page.check('#migrate');
  assert.ok(await page.isHidden('#copy-rollback'));
});

test('older portal releases keep manual migration available when switch installers are absent or invalid', async t => {
  const { page } = await fixture(t, { saas: { json: { ...release, installers: {
    'install-saas.sh': "invalid'", 'install-saas.ps1': 'e'.repeat(64),
  } } } });
  await page.goto(origin);
  await page.click('#launch');
  await page.selectOption('#client-target', 'saas');
  await page.check('#switch-node');
  await page.selectOption('#client-target', 'saas-linux-amd64');
  assert.ok(await page.isHidden('#switch-option'));
  assert.ok(await page.isHidden('#copy-rollback'));
  assert.ok(await page.isChecked('#migrate'));
  assert.match(await page.locator('#launch-command').textContent(), / --migrate[)]$/);
});

test('SaaS portable commands select a compatible platform and verify the matching file before connect or migration', async t => {
  const { page } = await fixture(t, { saas: { json: release } });
  await page.addInitScript(() => Object.defineProperty(navigator, 'userAgentData', { value: {
    platform: 'macOS', getHighEntropyValues: async () => ({ architecture: 'arm', bitness: '64' }),
  } }));
  await page.setViewportSize({ width: 1280, height: 940 });
  await page.goto(origin);
  await page.click('#launch');
  await expect(page.locator('#client-target')).toHaveValue('saas-darwin-arm64');
  await expect(page.locator('#saas-portable option')).toHaveCount(saasTargets.length);
  await expect(page.locator('#saas-download')).toContainText('SHA-256');
  await capture(page, 'portable');
  for (const key of saasTargets) {
    await page.selectOption('#client-target', `saas-${key}`);
    await expect(page.locator('#forget-option')).toBeHidden();
    const windows = key.startsWith('windows');
    const url = `${origin}/saas/${release.version}/xmesh-saas-${key}${windows ? '.exe' : ''}`;
    const hash = windows ? 'Get-FileHash -Algorithm SHA256' : key.startsWith('darwin') ? 'shasum -a 256' : 'sha256sum';
    for (const migrate of [false, true]) {
      const route = migrate ? 'relay' : 'private-direct';
      await openLaunchOptions(page);
      await page.selectOption('#saas-route', route);
      await page.check(`#saas-mode [value=${migrate ? 'migrate' : 'connect'}]`);
      await page.click('#copy-command');
      const cmd = await page.evaluate(() => window.copied);
      assert.equal(cmd, await page.locator('#launch-command').textContent());
      assert.ok(cmd.includes(`'${url}'`) && cmd.includes(release.sha256[key]));
      assert.ok(cmd.includes(hash) && cmd.indexOf(hash) < cmd.indexOf('connect --server'));
      assert.ok(cmd.includes(windows ? 'Remove-Item -LiteralPath' : 'trap '));
      assert.ok(cmd.includes(`connect --server '${origin}' --route ${route}`));
      assert.equal(cmd.includes('--migrate'), migrate);
      assert.ok(!/[\r\n@]|--forget|xmb1_|token=|device_code/.test(cmd));
    }
    await checkWidths(page);
  }
  await page.setViewportSize({ width: 390, height: 844 });
  await capture(page, 'portable-mobile');
  await page.selectOption('#client-target', 'saas');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas connect --server '${origin}' --route relay --migrate`);
  await page.selectOption('#client-target', 'connector');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas connector enable --server '${origin}' --route relay`);
});

test('file paths follow the selected device separator, volume and working directory', async () => {
  const { devicePath, destination } = await import('./static/files.js');
  for (const root of ['/', 'C:\\', 'D:\\']) {
    const dir = devicePath(root);
    assert.equal(dir.parent, undefined);
    assert.equal(dir.child('Data'), root + 'Data');
  }
  const win = devicePath('C:\\Users\\开发 示例');
  assert.equal(win.parent, 'C:\\Users');
  assert.deepEqual(win.crumbs.map(c => c.path), ['C:\\', 'C:\\Users', win.full]);
  assert.equal(win.child('main.go'), 'C:\\Users\\开发 示例\\main.go');
  assert.equal(destination(win, 'D:/project/reports'), 'D:\\project\\reports');
  assert.equal(destination(win, 'docs'), 'C:\\Users\\开发 示例\\docs');
  assert.throws(() => destination(win, 'C:folder'));
  assert.throws(() => destination(win, '\\\\server\\share'));
  assert.throws(() => destination(win, 'file.txt:sample', true));
  const unix = devicePath('/Users/test/Examples');
  assert.equal(unix.parent, '/Users/test');
  assert.equal(destination(unix, '/opt/项目 文档'), '/opt/项目 文档');
  assert.equal(destination(unix, 'new.txt', true), '/Users/test/Examples/new.txt');
  assert.throws(() => destination(unix, '/tmp/', true));
  assert.throws(() => devicePath('invalid'));
});

test('pairing explains the console defaults and only installed Agents offer login startup', async t => {
  const { page } = await fixture(t, { saas: { json: release } });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(origin);
  await page.click('#launch');
  await page.selectOption('#client-target', 'saas');
  await page.check('#migrate');
  await openLaunchOptions(page);
  await page.check('#launch-background');
  await expect(page.locator('#launch-command')).not.toContainText('--terminal');
  await expect(page.locator('#launch-hint')).toContainText('使用终端');
  await expect(page.locator('#launch-hint')).toContainText('工作区外');
  await page.check('#switch-node');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas switch --server '${origin}' --route private-direct`);
  await page.check('#migrate');
  await expect(page.locator('#launch-hint')).toContainText('新工作区默认只读');
  await page.click('#copy-command');
  assert.equal(await page.evaluate(() => window.copied), `xmesh-saas connect --server '${origin}' --route private-direct --migrate --background`);
  await expect(page.locator('#launch-hint')).toContainText('MCP 连接器单独授权');
  await checkWidths(page);
  await capture(page, 'login-service-mobile');
  await page.selectOption('#client-target', 'saas-linux-arm64');
  await expect(page.locator('#launch-background-option')).toBeHidden();
  await expect(page.locator('#launch-command')).not.toContainText('--readonly');
  await expect(page.locator('#launch-command')).toContainText('--migrate');
  await expect(page.locator('#launch-command')).not.toContainText('--background');
  await page.selectOption('#client-target', 'connector');
  await expect(page.locator('#launch-options')).toBeHidden();
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas connector enable --server '${origin}'`);
  await page.keyboard.press('Escape');
  await page.click('#launch');
  await page.selectOption('#client-target', 'saas');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh-saas connect --server '${origin}' --route private-direct`);
});

test('optional SaaS release rejects malformed metadata, keeps manual commands and respects an explicit target', async t => {
  const { page, routes } = await fixture(t);
  await page.goto(origin);
  for (const manifest of [
    { status: 404 }, { json: { ...release, version: 'v0.1.0-saas.1/other' } },
    { json: { ...release, version: '1.2.3' } }, { json: { ...release, version: "v0.1.0-saas.1'" } },
    { json: { ...release, sha256: { 'linux-arm64': 'A'.repeat(64), 'darwin-arm64': 'f'.repeat(63), 'other': 'b'.repeat(64) } } },
  ]) {
    routes.saas = manifest;
    const finished = page.waitForResponse('**/saas/manifest.json');
    await page.click('#launch');
    await finished;
    await page.click('#copy-command');
    assert.equal(await page.evaluate(() => window.copied), `xmesh-saas connect --server '${origin}' --route private-direct`);
    await expect(page.locator('#saas-portable option')).toHaveCount(0);
    await page.click('#connect .close');
  }
  let pending;
  routes.saas = route => { pending = route; };
  await page.click('#launch');
  await page.selectOption('#client-target', 'cli');
  await openLaunchOptions(page);
  await page.check('#forget');
  await pending.fulfill({ json: release });
  await expect(page.locator('#saas-portable option')).toHaveCount(saasTargets.length);
  await expect(page.locator('#client-target')).toHaveValue('cli');
  await expect(page.locator('#launch-command')).toHaveText(`xmesh connect --server '${origin}' --forget`);
});

test('signup, JSON credentials, empty workspace, logout and login errors', async t => {
  let submitted;
  const { page, routes } = await fixture(t, {
    me: anonymous, overview: { json: { ...overview, devices: [] } },
    signup: (route, data) => {
      submitted = data;
      return route.fulfill(data.signup_code ? { json: identity } : { status: 403, json: { error: 'invalid_signup_code' } });
    },
    logout: { status: 204 }, login: { status: 401, json: { error: 'invalid_credentials' } },
  });
  await page.goto(origin);
  await page.waitForSelector('#credentials');
  await checkWidths(page);
  await page.click('#switch');
  await page.fill('#email', identity.email);
  await page.fill('#password', 'test-only');
  await expect(page.locator('#signup-code')).toBeHidden();
  await page.click('#signin');
  await expect(page.locator('#signup-code')).toBeFocused();
  assert.ok(!Object.hasOwn(submitted, 'signup_code'));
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
  await expect(page.locator('#rx')).toHaveText('2 KB');
  await expect(page.locator('#portal')).toBeDisabled();
  await page.click('#copy-mcp');
  assert.equal(await page.evaluate(() => window.copied), mcp);
  await page.click('#guide');
  for (const scope of ['devices:read', 'sys:*', 'fs:read:*', 'exec:*', 'tag:ingress']) await expect(page.locator('#oauth')).toContainText(scope);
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
  await expect(page.locator('#rx')).toHaveText('2 KB');
  await expect(page.locator('#tx')).toHaveText('1 MB');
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
      await openLaunchOptions(page);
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

async function managedV2(t) {
  const fixture = await managed(t);
  const { page, status, routes } = fixture;
  Object.assign(status, { capabilities: ['config.v2', 'connector.v2', 'ci.v2', 'pi.v2'], platform: 'linux', arch: 'amd64',
    workspace: '/srv/workspace', tools: ['sys.info', 'fs.read', 'fs.download'], connector: { state: 'disabled', enabled: false } });
  const commands = [];
  routes.control = async (route, body) => {
    commands.push(body);
    const response = fixture.control?.(body);
    return route.fulfill(response || { json: { items: [] } });
  };
  await page.setViewportSize({ width: 1440, height: 980 });
  const open = async () => {
    await page.locator('#devices .manage').nth(1).click();
    await expect(page.locator('#agent-tabs')).toBeVisible();
  };
  return Object.assign(fixture, { commands, open });
}

const manualFields = 'input:visible:not([type=checkbox]):not([type=radio]), textarea:visible';
test('workspace choices keep existing values and copy a complete, automatically named template', async t => {
  const fx = await managedV2(t);
  const { page, status, commands } = fx;
  const extra = { disabled_tools: ['fs.read'], max_file_size: '8MiB', log_level: 'warn', route: 'relay', max_rtt_ms: 200 };
  Object.assign(status.config, extra, { directory: 'custom', retention_days: 23 });
  let saved;
  fx.control = body => {
    if (body.op === 'save') {
      saved = { ...body.data, id: 'template-a', revision: 1 };
      return { json: { item: saved } };
    }
    return { json: { items: [saved] } };
  };
  await fx.open();
  const form = page.locator('#config-form');
  const dir = form.locator('[name=directory_choice]');
  await expect(form.locator(manualFields)).toHaveCount(0);
  await expect(page.locator('#browse-folders')).toBeHidden();
  await expect(dir).toHaveValue('custom');
  await expect(form.locator('[name=retention_days_choice]')).toHaveValue('23');
  await dir.selectOption({ label: '自定义子目录…' });
  await page.fill('#agent-directory', 'src/ui');
  await dir.selectOption('.');
  await dir.selectOption({ label: '自定义子目录…' });
  await expect(page.locator('#agent-directory')).toHaveValue('src/ui');
  await dir.selectOption('.');
  await form.locator('.advanced > summary').click();
  await page.click('#config-copy');
  const template = page.locator('.template-editor');
  await expect(template).toBeVisible();
  await expect(template.locator(manualFields)).toHaveCount(0);
  await expect(template.locator('details[open]')).toHaveCount(0);
  await template.locator('[name=retention_days_choice]').selectOption('60');
  await template.locator('[value=developer]').check();
  const name = '开发 · 根目录 · 60 天';
  await expect(template.locator('.template-rename summary')).toContainText(name);
  await capture(page, 'template-default');
  await page.getByRole('button', { name: '保存模板' }).click();
  await expect(page.locator('#control-page h1')).toHaveText(name);
  assert.deepEqual(commands[0], { op: 'save', kind: 'template', data: {
    name, config: { ...extra, directory: '.', access: 'developer', retention_days: 60 },
  } });
  await expect(template.locator('[type=submit], button.primary')).toBeDisabled();
});

test('device profiles reuse groups and tags, preserve collapsed metadata and clear drafts on close', async t => {
  const fx = await managedV2(t);
  const { page, routes, commands } = fx;
  const data = { name: '构建机', group: '工程', alias: 'builder', notes: '每日构建', tags: ['Linux'] };
  routes.overview.json.devices = [
    { ...studio, metadata: { group: '研发', tags: ['构建', 'Linux'] } },
    { ...build, metadata: { ...data, revision: 9 } },
  ];
  fx.control = body => ({ json: { item: { ...body.data, revision: body.revision + 1 } } });
  await page.click('#refresh');
  await expect(page.locator('#devices .manage')).toHaveCount(2);
  await fx.open();
  await page.click('#tab-profile');
  const form = page.locator('#profile-form');
  await expect(form.locator(manualFields)).toHaveCount(1);
  await form.locator('[name=group_choice]').selectOption('研发');
  await capture(page, 'profile-default');
  await form.locator('summary').click();
  await expect(form.getByRole('checkbox', { name: 'Linux' })).toBeChecked();
  await form.getByRole('checkbox', { name: '构建' }).check();
  await form.locator('summary').click();
  await form.locator('button').click();
  await expect(page.locator('#profile-revision')).toHaveText('资料版本 10');
  assert.deepEqual(commands, [{ op: 'metadata', id: build.device_id, revision: 9,
    data: { ...data, group: '研发', tags: ['Linux', '构建'] } }]);
  await form.locator('summary').click();
  await form.locator('textarea').fill('临时备注');
  await page.click('#agent .close');
  await expect(form.locator('textarea')).toHaveValue('');
  await expect(form.locator('option, #profile-tags input, details[open]')).toHaveCount(0);
});

test('a failed takeover opens the exact runner after the device capability check', async t => {
  const app = await managedV2(t);
  const { page, status, requests, commands, responses, routes } = app;
  status.version = 'v0.1.0-saas.27';
  const target = { ...build, report: { version: status.version, reported_at: build.last_seen }, last_agent_version: 'v0.1.0-saas.24' };
  routes.overview.json.devices = [studio, target];
  const source = { id: 'denied', name: '旧来源', revision: 2, provider: 'github', auth_type: 'pat', has_secret: true, base_url: 'https://github.com' };
  const runner = { id: 'external-two', name: 'builder-2', provider: 'github', target: 'team/project', scope: 'repo',
    base_url: source.base_url, takeover_state: 'standalone', managed: false, status: 'external' };
  const task = { id: 'failed-adoption', kind: 'ci', action: 'ci.takeover', device_id: build.device_id, binding: runner.id,
    ref: source.id, name: source.name, revision: source.revision, runner_name: runner.name, state: 'failed', error: 'ci_source_forbidden', can_retry: true };
  responses['ci.list'] = { json: { result: { external: [{ ...runner, name: 'builder-1', id: 'external-one' }, runner] } } };
  app.control = ({ op }) => ({
    tasks: { json: { items: [task] } },
    list: { json: { items: [source, { ...source, id: 'allowed', name: 'TEAM', revision: 3 }] } },
    takeover_check: { json: { item: { ok: true } } },
  })[op];
  await page.reload();
  await page.click('[data-kind=tasks]');
  await expect(page.getByRole('button', { name: '重试', exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: '重新选择来源' }).click();
  await expect(page.locator('.st-root h3').filter({ hasText: runner.name })).toBeVisible();
  await expect(page.locator('.st-root [name=source]')).toHaveValue('allowed');
  assert.deepEqual(requests.map(r => [r.action, r.device_id]), [['status', build.device_id], ['ci.list', build.device_id]]);
  assert.deepEqual(commands.map(c => c.op), ['tasks', 'tasks', 'list']);
  await page.getByRole('button', { name: '预览变更' }).click();
  await expect(page.getByRole('button', { name: '确认接管' })).toBeEnabled();
  assert.deepEqual(commands.slice(3), [{ op: 'takeover_check', kind: 'ci', id: 'allowed', revision: 3,
    devices: [build.device_id], input: { id: runner.id } }]);
});

test('device tabs and service navigation keep the selected device on desktop and mobile', async t => {
  const { page, status, requests, responses, open } = await managedV2(t);
  status.readonly_lock = true;
  status.startup = { supported: true, enabled: true, recovery: true };
  responses['ci.list'] = { json: { result: { runners: [], external: [], jobs: [] } } };
  responses['pi.profiles'] = { json: { result: { profiles: [] } } };
  responses['pi.sessions'] = { json: { result: { sessions: [], total: 0 } } };
  await open();
  const tabs = page.getByRole('tab');
  await expect(tabs).toHaveText(['设备配置', '基本资料', '日志与更新']);
  await page.click('#tab-config');
  for (const [key, tab] of [['ArrowRight', 'profile'], ['ArrowRight', 'maintenance'], ['ArrowRight', 'config'], ['End', 'maintenance'], ['Home', 'config']]) {
    await page.keyboard.press(key);
    await expect(page.locator('#tab-' + tab)).toBeFocused();
    await expect(page.locator('#agent-' + tab)).toBeVisible();
  }
  const service = kind => page.locator('[data-kind=' + kind + ']');
  for (const kind of ['connector', 'ci', 'tools', 'files', 'terminal']) {
    await expect(service(kind)).toHaveAttribute('href', '#' + kind + '/' + build.device_id);
  }
  // Conversations follow the selected device; the model catalog is account-wide.
  await expect(service('chat')).toHaveAttribute('href', '#pi/' + build.device_id);
  await expect(service('pi')).toHaveAttribute('href', '#pi');
  await expect(page.locator('#config-form [value=developer]')).toBeDisabled();
  await expect(page.locator('#access-help')).toContainText('更新 Agent');
  await expect(page.locator('#copy-access')).toHaveCount(0);
  await capture(page, 'device-services');
  await page.click('#access-update');
  await expect(page.locator('#tab-maintenance')).toHaveAttribute('aria-selected', 'true');
  await expect(page.locator('#update-check')).toBeFocused();
  await capture(page, 'device-update');
  await checkWidths(page);
  await page.setViewportSize({ width: 1440, height: 980 });
  await page.click('#tab-config');
  assert.deepEqual(requests, [statusInput('status')]);
  await setDirectory(page, 'draft');
  await service('connector').click();
  await expect(page.locator('#agent-connector')).toBeVisible();
  await expect(page.locator('#agent-tabs')).toBeHidden();
  await expect(page.locator('#agent-config')).toBeHidden();
  await expect(service('connector')).toHaveAttribute('aria-current', 'page');
  await expect(page.locator('#agent-title')).toHaveText('连接器');
  await capture(page, 'connector-service');
  await page.goBack();
  await expect(page.locator('#agent-directory')).toBeVisible();
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
  await page.click('#config-revert');
  delete status.readonly_lock;
  status.terminal_approved = false;
  await page.click('#agent-refresh');
  await expect(page.locator('#config-form [value=developer]')).toBeEnabled();
  await expect(page.locator('#access-help')).toBeHidden();
  await expect(page.locator('#device-terminal')).toHaveText('本机未授权');
  await service('ci').click();
  await expect(page.locator('.st-root h1')).toHaveText(build.name + ' · CI 运行器');
  await expect(service('ci')).toHaveAttribute('aria-current', 'page');
  await expect(page.locator('#agent')).toBeHidden();
  await page.reload();
  await expect(page.locator('.st-root h1')).toHaveText(build.name + ' · CI 运行器');
  await page.goBack();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await checkWidths(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await capture(page, 'device-services-mobile');
  await service('chat').click();
  await expect(page.locator('.st-presence')).toContainText(build.name);
  await expect(service('chat')).toHaveAttribute('aria-current', 'page');
  await expect.poll(() => requests.some(r => r.action === 'pi.profiles')).toBe(true);
  assert.ok(requests.every(r => r.device_id === build.device_id));
  await service('overview').click();
  await expect(service('connector')).toHaveAttribute('href', '#connector');
  await expect(service('chat')).toHaveAttribute('href', '#chat');
  await expect(service('pi')).toHaveAttribute('href', '#pi');
  await expect(service('ci')).toHaveAttribute('href', '#ci');
  await page.click('#nav-more');
  await service('connector').click();
  await page.getByRole('button', { name: '状态与控制' }).first().click();
  await expect(page.locator('#agent-name')).toHaveText(studio.name);
  await expect(page.locator('#agent-connector')).toBeVisible();
  await expect(page.locator('#agent-tabs')).toBeHidden();
  await page.reload();
  await expect(page.locator('#agent-connector')).toBeVisible();
  await expect(page.locator('#agent-tabs')).toBeHidden();
  await page.click('#agent .close');
  await expect(page.locator('#control-page h1')).toHaveText('连接器');
});

test('legacy services share one device draft and a late Pi reply respects browser history', async t => {
  const { page, requests, responses } = await managed(t);
  await page.locator('.manage').nth(1).click();
  await setDirectory(page, 'in-progress');
  await page.click('[data-kind=connector]');
  await expect(page.locator('[data-kind=chat]')).toHaveAttribute('href', '#pi/' + build.device_id);
  await page.click('[data-kind=chat]');
  await expect(page.locator('#agent-pi')).toBeVisible();
  await expect(page.locator('#agent-tabs')).toBeHidden();
  let reply;
  responses['pi.chat'] = route => { reply = route; };
  await page.fill('#pi-text', 'first turn');
  await page.click('#pi-send');
  await expect.poll(() => Boolean(reply)).toBe(true);
  await page.goBack();
  await expect(page.locator('#agent-connector')).toBeVisible();
  await reply.fulfill({ json: { result: { text: 'arrived later' } } });
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await expect(page.locator('#agent-connector')).toBeVisible();
  await page.goBack();
  await expect(page.locator('#agent-directory')).toHaveValue('in-progress');
  await page.click('[data-kind=chat]');
  await expect(page.locator('.reply p')).toHaveText('arrived later');
  assert.deepEqual(requests.map(r => r.action), ['status', 'pi.chat']);
});

test('service navigation keeps profile saves and invalidates a pending configuration preview', async t => {
  const { page, responses, routes, requests, open } = await managedV2(t);
  await open();
  let save, preview;
  routes.control = (route, body) => { save = () => route.fulfill({ json: { item: { ...body.data, revision: 1 } } }); };
  await page.click('#tab-profile');
  await page.fill('#profile-form [name=name]', '工作站');
  await page.click('#profile-form button');
  await expect.poll(() => Boolean(save)).toBe(true);
  await page.click('[data-kind=connector]');
  await expect(page.locator('#agent-connector')).toBeVisible();
  await save();
  await expect(page.locator('#agent-name')).toHaveText('工作站');
  await expect(page.locator('[data-kind=ci]')).toHaveAttribute('title', /工作站/);
  await page.goBack();
  await expect(page.locator('#agent-profile')).toBeVisible();
  await page.click('#tab-config');
  responses['config.preview'] = route => { preview = route; };
  await setDirectory(page, 'pending');
  await page.click('#config-apply');
  await expect.poll(() => Boolean(preview)).toBe(true);
  await page.click('[data-kind=connector]');
  await expect(page.locator('#agent-connector')).toBeVisible();
  await preview.fulfill({ json: { result: { ok: true, revision: 8, mode: 'runtime_reload', restart_required: false } } });
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await expect(page.locator('#agent-confirm')).toBeHidden();
  await page.goBack();
  await expect(page.locator('#agent-directory')).toHaveValue('pending');
  await expect(page.locator('#config-apply')).toBeEnabled();
  assert.deepEqual(requests.map(r => r.action), ['status', 'config.preview']);
});

test('a preview belongs to its originating view before and after the device lock', async t => {
  const { page, responses, requests, open } = await managedV2(t);
  await open();
  await setDirectory(page, 'draft');
  await page.evaluate(() => {
    const locks = navigator.locks;
    const request = locks.request.bind(locks);
    locks.request = (...args) => new Promise(resolve => {
      window.allowPreview = () => { locks.request = request; resolve(request(...args)); };
    });
  });
  responses['config.preview'] = { json: { result: { ok: true, revision: 8, mode: 'runtime_reload', restart_required: false } } };
  await page.click('#config-apply');
  await page.click('[data-kind=connector]');
  await expect(page.locator('#agent-connector')).toBeVisible();
  await page.evaluate(() => window.allowPreview());
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await expect(page.locator('#agent-confirm')).toBeHidden();
  assert.deepEqual(requests, [statusInput('status')]);

  await page.goBack();
  let preview;
  responses['config.preview'] = route => { preview = route; };
  await page.click('#config-apply');
  await expect.poll(() => Boolean(preview)).toBe(true);
  await page.click('[data-kind=connector]');
  await expect(page.locator('#agent-connector')).toBeVisible();
  await preview.fulfill({ status: 409, json: { error: 'revision_conflict' } });
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await expect(page.locator('#agent-connector')).toBeVisible();
  await expect(page.locator('#agent-error')).toBeHidden();
  await page.goBack();
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
});

test('a recovered legacy reply survives an Agent upgrade and a visit to the CI studio', async t => {
  const { page, responses, status, lookups } = await managed(t);
  responses['pi.chat'] = { status: 409, json: { error: 'result_unknown' } };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await page.fill('#pi-text', 'recover me');
  await page.click('#pi-send');
  await expect(page.locator('#pending-state')).toContainText('结果未知');
  await page.click('#agent .close');
  status.capabilities = ['config.v2', 'ci.v2', 'pi.v2'];
  responses['ci.list'] = { json: { result: { runners: [], external: [], jobs: [] } } };
  let response;
  responses.lookup = route => { response = route; };
  await page.locator('.manage').nth(1).click();
  await page.click('#check-result');
  await expect.poll(() => Boolean(response)).toBe(true);
  await page.click('[data-kind=ci]');
  await expect(page.locator('.st-root h1')).toContainText(build.name);
  await response.fulfill({ json: { state: 'complete', result: { text: 'recovered after upgrade' } } });
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await page.goBack();
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await expect(page.locator('#recovered-reply')).toBeVisible();
  await expect(page.locator('#recovered-reply')).toHaveText('recovered after upgrade');
  await page.click('#dismiss-reply');
  await expect(page.locator('#recovered-reply')).toBeEmpty();
  assert.equal(lookups.length, 2);
});

test('current device drafts survive studio navigation and clear on device change', async t => {
  const { page, open, responses } = await managedV2(t);
  responses['ci.list'] = { json: { result: { runners: [], external: [], jobs: [] } } };
  await open();
  await setDirectory(page, 'draft');
  await page.click('[data-kind=ci]');
  await expect(page.locator('.st-root h1')).toContainText(build.name);
  await page.click('[data-kind=connector]');
  await expect(page.locator('#agent-connector')).toBeVisible();
  await expect(page.locator('#agent-refresh')).toBeEnabled();
  await page.goBack();
  await expect(page.locator('.st-root h1')).toContainText(build.name);
  await page.goBack();
  await expect(page.locator('#agent-directory')).toBeEnabled();
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
  await page.click('[data-kind=overview]');
  await page.locator('.manage').first().click();
  await expect(page.locator('#agent-name')).toHaveText(studio.name);
  await expect(page.locator('#agent-directory')).toHaveValue('.');
  await expect(page.locator('[data-kind=ci]')).toHaveAttribute('href', '#ci/' + studio.device_id);
});

test('switching services after a failed status read retries and keeps the recovery action', async t => {
  const { page, responses, requests } = await managed(t);
  responses.status = { status: 503, json: { error: 'agent_unavailable' } };
  await page.locator('.manage').nth(1).click();
  await expect(page.locator('#agent-migrate')).toBeVisible();
  await page.click('[data-kind=ci]');
  await expect(page.locator('#agent-title')).toHaveText('GitHub Actions');
  await expect(page.locator('#agent-migrate')).toBeVisible();
  await page.goBack();
  await expect(page.locator('#agent-title')).toHaveText('设备详情');
  await expect(page.locator('#agent-migrate')).toBeVisible();
  assert.deepEqual(requests.map(r => r.action), ['status', 'status', 'status']);
});

test('connector distinguishes a locked login keyring, failed consent storage and a port conflict', async t => {
  const { page, status, open } = await managedV2(t);
  status.connector = { enabled: true, state: 'error', error: 'keyring_unavailable' };
  await open();
  await page.click('[data-kind=connector]');
  await expect(page.locator('#connector-notice')).toContainText('连接器会自动重试');
  for (const [error, hint] of [
    ['authorization_storage_failed', '设备未能保存本次授权'],
    ['listen_failed', '端口是否已被占用'],
    ['unknown_error_from_device', '请运行诊断'],
  ]) {
    status.connector.error = error;
    await page.click('#agent-refresh');
    await expect(page.locator('#connector-notice')).toContainText(hint);
    await expect(page.locator('#copy-connector-config')).toBeHidden();
  }
});

test('an offline device with a saved report opens as offline and offers no workspace shortcuts', async t => {
  const { page, status, routes } = await managedV2(t);
  const report = { version: status.version, connector_state: 'ready', protocol: 'xmesh-agent-v2', reported_at: build.last_seen };
  assert.equal(!!laptop.online, false);
  routes.overview.json.devices = [studio, build, { ...laptop, report }];
  await page.click('#refresh');
  await page.locator('#devices .manage').last().click();
  await expect(page.locator('#agent')).toBeVisible();
  await expect(page.locator('#agent-state')).toHaveText('离线');
  await expect(page.locator('#agent-links')).toBeHidden();
});

test('control v2 metadata saves independently of config, respects conflicts and distinguishes missing heartbeats', async t => {
  const fx = await managedV2(t);
  const { page, status, commands, routes } = fx;
  const report = { version: status.version, connector_state: 'ready', protocol: 'xmesh-agent-v2', reported_at: build.last_seen };
  routes.overview.json.devices = [studio, { ...build, report }, { ...laptop, report: { ...report, connector_state: 'disabled' } }];
  await page.click('#refresh');
  const reports = page.locator('#devices .device-report');
  await expect(reports.first()).toHaveText('在线 · 尚未上报');
  await expect(reports.nth(1)).toContainText('xmesh-agent-v2 · 连接器已就绪');
  await expect(reports.last().locator('time')).toHaveAttribute('datetime', report.reported_at);
  await capture(page, 'control-overview');
  await fx.open();
  await setDirectory(page, 'draft');
  await page.click('#tab-profile');
  const data = { name: '上海构建机', alias: 'builder', group: '研发', tags: ['linux', '构建'], notes: '工作区每日同步' };
  await page.selectOption('#profile-form [name=group_choice]', 'custom');
  await page.click('#profile-form summary');
  for (const [key, value] of Object.entries(data)) await page.fill(`#profile-form [name=${key}]`, Array.isArray(value) ? 'linux, 构建，linux' : value);
  fx.control = body => ({ json: { item: { ...body.data, revision: body.revision + 1 } } });
  await page.click('#profile-form button');
  await expect(page.locator('#profile-revision')).toHaveText('资料版本 1');
  assert.deepEqual(commands, [{ op: 'metadata', id: build.device_id, revision: 0, data }]);
  await expect(page.locator('#agent-name')).toHaveText(data.name);
  await expect(page.locator('[data-kind=connector]')).toHaveAttribute('title', data.name + ' · 连接器');
  await expect(page.locator('#devices h3').nth(1)).toHaveText(data.name);
  await capture(page, 'control-profile');
  await page.fill('#profile-form textarea', '并发修改');
  await page.click('#agent-refresh');
  await expect(page.locator('#profile-form button')).toBeEnabled();
  fx.control = () => ({ status: 409, json: { error: 'revision_conflict' } });
  await page.click('#profile-form button');
  await expect(page.locator('#agent-error')).toContainText('资料已更新');
  assert.equal(commands.at(-1).revision, 1);
  await expect(page.locator('#profile-form textarea')).toHaveValue('并发修改');
  await expect(page.locator('#agent-directory')).toHaveValue('draft');
  await checkWidths(page);
  await page.click('#agent .close');
  routes.overview.json.devices[1].metadata = { ...data, revision: 8 };
  await page.click('#refresh');
  await fx.open();
  await page.click('#tab-profile');
  await expect(page.locator('#profile-revision')).toHaveText('资料版本 8');
  await expect(page.locator('#profile-form [name=tags]')).toHaveValue('linux，构建');
  fx.control = () => anonymous;
  await page.click('#profile-form button');
  await expect(page.locator('#console')).toBeHidden();
  await expect(page.locator('#profile-form textarea')).toHaveValue('');
  await expect(page.locator('#profile-id')).toBeEmpty();
});

test('control v2 signed update verifies restart and target, exports only diagnostic fields and scopes audit', async t => {
  const fx = await managedV2(t);
  const { page, status, responses, requests } = fx;
  status.connector = { state: 'ready', path: 'udp', quic_rtt_ms: 13, url: 'http://127.0.0.1:6333/mcp', authorization_url: 'private', error: 'private' };
  await fx.open();
  await page.click('#tab-maintenance');
  await expect(page.locator('#active-tools')).toContainText('fs.read');
  const download = page.waitForEvent('download');
  await page.click('#diagnostic-export');
  const report = JSON.parse(await readFile(await (await download).path(), 'utf8'));
  assert.deepEqual(report, { version: status.version, platform: 'linux', arch: 'amd64', revision: 7, access: 'readonly', retention_days: 30,
    tool_count: 3, connector: { state: 'ready', path: 'udp', quic_rtt_ms: 13 } });
  const release = { current: status.version, latest: 'v0.1.0-saas.10', restarting: false, verified: true };
  for (const invalid of [{ verified: false }, { current: 'v0.1.0-saas.2' }, { latest: 'v0.1.0-saas.0' }, { latest: 'v1.0.0' }]) {
    responses['update.check'] = { json: { result: { ...release, ...invalid } } };
    await page.click('#update-check');
    await expect(page.locator('#agent-error')).toContainText('签名');
    await expect(page.locator('#update-apply')).toBeDisabled();
  }
  responses['update.check'] = { json: { result: release } };
  await page.click('#update-check');
  await expect(page.locator('#update-apply')).toBeEnabled();
  assert.deepEqual(requests.at(-1), statusInput('update.check'));
  await capture(page, 'control-update');
  status.runners = [{ repo: 'team/demo', name: 'worker', status: 'busy' }];
  await page.click('#agent-refresh');
  await expect(page.locator('#update-note')).toContainText('CI');
  await expect(page.locator('#update-apply')).toBeDisabled();
  await expect(page.locator('#service-relaunch')).toBeDisabled();
  status.runners = [];
  await page.click('#agent-refresh');
  responses['update.apply'] = route => {
    status.started_at = '2026-02-01T00:00:00Z';
    status.version = release.latest;
    return route.fulfill({ json: { result: { ...release, restarting: true } } });
  };
  await page.click('#update-apply');
  await expect(page.locator('#confirm-text')).toContainText(release.latest);
  await page.click('#agent-continue');
  await expect(page.locator('#agent-feedback')).toContainText(`已确认版本 ${release.latest}`);
  await expect(page.locator('#update-current')).toHaveText(release.latest);
  assert.deepEqual(requests.slice(-2), [statusInput('update.apply'), statusInput('status')]);
  fx.control = () => ({ json: { items: [build, studio].map((d, i) => ({ id: `event-${i}`, device_id: d.device_id,
    action: 'update.apply', state: 'complete', updated_at: d.last_seen })) } });
  await page.click('#device-audit');
  await expect(page.locator('.event-row')).toHaveCount(1);
  await expect(page.locator('.event-row')).toContainText('已完成');
  await expect(page.locator('.event-row')).toContainText(build.name);
  await checkWidths(page);
});

test('the owner switches workspace access in both directions without changing terminal consent', async t => {
  const { page, open, status, requests, responses } = await managedV2(t);
  status.terminal_approved = false;
  await open();
  await expect(page.locator('#config-form [value=readonly]')).toBeChecked();
  await expect(page.locator('#access-help')).toBeHidden();
  for (const access of ['developer', 'readonly']) {
    const input = { ...status.config, access };
    const plan = { ok: true, revision: input.revision + 1, mode: 'runtime_reload', restart_required: false };
    responses['config.preview'] = { json: { result: plan } };
    responses['config.apply'] = route => {
      status.config = { ...input, revision: plan.revision };
      return route.fulfill({ json: { result: plan } });
    };
    const radio = page.locator('#config-form [value=' + access + ']');
    await radio.check();
    await page.click('#config-apply');
    await expect(page.locator('#agent-continue')).toBeVisible();
    assert.deepEqual(requests.at(-1), statusInput('config.preview', input));
    await page.click('#agent-continue');
    await expect(page.locator('#agent-feedback')).toContainText('已确认生效配置版本 ' + plan.revision);
    assert.deepEqual(requests.at(-2), statusInput('config.apply', input));
    assert.deepEqual(requests.at(-1), statusInput('status'));
    await expect(radio).toBeChecked();
    await expect(page.locator('#config-apply')).toBeDisabled();
    await expect(page.locator('#device-terminal')).toHaveText('本机未授权');
  }
});

test('control v2 full config preview, staged reboot, rollback and kernel reload use distinct receipts', async t => {
  const { page, open, status, requests, responses } = await managedV2(t);
  status.readonly_lock = true;
  await open();
  await expect(page.locator('#config-form [value=developer]')).toBeDisabled();
  await expect(page.locator('#device-root')).toHaveText(status.workspace);
  await page.click('#config-form .advanced > summary');
  await page.getByText('网络与连接器 · 需要重启', { exact: true }).click();
  await expect(page.locator('#config-form').locator(manualFields)).toHaveCount(0);
  await page.selectOption('#config-form [name=stun_choice]', 'custom');
  await page.fill('#config-form [name=stun]', '127.0.0.1:3333');
  await page.click('#config-apply');
  await expect(page.locator('#agent-error')).toContainText('STUN');
  assert.equal(requests.length, 1);
  await page.getByText('允许使用的工具 · 需要重载', { exact: true }).click();
  await page.getByText('目录与调用限额 · 需要重载', { exact: true }).click();
  await page.getByText('弱网与超时 · 需要重载', { exact: true }).click();
  await expect(page.locator('#config-form').locator(manualFields)).toHaveCount(1);
  const settings = { log_level: 'warn', ci_drain_seconds: 42, default_cwd: 'src', max_file_size: '64MiB', max_call_duration: '30s', calls_per_hour: 200, max_concurrent: 3,
    route: 'relay', stun: 'off', connector_port: 8811, disable_udp: true, max_rtt_ms: 500, max_jitter_ms: 125, max_loss_pct: 3,
    backoff_ms: 10000, max_backoff_ms: 90000, signal_timeout_ms: 3000, direct_timeout_ms: 2000, relay_timeout_ms: 5000, stall_timeout_ms: 4500 };
  for (const [key, value] of Object.entries(settings)) {
    const field = page.locator(`#config-form [name=${key}]`);
    if (['route', 'disable_udp', 'log_level'].includes(key)) await field.selectOption(String(value));
    else {
      const choices = page.locator(`#config-form [name=${key}_choice]`);
      if (await choices.locator(`option[value="${value}"]`).count()) await choices.selectOption(String(value));
      else {
        await choices.selectOption('custom');
        await field.fill(String(value));
      }
    }
  }
  await page.uncheck('#config-form [value="fs.download"]');
  const input = { ...status.config, ...settings, disabled_tools: ['fs.download'] };
  const plan = { ok: true, revision: 8, mode: 'process_restart', restart_required: true };
  responses['config.preview'] = { json: { result: plan } };
  responses['config.apply'] = route => {
    status.pending_config = { ...input, revision: 8 };
    return route.fulfill({ json: { result: plan } });
  };
  await page.click('#config-apply');
  await expect(page.locator('#confirm-text')).toContainText('需单独重启进程');
  assert.deepEqual(requests.at(-1), statusInput('config.preview', input));
  await page.click('#agent-continue');
  await expect(page.locator('#agent-feedback')).toContainText('已暂存版本 8');
  assert.deepEqual(requests.at(-2), statusInput('config.apply', input));
  await expect(page.locator('#agent-revision')).toHaveText('版本 7');
  await expect(page.locator('#update-apply')).toBeDisabled();
  responses['config.rollback'] = route => {
    status.pending_config = null;
    return route.fulfill({ json: { result: { ok: true, revision: 7, mode: 'unchanged' } } });
  };
  await page.click('#device-rollback');
  await page.click('#agent-continue');
  await expect(page.locator('#staged-changes')).toBeHidden();
  assert.deepEqual(requests.at(-2), statusInput('config.rollback', { revision: 7 }));
  status.pending_config = { ...input, revision: 8 };
  await page.click('#agent-refresh');
  await expect(page.locator('#staged-changes')).toBeVisible();
  responses['service.relaunch'] = route => {
    status.started_at = '2026-03-10T00:00:00Z';
    status.config = status.pending_config;
    status.pending_config = null;
    return route.fulfill({ json: { result: { ok: true, restarting: true } } });
  };
  await page.click('#service-relaunch');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-feedback')).toContainText('已确认配置版本 8');
  assert.deepEqual(requests.at(-2), statusInput('service.relaunch'));
  await page.click('#agent-restart');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-feedback')).toHaveText('内核已重载');
  assert.deepEqual(requests.at(-2), statusInput('service.reload'));
  await page.evaluate(() => window.scrollTo(0, 0));
  await capture(page, 'control-device');
  if (process.env.XMESH_PORTAL_SCREENSHOTS) await page.screenshot({ path: `${process.env.XMESH_PORTAL_SCREENSHOTS}/control-configuration.png`, fullPage: true });
  await checkWidths(page);
});

test('managed startup toggles next login and refreshes the read-only certificate fingerprint', async t => {
  const { page, open, status, responses } = await managedV2(t);
  status.certificate_fingerprint = 'test-fingerprint';
  status.startup = { supported: true, enabled: false, recovery: true };
  responses['service.startup'] = route => {
    assert.deepEqual(route.request().postDataJSON().input, { enabled: true });
    status.startup.enabled = true;
    return route.fulfill({ json: { result: status.startup } });
  };
  await open();
  await expect(page.locator('#service-startup')).toBeHidden();
  await page.click('#device-settings summary');
  await expect(page.locator('#device-fingerprint')).toHaveText(status.certificate_fingerprint);
  await page.click('#service-startup');
  await page.click('#agent-continue');
  await expect(page.locator('#service-startup')).toHaveText('关闭登录自启');
});

test('device filters combine searchable metadata with online state and compact navigation', async t => {
  const devices = [{ ...studio, metadata: { group: '设计', tags: ['Mobile'] } }, build, laptop];
  const { page } = await fixture(t, { overview: { json: { ...overview, devices } } });
  await page.goto(origin);
  const rows = page.locator('#devices li:visible');
  await expect(rows).toHaveCount(devices.length);
  await page.fill('#device-search', 'mobile');
  await expect(rows).toHaveCount(1);
  await expect(rows.locator('h3')).toHaveText(studio.name);
  await page.selectOption('#device-status', 'offline');
  await expect(page.locator('#device-unmatched')).toBeVisible();
  await page.fill('#device-search', '');
  await expect(rows.locator('h3')).toHaveText(laptop.name);
  await expect(rows.locator('[data-work=tools]')).toBeDisabled();
  await page.selectOption('#device-status', 'online');
  await expect(rows).toHaveCount(2);
  await expect(rows.first().locator('[data-work=files]')).toBeEnabled();
  await checkWidths(page);
  await page.click('#nav-more');
  await expect(page.getByRole('link', { name: '操作审计' })).toBeVisible();
  await page.click('#nav-services [data-kind=connector]');
  await expect(page.locator('#nav-more')).toHaveAttribute('aria-expanded', 'false');
  await expect(page.locator('#control-page')).toBeVisible();
  await page.click('#console-nav [data-kind=overview]');
  await expect(rows).toHaveCount(2);
});

test('new accounts can go directly from any workspace section to local setup', async t => {
  const { page } = await fixture(t, { overview: { json: { ...overview, devices: [] } } });
  await page.goto(origin + '/#files');
  for (const section of ['files', 'tools', 'terminal']) {
    await page.click('#console-nav [data-kind="' + section + '"]');
    await expect(page.locator('#workspace-page h3')).toHaveText('先连接一台设备');
    await checkWidths(page);
  }
  await page.locator('#workspace-page').getByRole('button', { name: '命令启动' }).click();
  await expect(page.locator('#connect')).toBeVisible();
  await expect(page.locator('#launch-command')).toContainText('xmesh-saas connect');
});

test('the first-run guide follows devices and requests, opens each step and stays hidden once dismissed', async t => {
  let current = { ...overview, devices: [], usage: { ...usage, requests: 0 } };
  const { page } = await fixture(t, { overview: route => route.fulfill({ json: current }) });
  await page.goto(origin);
  const guide = page.locator('#quickstart');
  await expect(guide).toBeVisible();
  await expect(page.locator('#quick-progress')).toHaveText('已完成 0 / 3 步');
  await expect(guide.locator('[aria-current=step]')).toHaveAttribute('id', 'quick-device');
  await checkWidths(page);
  await page.click('#first-launch');
  await expect(page.locator('#launch-command')).toContainText('xmesh-saas connect');
  await page.locator('#connect .close').first().click();
  await page.click('#quick-launch');
  await expect(page.locator('#connect')).toBeVisible();
  await page.locator('#connect .close').first().click();

  current = { ...current, devices: [device] };
  await page.click('#refresh');
  await expect(page.locator('#quick-progress')).toHaveText('已完成 1 / 3 步');
  await expect(page.locator('#quick-device')).toHaveClass('done');
  await expect(page.locator('#quick-launch')).toBeHidden();
  await expect(guide.locator('[aria-current=step]')).toHaveAttribute('id', 'quick-address');
  await page.click('#quick-copy');
  assert.equal(await page.evaluate(() => window.copied), mcp);
  await page.click('#quick-guide');
  await expect(page.locator('#oauth')).toBeVisible();
  await page.locator('#oauth .close').click();
  await checkWidths(page);

  await page.click('#quick-dismiss');
  await expect(guide).toBeHidden();
  await page.reload();
  await expect(page.locator('#devices li')).toHaveCount(1);
  await expect(guide).toBeHidden();

  await page.evaluate(() => localStorage.clear());
  current = { ...current, usage: { ...usage, requests: 1 } };
  await page.reload();
  await expect(page.locator('#devices li')).toHaveCount(1);
  await expect(guide).toBeHidden();
});

test('the overview and navigation warn about CI projects missing a device until they recover', async t => {
  let current = { ...overview, ci_alerts: 2 };
  const { page } = await fixture(t, { overview: route => route.fulfill({ json: current }) });
  await page.goto(origin);
  const warning = page.locator('#ci-alert');
  await expect(warning).toContainText('2 个项目的 CI 运行器缺台或异常');
  await expect(warning).toHaveAttribute('href', '#ci');
  await expect(page.locator('#console-nav [data-kind="ci"]')).toHaveAttribute('data-alerts', '2');
  await checkWidths(page);

  current = { ...current, ci_alerts: 0 };
  await page.click('#refresh');
  await expect(warning).toBeHidden();
  await expect(page.locator('#console-nav [data-kind="ci"]')).not.toHaveAttribute('data-alerts');
});

async function updatePage(t) {
  const latest = 'v0.1.0-saas.10';
  const managed = (d, version) => ({ ...d, report: { version, reported_at: d.last_seen, protocol: 'xmesh-agent-v2', connector_state: 'ready' } });
  const devices = [managed(studio, 'v0.1.0-saas.9'), managed(build, 'v0.1.0-saas.2'), managed(device, latest), laptop];
  const data = { ...overview, devices, agent_release: latest, agent_updates: [], usage: { ...usage, device_limit: 8 } };
  const commands = [];
  const { page, routes } = await fixture(t, {
    overview: { json: data },
    control: (route, body) => {
      if (body.op === 'deploy') {
        commands.push(body);
        data.agent_updates = body.devices.map((device_id, i) => ({ id: 'c'.repeat(31) + i, device_id, ref: 'b'.repeat(32),
          name: latest, action: 'update.apply', kind: 'update', state: 'queued', phase: 'waiting', updated_at: '2026-01-18T04:00:00Z' }));
      } else if (body.op === 'retry') {
        commands.push(body);
        Object.assign(data.agent_updates[0], { state: 'queued', phase: 'waiting', error: '' });
      } else assert.ok(['updates', 'tasks'].includes(body.op));
      return route.fulfill({ json: { items: data.agent_updates, release: latest } });
    },
  });
  await page.goto(origin);
  await expect(page.locator('#updates')).toBeVisible();
  return { page, commands, data, routes };
}

test('Agent updates select, preview and queue only approved devices on desktop and mobile', async t => {
  const { page, commands, data } = await updatePage(t);
  const rows = page.locator('#devices > li');
  await expect(rows.nth(2).locator('.update-action')).toBeHidden();
  await expect(rows.nth(2).locator('.update-phase')).toHaveText('已是最新');
  await expect(page.locator('#update-summary')).toContainText('2 台可更新');
  await page.setViewportSize({ width: 1500, height: 1020 });
  await page.locator('#updates').scrollIntoViewIfNeeded();
  await capture(page, 'updates-list');
  await rows.first().locator('.update-select').check();
  await rows.nth(1).locator('.update-select').check();
  await expect(page.locator('#updates-batch')).toContainText('更新所选（2）');
  await page.click('#updates-batch');
  await expect(page.locator('#update-plan li')).toHaveCount(2);
  await expect(page.locator('#defer-offline')).toBeHidden();
  await page.keyboard.press('Escape');
  assert.equal(commands.length, 0);
  await page.click('#updates-clear');
  await page.click('#updates-batch');
  await expect(page.locator('#update-plan li')).toHaveCount(3);
  await expect(page.locator('#include-offline')).not.toBeChecked();
  await expect(page.locator('#update-submit')).toContainText('2 台');
  await page.check('#include-offline');
  await expect(page.locator('#update-submit')).toContainText('3 台');
  await capture(page, 'updates-confirm');
  await checkWidths(page);
  await page.setViewportSize({ width: 390, height: 840 });
  await capture(page, 'updates-mobile');
  await page.click('#update-submit');
  await expect(page.locator('#update-confirm')).toBeHidden();
  assert.equal(commands.length, 1);
  const [cmd] = commands;
  assert.equal(cmd.kind, 'update');
  assert.equal(cmd.id, data.agent_release);
  assert.match(cmd.request_id, /^[a-f0-9]{32}$/);
  assert.deepEqual(cmd.devices, [studio.device_id, build.device_id, laptop.device_id]);
  assert.equal(cmd.input.include_offline, true);
  Object.assign(data.agent_updates[0], { state: 'running', phase: 'downloading', percent: 47 });
  Object.assign(data.agent_updates[1], { state: 'queued', phase: 'ci_busy' });
  await expect(rows.first().locator('progress')).toHaveAttribute('value', '47');
  await expect(rows.nth(1).locator('.update-phase')).toHaveText('等待 CI 完成');
  await checkWidths(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.locator('#updates').evaluate(el => el.scrollIntoView());
  await capture(page, 'updates-mobile-progress');
  await rows.first().locator('.update-action').click();
  await expect(page.locator('.event-row')).toHaveCount(3);
  await expect(page.locator('.event-row progress')).toHaveAttribute('value', '47');
  await checkWidths(page);
});

test('Agent updates single and selected jobs persist and display verified rollback with scoped retry', async t => {
  const { page, commands, data } = await updatePage(t);
  const row = page.locator('#devices > li').first();
  await row.locator('.update-action').click();
  await expect(page.locator('#update-plan li')).toHaveCount(1);
  await page.click('#update-submit');
  await expect(page.locator('#update-confirm')).toBeHidden();
  assert.deepEqual(commands[0].devices, [studio.device_id]);
  assert.equal(commands[0].input.include_offline, false);
  Object.assign(data.agent_updates[0], { state: 'unknown', phase: 'reconnecting' });
  await page.reload();
  await expect(row.locator('.update-phase')).toHaveText('等待重启并核对版本');
  Object.assign(data.agent_updates[0], { state: 'failed', phase: 'rolled_back', error: 'update_rolled_back' });
  await expect(row.locator('.update-phase')).toHaveText('已回滚');
  await expect(row.locator('.update-detail')).toContainText('已恢复原版本');
  await row.locator('.update-action').click();
  await page.click('#update-submit');
  await expect(page.locator('#update-confirm')).toBeHidden();
  assert.equal(commands[1].op, 'retry');
  assert.equal(commands[1].id, data.agent_updates[0].id);
  Object.assign(data.agent_updates[0], { state: 'succeeded', phase: 'completed' });
  data.devices[0].report.version = data.agent_release;
  await expect(row.locator('.update-phase')).toHaveText('更新成功');
  await expect(row.locator('.update-action')).toBeHidden();
  await page.locator('#devices > li').nth(1).locator('.update-select').check();
  await page.click('#updates-batch');
  await page.click('#update-submit');
  await expect(page.locator('#update-confirm')).toBeHidden();
  assert.deepEqual(commands[2].devices, [build.device_id]);
});

test('Agent updates keep management usable while the tool connection catches up', async t => {
  const { page, commands, data } = await updatePage(t);
  const row = page.locator('#devices > li').first();
  await row.locator('.update-action').click();
  await page.click('#update-submit');
  await expect(page.locator('#update-confirm')).toBeHidden();
  data.devices[0].online = false;
  data.devices[0].report.version = data.agent_release;
  Object.assign(data.agent_updates[0], { state: 'succeeded', phase: 'completed' });
  await expect(row.locator('.update-phase')).toHaveText('更新成功');
  await expect(row.locator('.status')).toHaveText('工作台连接中');
  await expect(row.locator('.manage')).toBeEnabled();
  await expect(row.locator('[data-work="files"]')).toBeDisabled();
  await page.locator('#devices > li').nth(1).locator('.update-select').check();
  data.devices[0].online = true;
  await expect(row.locator('.status')).toHaveText('在线', { timeout: 8000 });
  await expect(row.locator('[data-work="files"]')).toBeEnabled();
  await expect(page.locator('#updates-batch')).toHaveText('更新所选（1）');
  assert.equal(commands.length, 1);
});

test('Agent updates refresh a late heartbeat without losing a pending update confirmation', async t => {
  const { page, data, commands } = await updatePage(t);
  const first = page.locator('#devices > li').first();
  const second = page.locator('#devices > li').nth(1);
  const report = data.devices[0].report;
  data.devices[0].last_agent_version = report.version;
  delete data.devices[0].report;
  await page.reload();
  await expect(first.locator('.update-action')).toBeHidden();
  await expect(page.locator('#update-summary')).toContainText('1 台等待上报');
  await second.locator('.update-action').click();
  data.devices[0].report = report;
  await page.waitForTimeout(2100);
  await expect(page.locator('#update-confirm')).toBeVisible();
  await page.click('#update-cancel');
  await expect(first.locator('.update-action')).toHaveText('立即更新', { timeout: 8000 });
  assert.equal(commands.length, 0);
});

test('an authenticated Agent can open device settings before its workspace connects', async t => {
  const { page, routes, status, requests } = await managed(t);
  routes.overview.json.devices = [{ ...build, online: false, report: {
    reported_at: build.last_seen, version: status.version, protocol: 'xmesh-agent-v2',
  } }];
  await page.click('#refresh');
  const row = page.locator('#devices > li');
  await expect(row).toHaveCount(1);
  await expect(row.locator('[data-work="tools"]')).toBeDisabled();
  await row.locator('.manage').click();
  await expect(page.locator('#agent-version')).toHaveText(status.version);
  assert.deepEqual(requests, [statusInput('status')]);
});
