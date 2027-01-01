// Run with SERVER_BIN and SAAS_BIN pointing at local builds (including the Pi
// worker), using node --test internal/hostportal/agent.browser.mjs.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { mkdir, mkdtemp, rm, readFile, readdir } from 'node:fs/promises';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { test } from 'node:test';

const { chromium, expect } = createRequire(new URL('../../ui/package.json', import.meta.url))('@playwright/test');
const { SERVER_BIN, SAAS_BIN, PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } = process.env;

test('loopback console, managed Agent, lost reload response and embedded Pi', {
  skip: !SERVER_BIN || !SAAS_BIN, timeout: 90000,
}, async t => {
  const root = await mkdtemp(join(tmpdir(), 'hp-'));
  const workspace = join(root, 'work');
  const children = [];
  const turns = [];
  const key = randomBytes(32).toString('hex');
  const provider = createServer(async (req, res) => {
    if (req.url !== '/v1/chat/completions' || req.headers.authorization !== `Bearer ${key}`) return res.writeHead(403).end();
    let body = '';
    for await (const chunk of req.setEncoding('utf8')) body += chunk;
    const { messages } = JSON.parse(body);
    turns.push(messages.filter(m => m.role !== 'system').length);
    res.setHeader('Content-Type', 'text/event-stream');
    for (const [delta, finish_reason] of [[{ content: `reply ${turns.length}` }, null], [{}, 'stop']]) {
      res.write(`data: ${JSON.stringify({ id: 'chatcmpl-1', object: 'chat.completion.chunk', choices: [{ index: 0, delta, finish_reason }] })}\n\n`);
    }
    res.end('data: [DONE]\n\n');
  });
  let browser;
  t.after(async () => {
    await browser?.close();
    for (const child of children.reverse()) {
      if (child.exitCode !== null || child.signalCode) continue;
      const stopped = new Promise(resolve => child.once('exit', resolve));
      child.kill('SIGTERM');
      const timeout = setTimeout(() => child.kill('SIGKILL'), 3000);
      await stopped;
      clearTimeout(timeout);
    }
    provider.close();
    await rm(root, { recursive: true, force: true });
  });
  await mkdir(join(workspace, 'src'), { recursive: true });
  await new Promise(resolve => provider.listen(0, '127.0.0.1', resolve));

  function launch(file, args, ready, stdin, extra = {}) {
    const child = spawn(resolve(file), args, {
      cwd: root, stdio: ['pipe', 'pipe', 'ignore'], signal: t.signal,
      env: { PATH: process.env.PATH, HOME: root, TMPDIR: root, XDG_CONFIG_HOME: join(root, 'config'), ...extra },
    });
    children.push(child);
    const lines = createInterface({ input: child.stdout });
    child.stdin.end(stdin);
    return new Promise((resolve, reject) => {
      child.once('error', reject);
      child.once('exit', () => reject(new Error('Local service exited before readiness')));
      lines.on('line', line => {
        const match = line.match(ready);
        if (match) resolve(match[1]);
      });
    });
  }

  const origin = await launch(SERVER_BIN, ['--local', '--listen', '127.0.0.1:0', '--state-dir', join(root, 'edge')],
    /listening (https:\/\/127\.0\.0\.1:\d+)$/);
  browser = await chromium.launch({ executablePath: PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, args: ['--no-proxy-server'] });
  const context = await browser.newContext({ ignoreHTTPSErrors: true, serviceWorkers: 'block', locale: 'zh-CN' });
  const actions = [], faults = [];
  await context.route('**/*', route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin !== origin) {
      faults.push('external request');
      return route.abort();
    }
    if (['/v1/agent', '/v1/pi/chat'].includes(url.pathname)) actions.push(req.postDataJSON().action);
    if (url.pathname === '/v1/agent/result') actions.push('lookup');
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  page.on('pageerror', error => faults.push(error.name));
  const click = name => page.getByRole('button', { name, exact: true }).click();
  const field = name => page.locator(`.st-root [name=${name}]`);
  const capture = async name => {
    const dir = process.env.XMESH_PORTAL_SCREENSHOTS;
    if (dir) await page.screenshot({ path: join(dir, `loopback-${name}.png`), fullPage: true });
  };
  t.after(() => t.diagnostic(`Agent operations: ${actions.join(', ')}`));
  const loginSecret = randomBytes(24).toString('hex');
  await page.goto(origin);
  await page.click('#switch');
  await page.fill('#email', 'local@example.invalid');
  await page.locator('#credentials input[autocomplete=new-password]').fill(loginSecret);
  await page.click('#signin');
  const bootstrap = page.waitForResponse('**/v1/bootstrap');
  await page.click('#add');
  const { url } = await (await bootstrap).json();
  await launch(SAAS_BIN, ['connect', '--server', origin, '--bind-stdin', '--workspace', workspace, '--route', 'relay'],
    /Agent 管理已就绪/, `${url}\ny\n`, { XMESH_PI_LOCAL_API_KEY: key, XMESH_PI_LOCAL_BASE_URL: `http://127.0.0.1:${provider.address().port}/v1` });
  await page.click('#check-bind');
  await page.click('.manage:enabled');
  await expect(page.locator('#agent-route')).toHaveText('仅云端中继');
  await page.selectOption('#config-form [name=directory_choice]', 'custom');
  await page.fill('#agent-directory', 'src');
  await page.check('[name=access][value=readonly]');
  await page.selectOption('#config-form [name=retention_days_choice]', '14');
  await page.click('#config-apply');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-revision')).toHaveText('版本 2');

  // Drop the confirmed reply at the browser boundary, after the actual device
  // and platform have completed the reload and recorded its outcome.
  await page.evaluate(() => {
    const fetch = window.fetch;
    window.fetch = async (path, init) => {
      const response = await fetch(path, init);
      if (path === '/v1/agent' && JSON.parse(init.body).action === 'service.reload' && response.ok) {
        window.fetch = fetch;
        throw new TypeError('interrupted');
      }
      return response;
    };
  });
  await page.click('#agent-restart');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-feedback')).toHaveText('内核已重载');
  assert.deepEqual(actions, ['status', 'config.preview', 'config.apply', 'status', 'service.reload', 'lookup', 'status']);
  await expect(page.locator('#agent-directory')).toHaveValue('src');
  await expect(page.locator('#agent-retention')).toHaveValue('14');
  await expect(page.locator('[name=access][value=readonly]')).toBeChecked();
  await page.click('#tab-profile');
  await page.fill('#profile-form [name=name]', '本地构建机');
  await page.click('#profile-form summary');
  await page.fill('#profile-form [name=tags]', 'loopback, test');
  await page.click('#profile-form button');
  await expect(page.locator('#profile-revision')).toHaveText('资料版本 1');
  await page.click('#tab-config');
  await capture('device');
  await page.click('#config-copy');
  await page.click('.template-rename summary');
  await page.fill('#template-name', '本地只读模板');
  await page.selectOption('.template-editor [name=retention_days_choice]', 'custom');
  await page.fill('#template-agent-retention', '15');
  await click('保存模板');
  await page.check('.targets input');
  page.once('dialog', dialog => dialog.accept());
  await click('下发到 1 台设备');
  const completed = name => expect(page.locator('.event-row').filter({ hasText: name })).toContainText('已完成', { timeout: 16000 });
  await completed('本地只读模板');
  await page.click('[data-kind=overview]');
  await page.click('#refresh');
  await expect(page.locator('#devices h3')).toHaveText('本地构建机');
  await page.click('.manage:enabled');
  await expect(page.locator('#agent-retention')).toHaveValue('15');
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=ci]');
  await expect(page.locator('.st-root')).toContainText('托管实例 · 0');
  await click('读取作业');
  await expect.poll(() => actions.at(-1)).toBe('ci.jobs');
  await expect(page.locator('.st-root [role=status]')).toBeEmpty();
  await expect(page.locator('.st-root [role=alert]')).toBeHidden();
  await page.click('[data-kind=chat]');
  await expect(page.locator('.st-presence')).toContainText('本地构建机');
  await click('模型与配置');
  await click('新建模型配置');
  await field('provider').selectOption('local');
  await page.getByText('API Key（可选）').click();
  await page.locator('.st-root').getByText(/^高级选项/).click();
  await field('name').fill('回环模型');
  await field('base_url').fill(`http://127.0.0.1:${provider.address().port}/v1`);
  await page.getByText('自定义模型 ID').click();
  await field('models').fill('mock-chat');
  await field('secret').fill(key);
  await click('保存');
  await click('下发');
  await page.getByLabel('全选').check();
  await click('预览变更');
  const deploy = page.waitForResponse(r => r.url() === origin + '/v1/control' && r.request().postDataJSON().op === 'deploy');
  await click('确认下发');
  assert.equal((await (await deploy).json()).error, undefined);
  await completed('回环模型');
  await capture('tasks');
  await page.click('[data-kind=overview]');
  await page.click('.manage:enabled');
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await expect(field('model')).toHaveValue('mock-chat');
  await expect(field('device_mode')).toHaveValue('ask');
  await field('device_mode').selectOption('full');
  await click('开启完整访问');
  await expect(field('device_mode')).toHaveValue('full');
  for (const n of [1, 2, 3]) {
    if (n === 3) {
      await capture('pi');
      await click('新建对话');
      await expect(page.locator('.st-message')).toHaveCount(0);
    }
    await expect(field('text')).toBeEnabled();
    await expect(field('device_mode')).toHaveValue('full');
    await field('text').fill(`message ${n}`);
    await click('发送');
    await expect(page.locator('.st-message:not(.st-user):has(button)').last()).toContainText(`reply ${n}`, { timeout: 12000 });
  }
  assert.deepEqual(turns, [1, 3, 1]);
  assert.equal(actions.filter(a => a === 'pi.start').length, 3);
  await page.click('[data-kind=audit]');
  await expect(page.locator('.event-row').filter({ hasText: 'service.reload' }).first()).toContainText('已完成');
  await capture('audit');
  // A fresh login has no shared cookies, tab state or cached transcript.
  const second = await chromium.launch({ executablePath: PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, args: ['--no-proxy-server'] });
  try {
    const other = await second.newPage({ ignoreHTTPSErrors: true, serviceWorkers: 'block', locale: 'zh-CN' });
    other.setDefaultTimeout(10000);
    await other.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    await other.goto(origin);
    await other.fill('#email', 'local@example.invalid');
    await other.locator('#credentials input[autocomplete^=current-]').fill(loginSecret);
    await other.click('#signin');
    await other.click('.manage:enabled');
    await expect(other.locator('#agent-tabs')).toBeVisible();
    await other.click('[data-kind=chat]');
    const executionMode = other.getByRole('combobox', { name: '执行模式' });
    await expect(executionMode).toHaveValue('full');
    await other.locator('.st-session').filter({hasText:'message 1'}).click();
    await expect(other.locator('.st-message').last()).toContainText('reply 2');
    await expect(executionMode).toHaveValue('full');
    await executionMode.selectOption('ask');
    await expect(executionMode).toHaveValue('ask');
    await other.locator('.st-root [name=text]').fill('message 4');
    await other.getByRole('button',{name:'发送',exact:true}).click();
    await expect(other.locator('.st-message').last()).toContainText('reply 4', {timeout:12000});
    assert.deepEqual(turns, [1, 3, 1, 5]);
    if (process.env.XMESH_PORTAL_SCREENSHOTS) await other.screenshot({path:join(process.env.XMESH_PORTAL_SCREENSHOTS, 'loopback-resume.png'),fullPage:true});
  } finally { await second.close(); }
  await page.click('[data-kind=overview]');
  await page.click('.manage:enabled');
  await expect(page.locator('#agent-tabs')).toBeVisible();
  await page.click('[data-kind=chat]');
  await expect(field('device_mode')).toHaveValue('ask');
  const databases = (await readdir(join(root,'edge'))).filter(n=>n.startsWith('control.sqlite3'));
  assert.ok(databases.length);
  for (const file of databases) {
    const bytes = await readFile(join(root,'edge',file));
    for (const value of [key,'message 4','reply 4']) assert.equal(bytes.includes(value),false);
  }
  t.diagnostic('Fresh browser continued first session with five input messages. No cleartext fixture key or turn in control database.');
  assert.deepEqual(faults, []);
});
