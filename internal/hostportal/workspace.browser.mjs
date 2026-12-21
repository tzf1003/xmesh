// SERVER_BIN and SAAS_BIN point to local builds. All data and state are disposable.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes, createHash } from 'node:crypto';
import { mkdir, mkdtemp, rm, readFile, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { test } from 'node:test';

const { chromium, expect } = createRequire(new URL('../../ui/package.json', import.meta.url))('@playwright/test');
const { SERVER_BIN, SAAS_BIN, PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, XMESH_PORTAL_SCREENSHOTS } = process.env;
const options = { skip: !SERVER_BIN || !SAAS_BIN, timeout: 90000 };
const hash = bytes => createHash('sha256').update(bytes).digest('hex');

async function workspace(t, scopes, flags, grants = '') {
  const root = await mkdtemp(join(tmpdir(), 'xw-')), dir = join(root, 'work');
  const children = [], faults = [];
  let browser;
  t.after(async () => {
    await browser?.close();
    for (const child of children.reverse()) {
      if (child.exitCode !== null || child.signalCode) continue;
      const stopped = new Promise(resolve => child.once('exit', resolve));
      child.kill('SIGTERM');
      const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
      await stopped;
      clearTimeout(timer);
    }
    await rm(root, { recursive: true, force: true });
    assert.deepEqual(faults, []);
  });
  await mkdir(join(dir, 'src'), { recursive: true });
  await mkdir(join(dir, 'docs'));
  await Promise.all(Array.from({ length: 104 }, (_, i) => writeFile(join(dir, 'docs', 'note-' + i + '.txt'), 'note')));
  await writeFile(join(dir, 'README.md'), '\ufeff# XMesh\r\n\r\n设备工作台\r\n');
  await writeFile(join(dir, 'main.go'), 'package main\n');
  await writeFile(join(dir, '.hidden'), '');
  await writeFile(join(dir, 'config.json'), '{ "theme": "system" }\n');

  function launch(program, args, ready, stdin, home = root) {
    const child = spawn(resolve(program), args, {
      cwd: root, stdio: ['pipe', 'pipe', 'ignore'], signal: t.signal,
      env: { PATH: process.env.PATH, HOME: home, TMPDIR: home, XDG_CONFIG_HOME: join(home, 'config'), SHELL: '/bin/sh' },
    });
    children.push(child);
    const lines = createInterface({ input: child.stdout });
    child.stdin.end(stdin);
    return new Promise((resolve, reject) => {
      child.once('error', reject);
      child.once('exit', code => !ready && code === 0 ? resolve() : reject(new Error('Local service exited before readiness')));
      lines.on('line', line => {
        if (!ready) return;
        const match = line.match(ready);
        if (match) resolve(match[1]);
      });
    });
  }
  const origin = await launch(SERVER_BIN, ['--local', '--listen', '127.0.0.1:0', '--state-dir', join(root, 'edge'), '--scopes', scopes, '--saas-workspace-grants', grants],
    /listening (https:\/\/127\.0\.0\.1:\d+)$/);
  browser = await chromium.launch({ executablePath: PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, args: ['--no-proxy-server'] });
  const context = await browser.newContext({ ignoreHTTPSErrors: true, serviceWorkers: 'block', locale: 'zh-CN',
    viewport: { width: 1440, height: 940 } });
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === origin) return route.continue();
    faults.push('external request');
    return route.abort();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(9000);
  page.on('pageerror', error => faults.push(error.message));
  await page.addInitScript(() => {
    window.violations = [];
    document.addEventListener('securitypolicyviolation', event => window.violations.push(event.violatedDirective));
  });
  const screenshot = async name => {
    if (!XMESH_PORTAL_SCREENSHOTS) return;
    await page.mouse.move(0, 0);
    await page.screenshot({ path: join(XMESH_PORTAL_SCREENSHOTS, 'workspace-' + name + '.png'),
      fullPage: !await page.locator('dialog[open]').count(), animations: 'disabled' });
  };
  const check = async name => {
    for (const width of [1440, 1101, 1024, 768, 390, 320]) {
      await page.setViewportSize({ width, height: width < 600 ? 844 : 940 });
      if (name === 'terminal') {
        await page.waitForFunction(() => {
          const grid = document.querySelector('.xterm-screen'), host = document.querySelector('.tty-host');
          return grid.clientWidth <= host.clientWidth && host.clientWidth - grid.clientWidth < 32;
        });
      }
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      if (width === 1440 || width === 390) await screenshot(name + (width === 390 ? '-mobile' : ''));
      const overflow = await page.evaluate(() => [...document.querySelectorAll('html, #console-nav, dialog[open], #workspace-page, .work-pane:not([hidden]), .file-scroll, .work-connection')]
        .filter(d => d.scrollWidth > d.clientWidth).map(d => [d.className || d.tagName, d.clientWidth, d.scrollWidth]));
      assert.deepEqual(overflow, [], name + ' width ' + width + ': ' + JSON.stringify(overflow));
    }
    await page.setViewportSize({ width: 1440, height: 940 });
    assert.deepEqual(await page.evaluate(() => window.violations), []);
  };
  const click = name => page.getByRole('button', { name, exact: true }).click();
  const nav = kind => page.locator('#console-nav [data-kind="' + kind + '"]').click();
  await page.goto(origin);
  await page.click('#switch');
  await page.fill('#email', 'studio@example.invalid');
  await page.locator('#credentials input[autocomplete=new-password]').fill(randomBytes(24).toString('hex'));
  await page.click('#signin');
  const enroll = async (home, extra) => {
    const bootstrap = page.waitForResponse('**/v1/bootstrap');
    await page.click('#add');
    const { url } = await (await bootstrap).json();
    await launch(SAAS_BIN, ['connect', '--server', origin, '--bind-stdin', '--workspace', join(home, 'work'), '--route', 'relay', ...extra],
      /Agent 管理已就绪/, url + '\ny\n', home);
    await page.click('#check-bind');
    await expect(page.locator('#binding')).toBeHidden();
    await page.locator('[data-work="tools"]:enabled').last().waitFor();
  };
  await enroll(root, flags);
  let primary = children.at(-1);
  const addReadonly = async () => {
    const home = join(root, 'second');
    await mkdir(join(home, 'work'), { recursive: true });
    await writeFile(join(home, 'work', 'second.md'), 'Readonly device');
    await enroll(home, []);
  };
  async function restart(mode) {
    const child = primary;
    const stopped = new Promise(resolve => child.once('exit', resolve));
    child.kill('SIGTERM');
    await stopped;
    if (mode) await launch(SAAS_BIN, ['approve', '--server', origin, '--terminal', mode], null, 'y\n');
    await launch(SAAS_BIN, ['connect', '--server', origin, '--route', 'relay'], /Agent 管理已就绪/);
    primary = children.at(-1);
  }
  async function setAccess(access, view = page) {
    const active = access === 'developer' ? 'readonly' : 'developer';
    await expect(view.locator('#config-form [value=' + active + ']')).toBeChecked();
    await expect(view.locator('#access-help')).toBeHidden();
    const choice = view.locator('#config-form [value=' + access + ']');
    await choice.check();
    await view.click('#config-apply');
    await expect(view.locator('#confirm-text')).toContainText('断开已有工具连接和终端会话');
    await view.click('#agent-continue');
    await expect(view.locator('#agent-feedback')).toContainText('已确认生效', { timeout: 10000 });
    await expect(choice).toBeChecked();
  }
  async function startDevelopment() {
    await page.click('#devices .manage:enabled');
    await setAccess('developer');
    await nav('overview');
    await expect(page.locator('#refresh')).toBeEnabled();
  }
  return { page, dir, click, check, screenshot, nav, agent: primary, addReadonly, restart, setAccess, startDevelopment };
}

test('account workspace calls local tools, manages files and maintains a real interactive PTY', options, async t => {
  const { page, dir, click, nav, check, screenshot, startDevelopment } = await workspace(t, 'devices:read sys:* fs:read:*', ['--terminal', 'on'], 'fs:write:* pty:*');
  await startDevelopment();
  await check('overview');
  await page.setViewportSize({ width: 320, height: 680 });
  await click('更多功能');
  await expect(page.locator('#nav-services [data-kind=pi]')).toBeVisible();
  await expect(page.locator('#nav-services [data-kind=audit]')).toBeVisible();
  await expect(page.locator('#nav-services')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.locator('#nav-services')).toBeHidden();
  await page.setViewportSize({ width: 1440, height: 940 });
  await page.click('button[data-work="tools"]');
  await expect(page.locator('.work-state')).toHaveText('已连接');
  await expect(page.locator('.tool-info h2')).toHaveText('sys_info');
  await click('运行测试');
  await expect(page.locator('.tool-response .work-badge')).toHaveText('成功');
  await expect(page.locator('.tool-trace code')).not.toBeEmpty();
  await page.fill('.tool-menu input', '列出目录');
  await page.locator('.tool-entry').click();
  await page.fill('.tool-menu input', '');
  await click('JSON');
  await page.fill('.tool-json', '{');
  await click('运行测试');
  await expect(page.locator('.tool-editor .work-feedback')).toContainText('JSON 格式');
  await page.fill('.tool-json', '{"path":".","depth":1}');
  await click('表单');
  await click('运行测试');
  await expect(page.locator('.tool-response .tool-output')).toContainText('README.md');
  await check('tools');
  await click('完整响应');
  await expect(page.locator('.tool-response .tool-output')).toContainText('xmesh/trace_id');
  await page.locator('.tool-entry').filter({ hasText: 'fs_stat' }).click();
  await click('JSON');
  await page.fill('.tool-json', '{}');
  await click('表单');
  const path = page.getByLabel('path', { exact: true });
  await path.fill('missing.txt');
  await path.press('Control+Enter');
  await expect(page.locator('.tool-response .work-badge')).toHaveText('成功');
  await expect(page.locator('.tool-response .tool-output')).toContainText('"exists": false');
  await page.locator('.tool-entry').filter({ hasText: 'fs_read' }).click();
  await path.fill('missing.txt');
  await click('运行测试');
  await expect(page.locator('.tool-response .work-badge')).toHaveText('失败');
  await expect(page.locator('.tool-response [role=alert]')).toContainText('路径不可用');
  await expect(page.locator('.tool-trace code')).not.toBeEmpty();
  await page.locator('.tool-recent').selectOption('2');
  await expect(page.locator('.tool-info h2')).toHaveText('fs_list');
  await expect(path).toHaveValue('.');
  await expect(page.locator('.tool-response .tool-output')).toHaveCount(0);
  await page.locator('.tool-entry').filter({ hasText: 'fs_mkdir' }).click();
  await click('JSON');
  await page.fill('.tool-json', '{"path":"new-folder"}');
  await click('运行测试');
  await page.locator('dialog[open]').getByRole('button', { name: '取消' }).click();
  await assert.rejects(readFile(join(dir, 'new-folder')), { code: 'ENOENT' });
  await click('运行测试');
  await click('确认运行');
  await expect(page.locator('.tool-response .tool-output')).toContainText('"created": true');
  await nav('files');
  const item = name => page.getByRole('button', { name, exact: true });
  await item('README.md').waitFor();
  await check('files');
  await submit('前往目录', '目录路径', './docs/', '前往');
  await expect(page.locator('.file-item')).toHaveCount(100);
  await page.fill('.file-controls input[type=search]', 'note-');
  const scroll = page.locator('.file-scroll');
  await scroll.evaluate(el => { el.scrollTop = 210; });
  await nav('tools');
  await click('JSON');
  await page.fill('.tool-json', '{"path":"docs/note-105"}');
  await click('运行测试');
  await click('确认运行');
  await expect(page.locator('.tool-response .tool-output')).toContainText('"created": true');
  await nav('files');
  await item('note-105').waitFor();
  await expect(page.locator('.file-controls input[type=search]')).toHaveValue('note-');
  assert.equal(await scroll.evaluate(el => el.scrollTop), 210);
  await click('下一页');
  await expect(page.locator('.file-item')).toHaveCount(5);
  await click('上一级目录');
  await item('README.md').waitFor();
  await expect(item('.hidden')).toHaveCount(0);
  await page.check('.file-hidden input');
  await expect(item('.hidden')).toBeVisible();
  await page.fill('.file-controls input[type=search]', 'read');
  await expect(page.locator('.file-item')).toHaveCount(1);
  await page.fill('.file-controls input[type=search]', '');
  await click('README.md');
  await expect(page.locator('.file-content')).toHaveValue('# XMesh\n\n设备工作台\n');
  await page.fill('.file-content', '# 新版\n');
  await check('editor');
  await click('保存修改');
  await expect(page.locator('.editor-dialog')).toHaveCount(0);
  assert.equal(await readFile(join(dir, 'README.md'), 'utf8'), '\ufeff# 新版\r\n');
  await click('README.md');
  await page.fill('.file-content', 'draft');
  await writeFile(join(dir, 'README.md'), 'updated');
  await click('保存修改');
  await expect(page.locator('.editor-dialog .work-feedback')).toContainText('文件已变化');
  assert.equal(await readFile(join(dir, 'README.md'), 'utf8'), 'updated');
  const draft = page.waitForEvent('download');
  await click('下载草稿');
  assert.equal(await readFile(await (await draft).path(), 'utf8'), '\ufeffdraft');
  page.once('dialog', d => d.accept());
  await click('关闭预览');

  async function submit(name, label, value, confirm) {
    await click(name);
    const dialog = page.locator('dialog[open]');
    await dialog.getByRole('textbox', { name: label, exact: true }).fill(value);
    await dialog.getByRole('button', { name: confirm, exact: true }).click();
  }
  await submit('新建文件夹', '文件夹名称', '临时目录', '创建');
  await click('临时目录');
  await expect(page.locator('.file-empty')).toContainText('目录为空');
  await page.locator('.files-card').evaluate(card => {
    const dataTransfer = new DataTransfer();
    dataTransfer.items.add(new File(['alpha\r\nbeta\n'], 'mixed.txt'));
    dataTransfer.items.add(new File(['拖放上传'], 'drag.txt'));
    for (const type of ['dragover', 'drop']) card.dispatchEvent(new DragEvent(type, { dataTransfer, bubbles: true, cancelable: true }));
  });
  await item('drag.txt').waitFor();
  assert.equal(await readFile(join(dir, '临时目录', 'drag.txt'), 'utf8'), '拖放上传');
  await click('mixed.txt');
  await expect(page.locator('.file-content')).toHaveJSProperty('readOnly', true);
  await expect(page.locator('.editor-dialog')).toContainText('混合换行');
  await page.keyboard.press('Escape');
  await submit('新建文件', '文件名', '空.txt', '创建');
  await item('空.txt').waitFor();
  assert.equal((await readFile(join(dir, '临时目录', '空.txt'))).length, 0);
  await submit('重命名或移动 空.txt', '新路径', '临时目录/test.txt', '保存');
  await item('test.txt').waitFor();
  const bytes = randomBytes(1048576 + 7359);
  const upload = (name, buffer) => page.locator('.file-controls input[type=file]').setInputFiles({ name, mimeType: 'application/octet-stream', buffer });
  await upload('demo.bin', bytes);
  await item('demo.bin').waitFor();
  const uploaded = join(dir, '临时目录', 'demo.bin');
  assert.equal(hash(await readFile(uploaded)), hash(bytes));
  await upload('demo.bin', Buffer.from('duplicate'));
  await expect(page.locator('.files-card .work-feedback')).toContainText('已存在');
  assert.equal(hash(await readFile(uploaded)), hash(bytes));
  const download = page.waitForEvent('download');
  await click('下载 demo.bin');
  const received = await download;
  assert.equal(received.suggestedFilename(), 'demo.bin');
  assert.equal(hash(await readFile(await received.path())), hash(bytes));
  await click('上一级目录');
  await submit('删除 临时目录', '输入文件夹名称确认', '临时目录', '确认删除');
  await expect(item('临时目录')).toHaveCount(0);
  await assert.rejects(readFile(uploaded), { code: 'ENOENT' });
  await click('src');
  await expect(page.locator('.file-empty')).toContainText('目录为空');
  await click('测试列出当前目录');
  await expect(page.locator('.tool-info h2')).toHaveText('fs_list');
  await expect(page.getByLabel('path', { exact: true })).toHaveValue('./src');
  await nav('files');
  await click('在此目录打开终端');
  await expect(page.getByLabel('终端起始目录')).toHaveValue(/\/src$/);
  await expect(page.locator('#toast')).toBeHidden();
  await screenshot('terminal-start');
  await click('打开终端');
  await expect(page.locator('.tty-status')).toHaveText('会话运行中');
  const command = async text => {
    await page.locator('.xterm-helper-textarea').focus();
    await page.keyboard.insertText(text);
    await page.keyboard.press('Enter');
  };
  const output = page.locator('.xterm-rows');
  await command('echo "XMesh $((6 * 7))"');
  await expect(output).toContainText('XMesh 42');
  const paste = text => page.locator('.xterm-helper-textarea').evaluate((field, text) => {
    const clipboardData = new DataTransfer();
    clipboardData.setData('text/plain', text);
    field.dispatchEvent(new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true }));
  }, text);
  await paste('echo cancelled-paste\n');
  await page.locator('dialog[open]').getByRole('button', { name: '取消' }).click();
  await paste('echo accepted-paste\n');
  await click('粘贴到终端');
  await expect(output).toContainText('accepted-paste');
  await expect(output).not.toContainText('cancelled-paste');
  page.once('dialog', d => d.dismiss());
  await nav('overview');
  await expect(page.locator('.tty-status')).toHaveText('会话运行中');
  await expect(page.locator('#console-nav [data-kind=terminal]')).toHaveAttribute('aria-current', 'page');
  await command('printf "local" > check.txt');
  await expect.poll(async () => readFile(join(dir, 'src', 'check.txt'), 'utf8').catch(() => '')).toBe('local');
  await command('ls -1');
  await expect(output).toContainText(/ls -1\s*check\.txt/);
  await command('printf "\\033[1;32m✓\\033[0m  设备工作台已连接\\n"');
  await expect(output).toContainText('✓  设备工作台已连接');
  await check('terminal');
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.locator('.tty-grid')).toHaveText(/^\d{2} × \d+$/);
  const [cols, rows] = (await page.locator('.tty-grid').textContent()).split(' × ');
  await command('stty size');
  await expect(output).toContainText(rows + ' ' + cols);
  await page.setViewportSize({ width: 1440, height: 940 });
  await nav('files');
  await item('check.txt').waitFor();
  await nav('terminal');
  await expect(output).toContainText('XMesh 42');
  await command('sleep 30');
  await click('Ctrl+C');
  await command('echo $((3 * 17))');
  await expect(output).toContainText('51');
  await click('展开终端');
  await expect(page.locator('.terminal-card')).toHaveClass(/expanded/);
  await expect(page.locator('.tty-device')).toBeVisible();
  await expect(page.locator('.tty-path')).toHaveText(/\/src$/);
  await click('收起终端');
  await expect(page.locator('.terminal-card')).not.toHaveClass(/expanded/);
  await click('结束会话');
  await page.locator('dialog[open] .danger').click();
  await expect(page.locator('.tty-status')).toHaveText('会话已结束');
  await click('新建终端');
  await expect(page.locator('.tty-status')).toHaveText('会话运行中');
  await command('exit');
  await expect(page.locator('.tty-status')).toHaveText('会话已结束');
  await nav('overview');
  await expect(page.locator('#request-count')).toHaveText(/^[1-9]/);
  assert.deepEqual(await page.evaluate(() => window.violations), []);
});

test('readonly workspace exposes no file mutations and explains terminal consent', options, async t => {
  const { page, nav, check, agent } = await workspace(t, 'devices:read sys:* fs:read:*', []);
  await nav('terminal');
  await expect(page.locator('.terminal-help')).toContainText('终端需要单独授权');
  await expect(page.locator('.terminal-help')).toContainText('--saas-workspace-grants');
  await expect(page.locator('.terminal-command')).toContainText('--terminal on');
  await check('terminal-help');
  await nav('files');
  await expect(page.locator('.file-footer')).toContainText('只读');
  await page.locator('.file-access').click();
  await expect(page.locator('dialog[open]')).toContainText('fs:write:');
  await page.keyboard.press('Escape');
  await expect(page.getByRole('button', { name: '上传', exact: true })).toBeHidden();
  await page.getByRole('button', { name: 'README.md', exact: true }).click();
  await expect(page.locator('.file-content')).toHaveJSProperty('readOnly', true);
  await page.keyboard.press('Escape');
  agent.kill('SIGTERM');
  await expect(page.locator('.work-state')).toHaveText('已断开', { timeout: 20000 });
  await check('disconnected');
});

test('switching devices separates file state and a locally withdrawn PTY grant stays disabled after restart', options, async t => {
  const { page, click, nav, addReadonly, restart, startDevelopment } = await workspace(t, 'devices:read sys:* fs:* pty:*', ['--terminal', 'on']);
  await startDevelopment();
  await addReadonly();
  await expect(page.locator('#devices li.online')).toHaveCount(2);
  await nav('terminal');
  await click('打开终端');
  await expect(page.locator('.tty-status')).toHaveText('会话运行中');
  const picker = page.locator('.device-picker');
  const first = await picker.inputValue();
  page.once('dialog', d => d.dismiss());
  await picker.selectOption({ index: 1 });
  await expect(picker).toHaveValue(first);
  await expect(page.locator('.tty-status')).toHaveText('会话运行中');
  page.once('dialog', d => d.accept());
  await picker.selectOption({ index: 1 });
  await expect(page.locator('.terminal-help')).toBeVisible();
  await nav('files');
  await expect(page.locator('.file-item')).toHaveText('second.md');
  await expect(page.locator('.file-access')).toBeVisible();
  await picker.selectOption(first);
  await expect(page.locator('.file-item').filter({ hasText: 'README.md' })).toBeVisible();
  await expect(page.locator('.file-access')).toHaveCount(0);
  async function verifyRestart(mode) {
    await nav('overview');
    await expect(page.locator('#refresh')).toBeEnabled();
    await restart(mode);
    await expect.poll(async () => {
      const refreshed = page.waitForResponse('**/v1/overview');
      await page.click('#refresh');
      await refreshed;
      await expect(page.locator('#refresh')).toBeEnabled();
      return page.locator('#devices li.online').count();
    }, { timeout: 12000 }).toBe(2);
    await nav('terminal');
    await expect(picker).toHaveValue(first);
  }
  await verifyRestart();
  await expect(page.getByRole('button', { name: '打开终端', exact: true })).toBeEnabled();
  await verifyRestart('off');
  await expect(page.locator('.terminal-help')).toBeVisible();
  await expect(page.locator('.terminal-help')).not.toContainText('--saas-workspace-grants');
  assert.deepEqual(await page.evaluate(() => window.violations), []);
});

test('files link to the selected device and cloud access survives restart without granting terminal access', options, async t => {
  const { page, dir, click, nav, restart, setAccess, check } = await workspace(t, 'devices:read sys:* fs:read:*', [], 'fs:write:* pty:*');
  await nav('files');
  await expect(page.locator('.file-access')).toHaveText('只读 · 前往设备配置');
  await check('readonly');
  await page.setViewportSize({ width: 390, height: 844 });
  await page.click('.file-access');
  await expect(page.locator('#config-form [value=readonly]')).toBeFocused();
  await expect(page.locator('#config-form .access-options')).toBeInViewport({ ratio: 1 });
  await expect(page.locator('#device-terminal')).toHaveText('本机未授权');
  await setAccess('developer');
  await page.setViewportSize({ width: 1440, height: 940 });
  await nav('files');
  await click('main.go');
  await page.fill('.file-content', 'package example\n');
  await click('保存修改');
  await expect(page.locator('.editor-dialog')).toHaveCount(0);
  assert.equal(await readFile(join(dir, 'main.go'), 'utf8'), 'package example\n');
  await nav('terminal');
  await expect(page.locator('.terminal-help')).toContainText('终端需要单独授权');
  await click('设备配置');
  await setAccess('readonly');
  await nav('overview');
  await expect(page.locator('#refresh')).toBeEnabled();
  await restart();
  await page.reload();
  await page.click('#devices .manage:enabled');
  await expect(page.locator('#config-form [value=readonly]')).toBeChecked();
  await expect(page.locator('#config-form [value=developer]')).toBeEnabled();
  await nav('files');
  await expect(page.locator('.file-access')).toBeVisible();
  await click('main.go');
  await expect(page.locator('.file-content')).toHaveJSProperty('readOnly', true);
  await expect(page.locator('.file-content')).toHaveValue('package example\n');
  assert.deepEqual(await page.evaluate(() => window.violations), []);
});

test('switching back to read-only ends another tab’s active terminal and removes its file writes', options, async t => {
  const { page, click, nav, setAccess, startDevelopment } = await workspace(t, 'devices:read sys:* fs:* pty:*', ['--readonly', '--terminal', 'on']);
  await startDevelopment();
  const settings = await page.context().newPage();
  await settings.goto(new URL('/', page.url()).href);
  await settings.click('#devices .manage:enabled');
  await expect(settings.locator('#device-terminal')).toHaveText('本机已授权');
  await nav('terminal');
  await click('打开终端');
  await expect(page.locator('.tty-status')).toHaveText('会话运行中');
  await setAccess('readonly', settings);
  await expect(settings.locator('#device-terminal')).toHaveText('已授权 · 切换到开发后可用');
  await expect(page.locator('.work-state')).toHaveText('已断开', { timeout: 20000 });
  await expect(page.locator('.tty-status')).toHaveText('连接中断');
  await click('重新连接');
  await expect(page.locator('.terminal-help')).toBeVisible();
  await nav('files');
  await expect(page.locator('.file-access')).toBeVisible();
  await expect(page.getByRole('button', { name: '上传', exact: true })).toBeHidden();
  await setAccess('developer', settings);
  await expect(page.locator('.work-state')).toHaveText('已断开', { timeout: 20000 });
  await click('重新连接');
  await expect(page.getByRole('button', { name: '上传', exact: true })).toBeVisible();
  await nav('terminal');
  await expect(page.getByRole('button', { name: '打开终端', exact: true })).toBeEnabled();
});
