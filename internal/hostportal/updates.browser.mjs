// Use a disposable, update-capable previous build and a signed local mirror
// with the same publisher. Only the two test homes contact this loopback server.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes, createHash } from 'node:crypto';
import { chmod, copyFile, mkdir, mkdtemp, readFile, readdir, rm } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { test } from 'node:test';
import { setTimeout as wait } from 'node:timers/promises';

const { chromium, expect } = createRequire(new URL('../../ui/package.json', import.meta.url))('@playwright/test');
const { SERVER_BIN, SAAS_PREVIOUS_BIN, SAAS_MIRROR, PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, XMESH_PORTAL_SCREENSHOTS } = process.env;
const digest = async name => createHash('sha256').update(await readFile(name)).digest('hex');

test('managed batch survives page closure, rolls back a crashed trial and resumes on retry',
  { timeout: 160000, skip: !SERVER_BIN || !SAAS_PREVIOUS_BIN || !SAAS_MIRROR }, async t => {
    const root = await mkdtemp(join(tmpdir(), 'xu-'));
    const processes = [], homes = [], errors = [];
    const release = JSON.parse(await readFile(join(SAAS_MIRROR, 'manifest.json'), 'utf8'));
    const tag = process.platform + '-' + (process.arch === 'x64' ? 'amd64' : process.arch);
    const target = release.sha256[tag];
    const previous = await digest(SAAS_PREVIOUS_BIN);
    const exe = process.platform === 'win32' ? 'xmesh-saas.exe' : 'xmesh-saas';
    assert.ok(target && previous !== target);
    let browser;
    t.after(async () => {
      await browser?.close();
      for (const child of processes.reverse()) {
        if (child.exitCode !== null || child.signalCode) continue;
        const exit = new Promise(done => child.once('exit', done));
        child.kill('SIGTERM');
        const timer = setTimeout(() => child.kill('SIGKILL'), 10000);
        await exit;
        clearTimeout(timer);
      }
      await rm(root, { recursive: true, force: true });
      assert.deepEqual(errors, []);
    });
    const launch = (bin, args, home, ready, input = '') => {
      const proc = spawn(resolve(bin), args, { cwd: home, signal: t.signal,
        env: { PATH: process.env.PATH, HOME: home, TMPDIR: home, XDG_CONFIG_HOME: join(home, 'config'), SHELL: '/bin/sh' } });
      processes.push(proc);
      proc.stdin.end(input);
      const lines = createInterface({ input: proc.stdout });
      proc.stderr.resume();
      return new Promise((done, reject) => {
        proc.on('error', reject);
        proc.once('exit', code => reject(new Error('Early exit ' + code)));
        lines.on('line', line => { if (ready.test(line)) done(line.match(ready)[1] || proc); });
      });
    };
    const url = await launch(SERVER_BIN, ['--local', '--listen', '127.0.0.1:0', '--state-dir', join(root, 'edge'),
      '--saas-client-dir', resolve(SAAS_MIRROR)], root, /listening (https:\/\/127\.0\.0\.1:\d+)$/);
    browser = await chromium.launch({ executablePath: PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, args: ['--no-proxy-server'] });
    const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1420, height: 1050 } });
    await context.route('**/*', route => new URL(route.request().url()).origin === url ? route.continue() : route.abort());
    const open = async () => {
      const page = await context.newPage();
      page.setDefaultTimeout(12000);
      page.on('pageerror', e => errors.push(e.name));
      await page.goto(url);
      return page;
    };
    let page = await open();
    await page.click('#switch');
    await page.fill('#email', 'update-test@example.invalid');
    await page.locator('#credentials input[autocomplete=new-password]').fill(randomBytes(24).toString('hex'));
    await page.click('#signin');
    for (let i = 0; i < 2; i++) {
      const home = join(root, 'agent-' + i);
      await mkdir(join(home, 'work'), { recursive: true });
      await copyFile(SAAS_PREVIOUS_BIN, join(home, exe));
      await chmod(join(home, exe), 0o700);
      const link = page.waitForResponse('**/v1/bootstrap');
      await page.click('#add');
      const invite = (await (await link).json()).url;
      const proc = await launch(join(home, exe), ['connect', '--server', url, '--bind-stdin', '--route', 'relay', '--workspace', join(home, 'work')],
        home, /Agent 管理已就绪/, invite + '\ny\n');
      homes.push({ home, proc });
      await page.click('#check-bind');
      await expect(page.locator('#binding')).toBeHidden();
    }
    await page.click('#refresh');
    await expect(page.locator('.update-action:visible')).toHaveCount(2);
    await page.click('#updates-batch');
    await expect(page.locator('#update-submit')).toContainText('2 台');
    await page.click('#update-submit');
    await expect(page.locator('#update-confirm')).toBeHidden();
    await page.close();

    // Fail the first replacement after it reaches the authenticated channel
    // but before the supervisor's health window ends. Both executables live
    // in disposable homes and have independent service locks.
    const crashTrial = async () => {
      for (let n = 0; n < 300; n++) {
        for (const { home, proc } of homes) {
          const runtime = (await readdir(home, { recursive: true })).find(name => name.endsWith('runtime.json'));
          if (!runtime) continue;
          let data;
          try { data = JSON.parse(await readFile(join(home, runtime), 'utf8')); } catch { continue; }
          if (!data.online || data.version !== release.version || !(data.pid > 1) || data.pid === proc.pid) continue;
          assert.equal(await digest(join(home, exe)), target);
          process.kill(data.pid, 'SIGKILL');
          return home;
        }
        await wait(80);
      }
      throw new Error('Managed trial did not start');
    };
    const failed = await crashTrial();
    page = await open();
    const shot = async name => {
      if (XMESH_PORTAL_SCREENSHOTS) await page.screenshot({ path: join(XMESH_PORTAL_SCREENSHOTS, name + '.png'),
        mask: [page.locator('#mcp-url, #account-email, .identity code, .identity h3')], maskColor: '#8ca8ad' });
    };
    await expect(page.locator('.update-phase', { hasText: '已回滚' })).toHaveCount(1, { timeout: 25000 });
    await expect(page.locator('.update-phase', { hasText: '批次已暂停' })).toHaveCount(1);
    await expect(page.locator('#update-summary')).toHaveText('1 台待重试 · 1 台暂停');
    await expect(page.locator('#updates-batch')).toBeHidden();
    assert.equal(await digest(join(failed, exe)), previous);
    for (const { home } of homes) assert.equal(await digest(join(home, exe)), previous);
    await shot('guard-rollback');
    await page.getByRole('button', { name: /^重试 / }).click();
    await page.click('#update-submit');
    await expect(page.locator('.update-phase', { hasText: '更新成功' })).toHaveCount(2, { timeout: 55000 });
    for (const { home } of homes) {
      const receipt = JSON.parse(await readFile(join(home, '.xmesh-saas-update', 'installed.json'), 'utf8'));
      assert.equal(receipt.current.version, release.version);
      assert.equal(receipt.last.state, 'healthy');
      assert.equal(await digest(join(home, exe)), target);
    }
    await shot('guard-complete');
    await page.locator('.manage:enabled').first().click();
    await expect(page.locator('#config-form [value=readonly]')).toBeChecked();
    await page.click('#tab-maintenance');
    await expect(page.locator('#update-current')).toHaveText(release.version);
    await expect(page.locator('#update-apply')).toBeDisabled();
    await page.click('#update-check');
    await expect(page.locator('#update-signature')).toHaveText('验签通过');
  });
