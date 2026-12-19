// Run with SERVER_BIN and SAAS_BIN pointing at local builds (including the Pi
// worker), using node --test internal/hostportal/agent.browser.mjs.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { mkdir, mkdtemp, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { test } from 'node:test';

const { chromium, expect } = createRequire(new URL('../../ui/package.json', import.meta.url))('@playwright/test');
const { SERVER_BIN, SAAS_BIN, PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } = process.env;

test('loopback console, managed Agent, lost restart response and embedded Pi', {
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
    for (const [delta, finish_reason] of [[{ role: 'assistant', content: `reply ${turns.length}` }, null], [{}, 'stop']]) {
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
    if (url.pathname === '/v1/agent') actions.push(req.postDataJSON().action);
    if (url.pathname === '/v1/agent/result') actions.push('lookup');
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  page.on('pageerror', error => faults.push(error.name));
  await page.goto(origin);
  await page.click('#switch');
  await page.fill('#email', 'local@example.invalid');
  await page.locator('#credentials input[autocomplete=new-password]').fill(randomBytes(24).toString('hex'));
  await page.click('#signin');
  const bootstrap = page.waitForResponse('**/v1/bootstrap');
  await page.click('#add');
  const { url } = await (await bootstrap).json();
  await launch(SAAS_BIN, ['connect', '--server', origin, '--bind-stdin', '--workspace', workspace, '--route', 'relay'],
    /Agent 管理已就绪/, `${url}\ny\n`, { XMESH_PI_LOCAL_API_KEY: key, XMESH_PI_LOCAL_BASE_URL: `http://127.0.0.1:${provider.address().port}/v1` });
  await page.click('#check-bind');
  await page.click('.manage:enabled');
  await expect(page.locator('#agent-route')).toHaveText('仅云端中继');
  await page.fill('#agent-directory', 'src');
  await page.check('[name=access][value=readonly]');
  await page.fill('#agent-retention', '14');
  await page.click('#config-apply');
  await expect(page.locator('#agent-revision')).toHaveText('版本 2');

  // Drop the confirmed reply at the browser boundary, after the actual device
  // and platform have completed the restart and recorded its outcome.
  await page.evaluate(() => {
    const fetch = window.fetch;
    window.fetch = async (path, init) => {
      const response = await fetch(path, init);
      if (path === '/v1/agent' && JSON.parse(init.body).action === 'service.restart' && response.ok) {
        window.fetch = fetch;
        throw new TypeError('interrupted');
      }
      return response;
    };
  });
  await page.click('#agent-restart');
  await page.click('#agent-continue');
  await expect(page.locator('#agent-feedback')).toHaveText('重启请求已接受');
  assert.deepEqual(actions, ['status', 'config.apply', 'status', 'service.restart', 'lookup', 'status']);
  await expect(page.locator('#agent-directory')).toHaveValue('src');
  await expect(page.locator('#agent-retention')).toHaveValue('14');
  await expect(page.locator('[name=access][value=readonly]')).toBeChecked();
  await page.click('#tab-ci');
  await page.fill('#repo', 'example/private');
  await page.click('#repo-form button');
  await expect(page.locator('#agent-error')).toContainText('未授权');
  await page.click('#tab-pi');
  await page.fill('#pi-provider', 'local');
  await page.fill('#pi-model', 'mock-chat');
  await page.click('#pi-form button');
  await expect(page.locator('#pi-current')).toHaveText('local / mock-chat');
  for (const n of [1, 2, 3]) {
    if (n === 3) {
      await page.click('#pi-reset');
      await page.click('#agent-continue');
      await expect(page.locator('#pi-empty')).toBeVisible();
    }
    await page.fill('#pi-text', `message ${n}`);
    await page.click('#pi-send');
    await expect(page.locator('.reply p').last()).toHaveText(`reply ${n}`, { timeout: 12000 });
  }
  assert.deepEqual(turns, [1, 3, 1]);
  assert.deepEqual(actions.slice(6), ['ci.bind', 'pi.configure', 'status', 'pi.chat', 'pi.chat', 'pi.reset', 'status', 'pi.chat']);
  assert.deepEqual(faults, []);
});
