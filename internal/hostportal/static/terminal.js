import { el, group, icon, button, glyphButton, empty, announce, copy, promptAction } from './kit.js';

let stylesheet;
function loadStyles() {
  return stylesheet ??= new Promise((resolve, reject) => {
    const link = el('link');
    link.rel = 'stylesheet';
    link.href = '/portal/xterm.css';
    link.onload = resolve;
    link.onerror = () => { stylesheet = null; reject(new Error('终端样式加载失败，请重新打开。')); };
    document.head.append(link);
  });
}

// Use the document's per-response style nonce, including xterm's internal
// viewport styles created synchronously by open().
async function emulator(host) {
  const [{ Terminal }, { FitAddon }] = await Promise.all([import('./xterm.js'), import('./fit.js'), loadStyles()]);
  if (!host.isConnected) return;
  const original = document.createElement;
  const nonce = document.querySelector('meta[name="xmesh-style-nonce"]')?.content;
  const create = (tag, options) => {
    const element = original.call(document, tag, options);
    if (tag.toLowerCase() === 'style') element.nonce = nonce;
    return element;
  };
  const doc = new Proxy(document, {
    get(target, name) {
      if (name === 'createElement') return create;
      const value = Reflect.get(target, name, target);
      return typeof value === 'function' ? value.bind(target) : value;
    },
  });
  const term = new Terminal({
    documentOverride: doc, cursorBlink: true, cursorStyle: 'bar', fontSize: 14,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
    scrollback: 5000, lineHeight: 1.25, disableStdin: true,
    theme: { background: '#101c2b', foreground: '#dce7f5', cursor: '#55e0cb', selectionBackground: '#365476',
      green: '#6fe0c5', blue: '#8fbaff', cyan: '#79dce6', red: '#f18f91', yellow: '#f0d19a' },
  });
  const fit = new FitAddon();
  term.loadAddon(fit);
  document.createElement = create;
  try { term.open(host); } finally { document.createElement = original; }
  return { term, fit };
}

const dimensions = term => ({ cols: Math.min(512, term.cols), rows: Math.min(512, term.rows) });
const encoder = new TextEncoder();
export function mountTerminal(root, client) {
  const { hello, tools, signal, invoke, toast, device } = client;
  const ready = ['pty_open', 'pty_read', 'pty_write', 'pty_close'].every(t => tools.has(t));
  const notice = 'Shell 以设备当前用户身份运行，可访问工作区外的文件和程序。仅在可信设备上使用。';
  if (!ready) {
    const title = el('h2', '', '正在检查终端权限');
    const help = el('p', '', '正在读取设备的访问模式。');
    const settings = button('设备配置', 'tune', client.manage, 'primary');
    const retry = button('重新连接', 'refresh', client.reconnect);
    const panel = group('card terminal-help', group('work-avatar', icon('terminal')), title,
      help, group('work-actions', settings, retry), el('p', 'work-note', notice));
    title.setAttribute('role', 'status');
    root.append(panel);
    if (!hello.terminal_scope) {
      title.textContent = '平台尚未开放终端';
      help.textContent = '请确认设备管理连接在线。自建平台可在 --saas-workspace-grants 中添加 pty:' + hello.alias + ' 后重启平台服务。';
      settings.hidden = true;
      retry.classList.add('primary');
    } else {
      client.status().catch(() => null).then(status => {
        if (signal.aborted) return;
        if (status?.terminal_approved === false) {
          title.textContent = '这台设备已关闭终端';
          help.textContent = '此设备保留了本机的授权设置。请设备管理员确认终端授权后重新连接。';
        } else if (status?.config?.access === 'readonly') {
          title.textContent = '只读模式下终端已停用';
          help.textContent = '在设备配置中选择「开发」并应用配置，即可返回这里打开终端。';
        } else {
          title.textContent = '终端暂不可用';
          help.textContent = '请重连设备。若问题持续，请在设备配置中检查 Agent 版本、访问模式和终端状态。';
        }
      });
    }
    return {};
  }

  let tty, session, opening = false, closing = false, offline = false, resizeTimer;
  const nav = document.querySelector('[data-kind="terminal"]');
  const cwd = el('input', 'work-input');
  cwd.placeholder = '输入绝对路径，留空使用工作目录';
  cwd.autocomplete = 'off';
  cwd.spellcheck = false;
  cwd.setAttribute('aria-label', '终端起始目录');
  const start = button('打开终端', 'terminal', launch, 'primary');
  const caption = el('summary', '', '自定义起始目录');
  const directory = el('details', '', caption, cwd);
  directory.ontoggle = () => {
    caption.textContent = cwd.value.trim() && !directory.open ? '起始目录 · ' + cwd.value.trim() : '自定义起始目录';
  };
  const help = empty('terminal', '连接 ' + device.name, notice + '终端读写和调整窗口会计入工具用量。', group('terminal-start', directory, start));
  const status = el('span', 'tty-status', '未启动');
  const deviceLabel = el('span', 'tty-device', device.name || hello.alias);
  deviceLabel.title = deviceLabel.textContent;
  const locationLabel = el('code', 'tty-path', device.name);
  const grid = el('span', 'tty-grid');
  const feedback = el('p', 'work-feedback');
  feedback.hidden = true;
  const host = group('tty-host');
  const screen = group('tty-screen', host);
  screen.hidden = true;
  const interrupt = button('Ctrl+C', null, () => { input('\x03'); tty?.term.focus(); }, 'quiet');
  const clear = button('清屏', null, () => { tty?.term.clear(); tty?.term.focus(); }, 'quiet');
  function setExpanded(on) {
    card.classList.toggle('expanded', on);
    expand.title = on ? '收起终端' : '展开终端';
    expand.setAttribute('aria-label', expand.title);
    expand.setAttribute('aria-pressed', String(on));
  }
  const expand = glyphButton('展开终端', 'expand', () => {
    setExpanded(!card.classList.contains('expanded'));
    fit();
    tty?.term.focus();
  });
  const close = button('结束会话', 'stop', () => end(session, true), 'quiet tty-end');
  const copySelection = glyphButton('复制选中内容', 'copy', () => {
    const text = tty?.term.getSelection();
    if (text) copy(text, toast);
    else toast('请先选中终端内容。');
  });
  const actions = group('work-actions tty-actions', interrupt, clear, copySelection, expand, close);
  actions.hidden = true;
  const bar = group('tty-bar', group('tty-caption', icon('terminal'), deviceLabel, locationLabel, grid), actions);
  const panel = group('tty-panel', bar, help, screen);
  const keys = group('tty-keys');
  for (const [label, value] of [['Esc', '\x1b'], ['Tab', '\t'], ['↑', '\x1b[A'], ['↓', '\x1b[B'], ['←', '\x1b[D'], ['→', '\x1b[C'], ['Enter', '\r']]) {
    keys.append(button(label, null, () => { input(value); tty?.term.focus(); }));
  }
  keys.hidden = true;
  const card = group('card terminal-card', feedback, panel, keys, group('work-row tty-footer', status,
    el('small', 'work-note', '可切换至文件和调用测试。离开工作台会结束会话。')));
  root.append(card);
  cwd.addEventListener('keydown', e => { if (e.key === 'Enter') start.click(); });
  function fit() {
    if (!tty || !host.clientWidth || !host.clientHeight || root.hidden) return;
    tty.fit.fit();
    grid.textContent = tty.term.cols + ' × ' + tty.term.rows;
  }
  const observer = new ResizeObserver(() => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(fit, 90);
  });
  observer.observe(host);
  function sync() {
    nav.classList.toggle('has-session', !!session);
    status.textContent = offline ? '连接中断' : opening ? '正在打开…' : closing ? '正在关闭…' : session ? '会话运行中' : tty ? '会话已结束' : '未启动';
    status.classList.toggle('running', !!session);
    start.disabled = opening || offline || !!session;
    cwd.disabled = opening || offline;
    interrupt.disabled = close.disabled = !session || closing;
    keys.hidden = !session;
    actions.hidden = !tty;
    help.hidden = opening || !!session;
    screen.hidden = !tty && !opening;
    if (tty) {
      tty.term.options.disableStdin = !session || closing || offline;
      if (!session && !opening) {
        help.classList.add('restart-terminal');
        start.lastChild.textContent = '新建终端';
      }
    }
  }
  async function launch() {
    if (opening || session || offline || signal.aborted) return;
    opening = true;
    announce(feedback);
    tty?.term.dispose();
    tty = undefined;
    host.replaceChildren();
    sync();
    try {
      tty = await emulator(host);
      if (!tty || signal.aborted || offline) return;
      fit();
      const result = await invoke('pty_open', { ...dimensions(tty.term), ...(cwd.value.trim() ? { cwd: cwd.value.trim() } : {}) });
      if (!result.session_id) throw new Error('设备未返回终端会话。');
      if (signal.aborted || offline) return;
      const live = session = { id: result.session_id, controller: new AbortController(), buffer: '', writing: false };
      const path = result.resolved_path || device.name;
      locationLabel.replaceChildren(el('bdi', '', path));
      locationLabel.title = '起始目录 · ' + path;
      tty.term.onData(input);
      tty.term.onResize(() => {
        if (session !== live || closing || !tools.has('pty_resize')) return;
        request(live, 'pty_resize', dimensions(tty.term)).catch(error => report(live, error));
      });
      read(live);
    } catch (error) {
      if (!signal.aborted) announce(feedback, error.message, true);
      tty?.term.dispose();
      tty = undefined;
    } finally {
      opening = false;
      sync();
      if (session && !root.hidden) tty.term.focus();
    }
  }
  function request(live, name, args = {}) {
    return invoke(name, { session_id: live.id, ...args }, live.controller.signal);
  }
  function report(live, error) {
    if (session === live && !signal.aborted && !closing) announce(feedback, error.message, true);
  }
  function finish(live) {
    if (!live || session !== live) return;
    clearTimeout(live.timer);
    live.controller.abort();
    session = null;
    closing = false;
    setExpanded(false);
    sync();
  }
  async function end(live, ask) {
    if (!live || closing || live !== session) return;
    if (ask && !await promptAction({ title: '结束终端会话？', body: '正在运行的前台命令也会结束。', label: '结束会话', danger: true, signal })) return;
    if (session !== live || closing) return;
    closing = true;
    sync();
    try {
      await request(live, 'pty_close');
    } catch (error) {
      if (live === session && !signal.aborted && !['session_not_found', 'terminal_unavailable'].includes(error.code)) {
        announce(feedback, '未确认会话已结束，请检查设备。' + error.message, true);
      }
    } finally { finish(live); }
  }
  async function read(live) {
    let cursor = 0;
    try {
      while (session === live && !closing) {
        const out = await request(live, 'pty_read', { cursor, max_bytes: 65536, wait_ms: 25000 });
        if (session !== live) return;
        if (!Number.isSafeInteger(out.next_cursor) || out.next_cursor < cursor || typeof out.data !== 'string') throw new Error('设备输出格式异常。');
        cursor = out.next_cursor;
        if (out.truncated) announce(feedback, '输出较多，部分早期内容已移出滚动缓冲。');
        if (out.data) await new Promise(resolve => tty.term.write(out.data, resolve));
        if (out.eof) return finish(live);
      }
    } catch (error) {
      report(live, error);
      await end(live, false);
    }
  }
  // Hold only unsent input. Await each write to preserve key order through
  // relay latency and split large pastes on Unicode character boundaries.
  function input(data) {
    const live = session;
    if (!live || closing || offline) return;
    if (data.length + live.buffer.length > 256 * 1024) return announce(feedback, '待发送内容过长，请分段输入。', true);
    live.buffer += data;
    if (!live.writing && !live.timer) live.timer = setTimeout(() => flush(live), 24);
  }
  async function flush(live) {
    live.timer = null;
    live.writing = true;
    try {
      while (live.buffer && session === live && !closing) {
        let n = Math.min(live.buffer.length, 16384);
        if (n < live.buffer.length && /[\uD800-\uDBFF]/.test(live.buffer[n - 1])) n--;
        const data = live.buffer.slice(0, n);
        live.buffer = live.buffer.slice(n);
        const reply = await request(live, 'pty_write', { data });
        if (reply.written !== encoder.encode(data).length) throw new Error('终端只收到部分输入，请检查当前命令。');
        if (/[\r\n]/.test(data)) client.filesChanged();
      }
    } catch (error) {
      report(live, error);
      await end(live, false);
    } finally { live.writing = false; }
  }
  host.addEventListener('paste', async event => {
    const live = session, text = event.clipboardData?.getData('text/plain');
    if (!text || !live || !/[\r\n\x1b]/.test(text)) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    const yes = await promptAction({ title: '粘贴多行或控制字符？', body: '粘贴的内容可能立即执行。请确认来源和命令。',
      label: '粘贴到终端', signal });
    if (yes && session === live) { tty.term.paste(text); tty.term.focus(); }
  }, true);
  signal.addEventListener('abort', () => {
    clearTimeout(resizeTimer);
    observer.disconnect();
    finish(session);
    tty?.term.dispose();
  }, { once: true });
  sync();
  return {
    activate() { requestAnimationFrame(() => { if (!signal.aborted && !root.hidden) { fit(); if (session) tty?.term.focus(); } }); },
    chooseDirectory(path) {
      if (session || opening) { toast('已有终端运行，结束会话后可切换起始目录。'); return; }
      cwd.value = path;
      directory.open = true;
      start.focus();
    },
    warning: () => (session || opening) && '离开将结束终端会话',
    disconnect() { offline = true; finish(session); sync(); },
  };
}
