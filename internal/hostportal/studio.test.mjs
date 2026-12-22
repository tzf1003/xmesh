// Run with node --test internal/hostportal/studio.test.mjs and the UI Playwright installation.
import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';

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
const boot = `
  import { setupControl } from './control.js';
  document.getElementById('startup').hidden = true;
  document.getElementById('console').hidden = false;
  document.getElementById('avatar').textContent = '测';
  document.getElementById('account-email').textContent = '隔离测试 · 模拟设备';
  const devices = [{ device_id: 'a', name: '甲设备', online: true }, { device_id: 'b', name: '乙设备', online: false }];
  const control = setupControl({
    api: async (path, body, opts) => {
      const res = await fetch('/v1/' + path, { method: 'POST', body: JSON.stringify(body), signal: opts.signal });
      const data = await res.json();
      if (!res.ok) throw { code: data.error, status: res.status };
      return data;
    }, agent: { close() {}, needsPanel() { return false; }, suspend() {} }, toast() {}, signOut() {}, message: () => '请求失败', renderTime: String
  });
  await import('./studio.js');
  window.connect = online => { devices[1].online = online; control.update(devices); };
  control.update(devices);
`;
async function setup(t, route, overrides = {}) {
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
    if (pathname === '/') return r.fulfill({ contentType: 'text/html', headers: { 'Content-Security-Policy': "default-src 'self'; script-src 'self'; style-src 'self'" },
      body: shell });
    if (pathname === '/portal/boot.js') return r.fulfill({ contentType: 'text/javascript', body: boot });
    if (/^\/portal\/(?:studio|portal|control|updates|launch|config|agent|mark|mesh|icons|workspace|kit|files|tools|terminal)\.(?:js|css|svg)$/.test(pathname)) return r.fulfill({
      body: await readFile(new URL(`./static/${pathname.slice(8)}`, import.meta.url)),
      contentType: pathname.endsWith('svg') ? 'image/svg+xml' : pathname.endsWith('js') ? 'text/javascript' : 'text/css' });
    if (!['/v1/control', '/v1/agent', '/v1/pi/chat'].includes(pathname) || req.method() !== 'POST') {
      errors.push('unexpected request'); return r.abort();
    }
    const body = req.postDataJSON();
    calls.push(body);
    if ((body.action || ['deploy', 'revoke'].includes(body.op)) && (!/^[a-f0-9]{32}$/.test(body.request_id) || req.headers().origin !== origin)) errors.push('invalid agent request');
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

test('Pi edits preserve the credential and reject credential redirection', async t => {
  const { page, click, field, call, calls } = await setup(t, 'pi');
  await click('编辑');
  await expect(field('secret')).toHaveAttribute('type', 'password');
  await field('base_url').fill('https://other.invalid');
  await click('保存');
  await expect(page.getByRole('alert')).toContainText('重新输入');
  assert.ok(!calls.some(c => c.op === 'save'));
  await field('base_url').fill(pi.base_url);
  await page.getByText('显示名称、推理参数与请求策略').click();
  await field('temperature').fill('0');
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
  assert.equal(await page.evaluate(() => localStorage.length + sessionStorage.length), 0);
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
  await card('standalone').getByRole('button', { name: '接管' }).click();
  await expect(field('name')).toHaveValue('mac-standalone');
  await expect(field('name')).toBeDisabled();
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

test('CI prefers the last matching source on this device without changing the binding', async t => {
  const other = { ...ci, name: '另一个账号', id: 'other' };
  const external = [{ ...runner, managed: false, status: 'external', takeover_state: 'standalone' }];
  const task = { action: 'ci.takeover', kind: 'ci', device_id: 'a', binding: runner.id, state: 'failed', ref: ci.id };
  const { field, click, call } = await setup(t, 'ci/a', {
    'ci.list': r => r.fulfill({ json: { result: { external } } }),
    tasks: r => r.fulfill({ json: { items: [{ ...task, device_id: 'b', ref: other.id }, { ...task, binding: 'unrelated', ref: other.id }, task, { ...task, ref: other.id }] } }),
    list: r => r.fulfill({ json: { items: [other, ci] } }),
  });
  await click('接管');
  await expect(field('source')).toHaveValue(ci.id);
  await click('预览变更');
  await click('确认接管');
  const request = await call('deploy');
  assert.equal(request.id, ci.id);
  assert.equal(request.input.id, runner.id);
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
  await expect(field('name')).toHaveValue('ext-1');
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

test('CI probes use a versioned source and validate exactly the proposed installation', async t => {
  const { page, click, field, call, calls } = await setup(t, 'ci', {
    list: r => r.fulfill({ json: { items: [{ ...ci, repo: '' }] } }),
    test: r => r.fulfill({ json: { item: { ok: true } } }),
    targets: r => r.fulfill({ json: { item: { targets: [{ scope: 'repo', target: ci.repo }, { scope: 'repo', target: 'other/repo' }] } } }),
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
  await field('name').fill('-invalid');
  await click('验证配置');
  await expect(page.getByRole('alert')).toContainText('运行器名称');
  await field('name').fill('build');
  await field('labels').fill('mac, invalid!');
  await click('验证配置');
  await expect(page.getByRole('alert')).toContainText('标签');
  await field('labels').fill('mac, linux');
  await field('concurrency').fill('9');
  await click('验证配置');
  await expect(page.getByRole('alert')).toContainText('并发');
  assert.ok(!calls.some(c => c.op === 'validate'));
  await field('concurrency').fill('2');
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
      external: [{ ...runner, status: 'busy' }, { ...runner, status: 'idle' }] } } }),
    list: r => r.fulfill({ json: { items: [ci, { ...ci, id: 'app', auth_type: 'app_token', repo: '' },
      { ...ci, id: 'wrong', repo: 'different/repo' }, { ...ci, id: 'token', auth_type: 'registration_token' },
      { ...ci, id: 'disabled', disabled: true }, { ...ci, id: 'expired', expires_at: '2020-01-01T00:00:00Z' },
      { ...ci, id: 'host', base_url: 'https://other.invalid' }, { ...ci, id: 'vendor', provider: 'gitea', auth_type: 'api_token' }] } }),
  });
  await expect(page.getByText('启动中')).toBeVisible();
  await expect(page.getByRole('button', { name: '升级' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: '接管' }).first()).toBeDisabled();
  await page.getByRole('button', { name: '接管' }).last().click();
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
  await expect(row('stale')).toContainText('升级');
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
  await click('检查运行环境');
  await expect(page.getByText(/最低版本 22.19.0/)).toBeVisible();
  await expect(page.getByText('下载 Node.js')).toHaveAttribute('href', 'https://nodejs.org/en/download');
  await click('撤销配置');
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
  await click('返回Pi 模型中心');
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
  await page.locator('[data-kind="ci"]').click();
  await expect(page.getByText('内部构建')).toBeVisible();
  await capture('04-ci-center');
  await page.getByRole('button', { name: '添加运行器' }).first().click();
  await page.getByLabel(/甲设备/).check();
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
  await page.locator('[data-kind="pi"]').click();
  await expect(page.getByText('本机推理')).toBeVisible();
  await capture('10-pi-mobile');
  assert.ok(!calls.some(c => ['save', 'deploy', 'revoke'].includes(c.op)));
});
