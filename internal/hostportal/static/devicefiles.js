// Files on the selected device, reached over the owner's own workspace
// connection: previews and downloads from a conversation, and picking a file to
// give to Pi. Nothing here goes through the management channel. Only PNG, JPEG,
// WebP and GIF are shown as pictures, with a type chosen here; everything that
// reads as text, HTML and SVG included, is shown as plain text.
import { decodeText, MAX_FILE } from './attach.js';
import { devicePath, receive, saveAs } from './files.js';
import { button, checked, el, group, icon, size as sizeText } from './kit.js';
import { connect } from './socket.js';
import { visible } from './transcript.js';

const MAX_TEXT = 512 << 10;
const MAX_LISTED = 500;
const pictures = /\.(png|jpe?g|webp|gif)$/i;
const attachable = /\.(png|jpe?g|webp|gif|pdf)$/i;
const baseName = path => path.split(/[\\/]/).filter(Boolean).at(-1) || path;

function pictureType(b) {
  const ascii = (from, to) => String.fromCharCode(...b.subarray(from, to));
  if (b[0] === 0x89 && ascii(1, 4) === 'PNG') return 'image/png';
  if (b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return 'image/jpeg';
  if (ascii(0, 4) === 'GIF8') return 'image/gif';
  if (ascii(0, 4) === 'RIFF' && ascii(8, 12) === 'WEBP') return 'image/webp';
  return '';
}

function explain(err) {
  if (err.code === 'invalid_cwd' || err.code === 'not_found') return '文件不存在，或不在设备允许访问的范围内。';
  return err.message;
}

// A session lasts as long as the dialog or download that opened it.
function session(device, signal) {
  const controller = new AbortController();
  signal.addEventListener('abort', () => controller.abort(), { once: true, signal: controller.signal });
  const ready = new Promise((resolve, reject) => {
    controller.signal.addEventListener('abort', () => reject(new DOMException('已取消', 'AbortError')), { once: true });
    connect({
      id: device, signal: controller.signal, disconnected: reject,
      ready: (hello, call) => resolve({
        has: tool => hello.tools.some(t => t.name === tool) && !hello.external?.includes(tool),
        invoke: async (...args) => checked(await call(...args)),
      }),
    });
  });
  return { ready, signal: controller.signal, close: () => controller.abort() };
}

// Relative paths mean the same as in the call that named them.
const within = (invoke, cwd) => (tool, args, signal) => invoke(tool, cwd ? { ...args, cwd } : args, signal);

async function fetchFile(live, path, cwd, limit, progress = () => {}) {
  const device = await live.ready;
  if (!device.has('fs_download')) throw new Error('这台设备没有开放文件下载，请在设备权限中开启读取文件。');
  const { file } = await receive(within(device.invoke, cwd), path, live.signal, progress, limit);
  return file;
}

// A dialog that closes with the page and reports when it does.
function dialog(label, signal, closed, ...children) {
  const node = el('dialog', 'st-viewer', ...children);
  node.setAttribute('aria-label', label);
  const stop = () => node.close();
  signal.addEventListener('abort', stop, { once: true });
  node.addEventListener('close', () => {
    signal.removeEventListener('abort', stop);
    node.remove();
    closed();
  }, { once: true });
  document.body.append(node);
  node.showModal();
  return node;
}

// download saves a file of any type up to the transfer limit.
export async function downloadFile(device, path, cwd, signal, control) {
  const text = control.textContent;
  control.disabled = true;
  control.textContent = '下载中…';
  const live = session(device, signal);
  try {
    const file = await fetchFile(live, path, cwd, undefined, (done, total) => {
      control.textContent = `下载中 ${total ? Math.floor(done / total * 100) : 100}%`;
    });
    saveAs(file, baseName(path));
  } catch (err) {
    if (!signal.aborted) throw new Error(explain(err));
  } finally {
    live.close();
    control.disabled = false;
    control.textContent = text;
  }
}

export function previewFile(device, path, cwd, signal) {
  const live = session(device, signal);
  const name = visible(baseName(path));
  const note = el('p', 'st-note', '正在读取文件…');
  note.setAttribute('role', 'status');
  const body = el('div', 'st-preview');
  let url;
  const close = button('关闭', null, () => node.close(), 'quiet');
  const save = button('下载', null, () => downloadFile(device, path, cwd, live.signal, save)
    .catch(err => { note.textContent = err.message; note.hidden = false; }), 'quiet');
  const node = dialog(name, signal, () => {
    live.close();
    if (url) URL.revokeObjectURL(url);
  }, el('div', 'st-bar', el('strong', '', name), close), note, body, el('div', 'st-row', save));
  void (async () => {
    try {
      const picture = pictures.test(path);
      const file = await fetchFile(live, path, cwd, picture ? MAX_FILE : MAX_TEXT);
      const type = pictureType(file);
      if (type) {
        const image = el('img');
        image.alt = name;
        image.src = url = URL.createObjectURL(new Blob([file], { type }));
        body.append(image);
      } else {
        const text = file.length > MAX_TEXT ? null : file.length ? decodeText(file).text : '';
        if (text === null) throw new Error('这种文件不能预览，请下载后用本机应用打开。');
        body.append(el('pre', '', visible(text)));
      }
      note.hidden = true;
    } catch (err) {
      if (!live.signal.aborted) note.textContent = explain(err);
    }
  })();
}

// pickDeviceFile browses the device. A picture or PDF becomes an attachment
// through attach; any other file only has its path written into the message.
export function pickDeviceFile(device, signal, { attach, insert }) {
  const live = session(device, signal);
  const where = el('code', 'st-where');
  const note = el('p', 'st-note', '正在连接设备…');
  note.setAttribute('role', 'status');
  const filter = el('input');
  filter.type = 'search';
  filter.placeholder = '筛选当前目录';
  filter.setAttribute('aria-label', '筛选当前目录');
  const list = el('div', 'st-browse');
  const up = button('上一级目录', 'back', () => open(dir.parent), 'quiet');
  const close = button('关闭', null, () => node.close(), 'quiet');
  const node = dialog('设备上的文件', signal, () => live.close(),
    el('div', 'st-bar', el('strong', '', '设备上的文件'), close),
    el('p', 'st-note', attach ? '图片和 PDF 会作为附件添加，其他文件只把路径写进消息，由 Pi 自己读取。' :
      '选中的文件只把路径写进消息，由 Pi 自己读取。'),
    group('st-row', up, where), filter, note, list);
  let dir, entries = [], connected, busy = false;
  up.disabled = true;
  filter.hidden = true;

  function say(text, bad) {
    note.textContent = text;
    note.hidden = !text;
    note.classList.toggle('st-bad', !!bad);
  }
  function draw() {
    const term = filter.value.trim().toLocaleLowerCase();
    const matching = entries.filter(e => e.name.toLocaleLowerCase().includes(term));
    list.replaceChildren(...matching.slice(0, MAX_LISTED).map(entry => {
      const folder = entry.type === 'dir';
      const b = button(null, null, () => folder ? open(dir.child(entry.name)) : choose(entry), 'quiet st-entry');
      b.append(icon(folder ? 'folder' : 'file'), el('span', '', visible(entry.name)),
        el('small', '', folder ? '' : sizeText(entry.size)));
      return b;
    }));
    if (matching.length > MAX_LISTED) list.append(el('p', 'st-note', `只列出前 ${MAX_LISTED} 项，请用筛选缩小范围。`));
    else if (!matching.length) list.append(el('p', 'st-note', term ? '没有匹配项。' : '目录为空。'));
  }
  async function open(target) {
    if (busy) return;
    busy = true;
    say('正在读取目录…');
    try {
      const result = await connected.invoke('fs_list', { path: target, depth: 1, show_hidden: false }, live.signal);
      dir = devicePath(result.resolved_path);
      entries = (result.entries || []).filter(e => typeof e?.name === 'string' && e.name && !/[\\/]/.test(e.name) &&
        !['.', '..'].includes(e.name) && ['dir', 'file', 'symlink'].includes(e.type))
        .sort((a, b) => Number(b.type === 'dir') - Number(a.type === 'dir') || a.name.localeCompare(b.name, 'zh-CN'));
      where.textContent = visible(dir.full);
      filter.value = '';
      filter.hidden = false;
      up.disabled = !dir.parent;
      say('');
      draw();
    } catch (err) {
      if (!live.signal.aborted) say(explain(err), true);
    } finally { busy = false; }
  }
  async function choose(entry) {
    if (busy) return;
    const path = dir.child(entry.name);
    if (!attach || !attachable.test(entry.name) || entry.size > MAX_FILE || !connected.has('fs_download')) {
      insert(path);
      node.close();
      return;
    }
    busy = true;
    list.inert = up.inert = true;
    try {
      const file = await fetchFile(live, path, undefined, MAX_FILE, (done, total) =>
        say(`正在从设备读取 ${total ? Math.floor(done / total * 100) : 100}%`));
      const type = pictureType(file) || (/\.pdf$/i.test(entry.name) ? 'application/pdf' : '');
      attach(new File([file], entry.name, { type }));
      node.close();
    } catch (err) {
      if (!live.signal.aborted) say(explain(err), true);
    } finally {
      busy = false;
      list.inert = up.inert = false;
    }
  }
  filter.addEventListener('input', draw);
  live.ready.then(device => {
    connected = device;
    if (!device.has('fs_list')) return say('这台设备没有开放列目录，请在设备权限中开启读取文件。', true);
    return open('.');
  }).catch(err => { if (!live.signal.aborted) say(explain(err), true); });
}
