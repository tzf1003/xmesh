// Files on their way to the selected device and files a conversation carries.
// The browser turns each file into what a model can use; the device stores it.
// Only PNG, JPEG, WebP and GIF are ever shown as pictures, from blob addresses
// with a type chosen here; everything else is offered as a download.
import { requestID } from './control.js';
import { el, icon, promptAction, size as sizeText, sleep } from './kit.js';
import { visible } from './transcript.js';

const CHUNK = 128 << 10;
export const MAX_FILE = 25 << 20;
const MAX_VIEW = 3584 << 10;
const MAX_THUMB = 48 << 10;
const MAX_EDGE = 2000;
export const MAX_FILES = 10;
const pictures = ['image/png', 'image/jpeg', 'image/webp'];
const shown = [...pictures, 'image/gif'];

// ---- requests

const transient = err => !err.status || [502, 503, 504].includes(err.status) ||
  ['agent_busy', 'agent_unavailable', 'relay_limit'].includes(err.code);

// The upload endpoint takes no request ID: every action is safe to repeat.
async function call(device_id, action, input, signal) {
  for (let delay = 500; ; delay *= 2) {
    try {
      const res = await fetch('/v1/pi/attach', {
        method: 'POST', mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error',
        referrerPolicy: 'strict-origin', headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        signal: AbortSignal.any([signal, AbortSignal.timeout(90000)]),
        body: JSON.stringify({ device_id, action, input }),
      });
      const body = await res.json().catch(() => null);
      if (res.status !== 200 || !body?.result) throw { status: res.status, code: body?.error };
      return body.result;
    } catch (err) {
      signal.throwIfAborted();
      if (!transient(err) || delay > 8000) throw err;
      await sleep(delay, signal);
      signal.throwIfAborted();
    }
  }
}

// Three chunks at a time leaves the device room for a thumbnail or a download.
async function pool(items, signal, work) {
  const stop = new AbortController();
  const either = AbortSignal.any([signal, stop.signal]);
  let next = 0, failure;
  await Promise.all(Array.from({ length: Math.min(3, items.length) }, async () => {
    while (next < items.length && !either.aborted) {
      try { await work(items[next++], either); }
      catch (err) { failure ??= err; stop.abort(); }
    }
  }));
  signal.throwIfAborted();
  if (failure) throw failure;
}

const base64 = blob => new Promise((resolve, reject) => {
  const reader = new FileReader();
  reader.onload = () => resolve(reader.result.slice(reader.result.indexOf(',') + 1));
  reader.onerror = () => reject(reader.error);
  reader.readAsDataURL(blob);
});

async function upload(device, id, prepared, signal, progress) {
  const { name, kind, size, parts } = prepared;
  const manifest = parts.map(({ blob, ...part }) => ({ ...part, size: blob.size }));
  const total = parts.reduce((sum, part) => sum + part.blob.size, 0);
  const begin = () => call(device, 'pi.attach.begin', { attachment_id: id, name, kind, size, parts: manifest }, signal);
  for (let attempt = 0; ; attempt++) {
    try {
      const status = await begin();
      if (status.ready) return;
      const todo = [];
      let sent = 0;
      parts.forEach(({ blob }, part) => {
        const have = new Set(status.received[part]);
        for (let index = 0; index * CHUNK < blob.size; index++) {
          const length = Math.min(CHUNK, blob.size - index * CHUNK);
          if (have.has(index)) sent += length;
          else todo.push({ part, index, length });
        }
      });
      progress(sent / total);
      let ready = false;
      await pool(todo, signal, async ({ part, index, length }, either) => {
        const data = await base64(parts[part].blob.slice(index * CHUNK, index * CHUNK + length));
        const reply = await call(device, 'pi.attach.chunk', { attachment_id: id, part, index, data }, either);
        ready ||= reply.ready;
        progress((sent += length) / total);
      });
      if (ready || (await begin()).ready) return;
      throw { code: 'pi_attachment_invalid' };
    } catch (err) {
      // A restarted Agent forgets a half finished upload.
      if (err?.code !== 'pi_attachment_missing' || attempt) throw err;
    }
  }
}

async function readPart(device, id, part, signal) {
  const read = (index, own) => call(device, 'pi.attach.read', { attachment_id: id, part, index }, own);
  const decode = text => Uint8Array.from(atob(text), c => c.charCodeAt(0));
  const first = await read(0, signal);
  const pieces = [decode(first.data)];
  const rest = Array.from({ length: Math.ceil(first.size / CHUNK) - 1 }, (_, i) => i + 1);
  await pool(rest, signal, async (index, either) => { pieces[index] = decode((await read(index, either)).data); });
  return new Blob(pieces, { type: shown.includes(first.type) ? first.type : 'application/octet-stream' });
}

// ---- turning a file into parts

const encoder = new TextEncoder();
export function cleanName(raw) {
  let name = raw.replace(/\p{Cc}/gu, ' ').trim() || '附件';
  if (encoder.encode(name).length <= 240) return name;
  const dot = name.lastIndexOf('.');
  const ext = dot > 0 && name.length - dot <= 16 ? name.slice(dot) : '';
  const stem = Array.from(ext ? name.slice(0, dot) : name);
  while (encoder.encode(stem.join('') + ext).length > 240) stem.pop();
  return stem.join('').trim() + ext || '附件';
}

const digest = async blob => Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', await blob.arrayBuffer())),
  b => b.toString(16).padStart(2, '0')).join('');

const mimeOf = type => /^[a-z0-9][a-z0-9.+-]{0,63}\/[a-z0-9][a-z0-9.+-]{0,90}$/.test(type) ? type : 'application/octet-stream';

// Location and orientation live in metadata blocks. An image carrying one is
// drawn again, so the model gets it upright and without them. WebP and PNG may
// put them after the pixels, so the whole file is searched; a chance match only
// costs a redraw.
function hasMetadata(bytes) {
  const text = new TextDecoder('latin1').decode(bytes);
  return /Exif\0\0|eXIf|http:\/\/ns\.adobe\.com\/xap|XML:com\.adobe\.xmp|Raw profile type|EXIF|XMP |ANIM|acTL/.test(text);
}

function draw(bitmap, edge, type, quality, background) {
  const scale = Math.min(1, edge / Math.max(bitmap.width, bitmap.height));
  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.round(bitmap.width * scale));
  canvas.height = Math.max(1, Math.round(bitmap.height * scale));
  const context = canvas.getContext('2d');
  if (background) {
    context.fillStyle = background;
    context.fillRect(0, 0, canvas.width, canvas.height);
  }
  context.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  return new Promise((resolve, reject) => canvas.toBlob(blob => blob ?
    resolve({ blob, width: canvas.width, height: canvas.height }) : reject(new Error('canvas')), type, quality));
}

// Shrinks until the encoded image fits.
async function encode(bitmap, edge, limit, type, background) {
  for (let quality = 0.9; ; quality -= 0.1) {
    const out = await draw(bitmap, edge, type, quality, background);
    // A PNG ignores quality, so a large one turns into a JPEG.
    if (out.blob.size <= limit) return out;
    if (type === 'image/png') { type = 'image/jpeg'; background = '#fff'; continue; }
    if (quality < 0.5) { edge = Math.round(edge * 0.8); quality = 0.9; }
  }
}

async function picture(file, bytes) {
  const bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' });
  try {
    const type = mimeOf(file.type);
    const parts = [{ role: 'original', type, blob: file }];
    let view = { blob: file, type, width: bitmap.width, height: bitmap.height };
    if (pictures.includes(type) && file.size <= MAX_VIEW && Math.max(bitmap.width, bitmap.height) <= MAX_EDGE && !hasMetadata(bytes)) {
      Object.assign(parts[0], { width: bitmap.width, height: bitmap.height });
    } else {
      const lossless = type === 'image/png' || type === 'image/gif';
      const out = await encode(bitmap, MAX_EDGE, MAX_VIEW, lossless ? 'image/png' : 'image/jpeg', lossless ? null : '#fff');
      view = { ...out, type: out.blob.type };
      parts.push({ role: 'view', ...view });
    }
    const thumb = await encode(bitmap, 320, MAX_THUMB, 'image/jpeg', '#fff');
    parts.push({ role: 'thumb', type: 'image/jpeg', ...thumb });
    return parts;
  } finally { bitmap.close(); }
}

// Returns the text of a file, or null when it is not text. utf8 says that the
// file itself can be read as it is.
export function decodeText(bytes) {
  const attempt = label => {
    try { return new TextDecoder(label, { fatal: true }).decode(bytes); } catch { return null; }
  };
  const plain = text => {
    if (text === null || text.includes('\0')) return null;
    const controls = text.slice(0, 1 << 16).match(/[\x01-\x07\x0e-\x1a\x1c-\x1f]/g)?.length ?? 0;
    return controls > Math.min(text.length, 1 << 16) / 200 ? null : text;
  };
  if (bytes[0] === 0xff && bytes[1] === 0xfe) return { text: plain(attempt('utf-16le')), utf8: false };
  if (bytes[0] === 0xfe && bytes[1] === 0xff) return { text: plain(attempt('utf-16be')), utf8: false };
  const utf8 = plain(attempt('utf-8'));
  if (utf8 !== null) return { text: utf8, utf8: true };
  if (bytes.subarray(0, 1 << 16).includes(0)) return { text: null };
  return { text: plain(attempt('gb18030')), utf8: false };
}

// Formats whose bytes may happen to decode but are not something to read.
const opaque = /\.(zip|7z|rar|gz|xz|bz2|tar|docx?|xlsx?|pptx?|pdf|exe|dll|so|dylib|bin|iso|dmg|apk|jar|class|wasm|mp[34]|mov|avi|wav|flac|sqlite|db)$/i;

async function prepare(file, name, { password, signal, progress }) {
  const bytes = new Uint8Array(await file.arrayBuffer());
  const heic = /\.(heic|heif)$/i.test(name) || /^image\/hei[cf]$/.test(file.type);
  let kind = 'file', parts = [{ role: 'original', type: mimeOf(file.type), blob: file }];
  let pages;
  const notices = [];
  const pdf = (file.type === 'application/pdf' || /\.pdf$/i.test(name)) &&
    new TextDecoder('latin1').decode(bytes.subarray(0, 1024)).includes('%PDF-');
  if (pdf) {
    // The reader is large, so it arrives with the first PDF.
    const reader = await import('./pdfread.js');
    const out = await reader.readPDF(bytes, { password, signal, progress, encode });
    kind = 'pdf';
    parts[0].type = 'application/pdf';
    ({ pages } = out);
    if (out.omitted.length) notices.push(`扫描页超过 ${out.scans.length} 页，第 ${reader.ranges(out.omitted)} 页没有转成图片`);
    if (out.blank.length) notices.push(`第 ${reader.ranges(out.blank)} 页转出来是空白，可能是空白页或页内图片太大`);
    if (out.text) parts.push({ role: 'text', type: 'text/plain', blob: out.text });
    for (const { blob, width, height, page } of out.scans) parts.push({ role: 'page', type: blob.type, page, width, height, blob });
    if (out.thumb) parts.push({ role: 'thumb', type: 'image/jpeg', ...out.thumb });
  } else if (heic || /^image\/(?!svg)/.test(file.type)) {
    try { parts = await picture(file, bytes); kind = 'image'; }
    catch {
      if (heic) throw { code: 'heic' };
    }
  } else if (!opaque.test(name)) {
    const decoded = decodeText(bytes);
    if (decoded.text) {
      const converted = decoded.utf8 ? null : new Blob([decoded.text], { type: 'text/plain' });
      if (!converted || converted.size <= MAX_FILE) {
        kind = 'text';
        if (converted) parts.push({ role: 'text', type: 'text/plain', blob: converted });
      }
    }
  }
  for (const part of parts) part.sha256 = await digest(part.blob);
  return { name, kind, size: file.size, parts, pages, notice: notices.join('；') };
}

// Decoding several large photos at once can run a phone out of memory.
let decoding = Promise.resolve();
// A cancelled file gives up its turn at once: a PDF reader torn down halfway
// may never answer what it was asked.
function queued(work, signal) {
  const turn = decoding.then(() => new Promise((resolve, reject) => {
    signal.throwIfAborted();
    const stop = () => reject(signal.reason);
    signal.addEventListener('abort', stop, { once: true });
    work().then(resolve, reject).finally(() => signal.removeEventListener('abort', stop));
  }));
  decoding = turn.catch(() => {});
  return turn;
}

// ---- drafts

// Unsent files stay with their conversation while the page is open.
const drafts = new Map();

// tray manages the files of the message being written on one device. changed
// runs whenever what can be sent may have changed.
export function tray({ device, signal, changed, explain }) {
  const list = el('ul', 'st-files st-tray');
  list.setAttribute('aria-label', '附件');
  const status = el('p', 'st-sr');
  status.setAttribute('role', 'status');
  const alert = el('p', 'st-note st-bad');
  alert.setAttribute('role', 'alert');
  const node = el('div', 'st-attach', list, alert, status);
  let key = `${device}/new`;
  const items = () => drafts.get(key) || [];

  function draw() {
    list.replaceChildren(...items().map(row));
    list.hidden = !items().length;
    node.hidden = list.hidden && alert.hidden;
  }
  function complain(text) {
    alert.textContent = text;
    alert.hidden = !text;
    node.hidden = !text && !items().length;
  }
  function render() {
    draw();
    changed();
  }
  function remove(item) {
    const all = items();
    const i = all.indexOf(item);
    if (i < 0) return;
    all.splice(i, 1);
    item.controller?.abort();
    URL.revokeObjectURL(item.thumbURL);
    // Nothing else refers to an unsent upload.
    if (item.device) call(item.device, 'pi.attach.discard', { attachment_id: item.id }, new AbortController().signal).catch(() => {});
    complain('');
    render();
  }
  function label(item) {
    if (item.state === 'preparing') return item.reading || '处理中…';
    if (item.state === 'uploading') return `上传中 ${Math.floor(item.progress * 100)}%`;
    if (item.state === 'ready') return '已就绪';
    return item.error;
  }
  function row(item) {
    const art = item.thumbURL ? el('img', 'st-thumb-img') : icon('file');
    if (item.thumbURL) { art.src = item.thumbURL; art.alt = ''; }
    const state = el('small', item.state === 'error' ? 'st-bad' : '', label(item));
    const bar = el('progress');
    bar.max = 1;
    bar.value = item.progress;
    bar.hidden = item.state !== 'uploading';
    bar.setAttribute('aria-label', `${item.name} 上传进度`);
    const act = (text, handler) => {
      const b = el('button', 'quiet', text);
      b.type = 'button';
      b.setAttribute('aria-label', `${text} ${item.name}`);
      b.addEventListener('click', handler);
      return b;
    };
    const busy = ['preparing', 'uploading'].includes(item.state);
    item.parts = { state, bar };
    const { pages, notice } = item.prepared || {};
    return el('li', 'st-file', el('span', 'st-art', art),
      el('span', 'st-file-text', el('strong', '', visible(item.name)),
        el('small', '', [sizeText(item.file.size), pages ? `${pages} 页` : ''].filter(Boolean).join(' · ')), state,
        notice ? el('small', 'st-cut', notice) : null, bar),
      item.state === 'error' && item.locked ? act('输入密码', () => unlock(item)) : null,
      item.state === 'error' && !item.locked && !item.broken ? act('重试', () => start(item)) : null,
      act(busy ? '取消' : '移除', () => remove(item)));
  }
  // The password stays in this browser; the device gets what was read with it.
  async function unlock(item) {
    const password = await promptAction({ title: '输入 PDF 密码', body: `「${visible(item.name)}」有密码。密码只在这个浏览器里使用。`,
      field: '密码', secret: true, label: '打开', signal });
    if (!password || !items().includes(item)) return;
    item.password = password;
    void start(item);
  }
  function reading(item, done, total, rendering) {
    item.reading = rendering ? `扫描页转图片 ${done + 1}/${total}` : `读取第 ${done + 1}/${total} 页`;
    if (item.parts) item.parts.state.textContent = label(item);
  }
  function progress(item, value) {
    item.progress = value;
    if (!item.parts) return;
    item.parts.state.textContent = label(item);
    item.parts.bar.value = value;
  }
  // start prepares a file once and sends it to the device. Repeating it resumes.
  async function start(item) {
    item.controller?.abort();
    const controller = item.controller = new AbortController();
    const stop = item.stop = AbortSignal.any([controller.signal, signal]);
    const mine = () => item.controller === controller;
    try {
      if (!item.prepared) {
        item.state = 'preparing';
        item.reading = '';
        item.locked = item.broken = false;
        render();
        item.prepared = await queued(() => prepare(item.file, item.name, { password: item.password, signal: stop,
          progress: (...at) => { if (mine()) reading(item, ...at); } }), stop);
        stop.throwIfAborted();
        // pictures is what a model would have to see; image says there is
        // nothing else it could be given.
        const { kind, parts } = item.prepared;
        item.pictures = kind === 'image' ? 1 : parts.filter(p => p.role === 'page').length;
        item.image = kind === 'image' || item.pictures > 0 && !parts.some(p => p.role === 'text');
        const thumb = item.prepared.parts.find(p => p.role === 'thumb');
        if (thumb) item.thumbURL = URL.createObjectURL(thumb.blob);
      }
      item.state = 'uploading';
      item.device = device;
      item.progress = 0;
      render();
      await upload(device, item.id, item.prepared, stop, value => progress(item, value));
      if (!mine()) return;
      item.state = 'ready';
      status.textContent = `${item.name} 已就绪`;
    } catch (err) {
      if (!mine()) return;
      if (stop.aborted) { item.state = 'paused'; return; }
      item.state = 'error';
      item.locked = err?.code === 'pdf_password';
      item.broken = ['pdf_invalid', 'pdf_long'].includes(err?.code);
      item.error = err?.code === 'heic' ? '这张 HEIC 图片浏览器打不开，请改用 JPEG' :
        item.locked ? (err.wrong ? '密码不对' : '这个 PDF 有密码') :
        err?.code === 'pdf_long' ? '这个 PDF 超过 500 页，请拆分后再发' :
        err?.code === 'pdf_invalid' ? '这个 PDF 打不开，可能已经损坏' : explain(err);
      status.textContent = `${item.name}：${item.error}`;
    }
    if (!signal.aborted) render();
  }
  function add(files) {
    complain('');
    const all = drafts.get(key) || [];
    drafts.set(key, all);
    for (const file of files) {
      const name = cleanName(file.name || '粘贴的文件');
      if (all.length >= MAX_FILES) { complain(`一条消息最多带 ${MAX_FILES} 个附件。`); break; }
      if (!file.size) { complain(`「${visible(name)}」是空文件。`); continue; }
      if (file.size > MAX_FILE) { complain(`「${visible(name)}」超过 25 MB。`); continue; }
      const item = { id: requestID(), file, name, state: 'preparing', progress: 0 };
      all.push(item);
      void start(item);
    }
    render();
  }
  // A draft that moved to this device, or was left mid-upload, goes on.
  function resume() {
    for (const item of items()) {
      if (item.device && item.device !== device) {
        item.device = null;
        item.state = 'paused';
      }
      // Also picks up one cut off by leaving the page a moment ago.
      if (item.state === 'paused' || !['ready', 'error'].includes(item.state) && (!item.stop || item.stop.aborted)) void start(item);
    }
  }
  complain('');
  return {
    node, add,
    get items() { return items(); },
    // Shows the files of another conversation. The caller refreshes itself.
    show(conversation) {
      const next = `${device}/${conversation || 'new'}`;
      if (next !== key) complain('');
      key = next;
      resume();
      draw();
    },
    // The conversation being written got its identifier.
    promote(conversation) {
      const next = `${device}/${conversation}`;
      if (key !== `${device}/new`) return;
      const moved = drafts.get(key);
      drafts.delete(key);
      key = next;
      if (moved) drafts.set(key, [...(drafts.get(key) || []), ...moved]);
      draw();
    },
    // Hands the files to a message being sent; restore puts them back.
    take() {
      const from = key, taken = items();
      drafts.delete(from);
      render();
      return {
        files: taken,
        restore() {
          drafts.set(from, [...taken, ...(drafts.get(from) || [])]);
          render();
        },
      };
    },
    sent(files) { for (const item of files) URL.revokeObjectURL(item.thumbURL); },
    // Sends everything again, after the device says it no longer has a file.
    again() {
      for (const item of items()) {
        item.id = requestID();
        void start(item);
      }
    },
  };
}

// Moves the files being written to another device, which takes them anew.
export function carry(from, conversation, to) {
  const old = `${from}/${conversation || 'new'}`;
  const files = drafts.get(old);
  if (!files?.length) return;
  drafts.delete(old);
  for (const item of files) {
    item.controller?.abort();
    item.controller = null;
    item.state = 'paused';
    item.device = null;
    item.id = requestID();
  }
  drafts.set(`${to}/new`, [...files, ...(drafts.get(`${to}/new`) || [])]);
}

// ---- files of saved and sent messages

// gallery renders the files of messages. release frees what it loaded when the
// conversation leaves the screen.
export function gallery({ device, signal, report }) {
  let scope = new AbortController();
  const urls = new Map();
  const live = () => AbortSignal.any([scope.signal, signal]);
  function url(id, part) {
    const key = `${id}/${part}`;
    if (!urls.has(key)) {
      const loading = readPart(device, id, part, live()).then(blob => URL.createObjectURL(blob));
      loading.catch(() => urls.delete(key));
      urls.set(key, loading);
    }
    return urls.get(key);
  }
  const seen = new IntersectionObserver(entries => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      seen.unobserve(entry.target);
      entry.target.load?.();
    }
  }, { rootMargin: '200px' });
  signal.addEventListener('abort', () => release(), { once: true });
  function release() {
    scope.abort();
    scope = new AbortController();
    seen.disconnect();
    for (const loading of urls.values()) loading.then(URL.revokeObjectURL, () => {});
    urls.clear();
  }
  const part = (file, role) => file.parts.findIndex(p => p.role === role);

  async function download(file, control) {
    const text = control.textContent;
    control.disabled = true;
    control.textContent = '下载中…';
    try {
      const blob = await readPart(device, file.id, part(file, 'original'), live());
      const a = el('a');
      a.href = URL.createObjectURL(new Blob([blob], { type: 'application/octet-stream' }));
      a.download = file.name;
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    } catch (err) {
      if (!live().aborted) report(err);
    } finally {
      control.disabled = false;
      control.textContent = text;
    }
  }
  function downloader(file, text) {
    const b = el('button', 'quiet', text);
    b.type = 'button';
    b.setAttribute('aria-label', `${text} ${file.name}`);
    b.addEventListener('click', () => download(file, b));
    return b;
  }
  function open(file) {
    const original = part(file, 'original');
    const full = part(file, 'view') >= 0 ? part(file, 'view') : original;
    const image = el('img');
    image.alt = visible(file.name);
    const note = el('p', 'st-note', '正在读取图片…');
    const close = el('button', 'quiet', '关闭');
    close.type = 'button';
    const dialog = el('dialog', 'st-viewer', el('div', 'st-bar', el('strong', '', visible(file.name)), close),
      note, image, el('div', 'st-row', downloader(file, '下载原图')));
    dialog.setAttribute('aria-label', visible(file.name));
    close.addEventListener('click', () => dialog.close());
    const stop = () => dialog.close();
    scope.signal.addEventListener('abort', stop, { once: true });
    dialog.addEventListener('close', () => dialog.remove(), { once: true });
    document.body.append(dialog);
    dialog.showModal();
    url(file.id, full).then(src => { image.src = src; note.remove(); }, () => {
      note.textContent = '图片读取失败，请确认设备在线后重试。';
    });
  }
  // Describes files just sent, showing the thumbnails this browser already has.
  function adopt(items) {
    return items.map(({ id, prepared: { name, kind, size, parts } }) => {
      const file = { id, name, kind, size, parts: parts.map(({ role, type }) => ({ role, type })) };
      const small = part(file, 'thumb');
      if (small >= 0 && !urls.has(`${id}/${small}`)) urls.set(`${id}/${small}`, Promise.resolve(URL.createObjectURL(parts[small].blob)));
      return file;
    });
  }
  function render(files) {
    const list = el('ul', 'st-files');
    list.setAttribute('aria-label', '附件');
    for (const file of files) {
      const name = visible(file.name);
      if (file.kind === 'image') {
        const image = el('img', 'st-thumb-img');
        image.alt = name;
        const b = el('button', 'st-thumb', image);
        b.type = 'button';
        b.setAttribute('aria-label', `查看图片 ${name}`);
        b.title = name;
        b.addEventListener('click', () => open(file));
        const item = el('li', '', b);
        const small = part(file, 'thumb') >= 0 ? part(file, 'thumb') : part(file, 'original');
        item.load = () => url(file.id, small).then(src => { image.src = src; }, () => { b.append(name); });
        seen.observe(item);
        list.append(item);
      } else {
        const art = el('span', 'st-art', icon('file'));
        const item = el('li', 'st-file', art,
          el('span', 'st-file-text', el('strong', '', name), el('small', '', sizeText(file.size))),
          downloader(file, '下载'));
        const small = part(file, 'thumb');
        if (small >= 0) {
          item.load = () => url(file.id, small).then(src => {
            const image = el('img', 'st-thumb-img');
            image.alt = '';
            image.src = src;
            art.replaceChildren(image);
          }, () => {});
          seen.observe(item);
        }
        list.append(item);
      }
    }
    return list;
  }
  return { adopt, render, release };
}
