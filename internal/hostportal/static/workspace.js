import { el, group, icon, button, glyphButton, empty, checked, failure } from './kit.js';
import { mountTools } from './tools.js';
import { devicePath, mountFiles } from './files.js';
import { validDirectory } from './config.js';
import { mountTerminal } from './terminal.js';

export const workModes = new Map([
  ['tools', ['调用测试', mountTools]], ['files', ['文件管理', mountFiles]], ['terminal', ['交互式终端', mountTerminal]],
]);

// One socket = one selected device. Never replay input when connectivity changes.
function connect({ id, signal, ready, disconnected }) {
  const url = new URL('/v1/workspace', location.href);
  url.protocol = 'wss:';
  const ws = new WebSocket(url, 'xmesh-workspace-v1');
  const pending = new Map();
  let next = 0, connected = false, stopped = false;
  const deadline = setTimeout(() => stop(failure('device_unavailable')), 16000);
  function stop(reason) {
    if (stopped) return;
    stopped = true;
    clearTimeout(deadline);
    ws.close();
    for (const request of pending.values()) request.reject(failure('call_interrupted'));
    pending.clear();
    if (!signal.aborted) disconnected(reason);
  }
  signal.addEventListener('abort', () => stop(), { once: true });
  ws.addEventListener('close', () => stop(failure('disconnected', connected ?
    '连接已断开。写入或调用可能已执行，请核对结果后再试。' : '工作台连接失败，请检查网络和平台的 WebSocket 服务。')));
  ws.addEventListener('open', () => {
    if (!stopped) ws.send(JSON.stringify({ device_id: id }));
  });
  ws.addEventListener('message', event => {
    if (stopped) return;
    let data;
    try { data = JSON.parse(event.data); } catch { return stop(failure('invalid_response')); }
    if (data?.error === 'login_required' || data?.error && !data.id) return stop(failure(data.error));
    if (!connected) {
      if (data?.device_id !== id || !Array.isArray(data.tools)) return stop(failure('invalid_response'));
      connected = true;
      clearTimeout(deadline);
      ready(data, call);
      return;
    }
    const request = pending.get(data?.id);
    if (!request) return;
    pending.delete(data.id);
    if (data.error || !data.result) request.reject(failure(data.error));
    else request.resolve(data.result);
  });
  function call(tool, args = {}, abort) {
    return new Promise((resolve, reject) => {
      if (signal.aborted || abort?.aborted) return reject(new DOMException('已取消', 'AbortError'));
      if (stopped || !connected || ws.readyState !== WebSocket.OPEN) return reject(failure('device_unavailable'));
      const id = ++next;
      const raw = JSON.stringify({ id, tool, arguments: args });
      if (new TextEncoder().encode(raw).length > 2 * 1024 * 1024) return reject(failure('size', '单次请求超过 2 MiB，请分块传输文件。'));
      const cancel = () => {
        if (!pending.delete(id)) return;
        if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ cancel: id }));
        reject(new DOMException('已取消', 'AbortError'));
      };
      const finish = callback => value => {
        abort?.removeEventListener('abort', cancel);
        callback(value);
      };
      ws.send(raw);
      pending.set(id, { resolve: finish(resolve), reject: finish(reject) });
      abort?.addEventListener('abort', cancel, { once: true });
    });
  }
}

// The picker only lists children on request. A directory choice is still a draft.
export function browseFolders(id, status, lifetime, choose, signOut) {
  const controller = new AbortController();
  const { signal } = controller;
  const base = status.device_files ? '.' : status.config.directory;
  const path = el('code');
  const info = el('p', 'work-note', '正在连接设备…');
  info.setAttribute('role', 'status');
  const folders = group('directory-list');
  const cancel = button('取消', null, () => dialog.close());
  const confirm = button('选择此目录', null, () => {
    choose(selected);
    dialog.close();
  }, 'primary');
  confirm.disabled = true;
  const dialog = el('dialog', 'work-dialog', group('work-prompt', el('h2', '', '选择工作子目录'),
    path, info, folders, group('work-actions', cancel, confirm)));
  dialog.setAttribute('aria-label', '选择工作子目录');
  const close = () => dialog.close();
  dialog.onclose = () => {
    controller.abort();
    dialog.remove();
  };
  lifetime.addEventListener('abort', close, { once: true, signal });
  window.addEventListener('hashchange', close, { signal });
  document.body.append(dialog);
  dialog.showModal();
  let selected;
  function error(err) {
    if (signal.aborted || !dialog.open) return;
    if (err.code === 'login_required') { close(); signOut(err.message); return; }
    info.textContent = err.message;
    info.className = 'error';
    folders.replaceChildren();
    confirm.disabled = true;
  }
  function ready(hello, call) {
    if (!hello.tools.some(t => t.name === 'fs_list')) return error(failure('tool_unavailable'));
    async function list(relative) {
      confirm.disabled = true;
      folders.replaceChildren();
      info.textContent = '正在读取目录…';
      path.textContent = relative === '.' ? '工作区根目录' : relative;
      try {
        const root = devicePath(status.workspace);
        const target = relative === '.' ? root.full : root.child(relative.replaceAll('/', root.sep));
        const result = checked(await call('fs_list', { path: target, depth: 1, show_hidden: false }));
        if (signal.aborted || !dialog.open) return;
        if (!Array.isArray(result.entries) || devicePath(result.resolved_path || '').full !== target) {
          throw new Error('请刷新设备配置后重新选择目录。');
        }
        selected = relative;
        const paths = result.entries.filter(e => e?.type === 'dir' && typeof e.name === 'string' && !e.name.includes('/'))
          .map(e => relative === '.' ? e.name : relative + '/' + e.name)
          .filter(p => p !== '.' && validDirectory(p)).sort((a, b) => a.localeCompare(b, 'zh-CN'));
        if (relative !== base) folders.append(button('上一级目录', 'back', () => list(relative.split('/').slice(0, -1).join('/') || '.')));
        for (const child of paths) folders.append(button(child.split('/').at(-1), 'folder', () => list(child)));
        folders.scrollTop = 0;
        info.textContent = paths.length ? '点击文件夹继续浏览。' : '当前目录下没有可选的子目录。';
        confirm.disabled = false;
      } catch (err) { error(err); }
    }
    list(base);
  }
  connect({ id, signal, ready, disconnected: error });
}

export function setupWorkspace({ open, api, toast, signOut }) {
  const root = document.getElementById('workspace-page');
  let current, lastID;
  const needsAttention = () => current && [...current.panels.values()].map(p => p.warning?.()).filter(Boolean).join('。');
  function canLeave() {
    const warning = needsAttention();
    return !warning || window.confirm(warning + '。确认离开设备工作台？');
  }
  window.addEventListener('beforeunload', event => {
    if (needsAttention()) { event.preventDefault(); event.returnValue = true; }
  });
  function reset(forget = true) {
    current?.controller.abort();
    current = null;
    if (forget) lastID = '';
    root.replaceChildren();
    root.hidden = true;
    document.querySelector('[data-kind="terminal"]').classList.remove('has-session');
  }
  function display(session, kind) {
    session.kind = kind;
    const [name, mount] = workModes.get(kind);
    session.title.textContent = name;
    if (!session.client) return;
    for (const [mode, panel] of session.panels) panel.root.hidden = mode !== kind;
    if (!session.panels.has(kind)) {
      const pane = group('work-pane');
      session.body.append(pane);
      const panel = { root: pane, ...mount(pane, session.client) };
      session.panels.set(kind, panel);
      if (session.offline) panel.disconnect?.();
    }
    session.panels.get(kind).activate?.();
  }
  function begin(device, devices, kind) {
    const id = device.device_id;
    const picker = el('select', 'device-picker');
    picker.setAttribute('aria-label', '选择工作设备');
    for (const d of devices) {
      const duplicate = devices.some(other => other !== d && other.name === d.name);
      const label = (d.name || d.device_id) + (duplicate ? ' · ' + d.device_id.slice(-8) : '');
      const option = new Option(label + (d.online ? '' : ' · 离线'), d.device_id);
      option.disabled = !d.online && d.device_id !== id;
      picker.add(option);
    }
    picker.value = id;
    picker.addEventListener('change', () => {
      const target = picker.value;
      picker.value = id;
      open(current.kind, target);
    });
    const title = el('h1'), state = el('span', 'work-state', '连接中');
    state.setAttribute('role', 'status');
    const body = group('work-body'), banner = group('work-connection');
    banner.hidden = true;
    const controller = new AbortController(), { signal } = controller;
    const session = current = { id, kind, controller, panels: new Map(), title, body };
    function reconnect() {
      if (signal.aborted || !canLeave()) return;
      reset(false);
      begin(device, devices, session.kind);
    }
    const retry = glyphButton('重新连接设备', 'refresh', reconnect);
    const header = group('work-heading', title, group('work-device', state,
      el('label', 'picker-wrap', icon('device'), picker), retry));
    const waiting = group('work-wait', icon('refresh'), '正在读取设备工具…');
    waiting.setAttribute('role', 'status');
    body.append(waiting);
    root.hidden = false;
    root.replaceChildren(header, banner, body);
    display(session, kind);
    function disconnected(err) {
      if (signal.aborted) return;
      session.offline = true;
      if (err.code === 'login_required') return signOut(err.message);
      state.className = 'work-state disconnected';
      state.textContent = '已断开';
      for (const panel of session.panels.values()) panel.disconnect?.();
      if (!session.client) {
        body.replaceChildren(group('card', empty('network', '暂时无法连接设备', err.message,
          button('返回 Dashboard', 'back', () => open('overview')), button('重新连接', 'refresh', reconnect, 'primary'))));
      } else {
        banner.setAttribute('role', 'alert');
        banner.replaceChildren(icon('warning'), el('span', '', err.message), button('重新连接', 'refresh', reconnect));
        banner.hidden = false;
      }
      if (err.code === 'disconnected') api('me', undefined, { signal }).catch(e => {
        if (!signal.aborted && e.status === 401) signOut('登录已过期，请重新登录。');
      });
    }
    function ready(hello, call) {
      if (signal.aborted) return;
      state.classList.add('connected');
      state.textContent = '已连接';
      state.title = '设备别名 ' + hello.alias;
      const tools = new Map(hello.tools.map(tool => [tool.name, tool]));
      session.client = {
        signal, call, tools, hello, device, reconnect,
        status: async () => (await api('agent', { device_id: id, action: 'status', input: {} }, { signal })).result,
        toast: (...args) => { if (!signal.aborted) toast(...args); },
        invoke: async (...args) => checked(await call(...args)),
        manage: () => open('device', id, 'access'),
        filesChanged: () => session.panels.get('files')?.invalidate?.(),
        inspect: path => {
          if (signal.aborted) return;
          open('tools', id);
          session.panels.get('tools')?.inspect?.(path);
        },
        terminal: path => {
          if (signal.aborted) return;
          open('terminal', id);
          session.panels.get('terminal')?.chooseDirectory?.(path);
        },
      };
      waiting.remove();
      display(session, session.kind);
    }
    connect({ id, signal, ready, disconnected });
  }
  function navigate(kind, id, devices) {
    const work = workModes.has(kind);
    const target = id || current?.id || lastID;
    const device = devices.find(d => d.device_id === target) || (!id && !current && (devices.find(d => d.online) || devices[0]));
    if (current && (!work || device?.device_id !== current.id)) {
      if (!canLeave()) {
        history.replaceState(null, '', '#' + current.kind + '/' + encodeURIComponent(current.id));
        return false;
      }
      reset(false);
    }
    root.hidden = !work;
    if (!work) return true;
    if (!device) {
      const title = devices.length ? '设备已移除' : '先连接一台设备';
      root.replaceChildren(el('h1', '', workModes.get(kind)[0]), group('card work-missing',
        empty('device', title, '在 Dashboard 中选择在线设备，或使用命令启动 Agent。',
          button('Dashboard', 'back', () => open('overview')), button('命令启动', 'plus', () => {
            open('overview');
            document.getElementById('launch').click();
          }, 'primary'))));
      return true;
    }
    lastID = device.device_id;
    if (!id) history.replaceState(null, '', '#' + kind + '/' + encodeURIComponent(lastID));
    if (current) display(current, kind);
    else begin(device, devices, kind);
    return true;
  }
  return { navigate, reset, canLeave };
}
