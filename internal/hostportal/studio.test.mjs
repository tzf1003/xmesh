// Run with node --test internal/hostportal/studio.test.mjs and the UI Playwright installation.
import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { readFile } from 'node:fs/promises';
import { gunzipSync } from 'node:zlib';
import { createRequire } from 'node:module';
import { createHash } from 'node:crypto';
import { crc32 } from 'node:zlib';

const { chromium, expect } = createRequire(new URL('../../ui/package.json', import.meta.url))('@playwright/test');
let browser;
before(async () => {
  browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH });
});
after(async () => browser?.close());
const pi = { id: 'profile', name: '工作模型', revision: 3, provider: 'openai', protocol: 'openai-completions',
  models: ['alpha', 'beta'], default_model: 'alpha', base_url: 'https://models.invalid/v1', has_secret: true };
const ci = { id: 'source', name: '工作来源', revision: 4, provider: 'github', auth_type: 'pat', base_url: 'https://github.com', repo: 'owner/project', has_secret: true };
const runner = { id: 'runner', name: 'build', provider: ci.provider, base_url: ci.base_url, scope: 'repo', target: ci.repo,
  mode: 'host', managed: true, account: 'builder', status: 'idle', concurrency: 1, labels: ['macos'] };
const session = { id: 'old', title: '原会话', profile_id: pi.id, model: 'alpha' };
const origin = 'https://console.invalid';
const shell = (await readFile(new URL('./static/index.html', import.meta.url), 'utf8'))
  .replace('/portal/portal.js', '/portal/boot.js');
const boot = agentVersion => `
  import { setupControl } from './control.js';
  document.getElementById('startup').hidden = true;
  document.getElementById('console').hidden = false;
  document.getElementById('avatar').textContent = '测';
  document.getElementById('account-email').textContent = '隔离测试 · 模拟设备';
  const devices = [{ device_id: 'a', name: '甲设备', online: true, last_agent_version: ${JSON.stringify(agentVersion)} },
    { device_id: 'b', name: '乙设备', online: false }];
  const control = setupControl({
    api: async (path, body, opts) => {
      const res = await fetch('/v1/' + path, body === undefined ? { signal: opts.signal } : { method: 'POST', body: JSON.stringify(body), signal: opts.signal });
      const data = await res.json();
      if (!res.ok) throw { code: data.error, status: res.status };
      return data;
    }, agent: { close() {}, needsPanel() { return false; }, suspend() {} }, toast() {}, signOut() {}, message: () => '请求失败', renderTime: String
  });
  await import('./studio.js');
  window.connect = online => { devices[1].online = online; control.update(devices); };
  window.reportVersion = version => { devices[0].report = { version }; control.update(devices); };
  control.update(devices);
`;
async function setup(t, route, overrides = {}, agentVersion) {
  const page = await browser.newPage({ serviceWorkers: 'block', locale: 'zh-CN', timezoneId: 'Asia/Shanghai' });
  const calls = [], errors = [];
  page.setDefaultTimeout(8000);
  page.on('pageerror', e => errors.push(e.message));
  page.on('console', msg => { if (msg.type() === 'error' && !msg.text().includes('Failed to load resource')) errors.push(msg.text()); });
  t.after(async () => {
    await page.close();
    assert.deepEqual(errors, []);
  });
  await page.route('**/*', async r => {
    const req = r.request();
    const { pathname, origin: host } = new URL(req.url());
    if (host !== origin) { errors.push('unexpected host'); return r.abort(); }
    if (pathname === '/') return r.fulfill({ contentType: 'text/html', headers: { 'Content-Security-Policy': "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' blob:" },
      body: shell });
    if (pathname === '/portal/boot.js') return r.fulfill({ contentType: 'text/javascript', body: boot(agentVersion) });
    if (/^\/portal\/(?:studio|portal|control|updates|launch|config|agent|mark|mesh|icons|workspace|kit|files|tools|terminal|charts|dashboard|history|monitor|transcript|attach|pdfread|devicefiles|socket)\.(?:js|css|svg)$/.test(pathname)) return r.fulfill({
      body: await readFile(new URL(`./static/${pathname.slice(8)}`, import.meta.url)),
      contentType: pathname.endsWith('svg') ? 'image/svg+xml' : pathname.endsWith('js') ? 'text/javascript' : 'text/css' });
    if (pathname.startsWith('/portal/pdf/')) return r.fulfill({
      headers: { 'Content-Encoding': 'identity' },
      contentType: pathname.endsWith('bin') ? 'application/octet-stream' : 'text/javascript',
      body: gunzipSync(await readFile(new URL(`./static/${pathname.slice(8)}.gz`, import.meta.url))) });
    // The CI page also lists recorded runs below the runners.
    if (pathname === '/v1/ci/runs' && req.method() === 'GET') return r.fulfill({ json: { range: '14d', items: [], hours: [],
      summary: { ok: 0, failed: 0, cancelled: 0, running: 0, total: 0, avg_ms: 0, previous_avg_ms: 0 } } });
    if (!['/v1/control', '/v1/agent', '/v1/pi/chat', '/v1/pi/watch', '/v1/pi/attach'].includes(pathname) || req.method() !== 'POST') {
      errors.push('unexpected request'); return r.abort();
    }
    const body = req.postDataJSON();
    calls.push(body);
    if (body.op === 'takeover_check' && pathname !== '/v1/control') errors.push('unexpected preflight route');
    if (pathname !== '/v1/pi/attach' && (body.action && body.action !== 'pi.watch' || ['deploy', 'revoke'].includes(body.op)) && (!/^[a-f0-9]{32}$/.test(body.request_id) || req.headers().origin !== origin)) errors.push('invalid agent request');
    const key = body.action || body.op;
    if (overrides[key]) return overrides[key](r, body);
    if (pathname === '/v1/control') {
      if (key === 'list') return r.fulfill({ json: { items: body.kind === 'pi' ? [pi] : [ci] } });
      if (key === 'save') {
        const { secret, ...data } = body.data;
        return r.fulfill({ json: { item: { ...data, id: 'saved', revision: 1, has_secret: true } } });
      }
      return r.fulfill({ json: { items: [] } });
    }
    const branch = body.input?.session_id === 'old' && body.input.model === 'beta';
    if (pathname === '/v1/pi/chat') return r.fulfill({ contentType: 'application/x-ndjson',
      body: [{ delta: '**回复**\n```js\nconst n = 1;\n```\n<img src=x>' }, { result: { session_id: branch ? 'new' : body.input.session_id || 'created', session: branch ? { ...session, id: 'new', model: 'beta', parent_id: 'old', title: '新的问题' } : undefined } }].map(x => JSON.stringify(x)).join('\n') });
    const result = {
      'pi.profiles': { profiles: [pi] }, 'pi.sessions': { sessions: [session], total: 1 },
      'pi.discover': { models: ['gamma'] }, 'pi.history': { messages: [{ role: 'user', text: '原问题' }, { role: 'assistant', text: '原回复' }], next_before: body.input.before ? 0 : 1 },
      'ci.list': { runners: [runner], external: [], jobs: [] }, 'ci.discover': { external: [{ ...runner, id: 'existing', managed: false }] },
      'ci.jobs': { jobs: [{ id: 'job', duration_ms: 1250, log_url: 'https://ci.invalid/log', status: 'success' }] },
    }[key] || { ok: true };
    return r.fulfill({ json: { result } });
  });
  await page.goto(`${origin}/#${route}`);
  // The fixture imports Studio asynchronously before exposing its device hooks.
  await page.waitForFunction(() => typeof window.reportVersion === 'function');
  const click = name => page.getByRole('button', { name, exact: true }).click();
  const field = name => page.locator(`.st-root [name="${name}"]`);
  const call = async key => {
    await expect.poll(() => calls.some(c => (c.action || c.op) === key)).toBeTruthy();
    return calls.findLast(c => (c.action || c.op) === key);
  };
  const mobile = async () => {
    await page.setViewportSize({ width: 360, height: 740 });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  };
  return { page, click, field, call, calls, mobile };
}

const manualFields = page => page.locator('.st-root').locator('input:visible:not([type=checkbox]):not([type=radio]), textarea:visible');

test('Pi uses model choices and a generated name, and isolates drafts between providers', async t => {
  const { page, click, field, call, calls, mobile } = await setup(t, 'pi');
  await click('新建模型配置');
  await expect(manualFields(page)).toHaveCount(1);
  await expect(field('secret')).toBeVisible();
  await click('保存');
  await expect(page.getByRole('alert')).toContainText('至少选择一个模型');
  const mini = page.getByLabel('gpt-5.4-mini', { exact: true });
  const other = page.getByLabel('gpt-5.4', { exact: true });
  await other.check();
  await expect(field('default_model')).toBeHidden();
  await expect(other).toBeFocused();
  await mini.check();
  await expect(field('default_model')).toBeVisible();
  await field('default_model').selectOption('gpt-5.4-mini');
  await field('secret').fill('temporary');
  await field('provider').selectOption('local');
  await expect(manualFields(page)).toHaveCount(0);
  await expect(field('secret')).toHaveValue('');
  await expect(field('models')).toHaveValue('');
  await field('provider').selectOption('openai');
  await expect(mini).toBeChecked();
  await expect(other).toBeChecked();
  await expect(field('default_model')).toHaveValue('gpt-5.4-mini');
  await expect(field('secret')).toHaveValue('');
  await field('secret').fill('fixture');
  await mobile();
  await click('保存');
  assert.deepEqual((await call('save')).data, { name: 'OpenAI · gpt-5.4-mini', provider: 'openai', base_url: 'https://api.openai.com/v1',
    protocol: 'openai-completions', models: ['gpt-5.4', 'gpt-5.4-mini'], default_model: 'gpt-5.4-mini', secret: 'fixture' });
  assert.ok(!calls.some(c => c.op === 'deploy'));
});

test('Pi preserves custom endpoints, aliases and nested options when editing a saved model', async t => {
  const extra = { protocol: 'openai-responses', model_names: { beta: '备用' }, temperature: 0, context_window: 8192, stream: false, concurrency: 3 };
  const { page, click, field, call } = await setup(t, 'pi', {
    list: r => r.fulfill({ json: { items: [{ ...pi, ...extra }] } }),
  });
  await click('编辑');
  await expect(manualFields(page)).toHaveCount(0);
  const beta = page.getByRole('checkbox', { name: 'beta' });
  await beta.uncheck();
  await beta.check();
  await field('provider').selectOption('google');
  await field('secret').fill('another-service');
  await field('provider').selectOption(pi.provider);
  await expect(field('secret')).toHaveValue('');
  await expect(field('base_url')).toHaveValue(pi.base_url);
  await expect(field('protocol')).toHaveValue(extra.protocol);
  await page.getByText('自定义模型 ID').click();
  await field('models').fill('alpha\nbeta\ncustom/chat:2');
  await field('default_model').selectOption('custom/chat:2');
  await click('保存');
  assert.deepEqual((await call('save')).data, { ...extra, provider: pi.provider, name: pi.name, base_url: pi.base_url,
    models: ['alpha', 'beta', 'custom/chat:2'], default_model: 'custom/chat:2' });
});

test('Pi custom gateways expose required fields and reveal invalid nested settings on save', async t => {
  const { page, click, field, call, calls } = await setup(t, 'pi');
  await click('新建模型配置');
  await field('provider').selectOption('custom');
  await field('provider').focus();
  await page.keyboard.press('Tab');
  await expect(field('base_url')).toBeFocused();
  await field('base_url').fill('https://first.invalid/v1');
  await page.keyboard.press('Tab');
  await expect(field('secret')).toBeFocused();
  await field('secret').fill('temporary');
  await field('base_url').fill('https://gateway.invalid/v1');
  await expect(field('secret')).toHaveValue('');
  await field('models').fill('chat');
  const more = page.locator('.st-root').getByText(/^高级选项/);
  await more.click();
  await page.getByText('显示名称、推理参数与请求策略').click();
  await field('context_window_choice').selectOption('custom');
  await field('context_window').fill('100');
  await more.click();
  await click('保存');
  await expect(field('context_window')).toBeFocused();
  await expect(page.getByRole('alert')).toContainText('上下文长度');
  assert.ok(!calls.some(c => c.op === 'save'));
  await field('context_window').fill('8192');
  await field('concurrency').selectOption('4');
  await click('保存');
  const { data } = await call('save');
  assert.equal(data.concurrency, 4);
  assert.equal(data.default_model, 'chat');
  assert.equal(data.base_url, 'https://gateway.invalid/v1');
});

test('Pi edits preserve the credential and reject credential redirection', async t => {
  const { page, click, field, call, calls } = await setup(t, 'pi');
  await click('编辑');
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await expect(field('secret')).toHaveAttribute('type', 'password');
  await field('base_url').fill('https://other.invalid');
  await click('保存');
  await expect(page.getByRole('alert')).toContainText('重新输入');
  assert.ok(!calls.some(c => c.op === 'save'));
  await field('base_url').fill(pi.base_url);
  await page.getByText('显示名称、推理参数与请求策略').click();
  await field('temperature_choice').selectOption('0');
  await field('model_names').fill('beta=备用');
  await field('stream').selectOption('false');
  await field('default_model').selectOption('beta');
  await click('保存');
  const saved = await call('save');
  assert.equal(saved.revision, 3);
  assert.equal(saved.data.default_model, 'beta');
  assert.equal(saved.data.temperature, 0);
  assert.equal(saved.data.stream, false);
  assert.deepEqual(saved.data.model_names, { beta: '备用' });
  assert.ok(!Object.hasOwn(saved.data, 'secret'));
});

test('Pi subset deployment previews online and offline devices', async t => {
  const { page, click, field, call, calls, mobile } = await setup(t, 'pi');
  await click('下发');
  await page.getByLabel('全选').check();
  await page.getByRole('checkbox', { name: 'alpha' }).uncheck();
  await expect(field('default_model')).toHaveValue('beta');
  await click('预览变更');
  assert.ok(!calls.some(c => c.op === 'deploy'));
  await mobile();
  await click('确认下发');
  const { request_id, ...payload } = await call('deploy');
  assert.deepEqual(payload, { op: 'deploy', kind: 'pi', id: pi.id, revision: pi.revision, devices: ['a', 'b'], input: { models: ['beta'], default_model: 'beta' } });
});

test('Pi history, continuation, regeneration and switching models keep separate contexts', async t => {
  const { page, click, field, call, calls, mobile } = await setup(t, 'pi/a');
  await expect(page.getByText(/升级此设备的 Agent/)).toBeVisible();
  await expect(field('device_mode')).toHaveCount(0);
  await page.getByText('原会话').click();
  await click('加载更早消息');
  await expect(page.locator('.st-message')).toHaveCount(4);
  await expect(page.locator('.st-root [inert]')).toHaveCount(0);
  assert.equal((await call('pi.history')).input.before, 1);
  await mobile();
  await field('text').fill('问题');
  await click('发送');
  await expect(page.locator('.st-keyword').first()).toHaveText('const');
  assert.equal(await page.locator('.st-message img').count(), 0);
  assert.equal((await call('pi.send')).input.session_id, 'old');
  await click('重新生成');
  await expect.poll(() => calls.filter(c => c.action === 'pi.send').length).toBe(2);
  assert.deepEqual((await call('pi.send')).input, { profile_id: pi.id, model: 'alpha', session_id: 'old', text: '', regenerate: true });
  await expect(page.locator('.st-root [inert]')).toHaveCount(0);
  await field('model').selectOption('beta');
  await expect(page.getByText('关联新对话')).toBeVisible();
  await field('text').fill('新的问题');
  await click('发送');
  await expect.poll(() => calls.filter(c => c.action === 'pi.send').length).toBe(3);
  assert.deepEqual((await call('pi.send')).input, { profile_id: pi.id, model: 'beta', session_id: 'old', text: '新的问题' });
  // Only the ID of the conversation last shown is kept in the browser.
  await expect.poll(() => page.evaluate(() => [Object.entries(localStorage), sessionStorage.length]))
    .toEqual([[['xmesh.pi.last.a', 'new']], 0]);
});

test('Pi remembers the selected execution mode on this device and confirms individual actions in ask mode', async t => {
  let saved = { device_mode: 'ask', mode_revision: 'a'.repeat(32) };
  const args = { path: 'demo.txt', content: '<b>device text</b>\u202e' };
  const { page, click, field, calls, mobile } = await setup(t, 'pi/a', {
    'pi.profiles': r => r.fulfill({ json: { result: { profiles: [pi], ...saved,
      device_tools: ['sys_info', 'fs_read', 'fs_write', 'exec_run'], device_files: true } } }),
    pi_mode: (r, body) => {
      assert.equal(r.request().url(), origin + '/v1/control');
      assert.match(body.request_id, /^[0-9a-f]{32}$/);
      assert.equal(body.kind, 'pi');
      assert.equal(body.id, 'a');
      assert.equal(body.data.mode_revision, saved.mode_revision);
      saved = { device_mode: body.data.device_mode, mode_revision: body.request_id };
      return r.fulfill({ json: { item: saved } });
    },
    'pi.history': r => r.fulfill({ json: { result: { messages: [
      { role: 'user', text: '查询' }, { role: 'assistant', text: '结果', calls: [{ name: 'sys_info', state: 'done' }] },
    ] } } }),
    'pi.send': (r, { input }) => {
      const ask = input.device_mode === 'ask';
      const name = ask ? 'fs_write' : 'sys_info';
      const denied = input.text === 'decline';
      const outcome = denied ? 'denied' : 'done';
      const events = [];
      if (ask) events.push({ tool: { name, state: 'approval', arguments: args, call_id: 'confirm-id', timeout_ms: 20000, cwd: '/workspace' } });
      if (input.device_mode && !denied) events.push({ tool: { name, state: 'running' } });
      if (input.device_mode) events.push({ tool: { name, state: outcome } });
      events.push({ result: { text: '结果', session_id: 'old', calls: input.device_mode ? [{ name, state: outcome }] : undefined } });
      return r.fulfill({ contentType: 'application/x-ndjson', body: events.map(x => JSON.stringify(x)).join('\n') });
    },
  });
  const mode = field('device_mode');
  await expect(mode).toHaveValue('ask');
  assert.deepEqual(await mode.locator('option').allTextContents(), ['逐次确认执行', '完整访问']);
  const dialog = page.getByRole('dialog', { name: '开启完整访问' });
  await mode.selectOption('full');
  await expect(dialog).toContainText('甲设备');
  await expect(dialog).toContainText('可运行命令');
  await expect(dialog).toContainText('所有 Pi 对话');
  await expect(dialog.getByRole('button', { name: '取消' })).toBeFocused();
  if (evidence) await page.screenshot({ path: join(evidence, 'pi-enable-full.png') });
  await page.keyboard.press('Escape');
  await expect(page.locator('dialog.st-approval')).toHaveCount(0);
  await expect(page.locator('.st-root [inert]')).toHaveCount(0);
  await expect(mode).toHaveValue('ask');
  assert.ok(!calls.some(c => c.op === 'pi_mode'));
  await mode.selectOption('full');
  await click('开启完整访问');
  await expect(mode).toHaveValue('full');
  await page.getByText('原会话').click();
  await expect(page.locator('.st-receipts')).toHaveText('查询系统信息 · 已完成');
  await expect(mode).toHaveValue('full');
  await expect(page.locator('.st-permissions')).toContainText('自动执行');
  await field('text').fill('check');
  await click('发送');
  await expect(page.locator('.st-receipts')).toHaveCount(2);
  await expect(mode).toHaveValue('full');
  const request = calls.findLast(c => c.action === 'pi.send');
  assert.equal(request.input.device_mode, 'full');
  assert.equal(request.input.mode_revision, saved.mode_revision);
  assert.equal(request.input.profile_revision, pi.revision);
  assert.ok(!Object.hasOwn(request.input, 'device_tools'));
  assert.ok(!calls.some(c => c.action === 'pi.approve'));
  if (evidence) await page.screenshot({ path: join(evidence, 'pi-full.png'), fullPage: true });
  await click('重新生成');
  await expect.poll(() => calls.findLast(c => c.action === 'pi.send').input.regenerate).toBe(true);
  assert.ok(!Object.hasOwn(calls.findLast(c => c.action === 'pi.send').input, 'device_mode'));
  await click('新建对话');
  await field('model').selectOption('beta');
  await expect(mode).toHaveValue('full');
  await page.reload();
  await expect(mode).toHaveValue('full');
  await page.getByText('原会话').click();
  await expect(page.locator('.st-receipts')).toHaveText('查询系统信息 · 已完成');
  await mode.selectOption('ask');
  await expect(page.locator('.st-permissions')).toContainText('每次操作由你确认');
  await expect(mode).toHaveValue('ask');
  for (const decision of ['approve', 'decline', 'stop']) {
    // A phone keeps the explanation folded to leave room for the conversation.
    if (decision === 'stop') {
      await expect(page.getByText(/可运行命令/)).toBeHidden();
      await click('权限说明');
    }
    await expect(page.getByText(/可运行命令/)).toBeVisible();
    await field('text').fill(decision);
    await click('发送');
    const dialog = page.getByRole('dialog', { name: '确认写入文件' });
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText('甲设备');
    await expect(dialog).toContainText('/workspace');
    await expect(dialog.locator('pre')).toContainText('<b>device text</b>\\u202e');
    await expect(dialog.locator('b')).toHaveCount(0);
    await expect(dialog.getByRole('button', { name: '拒绝' })).toBeFocused();
    const request = calls.findLast(c => c.action === 'pi.send');
    assert.equal(request.input.device_mode, 'ask');
    assert.ok(!Object.hasOwn(request.input, 'mode_revision'));
    assert.equal(request.input.profile_revision, pi.revision);
    assert.ok(!Object.hasOwn(request.input, 'device_tools'));
    assert.ok(!calls.some(c => c.action === 'pi.approve' && c.input.request_id === request.request_id));
    if (decision === 'approve' && evidence) await page.screenshot({ path: join(evidence, 'pi-approval.png') });
    if (decision === 'decline') await mobile();
    if (decision === 'stop') {
      await click('停止任务');
      await expect(page.getByRole('alert')).toContainText('已停止生成');
      await expect(page.getByText('任务中断，请先核对设备操作再重试')).toBeVisible();
      assert.equal(calls.filter(c => c.action === 'pi.approve').length, 2);
    } else {
      if (decision === 'decline') await page.keyboard.press('Escape');
      else await click('允许这一次');
      await expect(page.locator('.st-receipts').last()).toHaveText('写入文件 · ' + (decision === 'approve' ? '已完成' : '已拒绝'));
      const ack = calls.findLast(c => c.action === 'pi.approve');
      assert.equal(ack.device_id, 'a');
      assert.deepEqual(ack.input, { request_id: request.request_id, call_id: 'confirm-id', allow: decision === 'approve' });
    }
    await expect(dialog).toHaveCount(0);
    await expect(mode).toHaveValue('ask');
  }
  await page.reload();
  await expect(mode).toHaveValue('ask');
  assert.deepEqual(calls.filter(c => c.op === 'pi_mode').map(c => c.data.device_mode), ['full', 'ask']);
  // The mode and the messages stay on the server and the device.
  assert.deepEqual(await page.evaluate(() => [Object.keys(localStorage).filter(k => k !== 'xmesh.pi.last.a'), sessionStorage.length]), [[], 0]);
});

test('Pi waits for a confirmed mode change and stops a stale tab from sending automatic requests', async t => {
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': r => r.fulfill({ json: { result: { profiles: [pi], device_mode: 'full',
      mode_revision: 'c'.repeat(32), device_tools: ['fs_write'] } } }),
    'pi.send': r => r.fulfill({ status: 409, json: { error: 'pi_mode_changed' } }),
    pi_mode: r => r.abort(),
  });
  await field('text').fill('示例消息');
  await click('发送');
  await expect(page.getByRole('alert')).toContainText('执行模式已变更');
  await expect(field('text')).toHaveValue('示例消息');
  await expect(page.getByRole('button', { name: '发送', exact: true })).toBeDisabled();
  await page.reload();
  await field('device_mode').selectOption('ask');
  await expect(page.locator('.st-permissions')).toContainText('刷新');
  await expect(page.getByRole('button', { name: '发送', exact: true })).toBeDisabled();
  assert.equal(calls.filter(c => c.action === 'pi.send').length, 1);
});

test('Pi can disable an existing automatic grant while device tools are unavailable', async t => {
  const { page, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': r => r.fulfill({ json: { result: { profiles: [pi], device_mode: 'full',
      mode_revision: 'd'.repeat(32), device_tools: [] } } }),
    pi_mode: r => r.fulfill({ json: { item: { device_mode: 'ask', mode_revision: 'e'.repeat(32) } } }),
  });
  await expect(page.locator('.st-permissions')).toContainText('恢复授权后将自动执行');
  await expect(field('text')).toBeDisabled();
  await field('device_mode').selectOption('ask');
  await expect(field('device_mode')).toHaveValue('ask');
  await expect(field('device_mode')).toBeDisabled();
  assert.deepEqual(calls.filter(c => c.op === 'pi_mode').map(c => c.data.device_mode), ['ask']);
});

test('Pi closes expired prompts without authorizing or resending operations', async t => {
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': r => r.fulfill({ json: { result: { profiles: [pi], device_tools: ['fs_write'] } } }),
    'pi.send': r => r.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({
      tool: { name: 'fs_write', state: 'approval', arguments: { path: 'example.txt' }, call_id: 'expire', timeout_ms: 1100 },
    }) + '\n' }),
  });
  await expect(field('device_mode')).toHaveValue('ask');
  await field('text').fill('查询');
  await click('发送');
  await expect(page.getByRole('alert')).toContainText('确认已过期');
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(field('device_mode')).toHaveValue('ask');
  assert.equal(calls.filter(c => c.action === 'pi.send').length, 1);
  assert.ok(!calls.some(c => c.action === 'pi.approve'));
});

// A device that owns its turns: pi.start answers at once and pi.watch streams.
const turnID = 't'.repeat(32);
const liveProfiles = r => r.fulfill({ json: { result: { profiles: [pi], live_turns: true, device_tools: ['fs_read'],
  device_mode: 'ask', mode_revision: 'a'.repeat(32) } } });
const started = (r, body) => r.fulfill({ json: { result: { turn_id: body.request_id,
  session: { ...session, id: body.input.session_id || 'live', title: '检查磁盘' } } } });
const events = (r, list, result) => r.fulfill({ contentType: 'application/x-ndjson',
  body: ['', ...list.map(event => JSON.stringify({ event })), ...result ? [JSON.stringify({ result })] : []].join('\n') + '\n' });
const finished = (r, list, end = { state: 'ok' }) => events(r, [...list, { seq: list.length + 1, end }], { state: end.state });

// Stands in for the device's side of the upload endpoint.
function attachmentStore() {
  const uploads = new Map(), reads = [], discarded = [], problems = [];
  const chunk = 128 << 10;
  const answer = (r, result) => r.fulfill({ json: { result } });
  const status = file => ({ chunk, ready: file.data.every((d, i) => d.length === file.parts[i].size),
    received: file.parts.map((p, i) => file.data[i].length === p.size ? Array.from({ length: Math.ceil(p.size / chunk) }, (_, n) => n) : []) });
  const guard = body => { if ('request_id' in body || body.device_id !== 'a') problems.push('unexpected attach envelope'); };
  return { uploads, reads, discarded, problems,
    'pi.attach.begin': (r, body) => {
      guard(body);
      const { input } = body;
      if (!uploads.has(input.attachment_id)) uploads.set(input.attachment_id, { ...input, data: input.parts.map(() => Buffer.alloc(0)), pieces: input.parts.map(() => []) });
      return answer(r, status(uploads.get(input.attachment_id)));
    },
    'pi.attach.chunk': (r, body) => {
      guard(body);
      const { attachment_id, part, index, data } = body.input, file = uploads.get(attachment_id);
      file.pieces[part][index] = Buffer.from(data, 'base64');
      const joined = Buffer.concat(file.pieces[part].filter(Boolean));
      if (joined.length === file.parts[part].size) {
        file.data[part] = joined;
        if (createHash('sha256').update(joined).digest('hex') !== file.parts[part].sha256) problems.push('checksum');
      }
      return answer(r, { ready: status(file).ready });
    },
    'pi.attach.discard': (r, body) => { discarded.push(body.input.attachment_id); return answer(r, { ok: true }); },
    'pi.attach.read': (r, body) => {
      const { attachment_id, part, index } = body.input, file = uploads.get(attachment_id);
      reads.push(`${file.name}/${file.parts[part].role}`);
      return answer(r, { data: file.data[part].subarray(index * chunk, (index + 1) * chunk).toString('base64'),
        size: file.data[part].length, type: file.parts[part].type });
    },
  };
}
const seeing = { ...pi, vision: { alpha: 'yes', beta: 'no' } };
const attachProfiles = r => r.fulfill({ json: { result: { profiles: [seeing], live_turns: true, attachments: true, device_tools: ['fs_read'],
  device_mode: 'ask', mode_revision: 'a'.repeat(32) } } });
const picture = async (page, width, height) => Buffer.from(await page.evaluate(([w, h]) => {
  const canvas = document.createElement('canvas');
  canvas.width = w;
  canvas.height = h;
  const context = canvas.getContext('2d');
  context.fillStyle = '#c33';
  context.fillRect(0, 0, w / 2, h);
  return canvas.toDataURL('image/png').split(',')[1];
}, [width, height]), 'base64');
// "中文" in GBK, then a line break.
const gbk = Buffer.from([0xd6, 0xd0, 0xce, 0xc4, 0x0a]);
const choose = (page, files) => page.locator('.st-add input[type=file]').first().setInputFiles(files);

test('Pi uploads pictures and text, sends them without words and shows them from history', async t => {
  const store = attachmentStore();
  let sent;
  const { page, click, field, call, calls, mobile } = await setup(t, 'pi/a', { ...store,
    'pi.profiles': attachProfiles,
    'pi.start': (r, body) => { sent = body.input; return started(r, body); },
    'pi.watch': r => finished(r, [{ seq: 1, text: '看到了。' }]),
    'pi.history': r => r.fulfill({ json: { result: { messages: sent ? [
      { role: 'user', text: '附件：图.png、gbk.log', auto_text: true, attachments: [...store.uploads].map(([id, f]) =>
        ({ id, name: f.name, kind: f.kind, size: f.size, parts: f.parts.map(({ role, type, size }) => ({ role, type, size })) })) },
      { role: 'assistant', text: '看到了。' }] : [{ role: 'user', text: '原问题' }, { role: 'assistant', text: '原回复' }], session } } }),
  });
  const png = await picture(page, 2600, 1300);
  await choose(page, [{ name: '图.png', mimeType: 'image/png', buffer: png }, { name: 'gbk.log', mimeType: '', buffer: gbk }]);
  const tray = page.locator('.st-tray li');
  await expect(tray).toHaveCount(2);
  await expect(tray.first()).toContainText('已就绪');
  await expect(tray.last()).toContainText('已就绪');
  await expect(page.locator('.st-attach-hint')).toContainText('发送后内容会交给 alpha（models.invalid）');
  const [image, log] = [...store.uploads.values()].sort((a, b) => a.name === '图.png' ? -1 : 1);
  assert.equal(image.kind, 'image');
  assert.deepEqual(image.parts.map(p => p.role), ['original', 'view', 'thumb']);
  assert.deepEqual([image.parts[1].width, image.parts[1].height], [2000, 1000]);
  assert.ok(image.data[0].equals(png), 'the original must arrive unchanged');
  assert.equal(log.kind, 'text');
  assert.deepEqual(log.parts.map(p => p.role), ['original', 'text']);
  assert.equal(log.data[1].toString('utf8'), '中文\n');
  await mobile();
  await click('发送');
  await expect(page.locator('.st-reply')).toContainText('看到了。');
  assert.equal(sent.text, '');
  assert.deepEqual([...sent.attachments].sort(), [...store.uploads.keys()].sort());
  await expect(tray).toHaveCount(0);
  const mine = page.locator('.st-user').last();
  await expect(mine.locator('.st-thumb img')).toHaveAttribute('src', /^blob:/);
  await expect(mine).toContainText('gbk.log');
  await expect(mine.locator('.st-plain')).toHaveCount(0);

  // Another browser has only what the device holds.
  await page.reload();
  await page.waitForFunction(() => typeof window.reportVersion === 'function');
  const old = page.locator('.st-user').first();
  await expect(old.locator('.st-thumb img')).toHaveAttribute('src', /^blob:/);
  await expect(old.locator('.st-plain')).toHaveCount(0);
  assert.ok(store.reads.includes('图.png/thumb'));
  await old.getByRole('button', { name: '查看图片 图.png' }).click();
  await expect(page.locator('dialog.st-viewer img')).toHaveAttribute('src', /^blob:/);
  assert.ok(store.reads.includes('图.png/view'));
  await page.locator('dialog.st-viewer').getByRole('button', { name: '关闭' }).click();
  const download = page.waitForEvent('download');
  await old.getByRole('button', { name: '下载 gbk.log' }).click();
  const saved = await download;
  assert.equal(saved.suggestedFilename(), 'gbk.log');
  assert.ok((await readFile(await saved.path())).equals(gbk));
  assert.deepEqual(store.problems, []);
});

test('Pi holds a picture back from a model that cannot see and resends files the device lost', async t => {
  const store = attachmentStore();
  let starts = 0;
  const { page, click, field, call, calls } = await setup(t, 'pi/a', { ...store,
    'pi.profiles': attachProfiles,
    'pi.vision': r => r.fulfill({ json: { result: { ok: true } } }),
    'pi.start': (r, body) => ++starts === 1 ? r.fulfill({ status: 409, json: { error: 'pi_attachment_missing' } }) : started(r, body),
    'pi.watch': r => finished(r, [{ seq: 1, text: '好。' }]),
  });
  await field('model').selectOption('beta');
  await field('text').fill('看这张图');
  // Pasting a file adds it.
  await field('text').evaluate((node, base64) => {
    const data = new DataTransfer();
    data.items.add(new File([Uint8Array.from(atob(base64), c => c.charCodeAt(0))], 'p.png', { type: 'image/png' }));
    node.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
  }, (await picture(page, 40, 20)).toString('base64'));
  const send = page.locator('.st-box-bar .primary');
  await expect(send).toHaveText('模型不能看图');
  await expect(send).toBeDisabled();
  await field('text').press('Enter');
  assert.equal(starts, 0);
  await click('这个模型能看图');
  const vision = await call('pi.vision');
  assert.deepEqual(vision.input, { profile_id: 'profile', model: 'beta', vision: true });
  await expect(send).toHaveText('发送');
  const first = [...store.uploads.keys()];
  await send.click();
  await expect(page.locator('.st-root [role=alert]').first()).toContainText('附件已经不在设备上');
  await expect(field('text')).toHaveValue('看这张图');
  await expect(send).toHaveText('发送');
  await expect.poll(() => store.uploads.size).toBe(2);
  await send.click();
  await expect(page.locator('.st-reply').last()).toContainText('好。');
  const last = calls.findLast(c => c.action === 'pi.start');
  assert.equal(last.input.attachments.length, 1);
  assert.notEqual(last.input.attachments[0], first[0]);
  assert.deepEqual(store.problems, []);
});

test('Pi redraws a large picture whose location sits after the pixels', async t => {
  const store = attachmentStore();
  const { page } = await setup(t, 'pi/a', { ...store, 'pi.profiles': attachProfiles });
  // A PNG chunk placed just before the end, far past the first 64 KiB.
  const png = Buffer.from(await page.evaluate(() => {
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 300;
    const context = canvas.getContext('2d');
    const image = context.createImageData(300, 300);
    for (let i = 0; i < image.data.length; i++) image.data[i] = i % 4 === 3 ? 255 : Math.random() * 256;
    context.putImageData(image, 0, 0);
    return canvas.toDataURL('image/png').split(',')[1];
  }), 'base64');
  const payload = Buffer.from('eXIfGPSMARKER');
  const chunk = Buffer.alloc(payload.length + 8);
  chunk.writeUInt32BE(payload.length - 4);
  payload.copy(chunk, 4);
  chunk.writeUInt32BE(crc32(payload), payload.length + 4);
  const tagged = Buffer.concat([png.subarray(0, -12), chunk, png.subarray(-12)]);
  assert.ok(png.length > 128 << 10);
  await choose(page, [{ name: 'place.png', mimeType: 'image/png', buffer: tagged }]);
  await expect(page.locator('.st-tray li')).toContainText('已就绪');
  const [file] = store.uploads.values();
  assert.deepEqual(file.parts.map(p => p.role), ['original', 'view', 'thumb']);
  assert.ok(file.data[0].includes('GPSMARKER'), 'the original stays as it was');
  assert.ok(!file.data[1].includes('GPSMARKER'), 'the model copy keeps no location');
  assert.deepEqual(store.problems, []);
});

test('Pi says when the pictures are too many for the model', async t => {
  const store = attachmentStore();
  const { page, click, field } = await setup(t, 'pi/a', { ...store,
    'pi.profiles': attachProfiles,
    'pi.start': r => r.fulfill({ status: 409, json: { error: 'pi_context_small' } }),
  });
  const png = await picture(page, 40, 20);
  await choose(page, ['a.png', 'b.png', 'c.png'].map(name => ({ name, mimeType: 'image/png', buffer: png })));
  await expect(page.locator('.st-tray li').filter({ hasText: '已就绪' })).toHaveCount(3);
  await field('text').fill('看图');
  await click('发送');
  await expect(page.locator('.st-root [role=alert]').first()).toContainText('3 张图片超出了这个模型的上下文');
  await expect(page.locator('.st-tray li')).toHaveCount(3);
  await expect(field('text')).toHaveValue('看图');
});

test('Pi retries and removes uploads and keeps them with their conversation', async t => {
  const store = attachmentStore();
  let fail = true;
  const begin = store['pi.attach.begin'];
  const { page, click, field } = await setup(t, 'pi/a', { ...store,
    'pi.profiles': attachProfiles,
    'pi.attach.begin': (r, body) => fail ? r.fulfill({ status: 409, json: { error: 'pi_attachment_full' } }) : begin(r, body),
  });
  await choose(page, [{ name: 'a.txt', mimeType: 'text/plain', buffer: Buffer.from('甲') }]);
  const item = page.locator('.st-tray li');
  await expect(item).toContainText('空间不够');
  const send = page.locator('.st-box-bar .primary');
  await expect(send).toHaveText('附件失败');
  await expect(send).toBeDisabled();
  fail = false;
  await click('重试 a.txt');
  await expect(item).toContainText('已就绪');
  // The draft stays with the new conversation while another one is open.
  await page.locator('.st-session').first().click();
  await expect(page.locator('.st-user')).toHaveCount(1);
  await expect(item).toHaveCount(0);
  await click('新建对话');
  await expect(item).toContainText('a.txt');
  await click('移除 a.txt');
  await expect(item).toHaveCount(0);
  await expect.poll(() => store.discarded.length).toBe(1);
  await expect(send).toHaveText('发送');
  await choose(page, [{ name: 'empty', mimeType: '', buffer: Buffer.alloc(0) }]);
  await expect(page.locator('.st-attach [role=alert]')).toContainText('是空文件');
});

// A two-page PDF: one with text and a filled form, one that is only a drawing and a note.
function twoPagePDF() {
  const draw = 'BT /F1 14 Tf 20 150 Td (MARKERPDF quarterly report, revenue grew.) Tj ET', box = '20 20 160 160 re f';
  const page = (n, annots) => `<</Type/Page/Parent 2 0 R/MediaBox[0 0 400 200]/Resources<</Font<</F1 5 0 R>>>>/Contents ${n} 0 R/Annots[${annots}]>>`;
  const widget = body => `<</Type/Annot/Subtype/Widget/Rect[20 40 200 60]/P 3 0 R${body}>>`;
  const stream = body => `<</Length ${body.length}>>\nstream\n${body}\nendstream`;
  const objects = ['<</Type/Catalog/Pages 2 0 R/AcroForm<</Fields[8 0 R 9 0 R 10 0 R 11 0 R]>>>>', '<</Type/Pages/Kids[3 0 R 4 0 R]/Count 2>>',
    page(6, '8 0 R 9 0 R 10 0 R 11 0 R'), page(7, '12 0 R'), '<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>', stream(draw), stream(box),
    widget('/FT/Tx/T(owner)/V(MARKERFIELD)'), widget('/FT/Btn/T(approved)/V/Yes/AS/Yes/AP<</N<</Yes 7 0 R/Off 7 0 R>>>>'),
    widget('/FT/Ch/Ff 2097152/T(colors)/Opt[[(r)(Red)][(g)(Green)][(b)(Blue)]]/V[(r)(b)]'), widget('/FT/Tx/T(empty)'),
    '<</Type/Annot/Subtype/FreeText/Rect[20 100 200 130]/Contents(MARKERNOTE)/DA(/F1 12 Tf 0 g)>>'];
  return assemblePDF(objects);
}
function assemblePDF(objects) {
  let out = '%PDF-1.7\n';
  const at = objects.map((body, i) => { const start = out.length; out += `${i + 1} 0 obj\n${body}\nendobj\n`; return start; });
  const table = out.length;
  out += `xref\n0 ${at.length + 1}\n0000000000 65535 f \n${at.map(n => `${String(n).padStart(10, '0')} 00000 n \n`).join('')}`;
  return Buffer.from(`${out}trailer\n<</Size ${at.length + 1}/Root 1 0 R>>\nstartxref\n${table}\n%%EOF\n`, 'latin1');
}

test('Pi reads a PDF in the browser and sends its text and the pages without text', async t => {
  const store = attachmentStore();
  let sent;
  const { page, click, field } = await setup(t, 'pi/a', { ...store, 'pi.profiles': attachProfiles,
    'pi.start': (r, body) => { sent = body.input; return started(r, body); },
    'pi.watch': r => finished(r, [{ seq: 1, text: '读完了。' }]),
    'pi.history': r => r.fulfill({ json: { result: { session, messages: [{ role: 'user', text: '总结一下', attachments: [...store.uploads].slice(0, 1).map(([id, f]) =>
      ({ id, name: f.name, kind: f.kind, size: f.size, parts: f.parts.map(({ role, type, size }) => ({ role, type, size })) })) }] } } }) });
  await choose(page, [{ name: '季报.pdf', mimeType: 'application/pdf', buffer: twoPagePDF() }]);
  const tray = page.locator('.st-tray li');
  await expect(tray).toContainText('2 页');
  await expect(tray).toContainText('已就绪');
  const [file] = [...store.uploads.values()];
  assert.equal(file.kind, 'pdf');
  assert.deepEqual(file.parts.map(p => p.role), ['original', 'text', 'page', 'thumb']);
  assert.equal(file.parts[2].page, 2);
  assert.ok(file.data[0].equals(twoPagePDF()));
  assert.match(file.data[1].toString(), /--- 第 1 页 ---\nMARKERPDF quarterly report/);
  assert.ok(file.data[1].toString().includes('【本页表单里填写的内容】\nowner：MARKERFIELD\napproved：已勾选\ncolors：Red、Blue\n\n--- 第 2 页 ---\n【本页的文字批注】\nMARKERNOTE\n（扫描页，图片另附）'), file.data[1].toString());
  // A file that only claims to be a PDF stays out of the message and says why.
  await choose(page, [{ name: '坏的.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-1.7\nnothing') }]);
  await expect(tray.last()).toContainText('这个 PDF 打不开，可能已经损坏');
  await expect(tray.last().getByRole('button', { name: /重试/ })).toHaveCount(0);
  await tray.last().getByRole('button', { name: /移除/ }).click();
  await field('text').fill('总结一下');
  await click('发送');
  await expect(page.locator('.st-reply')).toContainText('读完了。');
  assert.equal(sent.attachments.length, 1);
  // Another visit shows the first page the device kept.
  await page.reload();
  await page.waitForFunction(() => typeof window.reportVersion === 'function');
  await page.getByText('原会话').or(page.locator('.st-session').first()).first().click();
  await expect(page.locator('.st-user .st-file .st-art img')).toHaveAttribute('src', /^blob:/);
  assert.deepEqual(store.problems, []);
});

test('Pi takes more files after a PDF is cancelled while its reader never answers', async t => {
  const store = attachmentStore();
  const { page } = await setup(t, 'pi/a', { ...store, 'pi.profiles': attachProfiles });
  // A reader torn down halfway may leave what it was asked unanswered.
  await page.route('**/portal/pdf/pdf.mjs', r => r.fulfill({ contentType: 'text/javascript', body: `export const GlobalWorkerOptions = {};
    export const getDocument = () => ({ promise: Promise.resolve({ numPages: 3, getPage: () => new Promise(() => {}) }), destroy: () => new Promise(() => {}) });` }));
  await choose(page, [{ name: '大.pdf', mimeType: 'application/pdf', buffer: twoPagePDF() }]);
  const tray = page.locator('.st-tray li');
  await expect(tray).toContainText('读取第 1/3 页');
  await tray.getByRole('button', { name: '取消 大.pdf' }).click();
  await choose(page, [{ name: '图.png', mimeType: 'image/png', buffer: await picture(page, 40, 30) }]);
  await expect(tray).toContainText('已就绪');
  await expect(tray).toHaveCount(1);
});

test('Pi leaves out a picture too large to decode and says the page came out blank', async t => {
  const store = attachmentStore();
  const { page } = await setup(t, 'pi/a', { ...store, 'pi.profiles': attachProfiles });
  // The page is one picture that claims 30000 by 30000 pixels.
  const draw = 'q 200 0 0 200 0 0 cm /I Do Q';
  const objects = ['<</Type/Catalog/Pages 2 0 R>>', '<</Type/Pages/Kids[3 0 R]/Count 1>>',
    '<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]/Resources<</XObject<</I 5 0 R>>>>/Contents 4 0 R>>',
    `<</Length ${draw.length}>>\nstream\n${draw}\nendstream`,
    '<</Type/XObject/Subtype/Image/Width 30000/Height 30000/ColorSpace/DeviceGray/BitsPerComponent 8/Length 1>>\nstream\n0\nendstream'];
  await choose(page, [{ name: '大图.pdf', mimeType: 'application/pdf', buffer: assemblePDF(objects) }]);
  await expect(page.locator('.st-tray li')).toContainText('第 1 页转出来是空白，可能是空白页或页内图片太大');
  await expect(page.locator('.st-tray li')).toContainText('已就绪');
});

// Stands in for the device's tools behind the owner's workspace connection.
async function workspaceDevice(page, files, tools = ['fs_list', 'fs_download']) {
  const calls = [];
  const sha = data => createHash('sha256').update(data).digest('hex');
  await page.routeWebSocket(/\/v1\/workspace$/, ws => ws.onMessage(raw => {
    const message = JSON.parse(raw);
    if (message.device_id) return ws.send(JSON.stringify({ device_id: message.device_id, tools: tools.map(name => ({ name })) }));
    if (!message.tool) return;
    calls.push(message);
    const { path } = message.arguments;
    const answer = (value, isError) => ws.send(JSON.stringify({ id: message.id, result: { isError, structuredContent: value } }));
    if (message.tool === 'fs_list') return answer({ resolved_path: '/work', entries: Object.entries(files).map(([name, data]) => ({ name, type: 'file', size: data.length })) });
    const data = files[path.split('/').at(-1)];
    if (!data) return answer({ error: 'not_found' }, true);
    answer({ file_bytes: data.length, encoding: 'base64', data: data.toString('base64'), bytes: data.length, next_offset: data.length, eof: true, sha256: sha(data), file_sha256: sha(data) });
  }));
  await page.reload();
  await page.waitForFunction(() => typeof window.reportVersion === 'function');
  return calls;
}
const fileHistory = r => r.fulfill({ json: { result: { messages: [{ role: 'user', text: '给我看' }, { role: 'assistant', text: '好了', blocks: [
  { type: 'tool', call: 1, name: 'show_file', state: 'done', arguments: { path: 'out/page.html', cwd: '/work' } },
  { type: 'tool', call: 2, name: 'fs_read', state: 'done', arguments: { path: 'gone.txt' } }, { type: 'text', text: '好了' }] }] } } });

test('Pi shows files of the device as text or pictures, and picks them for a message', async t => {
  const store = attachmentStore();
  const html = Buffer.from('<img src="https://evil.invalid/x" onerror="window.pwned=1"><script>window.pwned=2</script>');
  const { page, click, field } = await setup(t, 'pi/a', { ...store, 'pi.profiles': attachProfiles, 'pi.history': fileHistory });
  const device = await workspaceDevice(page, { 'page.html': html, '代码.go': Buffer.from('package main\n'), '记录.png': await picture(page, 40, 30) });
  await page.getByText('原会话').click();
  const card = page.locator('.st-shown');
  await expect(card).toContainText('page.html');
  await card.getByRole('button', { name: '预览 out/page.html' }).click();
  const viewer = page.locator('dialog.st-viewer');
  await expect(viewer.locator('pre')).toHaveText(html.toString());
  assert.equal(await page.evaluate(() => window.pwned), undefined);
  assert.equal(device.at(-1).arguments.cwd, '/work');
  await viewer.getByRole('button', { name: '关闭' }).click();
  const download = page.waitForEvent('download');
  await card.getByRole('button', { name: '下载 out/page.html' }).click();
  assert.ok((await readFile(await (await download).path())).equals(html));
  const read = page.locator('.st-tool[data-tool=fs_read]');
  await read.locator('summary').click();
  await read.getByRole('button', { name: '预览 gone.txt' }).click();
  await expect(viewer).toContainText('文件不存在，或不在设备允许访问的范围内。');
  await viewer.getByRole('button', { name: '关闭' }).click();

  // Pictures become attachments; other files only leave their path in the message.
  const pick = async name => { await click('添加附件'); await click('设备上的文件'); await viewer.getByRole('button', { name }).click(); };
  await pick(/记录\.png/);
  await expect(page.locator('.st-tray li')).toContainText('已就绪');
  await pick(/代码\.go/);
  await expect(field('text')).toHaveValue('/work/代码.go');
  await expect(page.locator('.st-tray li')).toHaveCount(1);
});

test('Pi says when the device offers no file access', async t => {
  const { page, click } = await setup(t, 'pi/a', { 'pi.profiles': attachProfiles });
  await workspaceDevice(page, {}, []);
  await click('添加附件');
  await click('设备上的文件');
  await expect(page.locator('dialog.st-viewer')).toContainText('这台设备没有开放列目录');
});

test('Pi keeps a device-owned reply across a dropped stream and confirms inside the conversation', async t => {
  let approved;
  const approval = new Promise(resolve => { approved = resolve; });
  const call = { call: 1, name: 'fs_read', arguments: { path: 'a.log\u202e' } };
  const { page, click, field, calls, mobile } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles, 'pi.start': started,
    'pi.approve': (r, body) => { approved(body); return r.fulfill({ json: { result: { ok: true } } }); },
    'pi.watch': async (r, { input }) => {
      if (!input.after) return events(r, [{ seq: 1, text: '先看日志。' }, { seq: 2, tool: { ...call, state: 'approval', call_id: 'confirm' } }]);
      await approval;
      return events(r, [{ seq: 3, tool: { ...call, state: 'running' } }, { seq: 4, tool: { ...call, state: 'done', output: '磁盘已满' } },
        { seq: 5, text: '| 目录 | 占用 |\n| --- | --- |\n| /var | 18 GB |' }, { seq: 6, end: { state: 'ok' } }], { state: 'ok' });
    },
  });
  await field('text').fill('查一下磁盘');
  await field('text').press('Enter');
  const card = page.getByRole('region', { name: '等待你确认' });
  await expect(card).toContainText('要在 甲设备 上读取文件吗？');
  await expect(card.locator('pre')).toContainText('a.log\\u202e');
  await expect(page.locator('.st-session small').first()).toHaveText('等你确认');
  await expect.poll(() => calls.filter(c => c.action === 'pi.watch').map(c => c.input.after)).toContain(2);
  await mobile();
  await card.getByRole('button', { name: '允许这一次' }).click();
  await expect(card).toHaveCount(0);
  await expect(page.locator('.st-table td')).toHaveText(['/var', '18 GB']);
  await expect(page.locator('.st-tool summary')).toContainText('已完成');
  assert.deepEqual(await page.locator('.st-reply > *').evaluateAll(nodes => nodes.map(n => n.matches('.st-tool') ? 'tool' : 'text')),
    ['text', 'tool', 'text']);
  await page.locator('.st-tool summary').click();
  await expect(page.locator('.st-tool pre').last()).toHaveText('磁盘已满');
  const start = calls.find(c => c.action === 'pi.start');
  assert.deepEqual((await approval).input, { request_id: start.request_id, call_id: 'confirm', allow: true });
  assert.equal(start.input.device_mode, 'ask');
  assert.ok(!calls.some(c => c.action === 'pi.send'));
});

test('Pi names why a turn failed, retries it, continues a cut reply and keeps the draft when refused', async t => {
  let turns = 0;
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles,
    'pi.start': (r, body) => body.input.text === 'busy' ? r.fulfill({ status: 409, json: { error: 'agent_busy' } }) : started(r, body),
    'pi.watch': r => finished(r, turns ? [{ seq: 1, text: '第一部分' }] : [], turns++ ? { state: 'length' } : { state: 'failed', error: 'pi_rate_limited' }),
  });
  await field('text').fill('写总结');
  await click('发送');
  await expect(page.locator('.st-turn-state')).toHaveText('模型服务限流或额度不足，请稍后重试。');
  await click('重试');
  await expect(page.locator('.st-turn-state')).toContainText('达到输出上限');
  const retry = calls.findLast(c => c.action === 'pi.start').input;
  assert.equal(retry.regenerate, true);
  assert.equal(retry.text, '');
  await expect(page.locator('.st-user')).toHaveCount(1);
  await click('继续');
  await expect.poll(() => calls.findLast(c => c.action === 'pi.start').input.text).toBe('继续');
  await expect(page.locator('.st-user')).toHaveCount(2);
  await field('text').fill('busy');
  await click('发送');
  await expect(page.getByRole('alert')).toContainText('同时进行的对话太多');
  await expect(field('text')).toHaveValue('busy');
  await expect(page.locator('.st-user')).toHaveCount(2);
});

test('Pi finds a turn whose start reply was lost and keeps talking in the same conversation', async t => {
  let lost;
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles,
    // The turn has ended by the time the list is read, so only its end names it.
    'pi.sessions': r => r.fulfill({ json: { result: { total: lost ? 1 : 0,
      sessions: lost ? [{ ...session, id: 'found', title: '别的标题' }] : [] } } }),
    'pi.start': (r, body) => {
      if (lost) return started(r, body);
      lost = body.request_id;
      return r.fulfill({ status: 502, json: {} });
    },
    'pi.watch': r => finished(r, [{ seq: 1, text: '已经收到' }], { state: 'ok', session: 'found' }),
  });
  await field('text').fill('第一句');
  await click('发送');
  await expect(page.locator('.st-reply')).toHaveText('已经收到');
  await expect(page.getByRole('button', { name: '删除对话' })).toBeVisible();
  await field('text').fill('第二句');
  await click('发送');
  await expect.poll(() => calls.filter(c => c.action === 'pi.start').length).toBe(2);
  assert.equal(calls.findLast(c => c.action === 'pi.start').input.session_id, 'found');
});

test('Pi reopens a running conversation from the start of the turn and stops it', async t => {
  let stopped;
  const stop = new Promise(resolve => { stopped = resolve; });
  const running = { ...session, turn_id: turnID, state: 'running' };
  const { page, click, calls } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles,
    'pi.sessions': r => r.fulfill({ json: { result: { sessions: [running], total: 1 } } }),
    'pi.history': r => r.fulfill({ json: { result: { messages: [{ role: 'user', text: '旧问题' }, { role: 'assistant', text: '旧回复' }],
      turn: { turn_id: turnID, state: 'running', user: '还在进行的问题' } } } }),
    'pi.stop': r => { stopped(); return r.fulfill({ json: { result: { stopped: true } } }); },
    'pi.watch': async r => { await stop; return finished(r, [{ seq: 1, text: '写到一半' }], { state: 'stopped' }); },
  });
  await expect(page.locator('.st-user').last()).toHaveText('还在进行的问题');
  await expect(page.getByRole('button', { name: '发送', exact: true })).toBeDisabled();
  await click('停止生成');
  await expect(page.locator('.st-reply').last()).toHaveText('写到一半');
  await expect(page.locator('.st-turn-state').last()).toHaveText('已停止。');
  await expect(page.getByRole('button', { name: '发送', exact: true })).toBeEnabled();
  assert.equal(calls.find(c => c.action === 'pi.stop').input.request_id, turnID);
  assert.deepEqual(calls.find(c => c.action === 'pi.watch').input, { turn_id: turnID, after: 0 });
});

test('Pi resumes a reply whose connection went silent, on its own and when the network returns', async t => {
  let watches = 0;
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles, 'pi.start': started,
    // The first two requests stay open without ever sending a byte.
    'pi.watch': r => ++watches > 2 ? finished(r, [{ seq: 1, text: '接上了' }]) : undefined,
  });
  await page.clock.install();
  await field('text').fill('你好');
  await click('发送');
  await expect.poll(() => watches).toBe(1);
  await page.clock.fastForward(21000);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
  await expect.poll(() => watches).toBe(2);
  await page.clock.fastForward(46000);
  await expect(page.locator('.st-reply')).toHaveText('接上了');
  assert.equal(calls.filter(c => c.action === 'pi.start').length, 1);
});

test('Pi keeps asking for a lost turn until the device says it never got it', async t => {
  let answer = 'agent_unavailable', watches = 0;
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles,
    'pi.start': r => r.fulfill({ status: 409, json: { error: 'result_unknown' } }),
    'pi.watch': r => ++watches > 3 && answer === 'agent_unavailable' ? finished(r, [{ seq: 1, text: '设备其实收到了' }]) :
      r.fulfill({ status: 409, json: { error: answer } }),
  });
  await page.clock.install();
  const later = () => expect.poll(async () => { await page.clock.fastForward(16000); return page.locator('.st-reply, textarea').allInnerTexts(); });
  await field('text').fill('重启服务');
  await click('发送');
  await later().toContain('设备其实收到了');
  assert.equal(watches, 4);
  answer = 'pi_turn_gone';
  await field('text').fill('再重启一次');
  await click('发送');
  await expect.poll(async () => { await page.clock.fastForward(16000); return field('text').inputValue(); }).toBe('再重启一次');
  assert.equal(watches, 9);
  assert.equal(calls.filter(c => c.action === 'pi.start').length, 2);
});

test('Pi opens the last conversation again and shows the answer a failed redo left in place', async t => {
  let redos = 0;
  const { page, click, field, calls } = await setup(t, 'pi/a', {
    'pi.profiles': liveProfiles, 'pi.start': started,
    'pi.history': r => r.fulfill({ json: { result: { messages: [{ role: 'user', text: '原问题' },
      { role: 'assistant', text: '', truncated: true,
        blocks: [{ type: 'tool', call: 1, name: 'fs_read', state: 'done' }, { type: 'text', text: '原回复' }] }] } } }),
    'pi.watch': r => finished(r, [{ seq: 1, text: '半' }], redos++ ? { state: 'stopped', kept: true } :
      { state: 'failed', error: 'pi_rate_limited', kept: true }),
  });
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('新对话');
  await page.getByText('原会话').click();
  await expect(page.locator('.st-reply')).toContainText('原回复');
  await click('重新生成');
  await expect(page.getByRole('alert')).toContainText('原来的内容已保留。模型服务限流');
  await expect(page.locator('.st-reply')).toContainText('原回复');
  await expect(page.getByText('内容过长，这里只显示一部分。')).toBeVisible();
  // Stopping a redo is noted under the answer, not raised as an error.
  await click('重新生成');
  await expect(page.locator('.st-turn-state')).toHaveText('已停止，原来的内容已保留。');
  await page.reload();
  await expect(page.locator('.st-reply')).toContainText('原回复');
  // A new message leaves the saved operations in the transcript.
  await field('text').fill('接着问');
  await click('发送');
  await expect(page.locator('.st-user')).toHaveCount(1);
  await expect(page.locator('.st-tool')).toHaveCount(1);
  await click('新建对话');
  await page.reload();
  await expect(page.locator('.st-session')).toBeVisible();
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('新对话');
  await expect(field('text')).toBeEnabled();
  assert.equal(calls.filter(c => c.action === 'pi.history').length, 5);
});

test('Pi distinguishes a model reply from actual tool activity', async t => {
  const { page, click, field } = await setup(t, 'pi/a', {
    'pi.profiles': r => r.fulfill({ json: { result: { profiles: [pi], device_tools: ['sys_info'] } } }),
    'pi.send': r => r.fulfill({ contentType: 'application/x-ndjson',
      body: JSON.stringify({ result: { text: '回复', session_id: 'new', calls: [] } }) }),
  });
  await expect(field('device_mode')).toBeDisabled();
  await expect(field('device_mode')).toHaveValue('ask');
  await expect(field('device_mode').locator('option')).toHaveCount(1);
  await expect(page.getByText(/命令未授权/)).toBeVisible();
  await field('text').fill('检查设备');
  await click('发送');
  await expect(page.locator('.st-receipts')).toHaveText('本轮模型未调用设备工具。');
  if (evidence) await page.screenshot({ path: join(evidence, 'pi-device.png'), fullPage: true });
});

test('CI creates a GitHub source with one token and keeps the scope explicit', async t => {
  const { page, click, field, call, calls } = await setup(t, 'ci');
  await click('新建运行器来源');
  await expect(manualFields(page)).toHaveCount(1);
  await field('secret').fill('fixture');
  await click('保存');
  assert.deepEqual((await call('save')).data, { provider: 'github', name: 'GitHub Actions', base_url: 'https://github.com',
    auth_type: 'pat', secret: 'fixture', disabled: false });
  await expect(page.getByRole('button', { name: '新建运行器来源' })).toBeVisible();
  assert.ok(!calls.some(c => ['targets', 'deploy', 'validate'].includes(c.op)));
});

test('CI edits preserve the original expiry, credential and scoped repository in collapsed settings', async t => {
  const expires_at = '2039-04-06T16:17:47.321Z';
  const { page, click, field, call } = await setup(t, 'ci', {
    list: r => r.fulfill({ json: { items: [{ ...ci, expires_at, disabled: true }] } }),
  });
  await click('编辑');
  await expect(manualFields(page)).toHaveCount(0);
  await expect(page.locator('.st-root')).toContainText(ci.repo);
  await field('provider').selectOption('gitlab');
  await field('provider').selectOption('github');
  await expect(field('repo')).toHaveValue(ci.repo);
  await click('保存');
  assert.deepEqual((await call('save')).data, { provider: ci.provider, name: ci.name, base_url: ci.base_url, auth_type: ci.auth_type,
    scope: 'repo', target: ci.repo, repo: ci.repo, expires_at, disabled: true });
});

test('CI fixed repositories use a stable generated name through preview and explicit confirmation', async t => {
  const { page, click, field, calls, call, mobile } = await setup(t, 'ci');
  await click('添加运行器');
  await expect(manualFields(page)).toHaveCount(0);
  await expect(page.getByRole('button', { name: '读取授权目标' })).toBeHidden();
  await expect(field('target')).toBeHidden();
  await page.getByLabel(/甲设备/).check();
  await mobile();
  await click('预览变更');
  const summary = page.locator('.st-root h3').filter({ hasText: /^xmesh-/ });
  await expect(summary).toHaveText(/^xmesh-[a-f0-9]{8} · 隔离环境$/);
  const name = (await summary.textContent()).split(' ')[0];
  await click('返回修改');
  await click('预览变更');
  await expect(summary).toContainText(name);
  assert.ok(!calls.some(c => c.op === 'deploy'));
  await click('确认绑定');
  assert.deepEqual((await call('deploy')).input, { name, labels: [], scope: 'repo', target: ci.repo,
    mode: 'isolated', concurrency: 1, autostart: true, keep_awake: true });
});

test('the first CI runner goes from the source form straight to the device and repository', async t => {
  const { page, click, field, call, calls, mobile } = await setup(t, 'ci', { list: r => r.fulfill({ json: { items: [] } }) });
  await click('添加运行器');
  await expect(page.locator('.st-root')).toContainText('第 1 步，共 2 步');
  await field('secret').fill('fixture');
  await mobile();
  await click('保存并添加运行器');
  assert.equal((await call('save')).data.secret, 'fixture');
  await expect(page.locator('.st-root h3').filter({ hasText: /^添加运行器$/ })).toBeVisible();
  await expect(field('target')).toBeVisible();
  await expect(field('target')).toHaveAttribute('placeholder', 'owner/repo');
  await field('target').fill('owner/project');
  await page.getByLabel(/甲设备/).check();
  await click('预览变更');
  await click('确认绑定');
  const deploy = await call('deploy');
  assert.equal(deploy.id, 'saved');
  assert.equal(deploy.input.target, 'owner/project');
  assert.equal(calls.filter(c => c.op === 'save').length, 1);
});

test('the CI home lists each project roster from the platform, warns about missing devices and adds or drops one', async t => {
  const failed = { id: 'second', name: 'deploy', status: 'failed', mode: 'host' };
  const project = (target, devices) => ({ provider: ci.provider, base_url: ci.base_url, scope: 'repo', target, source_id: ci.id,
    total: devices.length, ok: devices.filter(d => d.state === 'ok').length, alert: devices.some(d => !['ok', 'pending'].includes(d.state)), devices });
  const build = { id: runner.id, name: runner.name, status: 'idle', mode: 'host', labels: ['macos'] };
  let items = [
    project(ci.repo, [{ device_id: 'a', name: '甲设备', state: 'ok', runners: [build, { ...build, id: 'twin', name: 'build-2' }] },
      { device_id: 'b', name: '乙设备', state: 'offline', runners: [build] },
      { device_id: 'gone', name: '旧设备', state: 'removed', runners: [build] }]),
    project('owner/other', [{ device_id: 'a', name: '甲设备', state: 'unhealthy', runners: [failed] }]),
  ];
  const { page, click, field, call, mobile } = await setup(t, 'ci', {
    list: r => r.fulfill({ json: { items: [{ ...ci, repo: undefined }] } }),
    projects: r => r.fulfill({ json: { items, reported: ['a'] } }),
    forget: (r, body) => {
      const devices = items[0].devices.filter(d => d.device_id !== body.devices[0]);
      items = [project(ci.repo, devices), items[1]];
      return r.fulfill({ json: { item: { device_id: body.devices[0] } } });
    },
  });
  const projects = page.locator('.st-root .st-panel:has(.st-fleet)');
  await expect(projects).toHaveCount(2);
  await expect(page.locator('.st-alert')).toContainText('2 个项目缺台或异常');
  await expect(page.locator('#console-nav a[data-kind="ci"]')).toHaveAttribute('data-alerts', '2');
  const main = projects.filter({ hasText: ci.repo });
  await expect(main).toContainText('1 / 3 台正常');
  // Two runners on one device are two rows and one device.
  await expect(main.locator('.st-fleet > *')).toHaveCount(4);
  await expect(main.locator('.st-fleet')).toContainText('乙设备设备离线');
  await expect(main.locator('.st-fleet')).toContainText('上次状态 · 空闲');
  await expect(main.locator('.st-fleet')).toContainText('旧设备设备已移除');
  await expect(projects.filter({ hasText: 'owner/other' }).locator('.st-fleet')).toContainText('失败');
  await expect(page.locator('.st-root')).not.toContainText('暂时看不到');
  await expect(page.locator('.st-root')).not.toContainText('null');
  await mobile();

  page.once('dialog', d => d.accept());
  await main.locator('.st-fleet > *').filter({ hasText: '旧设备' }).getByRole('button', { name: '从项目移除' }).click();
  await expect(main).toContainText('1 / 2 台正常');
  const forget = await call('forget');
  assert.deepEqual(forget, { op: 'forget', kind: 'ci', devices: ['gone'], data: { provider: ci.provider, base_url: ci.base_url, scope: 'repo', target: ci.repo } });

  await main.getByRole('button', { name: '添加设备' }).click();
  await expect(field('target')).toBeHidden();
  await expect(page.locator('.st-root')).toContainText(`仓库 · ${ci.repo}`);
  await page.getByLabel(/甲设备/).check();
  await click('预览变更');
  await click('确认绑定');
  const deploy = await call('deploy');
  assert.equal(deploy.id, ci.id);
  assert.equal(deploy.input.target, ci.repo);
});

test('a device that cannot be read is not counted as healthy', async t => {
  const { page } = await setup(t, 'ci', {
    'ci.list': r => r.fulfill({ status: 409, json: { error: 'agent_unavailable' } }),
    projects: r => r.fulfill({ json: { reported: ['a'], items: [{ provider: ci.provider, base_url: ci.base_url, scope: 'repo', target: ci.repo,
      total: 1, ok: 1, alert: false, devices: [{ device_id: 'a', name: '甲设备', state: 'ok', runners: [{ id: runner.id, name: 'build', status: 'idle' }] }] }] } }),
  });
  const project = page.locator('.st-root .st-panel:has(.st-fleet)');
  await expect(project.locator('.st-fleet')).toContainText('甲设备读取失败');
  await expect(project).toContainText('0 / 1 台正常');
  await expect(page.locator('.st-root')).toContainText('乙设备 离线，暂时看不到其上的运行器。');
});

test('the CI home retries a device when the server has no free result slot', async t => {
  let reads = 0;
  const { page } = await setup(t, 'ci', {
    list: r => r.fulfill({ json: { items: [ci] } }),
    'ci.list': r => ++reads === 1
      ? r.fulfill({ status: 503, json: { error: 'result_cache_full' } })
      : r.fulfill({ json: { result: { runners: [{ ...runner, source_id: ci.id }] } } }),
    projects: r => r.fulfill({ json: { reported: ['a'], items: [{ provider: ci.provider, base_url: ci.base_url, scope: 'repo', target: ci.repo,
      total: 1, ok: 1, alert: false, devices: [{ device_id: 'a', name: '甲设备', state: 'ok', runners: [{ id: runner.id, name: 'build', status: 'idle' }] }] }] } }),
  });
  // The saved roster shows at once, so wait for the retry before reading the result.
  await expect.poll(() => reads).toBe(2);
  const project = page.locator('.st-root .st-panel:has(.st-fleet)');
  await expect(project).toContainText('1 台全部正常');
  await expect(page.locator('.st-root')).not.toContainText('读取失败');
});

test('a project refuses a source that now points elsewhere, and the CI home does not wait for a slow device', async t => {
  let answer;
  let items = [];
  const { page, click, calls } = await setup(t, 'ci', {
    list: r => r.fulfill({ json: { items: [{ ...ci, repo: 'owner/new' }] } }),
    projects: r => r.fulfill({ json: { items } }),
    'ci.list': r => {
      answer = () => {
        items = [{ provider: ci.provider, base_url: ci.base_url, scope: 'repo', target: ci.repo, source_id: ci.id, total: 1, ok: 1,
          alert: false, devices: [{ device_id: 'a', name: '甲设备', state: 'ok', runners: [{ id: runner.id, name: 'build', status: 'idle' }] }] }];
        return r.fulfill({ json: { result: { runners: [{ ...runner, source_id: ci.id }] } } });
      };
    },
  });
  await expect(page.getByRole('button', { name: '添加运行器', exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: '管理实例' }).first()).toBeEnabled();
  await expect(page.locator('.st-root')).toContainText('正在读取各设备的运行器');
  await expect.poll(() => typeof answer).toBe('function');
  answer();
  const project = page.locator('.st-root .st-panel:has(.st-fleet)');
  await expect(project).toContainText(ci.repo);
  await project.getByRole('button', { name: '添加设备' }).click();
  await expect(page.locator('.st-root')).toContainText('已保存的来源不再指向这个项目');
  assert.ok(!calls.some(c => c.op === 'deploy'));
});

test('CI registration tokens stay with the parsed target and scope changes clear the previous selection', async t => {
  const { page, click, field, calls } = await setup(t, 'ci');
  await click('新建运行器来源');
  await page.getByText('从官方注册命令导入').click();
  await field('command').fill('./config.sh --url https://github.com/owner/project --token fixture');
  await click('解析命令');
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await expect(field('repo')).toHaveValue(ci.repo);
  await field('scope').selectOption('org');
  await expect(field('repo')).toHaveValue('');
  await expect(field('secret')).toHaveValue('');
  await expect(page.getByText(/已提取凭据/)).toHaveCount(0);
  await click('保存');
  await expect(page.getByRole('alert')).toContainText('凭据');
  assert.ok(!calls.some(c => c.op === 'save'));
});

test('CI registration import stays local and binds using a source reference', async t => {
  const { page, click, field, call, calls } = await setup(t, 'ci');
  await click('新建运行器来源');
  await page.getByText('从官方注册命令导入').click();
  const cmd = './config.sh --url https://github.com/owner/project --token samplevalue --name build --labels macos,arm64';
  await field('command').fill(cmd + ' && echo ignored');
  await click('解析命令');
  await expect(page.getByRole('alert')).toContainText('注册命令');
  await field('command').fill(cmd);
  await click('解析命令');
  await expect(field('command')).toHaveValue('');
  await expect(field('repo')).toHaveValue('owner/project');
  assert.ok(!JSON.stringify(calls).includes('samplevalue'));
  await click('保存');
  assert.equal((await call('save')).data.auth_type, 'registration_token');
  await expect(field('concurrency')).toBeDisabled();
  await page.getByLabel('全选').check();
  await click('预览变更');
  await expect(page.getByRole('alert')).toContainText('一台设备');
  await page.getByLabel(/乙设备/).uncheck();
  await click('预览变更');
  await click('确认绑定');
  const deploy = await call('deploy');
  assert.equal(deploy.id, 'saved');
  assert.deepEqual(deploy.input, { name: 'build', mode: 'isolated', labels: ['macos', 'arm64'], scope: 'repo', target: ci.repo, concurrency: 1, autostart: true, keep_awake: true });
  assert.ok(!JSON.stringify(calls).includes('config.sh'));
});

test('CI jobs, lifecycle, discovery and single-device takeover', async t => {
  const { page, click, call, mobile } = await setup(t, 'ci/a');
  await click('读取作业');
  await expect(page.getByText('1.25 秒')).toBeVisible();
  await mobile();
  page.once('dialog', d => d.accept());
  await click('暂停');
  assert.deepEqual((await call('ci.pause')).input, { id: runner.id });
  await click('发现运行器');
  assert.deepEqual((await call('ci.discover')).input, {});
  await click('接管');
  await click('预览变更');
  await click('确认接管');
  const { request_id, ...payload } = await call('deploy');
  assert.deepEqual(payload, { op: 'deploy', kind: 'ci', id: ci.id, revision: ci.revision, devices: ['a'],
    takeover: true, input: { id: 'existing', mode: 'host', preserve_registration: true, runner_name: runner.name } });
});

test('CI explains external startup detection and gates unsafe takeovers', async t => {
  const states = ['standalone', 'service', 'stopped', 'busy', 'unverified', 'unavailable', 'transferring', 'discovery_only', 'future'];
  const external = states.map(takeover_state => ({ ...runner, managed: false, status: 'external', takeover_state,
    id: 'external-' + takeover_state, name: 'mac-' + takeover_state }));
  external.push({ ...runner, managed: false, id: 'legacy', name: 'mac-legacy' },
    { ...runner, managed: false, id: 'draining', name: 'mac-draining', status: 'draining', takeover_state: 'service' });
  const { page, click, field, calls, mobile } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external } } }),
  });
  const card = name => page.locator('.st-panel .st-panel').filter({ has: page.getByRole('heading', { name: 'mac-' + name, exact: true }) });
  for (const [name, hint] of Object.entries({ standalone: '独立运行', service: '服务启动', stopped: '已停止', busy: '忙碌',
    unverified: '无法核验', unavailable: '服务不可用', transferring: '交接中', discovery_only: '已发现 Windows 上的外部运行器',
    future: '升级', legacy: '升级', draining: '作业' })) {
    await expect(card(name)).toContainText(hint);
    const takeover = card(name).getByRole('button', { name: '接管', exact: true });
    if (['standalone', 'service', 'stopped', 'legacy'].includes(name)) await expect(takeover).toBeEnabled();
    else await expect(takeover).toBeDisabled();
  }
  await mobile();
  await card('standalone').getByRole('button', { name: '接管', exact: true }).click();
  await expect(page.getByText('mac-standalone', { exact: true })).toBeVisible();
  await expect(field('name')).toHaveCount(0);
  await expect(page.locator('.st-root')).toContainText('独立运行');
  await click('预览变更');
  const summary = page.locator('.st-root');
  for (const text of ['mac-standalone', '独立运行', '预检', '停止原', '保留原注册', '工作目录']) await expect(summary).toContainText(text);
  await mobile();
  assert.ok(!calls.some(c => c.op === 'deploy'));
});

test('Windows classic takeover verifies one slot and preserves the registration', async t => {
  const states = { classic_ready: '可接管', classic_source: '待核对节点', external_path: '安装位置',
    windows_service: '服务托管中', windows_active: '原进程运行中', busy: '忙碌', discovery_only: '更新 Agent' };
  const external = Object.keys(states).map(key => ({ ...runner, managed: false, status: 'external',
    takeover_state: key, name: 'win-' + key, id: 'external-' + key, labels: [], autostart: false }));
  const { page, click, call, calls, mobile } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external } } }),
  });
  for (const [key, hint] of Object.entries(states)) {
    const card = page.locator('.st-panel .st-panel').filter({ has: page.getByRole('heading', { name: 'win-' + key, exact: true }) });
    await expect(card).toContainText(hint);
    const button = card.getByRole('button', { name: '接管', exact: true });
    if (key === 'classic_ready') await expect(button).toBeEnabled();
    else await expect(button).toBeDisabled();
  }
  await mobile();
  await page.getByRole('button', { name: '接管', exact: true, disabled: false }).click();
  await click('预览变更');
  for (const hint of ['独占锁', 'GitHub', '保留原标签', '工作目录和缓存', '恢复到停止状态', '本机账户权限']) {
    await expect(page.locator('.st-root')).toContainText(hint);
  }
  assert.ok(!calls.some(c => c.op === 'deploy'));
  await mobile();
  await click('确认接管');
  const { request_id, ...payload } = await call('deploy');
  assert.deepEqual(payload, { op: 'deploy', kind: 'ci', id: ci.id, revision: ci.revision, devices: ['a'],
    takeover: true, input: { id: external[0].id, mode: 'host', preserve_registration: true, runner_name: external[0].name } });
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
});

test('CI prefers a successful takeover of this exact device and binding on a legacy Agent', async t => {
  const other = { ...ci, name: 'owner', id: 'other' };
  const prior = { ...ci, repo: '' };
  const external = [{ ...runner, managed: false, status: 'external', takeover_state: 'standalone' }];
  const task = { action: 'ci.takeover', kind: 'ci', device_id: 'a', binding: runner.id, state: 'succeeded', ref: ci.id, revision: ci.revision };
  const { page, field, click, call, calls } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external } } }),
    tasks: r => r.fulfill({ json: { items: [{ ...task, device_id: 'b', ref: other.id }, { ...task, binding: 'unrelated', ref: other.id },
      { ...task, ref: other.id, updated_at: '2026-01-01T00:00:00Z' }, { ...task, updated_at: '2026-01-02T00:00:00Z' }] } }),
    list: r => r.fulfill({ json: { items: [other, prior] } }),
  }, 'v0.1.0-saas.26');
  await click('接管');
  await expect(field('source')).toHaveValue(ci.id);
  await expect(page.locator('.st-root')).toContainText('成功接管');
  await click('预览变更');
  await expect(page.locator('.st-root')).toContainText('执行接管时核对仓库权限和原注册');
  assert.ok(!calls.some(c => c.op === 'takeover_check' || c.op === 'deploy'));
  await click('确认接管');
  const request = await call('deploy');
  assert.equal(request.id, ci.id);
  assert.equal(request.input.id, runner.id);
});

const externalRunner = { ...runner, managed: false, status: 'external', takeover_state: 'standalone' };
const generic = { ...ci, id: 'general', name: '通用来源', repo: '' };
const ownerSource = { ...generic, id: 'owner-token', name: 'OwNeR', auth_type: 'app_token', revision: 2 };
const takeoverTask = { id: 'attempt', action: 'ci.takeover', kind: 'ci', device_id: 'a', binding: runner.id,
  ref: ci.id, name: ci.name, revision: ci.revision, state: 'failed', error: 'ci_source_forbidden' };
const foundRunner = r => r.fulfill({ json: { result: { external: [externalRunner] } } });
const checkPayload = s => ({ op: 'takeover_check', kind: 'ci', id: s.id, revision: s.revision, devices: ['a'], input: { id: runner.id } });

test('CI defaults use eligible repo or owner matches, excluding failed attempts in either list order', async t => {
  const pinned = { ...ci, scope: 'repo', target: ci.repo, repo: '', base_url: 'https://GitHub.com/' };
  const duplicate = { ...generic, id: 'second', name: '第二个来源' };
  const succeeded = { ...takeoverTask, state: 'succeeded', error: '', updated_at: '2026-01-01T00:00:00Z' };
  const cases = [
    { sources: [generic, ownerSource, pinned], id: pinned.id },
    { sources: [generic, ownerSource, { ...pinned, target: 'other/project' }], id: ownerSource.id },
    { sources: [pinned, ownerSource], tasks: [succeeded, { ...takeoverTask, updated_at: '2026-01-02T00:00:00Z' }], id: ownerSource.id },
    { sources: [pinned, ownerSource], tasks: [{ ...takeoverTask, error: 'ci_not_allowed' }], id: ownerSource.id },
    { sources: [pinned], tasks: [takeoverTask], id: '' },
    { sources: [generic, ownerSource], tasks: [{ ...takeoverTask, ref: ownerSource.id, revision: 2 }], id: '' },
    { sources: [generic, ownerSource], tasks: [{ ...takeoverTask, ref: ownerSource.id, revision: 2, error: 'ci_busy' }], id: ownerSource.id },
    { sources: [generic, ownerSource], tasks: [{ ...takeoverTask, ref: ownerSource.id, revision: 1 }], id: ownerSource.id },
    { sources: [generic, duplicate], tasks: [{ ...succeeded, ref: generic.id, revision: 1 }], id: '' },
    { sources: [generic, duplicate], tasks: [{ ...succeeded, ref: generic.id, runner_name: 'BUILD' }], id: '' },
    { sources: [generic, duplicate], tasks: [generic, duplicate].map(s => ({ ...succeeded, ref: s.id })), id: '' },
    { sources: [generic, duplicate], tasks: [{ ...takeoverTask, ref: generic.id }, { ...takeoverTask, ref: duplicate.id }], id: '' },
    { sources: [ownerSource, { ...duplicate, name: 'OWNER' }], id: '' },
    { sources: [ci, { ...duplicate, repo: ci.repo }], id: '' },
    { sources: [generic, { ...duplicate, name: 'owner-dev' }], id: '' },
  ];
  let sources, tasks = [];
  const { page, field, click, calls } = await setup(t, 'ci/a', {
    'ci.list': foundRunner,
    tasks: r => r.fulfill({ json: { items: tasks } }),
    list: r => r.fulfill({ json: { items: sources } }),
  }, 'v0.1.0-saas.27');
  for (const c of cases) {
    tasks = c.tasks || [];
    for (sources of [c.sources, [...c.sources].reverse()]) {
      if (calls.some(c => c.op === 'list')) await click('返回');
      await click('接管');
      await expect(field('source')).toHaveValue(c.id);
      await expect(page.getByText('仓库 · ' + ci.repo + ' · 本机环境')).toBeVisible();
      await expect(field('target')).toHaveCount(0);
      const preview = page.getByRole('button', { name: '预览变更' });
      if (c.id) await expect(preview).toBeEnabled();
      else await expect(preview).toBeDisabled();
      if (c.id === ownerSource.id) await expect(page.locator('.st-root')).toContainText('来源名与仓库所有者相同');
      if (!c.id) await expect(page.locator('.st-root')).toContainText('请选择有权读取');
    }
  }
  assert.ok(calls.every(c => ['ci.list', 'tasks', 'list'].includes(c.action || c.op)));
});

test('CI folds GitHub service and repository case and preserves the exact runner name', async t => {
  const external = { ...externalRunner, target: 'OwnER/ProJect', name: 'Mac-Build_01' };
  const pinned = { ...ci, scope: 'repo', repo: 'OWNER/PROJECT', target: 'OWNER/PROJECT', base_url: 'https://GitHub.com/' };
  const { page, field, click, call, calls } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external: [external] } } }),
    list: r => r.fulfill({ json: { items: [generic, pinned,
      { ...pinned, id: 'repo-mismatch', repo: 'owner/other' }, { ...pinned, id: 'target-mismatch', target: 'other/project' },
      { ...pinned, id: 'org', scope: 'org', target: 'owner', repo: '' }, { ...pinned, id: 'missing', has_secret: false }] } }),
    takeover_check: r => r.fulfill({ json: { item: { ok: true } } }),
  }, 'v0.1.0-saas.27');
  await click('接管');
  await expect(field('source')).toHaveValue(pinned.id);
  await expect(field('source').locator('option')).toHaveText([generic.name, pinned.name]);
  await expect(page.getByText(external.name, { exact: true })).toBeVisible();
  await expect(page.getByText('仓库 · ' + external.target + ' · 本机环境')).toBeVisible();
  await click('预览变更');
  await expect(page.locator('.st-root')).toContainText('仓库 · ' + external.target);
  await expect(page.locator('.st-root')).toContainText(external.name);
  assert.deepEqual(calls.filter(c => c.op === 'takeover_check'), [checkPayload(pinned)]);
  await click('确认接管');
  assert.deepEqual((await call('deploy')).input, { id: external.id, mode: 'host', preserve_registration: true, runner_name: external.name });
});

test('CI checks exactly the selected source on preview and confirms the same original registration', async t => {
  const alternative = { ...generic, id: 'second', name: '发布来源', revision: 9 };
  const { page, field, click, calls, call, mobile } = await setup(t, 'ci/a', {
    'ci.list': foundRunner,
    list: r => r.fulfill({ json: { items: [generic, alternative] } }),
    takeover_check: r => r.fulfill({ json: { item: { ok: true } } }),
  }, 'v0.1.0-saas.27');
  await click('接管');
  await expect(field('source')).toHaveValue('');
  await expect(page.getByRole('button', { name: '预览变更' })).toBeDisabled();
  await field('source').selectOption(alternative.id);
  const view = page.locator('.st-root');
  await expect(view).toContainText('仅使用「发布来源」');
  await expect(view).toContainText('只读核对仓库权限和原注册');
  assert.deepEqual(calls.map(c => c.op || c.action), ['ci.list', 'tasks', 'list']);
  await click('预览变更');
  await expect(view).toContainText('已使用「发布来源」通过只读预检');
  assert.deepEqual(calls.slice(3), [checkPayload(alternative)]);
  await click('返回修改');
  await field('source').selectOption(generic.id);
  await expect(view).toContainText('仅使用「通用来源」');
  await click('预览变更');
  for (const text of ['通用来源 · 版本 4', '执行账户 · builder', ci.repo, runner.name, '保留原注册', '甲设备']) await expect(view).toContainText(text);
  await expect(view).not.toContainText('发布来源');
  assert.deepEqual(calls.slice(3), [checkPayload(alternative), checkPayload(generic)]);
  await mobile();
  await click('确认接管');
  const { request_id, ...deploy } = await call('deploy');
  assert.deepEqual(deploy, { ...checkPayload(generic), op: 'deploy', takeover: true,
    input: { id: runner.id, mode: 'host', preserve_registration: true, runner_name: runner.name } });
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
});

const takeoverErrors = {
  ci_source_mismatch: '来源与目标不符', ci_source_unauthorized: 'GitHub 凭据已失效',
  ci_source_forbidden: '无权读取该仓库的运行器列表', ci_registration_missing: '原注册已失效',
  ci_runner_mismatch: '注册编号或名称不符', ci_provider_limited: '限流', ci_busy: '忙碌',
  ci_unavailable: '运行器服务暂不可用', ci_not_allowed: '来源的仓库权限',
};

test('CI preflight explains each failure and requires a positive item receipt on newer Agents', async t => {
  let reply;
  const { page, field, click, calls } = await setup(t, 'ci/a', {
    'ci.list': foundRunner,
    list: r => r.fulfill({ json: { items: [generic, ci] } }),
    takeover_check: r => reply ? r.fulfill(reply) : r.abort('failed'),
  }, 'v0.1.0-saas.100');
  await click('接管');
  const alert = page.getByRole('alert');
  const preview = page.getByRole('button', { name: '预览变更' });
  const confirm = page.getByRole('button', { name: '确认接管' });
  async function reject(response, hint) {
    reply = response;
    await field('source').selectOption(ci.id);
    await expect(alert).toBeHidden();
    const before = calls.length;
    await click('预览变更');
    await expect(alert).toContainText(hint);
    await expect(confirm).toHaveCount(0);
    assert.deepEqual(calls.slice(before), [checkPayload(ci)]);
  }
  for (const [error, hint] of Object.entries(takeoverErrors)) {
    await reject({ status: 409, json: { error } }, hint);
    if (error.startsWith('ci_source_') || error === 'ci_not_allowed') {
      await expect(field('source')).toHaveValue('');
      await expect(preview).toBeDisabled();
      await expect(alert).not.toContainText('升级');
    }
  }
  for (const json of [{}, { ok: true }, { item: {} }, { item: { ok: false } }, { item: { ok: 'true' } },
    { item: { ok: 1 } }, { item: { ok: true, extra: 'unexpected' } }]) {
    await reject({ json }, '只读预检未通过');
  }
  await reject({ json: { item: { ok: true, error: 'ci_registration_missing' } } }, '原注册已失效');
  await reject(null, '只读预检未完成');
  await click('刷新');
  await click('接管');
  await expect(field('source')).toHaveValue('');
  await expect(preview).toBeDisabled();
  await field('source').selectOption(generic.id);
  reply = { json: { item: { ok: true } } };
  await click('预览变更');
  await expect(confirm).toBeEnabled();
  assert.deepEqual(calls.at(-1), checkPayload(generic));
  assert.ok(!calls.some(c => c.op === 'deploy' || c.op === 'retry'));
});

test('CI disambiguates identical source names and ignores repeated preview clicks during preflight', async t => {
  const other = { ...generic, id: 'second' };
  let finish;
  const pending = new Promise(resolve => { finish = resolve; });
  const { page, field, click, call, calls } = await setup(t, 'ci/a', {
    'ci.list': foundRunner,
    list: r => r.fulfill({ json: { items: [generic, other] } }),
    takeover_check: async r => { await pending; return r.fulfill({ json: { item: { ok: true } } }); },
  }, 'v0.1.0-saas.27');
  await click('接管');
  await expect(field('source').locator('option')).toHaveText(['请选择 GitHub 来源', '通用来源 · general', '通用来源 · second']);
  await field('source').selectOption(other.id);
  await expect(page.locator('.st-root')).toContainText('仅使用「通用来源 · second」');
  await page.getByRole('button', { name: '预览变更' }).evaluate(b => { b.click(); b.click(); });
  assert.deepEqual(await call('takeover_check'), checkPayload(other));
  const submit = page.getByRole('button', { name: '确认接管' });
  await expect(submit).toHaveCount(0);
  finish();
  await expect(submit).toBeEnabled();
  await expect(page.locator('.st-root')).toContainText('通用来源 · second · 版本 4');
  assert.deepEqual(calls.filter(c => c.op === 'takeover_check'), [checkPayload(other)]);
  assert.ok(!calls.some(c => c.op === 'deploy'));
});

test('CI uses the live Agent report first and falls back only for absent or invalid versions', async t => {
  for (const [last, reported, supported] of [
    ['v0.1.0-saas.24', 'v0.1.0-saas.27', true],
    ['v0.1.0-saas.27', 'v0.1.0-saas.26', false],
    ['v0.1.0-saas.27', 'dev', true],
    ['v0.1.0-saas.25', 'v0.1.0-saas.027', false],
    ['dev', 'v0.1.0-saas.30', true],
  ]) {
    const { page, field, calls, click } = await setup(t, 'ci/a', {
      'ci.list': foundRunner,
      takeover_check: r => r.fulfill({ json: { item: { ok: true } } }),
    }, last);
    await page.evaluate(version => window.reportVersion(version), reported);
    await click('接管');
    await expect(field('source')).toHaveValue(ci.id);
    await expect(page.locator('.st-root')).toContainText(supported ? '仅使用「工作来源」' : '执行接管时核对');
    await click('预览变更');
    await expect(page.getByRole('button', { name: '确认接管' })).toBeEnabled();
    await expect(page.locator('.st-root')).toContainText(supported ? '通过只读预检' : '执行接管时核对');
    assert.deepEqual(calls.filter(c => c.op === 'takeover_check'), supported ? [checkPayload(ci)] : []);
    assert.ok(!calls.some(c => c.op === 'deploy'));
  }
});

test('CI rechecks the Agent version before confirmation and keeps a failed source out of the default', async t => {
  const { page, click, field, calls } = await setup(t, 'ci/a', {
    'ci.list': foundRunner,
    takeover_check: r => r.fulfill({ json: { item: { ok: true } } }),
    deploy: r => r.fulfill({ status: 409, json: { error: 'ci_source_unauthorized' } }),
  }, 'v0.1.0-saas.26');
  await click('接管');
  await click('预览变更');
  await page.evaluate(() => window.reportVersion('v0.1.1-saas.1'));
  await click('确认接管');
  await expect(page.getByRole('alert')).toContainText('设备版本已变化');
  assert.ok(!calls.some(c => ['deploy', 'takeover_check'].includes(c.op)));
  await click('返回修改');
  await click('返回');
  await click('接管');
  await click('预览变更');
  await click('确认接管');
  await expect(page.getByRole('alert')).toContainText('GitHub 凭据已失效');
  await expect(page.getByRole('button', { name: '确认接管' })).toBeDisabled();
  await click('重新选择来源');
  await expect(field('source')).toHaveValue('');
  await expect(page.getByRole('button', { name: '预览变更' })).toBeDisabled();
  assert.deepEqual(calls.filter(c => c.op === 'takeover_check'), [checkPayload(ci)]);
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
});

test('CI failed takeover tasks distinguish provider, permission, and registration errors', async t => {
  const items = Object.keys(takeoverErrors).map(error => ({ ...takeoverTask, id: error, error, can_retry: true }));
  const { page, calls, click, field } = await setup(t, 'tasks', {
    tasks: r => r.fulfill({ json: { items } }),
    list: r => r.fulfill({ json: { items: [ci, ownerSource] } }),
    'ci.list': foundRunner,
    takeover_check: r => r.fulfill({ json: { item: { ok: true } } }),
  }, 'v0.1.0-saas.27');
  const row = error => page.locator('.event-row').filter({ has: page.getByText(error, { exact: true }) });
  for (const [error, hint] of Object.entries(takeoverErrors)) {
    await expect(row(error)).toContainText(hint);
    if (error.startsWith('ci_source_') || error === 'ci_not_allowed') {
      await expect(row(error).getByRole('button', { name: '重试', exact: true })).toHaveCount(0);
      await expect(row(error).getByRole('button', { name: '重新选择来源' })).toBeEnabled();
    }
  }
  await row('ci_not_allowed').getByRole('button', { name: '重新选择来源' }).click();
  await expect(field('source')).toHaveValue(ownerSource.id);
  await expect(page.locator('.st-root h1')).toContainText('甲设备');
  assert.ok(!calls.some(c => c.op === 'takeover_check'));
  await click('预览变更');
  await expect(page.getByRole('button', { name: '确认接管' })).toBeEnabled();
  assert.deepEqual(calls.filter(c => c.op === 'takeover_check'), [checkPayload(ownerSource)]);
  assert.ok(!calls.some(c => c.op === 'retry' || c.op === 'deploy'));
});

test('CI isolates active takeovers by device and binding and blocks repeated confirmation', async t => {
  const external = ['queued', 'running', 'unknown', 'failed'].map(state =>
    ({ ...runner, id: 'external-' + state, managed: false, takeover_state: 'standalone', name: 'runner-' + state }));
  const items = external.map(({ id }, i) => ({ id: 'job-' + i, binding: id, device_id: 'a', kind: 'ci', action: 'ci.takeover',
    state: id.slice('external-'.length), ref: 'older-source' }));
  items.push({ ...items[0], id: 'other', binding: 'external-failed', device_id: 'b' });
  let finish;
  const response = new Promise(resolve => { finish = resolve; });
  const { page, click, calls, call } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external } } }),
    tasks: r => r.fulfill({ json: { items } }),
    deploy: async r => { await response; return r.fulfill({ status: 409, json: { error: 'ci_takeover_pending' } }); },
  });
  const buttons = page.getByRole('button', { name: '接管', exact: true });
  for (let i = 0; i < 3; ++i) await expect(buttons.nth(i)).toBeDisabled();
  await buttons.last().click();
  await click('预览变更');
  const submit = page.getByRole('button', { name: '确认接管' });
  await submit.evaluate(b => { b.click(); b.click(); });
  const request = await call('deploy');
  assert.deepEqual(request.input, { id: 'external-failed', mode: 'host', preserve_registration: true, runner_name: 'runner-failed' });
  await expect(submit).toBeDisabled();
  finish();
  await expect(page.getByRole('alert')).toContainText('已有接管任务');
  await expect(submit).toBeDisabled();
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
});

test('CI keeps managed instances available while task history is unavailable and rechecks on discovery', async t => {
  const external = [{ ...runner, managed: false, id: 'ext-1', name: '', takeover_state: 'stopped' }];
  let reads = 0;
  const { page, click, call, field, calls } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { runners: [runner], external } } }),
    'ci.discover': r => r.fulfill({ json: { result: { external } } }),
    tasks: r => ++reads === 1 ? r.fulfill({ status: 503, json: { error: 'storage_unavailable' } }) : r.fulfill({ json: { items: [] } }),
    deploy: r => r.fulfill({ json: { items: [{ id: 'latest-task' }] } }),
  });
  await expect(page.getByText(/暂时无法核对已有接管任务/)).toBeVisible();
  await expect(page.getByRole('button', { name: '暂停' })).toBeEnabled();
  await expect(page.getByRole('button', { name: '接管', exact: true })).toBeDisabled();
  await click('发现运行器');
  await click('接管');
  await expect(page.getByText('ext-1', { exact: true })).toBeVisible();
  await click('预览变更');
  await expect(page.locator('.st-root')).toContainText('已停止');
  await click('确认接管');
  assert.deepEqual((await call('deploy')).input, { id: 'ext-1', mode: 'host', preserve_registration: true });
  await expect(page.locator('.record-filters input')).toHaveValue('latest-task');
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
});

test('CI checks task history after a lost takeover response instead of posting a second task', async t => {
  const external = { ...runner, id: 'external-mac-build', managed: false, takeover_state: 'service' };
  const { page, click, calls } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external: [external] } } }),
    deploy: r => r.abort('failed'),
  });
  await click('接管');
  await click('预览变更');
  await expect(page.locator('.st-root')).toContainText('停止原启动服务');
  await click('确认接管');
  await expect(page.getByRole('alert')).toContainText('结果待确认');
  await expect(page.getByRole('button', { name: '确认接管' })).toBeDisabled();
  await click('查看接管任务');
  await expect(page.locator('.record-filters input')).toHaveValue(external.id);
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
});

test('CI switches between target choices and manual entry as the source changes', async t => {
  const { page, click, field, calls, call } = await setup(t, 'ci/a', {
    list: r => r.fulfill({ json: { items: [{ ...ci, repo: '' }, { ...ci, id: 'manual', repo: '', auth_type: 'registration_token' }] } }),
    targets: r => r.fulfill({ json: { item: { targets: [{ scope: 'repo', target: ci.repo }] } } }),
  });
  await click('添加运行器');
  await click('读取授权目标');
  await click('仓库 · owner/project');
  await expect(manualFields(page)).toHaveCount(0);
  await expect(field('target')).toHaveValue(ci.repo);
  await field('source').selectOption('manual');
  await expect(field('target')).toBeVisible();
  await expect(field('target')).toHaveValue('');
  await expect(page.getByRole('button', { name: '读取授权目标' })).toBeHidden();
  await field('target').fill('owner/next');
  await field('scope').selectOption('org');
  await expect(field('target')).toHaveValue('');
  await field('target').fill('owner');
  await click('预览变更');
  await expect(page.locator('.st-root')).toContainText('组织 · owner');
  assert.ok(!calls.some(c => c.op === 'deploy'));
  await click('确认绑定');
  const result = await call('deploy');
  assert.equal(result.id, 'manual');
  assert.equal(result.input.scope, 'org');
  assert.equal(result.input.target, 'owner');
});

test('CI probes use a versioned source and validate exactly the proposed installation', async t => {
  const { page, click, field, call, calls } = await setup(t, 'ci', {
    list: r => r.fulfill({ json: { items: [{ ...ci, repo: '' }] } }),
    test: r => r.fulfill({ json: { item: { ok: true } } }),
    targets: r => r.fulfill({ json: { item: { targets: [ci.repo, 'other/repo', 'team/app', 'team/ui', 'team/cli', 'team/api']
      .map(target => ({ scope: 'repo', target })) } } }),
    validate: r => r.fulfill({ json: { item: { mode: 'host', account: 'builder' } } }),
  });
  const ref = { kind: 'ci', id: ci.id, revision: ci.revision, devices: ['a'] };
  await click('验证连接');
  await click('发起验证');
  await expect(page.getByText('来源连接成功')).toBeVisible();
  assert.deepEqual(await call('test'), { ...ref, op: 'test' });
  await click('返回');
  await click('添加运行器');
  await page.getByLabel(/乙设备/).check();
  await click('读取授权目标');
  await expect(page.getByRole('alert')).toContainText('在线设备');
  assert.ok(!calls.some(c => c.op === 'targets'));
  await page.getByLabel(/乙设备/).uncheck();
  await page.getByLabel(/甲设备/).check();
  await click('读取授权目标');
  assert.deepEqual(await call('targets'), { ...ref, op: 'targets' });
  await field('filter').fill('project');
  await expect(page.getByText('仓库 · other/repo')).toHaveCount(0);
  await click('仓库 · owner/project');
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await field('name').fill('-invalid');
  await click('验证配置');
  await expect(page.getByRole('alert')).toContainText('运行器名称');
  await field('name').fill('build');
  await field('labels').fill('mac, invalid!');
  await click('验证配置');
  await expect(page.getByRole('alert')).toContainText('标签');
  await field('labels').fill('mac, linux');
  await expect(field('concurrency').locator('option')).toHaveText(['1', '2', '3', '4', '5', '6', '7', '8']);
  assert.ok(!calls.some(c => c.op === 'validate'));
  await field('concurrency').selectOption('2');
  await field('mode').selectOption('host');
  await click('验证配置');
  const input = { name: 'build', labels: ['mac', 'linux'], concurrency: 2, mode: 'host', scope: 'repo', target: ci.repo, autostart: true, keep_awake: true };
  assert.deepEqual(await call('validate'), { ...ref, op: 'validate', input });
  await expect(page.getByText(/执行账户 builder/)).toBeVisible();
  await click('预览变更');
  await expect(page.getByText(/执行账户 builder/)).toBeVisible();
  await click('确认绑定');
  const { request_id, ...deploy } = await call('deploy');
  assert.deepEqual(deploy, { ...ref, op: 'deploy', input });
});

test('CI restricts takeover to eligible GitHub sources and respects adopted lifecycle', async t => {
  const { page, click, field, call } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { runners: [{ ...runner, status: 'starting', adopted: true }],
      external: [{ ...externalRunner, id: 'busy', status: 'busy' }, { ...externalRunner, id: 'idle', status: 'idle' }] } } }),
    list: r => r.fulfill({ json: { items: [ci, { ...ci, id: 'app', auth_type: 'app_token', repo: '' },
      { ...ci, id: 'wrong', repo: 'different/repo' }, { ...ci, id: 'token', auth_type: 'registration_token' },
      { ...ci, id: 'disabled', disabled: true }, { ...ci, id: 'expired', expires_at: '2020-01-01T00:00:00Z' },
      { ...ci, id: 'host', base_url: 'https://other.invalid' }, { ...ci, id: 'vendor', provider: 'gitea', auth_type: 'api_token' }] } }),
  });
  await expect(page.getByText('启动中')).toBeVisible();
  await expect(page.getByRole('button', { name: '升级' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: '接管', exact: true }).first()).toBeDisabled();
  await page.getByRole('button', { name: '接管', exact: true }).last().click();
  await expect(field('source').locator('option')).toHaveCount(2);
  assert.deepEqual(await field('source').locator('option').evaluateAll(nodes => nodes.map(n => n.value)), [ci.id, 'app']);
  await click('返回');
  let message;
  page.once('dialog', d => { message = d.message(); return d.accept(); });
  await click('解绑');
  assert.match(message, /保留原注册目录/);
  assert.match(message, /厂商侧的注册记录会保留/);
  assert.deepEqual((await call('ci.unbind')).input, { id: runner.id });
});

test('CI unbind describes local files and vendor registration before confirmation', async t => {
  for (const provider of ['github', 'gitlab', 'gitea', 'forgejo']) {
    const { page, click, calls } = await setup(t, 'ci/a', {
      'ci.list': r => r.fulfill({ json: { result: { runners: [{ ...runner, provider }] } } }),
    });
    let message;
    page.once('dialog', d => { message = d.message(); return d.dismiss(); });
    await click('解绑');
    assert.match(message, /删除本机托管目录/);
    assert.match(message, provider === 'gitlab' ? /只注销本机的 Runner Manager/ : /厂商侧的注册记录会保留/);
    assert.ok(!calls.some(c => c.action === 'ci.unbind'));
  }
});

test('rolled-back tasks present an actionable status and use a fresh retry key', async t => {
  const { page, click, call } = await setup(t, 'tasks', {
    tasks: r => r.fulfill({ json: { items: [{ id: 'port-test', name: '端口变更', kind: 'template', device_id: 'a',
      revision: 2, state: 'failed', error: 'config_rolled_back' }] } }),
  });
  await expect(page.getByText(/设备已恢复原配置/)).toBeVisible();
  page.once('dialog', d => d.accept());
  await click('重试');
  const retry = await call('retry');
  assert.equal(retry.id, 'port-test');
  assert.match(retry.request_id, /^[a-f0-9]{32}$/);
});

test('CI tasks identify runners, honor server retry restrictions and retain legacy safeguards', async t => {
  const base = { name: ci.name, kind: 'ci', action: 'ci.takeover', device_id: 'a', revision: 2, state: 'failed',
    error: 'ci_not_allowed', runner_name: 'mac-release', binding: 'external-' + 'ab'.repeat(32) };
  const items = [
    { ...base, id: 'stale', can_retry: false },
    { ...base, id: 'legacy', runner_name: '', binding: 'external-' + 'cd'.repeat(32), error: 'ci_busy' },
    { ...base, id: 'uncertain', error: 'result_unknown', can_retry: true },
    { ...base, id: 'ambiguous', action: 'ci.install', error: 'ci_failed' },
    { ...base, id: 'queued', state: 'queued', error: '', can_retry: false },
    { ...base, id: 'unverified', error: 'ci_runner_unverified', can_retry: false },
    { ...base, id: 'unavailable', error: 'ci_service_unavailable', can_retry: false },
    { ...base, id: 'timeout', error: 'ci_handoff_timeout', can_retry: false },
    { ...base, id: 'denied', action: 'ci.install', error: 'ci_not_allowed', can_retry: false },
  ];
  const { page, call, mobile } = await setup(t, 'tasks', { tasks: r => r.fulfill({ json: { items } }) });
  const rows = page.locator('.event-row');
  const row = id => rows.filter({ has: page.getByText(id, { exact: true }) });
  await expect(row('stale')).toContainText('mac-release');
  await expect(row('stale')).toContainText(ci.name);
  await expect(row('stale')).toContainText('来源的仓库权限');
  await expect(row('stale')).not.toContainText('升级');
  await expect(row('stale').getByRole('button', { name: '重新选择来源' })).toBeEnabled();
  await expect(row('denied')).toContainText('权限');
  await expect(row('denied')).not.toContainText('接管');
  await expect(row('unverified')).toContainText('无法核验运行器的目录、程序或进程');
  await expect(row('unverified')).toContainText('目录联接、账户权限');
  await expect(row('unavailable')).toContainText('服务');
  await expect(row('timeout')).toContainText('超时');
  await expect(row('legacy')).toContainText('external-cd');
  await expect(row('legacy')).toContainText('忙碌');
  await expect(page.getByRole('button', { name: '重试', exact: true })).toHaveCount(1);
  await expect(row('queued').getByRole('button', { name: '取消' })).toBeEnabled();
  await mobile();
  const search = page.locator('.record-filters input');
  await search.fill('MAC-RELEASE');
  await expect(row('legacy')).toHaveCount(0);
  await search.fill(items[1].binding);
  await expect(rows).toHaveCount(1);
  let message;
  page.once('dialog', d => { message = d.message(); return d.accept(); });
  await row('legacy').getByRole('button', { name: '重试' }).click();
  assert.equal((await call('retry')).id, 'legacy');
  assert.match(message, /external-cd/);
});

test('CI refreshes stale task controls after a conflicting retry and preserves the runner filter', async t => {
  let eligible = true;
  const { page, click, calls } = await setup(t, 'tasks', {
    tasks: r => r.fulfill({ json: { items: [{ id: 'old', action: 'ci.takeover', kind: 'ci', name: ci.name, revision: 1,
      runner_name: 'mac-1', binding: 'external-1', state: 'failed', error: 'ci_busy', device_id: 'a', can_retry: eligible }] } }),
    retry: r => { eligible = false; return r.fulfill({ status: 409, json: { error: 'task_conflict' } }); },
  });
  await page.locator('.record-filters input').fill('mac-1');
  page.once('dialog', d => { assert.match(d.message(), /mac-1/); return d.accept(); });
  await click('重试');
  await expect(page.getByRole('alert')).toContainText('任务状态已变化');
  await expect(page.locator('.event-row')).toContainText('此任务不可重试');
  await expect(page.getByRole('button', { name: '重试', exact: true })).toHaveCount(0);
  await expect(page.locator('.record-filters input')).toHaveValue('mac-1');
  assert.equal(calls.filter(c => c.op === 'retry').length, 1);
});

test('CI audit and source history resolve takeover identity without replacing the recorded result', async t => {
  const task = { id: 'takeover-id', device_id: 'a', kind: 'ci', action: 'ci.takeover', state: 'succeeded',
    name: ci.name, revision: ci.revision, ref: ci.id, binding: 'external-42', runner_name: 'mac-builder' };
  const { page, click, mobile } = await setup(t, 'audit', {
    audit: r => r.fulfill({ json: { items: [
      { id: task.id, device_id: 'a', action: task.action, state: 'complete', error: 'ci_runner_unverified' },
      { id: 'older-id', device_id: 'a', action: task.action, state: 'queued', binding: 'external-old', runner_name: 'old-mac' },
      { id: task.id, device_id: 'b', action: task.action, state: 'queued' },
    ] } }),
    tasks: r => r.fulfill({ json: { items: [task] } }),
  });
  const rows = page.locator('.event-row');
  await expect(rows.first()).toContainText('mac-builder');
  await expect(rows.first()).toContainText('无法核验');
  await expect(rows.first()).toContainText('失败');
  await expect(rows.nth(1)).toContainText('old-mac');
  await expect(rows.last()).not.toContainText('mac-builder');
  await expect(page.getByRole('button', { name: '重试' })).toHaveCount(0);
  await page.locator('.record-filters input').fill('external-42');
  await expect(rows).toHaveCount(1);
  await mobile();
  await click('更多功能');
  await page.locator('[data-kind="ci"]').click();
  await expect(page.locator('#nav-services')).toBeHidden();
  await click('关联任务');
  await expect(page.locator('.st-root')).toContainText('mac-builder');
  await expect(page.locator('.st-root')).toContainText('已完成');
});

test('CI GitLab, Gitea and Forgejo source fields stay provider-specific', async t => {
  const { page, click, field, call, calls } = await setup(t, 'ci');
  await click('新建运行器来源');
  await field('provider').selectOption('gitlab');
  await expect(field('uuid')).toBeHidden();
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await field('name').fill('project');
  await field('scope').selectOption('project');
  await field('repo').fill('owner/project');
  await field('secret').fill('test-value');
  await click('保存');
  await expect(page.getByRole('alert')).toContainText('数字 ID');
  await field('repo').fill('27');
  await click('保存');
  assert.deepEqual((await call('save')).data, { disabled: false, provider: 'gitlab', auth_type: 'runner_token', base_url: 'https://gitlab.com',
    name: 'project', scope: 'project', target: '27', secret: 'test-value' });
  await click('新建运行器来源');
  await field('provider').selectOption('gitea');
  await field('auth_type').selectOption('api_token');
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await field('scope').selectOption('instance');
  await expect(field('repo')).toBeDisabled();
  await field('secret').fill('previous');
  await field('provider').selectOption('forgejo');
  await expect(field('secret')).toHaveValue('');
  await field('auth_type').selectOption('runner_secret');
  await field('name').fill('Forgejo');
  await field('base_url').fill('https://forge.invalid');
  await field('scope').selectOption('user');
  await field('repo').fill('builder');
  await field('secret').fill('shared');
  await field('uuid').fill('bad-uuid');
  await click('保存');
  await expect(page.getByRole('alert')).toContainText('UUID');
  const uuid = 'abcd1234-1234-4321-1234-123456789abc';
  await field('uuid').fill(uuid);
  await click('保存');
  await expect.poll(() => calls.filter(c => c.op === 'save').length).toBe(2);
  assert.deepEqual((await call('save')).data, { disabled: false, provider: 'forgejo', auth_type: 'runner_secret', uuid,
    base_url: 'https://forge.invalid', name: 'Forgejo', scope: 'user', target: 'builder', secret: 'shared' });
});

test('Pi model discovery imports display names and checks the device revision before testing', async t => {
  const { page, click, field, call } = await setup(t, 'pi', {
    'pi.discover': r => r.fulfill({ json: { result: { models: ['gamma', 'sk-invalid'], model_names: { gamma: '新模型' }, truncated: true } } }),
    'pi.test': r => r.fulfill({ json: { result: { ok: true, model: 'alpha', latency_ms: 87 } } }),
  });
  await click('测试连接');
  await click('发起测试');
  await expect(page.getByText(/87 毫秒/)).toBeVisible();
  assert.deepEqual((await call('pi.test')).input, { profile_id: pi.id, model: 'alpha' });
  await click('返回');
  await click('编辑');
  await page.getByText('从已下发的配置获取模型').click();
  await click('获取模型');
  await expect(page.getByText(/仅显示部分模型/)).toBeVisible();
  await expect(page.getByText('sk-invalid')).toHaveCount(0);
  await page.getByLabel('新模型 · gamma').check();
  await click('添加所选模型');
  await field('default_model').selectOption('gamma');
  await click('保存');
  assert.deepEqual((await call('pi.discover')).input, { profile_id: pi.id });
  const { data } = await call('save');
  assert.deepEqual(data.models, ['alpha', 'beta', 'gamma']);
  assert.deepEqual(data.model_names, { gamma: '新模型' });
  assert.equal(data.default_model, 'gamma');
});

test('Pi reconnects a device, checks its runtime and revokes through a versioned control task', async t => {
  let attempts = 0;
  const { page, click, call, calls } = await setup(t, 'pi/b', {
    'pi.runtime': r => r.fulfill({ json: { result: { ok: false, bundle: true, minimum_node: '22.19.0', node_version: '20.0.0', install_url: 'https://untrusted.invalid' } } }),
    revoke: r => ++attempts === 1 ? r.fulfill({ status: 503, json: { error: 'untrusted diagnostics' } }) : r.fulfill({ json: { items: [] } }),
  });
  await expect(page.getByText('等待设备上线', { exact: true })).toBeVisible();
  assert.equal(calls.length, 0);
  await page.evaluate(() => window.connect(true));
  await expect(page.getByText('原会话')).toBeVisible();
  assert.equal((await call('pi.sessions')).device_id, 'b');
  await click('模型与配置');
  await page.locator('.st-bar', { hasText: '乙设备' }).getByRole('button', { name: '检查运行环境' }).click();
  await expect(page.getByText(/最低版本 22.19.0/)).toBeVisible();
  await expect(page.getByText('下载 Node.js')).toHaveAttribute('href', 'https://nodejs.org/en/download');
  await click('撤销');
  await page.getByLabel(/乙设备/).check();
  page.on('dialog', d => d.accept());
  await click('确认撤销');
  await expect(page.getByRole('alert')).toContainText('核对状态');
  await expect(page.locator('body')).not.toContainText('untrusted diagnostics');
  await click('确认撤销');
  await expect.poll(() => attempts).toBe(2);
  const first = calls.find(c => c.op === 'revoke');
  const { request_id, ...payload } = await call('revoke');
  assert.equal(request_id, first.request_id);
  assert.deepEqual(payload, { op: 'revoke', kind: 'pi', devices: ['b'], id: pi.id, revision: pi.revision });
  assert.ok(!calls.some(c => c.action === 'pi.remove'));
});

test('Pi search, paging, rename and delete stay on the device', async t => {
  const { page, click, field, call } = await setup(t, 'pi/a', {
    'pi.sessions': (r, { input }) => r.fulfill({ json: { result: { total: input.query ? 1 : 13,
      sessions: input.query || input.offset ? [session] : Array.from({ length: 12 }, (_, i) => ({ ...session, id: 'item' + i, title: '历史' + i })) } } }),
  });
  await click('下一页');
  await expect(page.getByText('第 2 页')).toBeVisible();
  assert.equal((await call('pi.sessions')).input.offset, 12);
  await field('search').fill('原会话');
  await click('搜索');
  await expect(page.getByText('第 2 页')).toHaveCount(0);
  assert.deepEqual((await call('pi.sessions')).input, { query: '原会话', offset: 0, limit: 12 });
  await page.getByText('原会话').click();
  page.once('dialog', d => d.accept('自定标题'));
  await click('重命名');
  assert.deepEqual((await call('pi.rename')).input, { session_id: 'old', title: '自定标题' });
  await expect(page.getByText('自定标题')).toHaveCount(2);
  page.once('dialog', d => d.accept());
  await click('删除对话');
  await expect(page.getByText('开始对话')).toBeVisible();
  assert.deepEqual((await call('pi.delete')).input, { session_id: 'old' });
});

test('Pi split UTF-8, stop, incomplete streams, failed regeneration and navigation cancellation', async t => {
  const { page, field, click } = await setup(t, 'pi/a');
  await page.getByText('原会话').click();
  await expect(page.getByText('原回复')).toBeVisible();
  await page.evaluate(() => {
    const fetch = window.fetch;
    window.aborts = 0;
    window.fetch = (url, options) => {
      if (url !== '/v1/pi/chat') return fetch(url, options);
      const { input } = JSON.parse(options.body);
      return Promise.resolve(new Response(new ReadableStream({
        start(controller) {
          const emit = obj => {
            for (const b of new TextEncoder().encode(JSON.stringify(obj))) controller.enqueue(Uint8Array.of(b));
          };
          emit({ delta: '分片测试🙂' });
          controller.enqueue(Uint8Array.of(10));
          if (input.text === 'stop') {
            options.signal.addEventListener('abort', () => { window.aborts++; controller.error(options.signal.reason); });
            return;
          }
          if (input.regenerate) emit({ error: 'pi_failed' });
          if (input.text === 'finish') emit({ result: { session_id: 'old' } });
          controller.close();
        },
      })));
    };
  });
  const send = async text => { await field('text').fill(text); await click('发送'); };
  await send('stop');
  await expect(page.getByText('分片测试🙂')).toBeVisible();
  await click('停止生成');
  await expect(page.getByRole('alert')).toContainText('已停止生成');
  await expect(field('text')).toHaveValue('stop');
  assert.equal(await page.evaluate(() => window.aborts), 1);
  await send('disconnect');
  await expect(page.getByRole('alert')).toContainText('回复已中断');
  await click('重新生成');
  await expect(page.getByRole('alert')).toContainText('Pi 请求失败');
  await expect(page.getByText('原回复')).toBeVisible();
  await expect(field('text')).toHaveValue('disconnect');
  await send('finish');
  await expect(page.locator('.st-prose').last()).toHaveText('分片测试🙂');
  await expect(page.locator('.st-message')).toHaveCount(4);
  await send('stop');
  await expect(page.getByRole('button', { name: '停止生成' })).toBeVisible();
  await click('模型与配置');
  await expect(page.getByText('工作模型')).toBeVisible();
  assert.equal(await page.evaluate(() => window.aborts), 2);
});

const evidence = process.env.STUDIO_EVIDENCE_DIR;
if (evidence) test('Studio screenshots in the isolated portal shell', async t => {
  const profiles = [pi, { ...pi, id: 'local', provider: 'local', name: '本机推理', revision: 1, models: ['qwen3:8b'],
    default_model: 'qwen3:8b', base_url: 'http://127.0.0.1:11434/v1', has_secret: false }];
  const sources = [ci, { id: 'forge', name: '内部构建', revision: 2, provider: 'forgejo', base_url: 'https://forge.invalid',
    scope: 'org', target: 'team', auth_type: 'runner_secret', has_secret: true, uuid: 'abcd1234-1234-4321-1234-123456789abc' }];
  const external = [{ ...runner, id: 'external-macos', name: 'macos-release', managed: false, takeover_state: 'standalone', labels: ['macos', 'arm64'] }];
  const jobs = [{ id: 'build-1024', source_name: ci.name, target: ci.repo, runner_name: runner.name, status: 'success',
    started_at: '2026-12-18T01:20:00Z', duration_ms: 32300, log_url: 'https://ci.invalid/log' }];
  const agent = result => r => r.fulfill({ json: { result } });
  const { page, click, field, calls } = await setup(t, 'pi', {
    list: (r, body) => r.fulfill({ json: { items: body.kind === 'pi' ? profiles : sources } }),
    'pi.sessions': agent({ sessions: [{ ...session, title: '统计成功的作业', updated_at: '2026-12-18T01:30:00Z' }], total: 1 }),
    'pi.history': agent({ messages: [{ role: 'user', text: '如何用 JavaScript 统计成功的构建作业？' },
      { role: 'assistant', text: '用 **filter** 筛选状态为 `success` 的作业，再读取数组长度。\n```js\nconst count = jobs.filter(job => job.status === "success").length;\n```' }] }),
    'ci.list': agent({ runners: [{ ...runner, mode: 'isolated', source: ci, autostart: true, keep_awake: true },
      { ...runner, source: ci, id: 'archive', name: 'archive', adopted: true, status: 'starting' }], external, jobs }),
    validate: r => r.fulfill({ json: { item: { account: 'builder', mode: 'isolated' } } }),
  });
  const capture = async name => {
    await expect(page.locator('.st-root [inert]')).toHaveCount(0);
    await expect(page.locator('.st-root [role=alert]')).toBeHidden();
    await page.mouse.move(0, 0);
    await page.evaluate(() => { document.activeElement?.blur(); window.scrollTo(0, 0); });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), name);
    await page.screenshot({ path: join(evidence, `${name}.png`), fullPage: true, animations: 'disabled' });
  };
  await page.setViewportSize({ width: 1366, height: 900 });
  await expect(page.getByText('本机推理')).toBeVisible();
  await capture('01-pi-center');
  await click('新建模型配置');
  await page.getByLabel('gpt-5.4-mini', { exact: true }).check();
  await capture('pi-config');
  await page.setViewportSize({ width: 390, height: 844 });
  await capture('pi-config-mobile');
  await page.setViewportSize({ width: 1366, height: 900 });
  await click('取消');
  await page.getByRole('button', { name: '下发', exact: true }).first().click();
  await page.getByLabel('全选').check();
  await page.getByRole('checkbox', { name: 'alpha' }).uncheck();
  await click('预览变更');
  await capture('02-pi-deploy');
  await page.locator('[data-kind="ci"]').click();
  await expect(page.getByText('内部构建')).toBeVisible();
  await page.locator('[data-kind="pi"]').click();
  await expect(page.getByText('本机推理')).toBeVisible();
  await page.getByRole('button', { name: '打开对话' }).first().click();
  await page.getByText('统计成功的作业').click();
  await expect(page.locator('.st-keyword')).toHaveText('const');
  await capture('03-pi-chat');
  await click('模型与配置');
  await page.locator('[data-kind="ci"]').click();
  await expect(page.getByText('内部构建')).toBeVisible();
  await capture('04-ci-center');
  await click('新建运行器来源');
  await capture('ci-source');
  await page.setViewportSize({ width: 390, height: 844 });
  await capture('ci-source-mobile');
  await page.setViewportSize({ width: 1366, height: 900 });
  await click('取消');
  await page.getByRole('button', { name: '添加运行器' }).first().click();
  await page.getByLabel(/甲设备/).check();
  await capture('05-ci-default');
  await page.setViewportSize({ width: 390, height: 844 });
  await capture('ci-binding-mobile');
  await page.setViewportSize({ width: 1366, height: 900 });
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await field('name').fill('build');
  await field('labels').fill('macos, arm64');
  await click('验证配置');
  await expect(page.getByText(/执行账户 builder/)).toBeVisible();
  await capture('05-ci-install');
  await click('预览变更');
  await capture('06-ci-preview');
  await page.locator('[data-kind="pi"]').click();
  await page.locator('[data-kind="ci"]').click();
  await page.getByRole('button', { name: '管理实例' }).first().click();
  await expect(page.getByText('build-1024')).toBeVisible();
  await capture('07-ci-device');
  await click('接管');
  await click('预览变更');
  await capture('08-ci-takeover');
  await page.setViewportSize({ width: 390, height: 844 });
  await capture('09-ci-mobile');
  await click('返回CI 运行器');
  await click('更多功能');
  await page.locator('[data-kind="pi"]').click();
  await expect(page.getByText('本机推理')).toBeVisible();
  await capture('10-pi-mobile');
  assert.ok(!calls.some(c => ['save', 'deploy', 'revoke'].includes(c.op)));
});

test('CI batch prechecks idle slots on one device and queues only verified selections', async t => {
  const external = ['classic_ready', 'stopped', 'stopped', 'busy', 'stopped', 'standalone', 'stopped'].map((state, i) =>
    ({ ...externalRunner, id: 'slot-' + i, name: 'build-' + i, takeover_state: state }));
  const { page, click, field, calls, mobile } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { runners: [runner], external: [...external, external[0],
      { ...external[0], id: 'managed', managed: true }, { ...external[0], id: 'adopted', adopted: true },
      { ...external[0], id: runner.id }] } } }),
    list: r => r.fulfill({ json: { items: [generic, ownerSource, { ...generic, revision: 9 }] } }),
    tasks: r => r.fulfill({ json: { items: [{ ...takeoverTask, state: 'running', binding: 'slot-4', error: '' }] } }),
    takeover_check: (r, b) => b.input.id === 'slot-1' ? r.fulfill({ status: 409, json: { error: 'ci_source_forbidden' } }) :
      r.fulfill({ json: { item: { ok: true } } }),
    deploy: (r, b) => r.fulfill({ json: { items: [{ action: 'ci.takeover', id: 'job-' + b.input.id, device_id: 'a', binding: b.input.id }] } }),
  }, 'v0.1.0-saas.27');
  await click('批量接管');
  await expect(field('source-slot-0')).toHaveValue(ownerSource.id);
  await expect(field('source-slot-0').locator('option')).toHaveCount(2);
  await expect(page.locator('.st-root select')).toHaveCount(4);
  await page.getByRole('checkbox', { name: 'build-6' }).uncheck();
  await mobile();
  assert.ok(!calls.some(c => c.op === 'takeover_check'));
  await click('批量预检');
  await expect(page.locator('.st-root')).toContainText('预检通过 2 / 3');
  assert.deepEqual(calls.filter(c => c.op === 'takeover_check').map(c => [c.input.id, c.id]),
    [0, 1, 2].map(i => ['slot-' + i, ownerSource.id]));
  assert.ok(!calls.some(c => c.op === 'deploy'));
  await click('确认批量接管');
  await expect(page.locator('.st-root')).toContainText('已收到 2 / 2 个任务回执');
  const sent = calls.filter(c => c.op === 'deploy');
  assert.equal(new Set(sent.map(c => c.request_id)).size, 2);
  assert.deepEqual(sent.map(c => c.input.id), ['slot-0', 'slot-2']);
  assert.ok(sent.every(c => c.takeover && c.id === ownerSource.id && c.revision === ownerSource.revision &&
    c.devices.length === 1 && c.devices[0] === 'a' && c.input.preserve_registration && c.input.mode === 'host'));
  await mobile();
});

test('CI batch leaves ambiguous entries unselected and stops on a lost receipt', async t => {
  const external = ['slot-a', 'slot-b'].map(id => ({ ...externalRunner, id, name: id, takeover_state: 'stopped' }));
  const { page, click, field, calls } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external } } }),
    list: r => r.fulfill({ json: { items: [generic, { ...generic, id: 'another', name: '另一个来源' }] } }),
    takeover_check: r => r.fulfill({ json: { item: { ok: true } } }),
    deploy: r => r.abort('failed'),
  }, 'v0.1.0-saas.27');
  await click('批量接管');
  await expect(field('source-slot-a')).toHaveValue('');
  await click('批量预检');
  await expect(page.getByRole('alert')).toContainText('请勾选');
  assert.ok(!calls.some(c => c.op === 'takeover_check'));
  await field('source-slot-a').selectOption(generic.id);
  await field('source-slot-b').selectOption('another');
  await click('批量预检');
  await click('确认批量接管');
  await expect(page.locator('.st-root')).toContainText('结果待核对');
  assert.equal(calls.filter(c => c.op === 'deploy').length, 1);
  await expect(page.getByRole('button', { name: '确认批量接管' })).toHaveCount(0);
});
