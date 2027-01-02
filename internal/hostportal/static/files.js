import { el, group, icon, button, glyphButton, empty, announce, copy, search, size, promptAction } from './kit.js';

const blockSize = 1024 * 1024;
const fileLimit = 64 * blockSize;
const editorLimit = 512 * 1024;
const pageSize = 100;
const compare = new Intl.Collator('zh-CN', { numeric: true });
const date = new Intl.DateTimeFormat('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false });

async function digest(data) {
  const hash = new Uint8Array(await crypto.subtle.digest('SHA-256', data));
  return Array.from(hash, b => b.toString(16).padStart(2, '0')).join('');
}
function encode(bytes) {
  if (bytes.toBase64) return bytes.toBase64();
  let raw = '';
  for (let i = 0; i < bytes.length; i += 8192) raw += String.fromCharCode(...bytes.subarray(i, i + 8192));
  return btoa(raw);
}
function decode(data) {
  if (Uint8Array.fromBase64) return Uint8Array.fromBase64(data);
  return Uint8Array.from(atob(data), c => c.charCodeAt(0));
}
function tooLarge() { return new Error('浏览器单文件传输上限为 ' + size(fileLimit) + '。'); }
function invalid() { return new Error('文件校验失败，请刷新目录后重新传输。'); }

export async function receive(invoke, path, signal, progress, limit = fileLimit) {
  let offset = 0, transfer, file;
  for (;;) {
    signal.throwIfAborted();
    const part = await invoke('fs_download', { path, byte_offset: offset, transfer_id: transfer, chunk_size: blockSize }, signal);
    const total = part.file_bytes;
    if (!Number.isSafeInteger(total) || total < 0 || part.encoding !== 'base64') throw invalid();
    if (total > fileLimit) throw tooLarge();
    if (total > limit) throw new Error('文件超过预览上限，请下载后查看。');
    file ??= new Uint8Array(total);
    const bytes = decode(part.data);
    if (total !== file.length || bytes.length !== part.bytes || part.next_offset !== offset + bytes.length ||
        part.next_offset > total || await digest(bytes) !== part.sha256) throw invalid();
    file.set(bytes, offset);
    offset = part.next_offset;
    progress(offset, total);
    if (part.eof === true) {
      if (offset !== total || await digest(file) !== part.file_sha256) throw invalid();
      return { file, hash: part.file_sha256 };
    }
    if (!bytes.length || !part.transfer_id || offset >= total) throw invalid();
    transfer = part.transfer_id;
  }
}

async function send(invoke, path, file, signal, progress) {
  if (file.size > fileLimit) throw tooLarge();
  const bytes = new Uint8Array(await file.arrayBuffer());
  const sha256 = await digest(bytes);
  let offset = 0, transfer;
  do {
    signal.throwIfAborted();
    const chunk = bytes.subarray(offset, offset + blockSize);
    const final = offset + chunk.length === bytes.length;
    const part = await invoke('fs_upload', {
      path, byte_offset: offset, transfer_id: transfer, data: encode(chunk), sha256, final, force: false,
    }, signal);
    offset += chunk.length;
    if (part.bytes !== offset || part.complete !== final) throw invalid();
    progress(offset, bytes.length);
    if (final) {
      if (part.sha256 !== sha256) throw invalid();
      return;
    }
    if (!part.transfer_id || part.next_offset !== offset) throw invalid();
    transfer = part.transfer_id;
  } while (offset < bytes.length);
}

export function saveAs(bytes, name) {
  const a = el('a');
  a.href = URL.createObjectURL(new Blob([bytes], { type: 'application/octet-stream' }));
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 30000);
}
function validName(name) {
  if (!name) return '';
  return name === '.' || name === '..' || name !== name.trim() || /[\\/\0-\x1f]/.test(name) ? '请输入单个文件名，去掉路径分隔符和首尾空格。' : '';
}
// All navigation is based on the device's resolved path, including when
// the browser and the device use different operating systems.
export function devicePath(path) {
  const drive = /^[a-z]:[\\/]/i.test(path);
  const sep = drive ? '\\' : '/';
  if (!drive && !path.startsWith('/')) throw new Error('设备未返回有效的绝对路径。');
  const root = drive ? path.slice(0, 2) + sep : '/';
  const names = path.slice(root.length).split(drive ? /[\\/]/ : '/').filter(Boolean);
  const crumbs = [{ name: root, path: root }];
  const join = (base, name) => base + (base.endsWith(sep) ? '' : sep) + name;
  for (const name of names) {
    if (name === '.' || name === '..') throw new Error('设备返回了无效的目录层级。');
    crumbs.push({ name, path: join(crumbs.at(-1).path, name) });
  }
  const full = crumbs.at(-1).path;
  return { full, drive, sep, crumbs, parent: crumbs.at(-2)?.path, child: name => join(full, name) };
}

export function destination(dir, input, move = false) {
  const value = input.trim();
  if (!value || /[\0-\x1f]/.test(value) || value.includes('$HOME') || value.includes('%USERPROFILE%')) {
    throw new Error('请填写设备上的实际路径。');
  }
  if (dir.drive) {
    if (/^[\\/]/.test(value) || /^[a-z]:(?![\\/])/i.test(value) || /[<>:"|?*]/.test(value.replace(/^[a-z]:/i, ''))) {
      throw new Error('请使用本地盘符和完整路径，例如 C:\\Projects。');
    }
  } else if (/^[a-z]:[\\/]|^\\\\/i.test(value)) {
    throw new Error('这台设备的绝对路径以 / 开头。');
  }
  const path = dir.drive ? value.replaceAll('/', '\\') : value;
  if (move && ['', '.', '..'].includes(path.split(dir.sep).at(-1))) throw new Error('请填写包含名称的目标路径。');
  if (dir.drive ? /^[a-z]:\\/i.test(path) : path.startsWith('/')) return path;
  if (!move && (path === '~' || path.startsWith('~' + dir.sep))) return path;
  return dir.child(path);
}

function textFile(bytes) {
  const bom = bytes[0] === 239 && bytes[1] === 187 && bytes[2] === 191;
  let text;
  try { text = new TextDecoder('utf-8', { fatal: true }).decode(bytes); } catch { return null; }
  if (text.includes('\0')) return null;
  const newline = text.match(/\r\n|\r|\n/)?.[0] || '\n';
  const mixed = /[\r\n]/.test(text.replaceAll(newline, ''));
  return { text, mixed, encode: value => (bom ? '\ufeff' : '') + value.replaceAll('\n', newline) };
}

export function mountFiles(root, client) {
  const { signal, hello, invoke, toast } = client;
  const has = key => client.tools.has(key) && !hello.external?.includes(key);
  if (!has('fs_list')) {
    root.append(group('card', empty('folder', '目录浏览尚未开放', '请在设备配置中启用列目录，并确认平台允许读取文件。',
      button('设备配置', 'tune', client.manage))));
    return {};
  }
  let dir, work, entries = [], sort = 'name', direction = 1, page = 0;
  let busy, disconnected, loaded = false, dirty = false, editorDisconnected, stale = false;
  const writable = ['fs_upload', 'fs_write', 'fs_mkdir', 'fs_move', 'fs_delete'].some(has);
  const pathOf = name => dir.child(name);
  const filter = search('筛选当前目录'), query = filter.querySelector('input');
  const hidden = el('input');
  hidden.type = 'checkbox';
  hidden.addEventListener('change', () => list(dir.full, true));
  const fileInput = el('input');
  fileInput.type = 'file';
  fileInput.hidden = true;
  fileInput.multiple = true;
  fileInput.addEventListener('change', () => { upload([...fileInput.files]); fileInput.value = ''; });
  const uploadButton = button('上传', 'up', () => fileInput.click(), 'primary');
  const mkdir = button('新建文件夹', 'folder', () => create(true));
  const newFile = button('新建文件', 'plus', () => create(false));
  uploadButton.hidden = newFile.hidden = !has('fs_upload');
  mkdir.hidden = !has('fs_mkdir');
  const up = glyphButton('上一级目录', 'back', () => list(dir.parent));
  const home = button('工作目录', 'folder', () => list('.'), 'quiet file-home');
  home.setAttribute('aria-label', '返回工作目录');
  const trail = el('nav', 'file-breadcrumbs');
  trail.setAttribute('aria-label', '目录路径');
  const followPath = new ResizeObserver(() => { trail.scrollLeft = trail.scrollWidth; });
  followPath.observe(trail);
  signal.addEventListener('abort', () => followPath.disconnect(), { once: true });
  const address = el('input', 'work-input file-address');
  address.autocomplete = 'off';
  address.spellcheck = false;
  address.autocapitalize = 'none';
  address.setAttribute('aria-label', '目录路径');
  address.enterKeyHint = 'go';
  address.dir = 'ltr';
  address.hidden = true;
  const jump = glyphButton('前往目录', 'edit', editPath);
  const go = glyphButton('前往', 'arrow', submitPath);
  const cancel = glyphButton('取消编辑路径', 'close', () => finishPath(true));
  go.hidden = cancel.hidden = true;
  const refresh = glyphButton('刷新目录', 'refresh', () => list(dir?.full || '.'));
  const copyPath = glyphButton('复制当前路径', 'copy', () => copy(dir.full, toast));
  const inspect = glyphButton('测试列出当前目录', 'play', () => client.inspect(dir.full));
  const terminal = glyphButton('在此目录打开终端', 'terminal', () => client.terminal(dir.full));
  terminal.hidden = !has('pty_open');
  const actions = group('work-actions file-actions', inspect, copyPath, terminal, refresh);
  trail.addEventListener('click', event => {
    if (event.target === trail && !jump.disabled) editPath();
  });
  const location = group('work-row file-path', group('work-actions file-nav', up, home),
    group('file-location', trail, address, jump, cancel, go), actions);
  address.addEventListener('keydown', event => {
    if (event.isComposing) return;
    if (event.key === 'Escape') { event.preventDefault(); finishPath(true); }
    if (event.key === 'Enter') { event.preventDefault(); submitPath(); }
  });
  root.addEventListener('keydown', event => {
    if (event.altKey && event.key === 'ArrowUp' && !event.target.closest('input, textarea') && !up.disabled && !busy) {
      event.preventDefault();
      up.click();
    }
  });
  const count = el('span', 'work-note');
  const pageLabel = el('span', 'work-note');
  const prev = button('上一页', null, () => { page--; scroll.scrollTop = 0; draw(); }, 'quiet');
  const next = button('下一页', null, () => { page++; scroll.scrollTop = 0; draw(); }, 'quiet');
  const pages = group('work-actions file-pages', prev, pageLabel, next);
  const toolbar = group('work-row file-toolbar', group('work-actions', filter, el('label', 'file-hidden', hidden, '隐藏项')),
    group('work-actions', newFile, mkdir, uploadButton));
  const progress = el('progress');
  const progressNote = el('span', 'work-note');
  const meter = group('file-transfer', progressNote, progress, button('取消传输', null, () => busy?.abort(), 'quiet'));
  const feedback = el('p', 'work-feedback');
  meter.hidden = feedback.hidden = true;
  const table = el('table', 'file-table');
  const header = el('tr'), tbody = el('tbody');
  const columns = [['name', '名称'], ['size', '大小'], ['mtime', '修改时间']];
  for (const [key, label] of columns) {
    const trigger = button(label, null, () => {
      direction = key === sort ? -direction : key === 'name' ? 1 : -1;
      sort = key;
      page = scroll.scrollTop = 0;
      draw();
    }, 'quiet');
    header.append(el('th', '', trigger));
  }
  header.append(el('th', '', '操作'));
  table.append(el('thead', '', header), tbody);
  const blank = group('file-empty');
  const hint = writable ? el('span', 'work-note', has('fs_upload') ? '可拖入文件上传 · 单个文件 ≤ 64 MiB' : '部分写入操作已授权') :
    button(hello.write_scope ? '只读 · 前往设备配置' : '只读 · 如何开启写入', 'tune', async () => {
      if (hello.write_scope) return client.manage();
      const details = '请平台管理员在 --saas-workspace-grants 中添加 fs:write:' + hello.alias + '，然后重启服务。';
      const confirmed = await promptAction({ title: '文件写入权限', body: details +
        '在设备配置中选择「开发」并启用所需的文件工具，应用配置后重新连接。',
        label: '查看设备配置', signal });
      if (confirmed) client.manage();
    }, 'quiet file-access');
  const footer = group('work-row file-footer', count, pages, hint);
  const controls = group('file-controls', location, toolbar, fileInput);
  const scroll = group('file-scroll', table, blank);
  const card = group('card files-card', controls, feedback, meter, scroll, footer);
  root.append(card);
  query.addEventListener('input', () => { page = scroll.scrollTop = 0; draw(); });
  function sync() {
    controls.inert = !!busy;
    scroll.inert = toolbar.inert = pages.inert = !!busy || !address.hidden;
    up.disabled = !dir?.parent || disconnected;
    home.disabled = disconnected || !loaded;
    jump.disabled = go.disabled = disconnected || !loaded;
    home.title = work ? '返回工作目录 · ' + work : '返回工作目录';
    refresh.disabled = disconnected;
    copyPath.disabled = !loaded;
    for (const b of [newFile, mkdir, uploadButton, terminal, inspect, hidden]) b.disabled = disconnected || !loaded;
    card.setAttribute('aria-busy', String(!!busy));
    meter.hidden = !busy || !busy.transfer;
  }
  function draw() {
    for (const [i, [key, label]] of columns.entries()) {
      const th = header.children[i];
      th.setAttribute('aria-sort', sort === key ? direction === 1 ? 'ascending' : 'descending' : 'none');
      th.firstChild.textContent = label + (sort === key ? direction === 1 ? ' ↑' : ' ↓' : '');
    }
    trail.replaceChildren();
    trail.title = dir?.full || '';
    for (const [index, item] of (dir?.crumbs || []).entries()) {
      if (index > 1) trail.append(el('span', 'path-separator', dir.sep));
      const current = item.path === dir.full;
      const crumb = button(item.name, null, current ? editPath : () => list(item.path), 'quiet');
      crumb.title = item.path;
      crumb.disabled = disconnected || !loaded;
      if (current) crumb.setAttribute('aria-current', 'location');
      trail.append(crumb);
    }
    trail.scrollLeft = trail.scrollWidth;
    const term = query.value.trim().toLocaleLowerCase();
    const shown = entries.filter(item => item.name.toLocaleLowerCase().includes(term));
    shown.sort((a, b) => Number(b.type === 'dir') - Number(a.type === 'dir') ||
      direction * (sort === 'size' ? a.size - b.size : compare.compare(a[sort], b[sort])) || compare.compare(a.name, b.name));
    const total = Math.ceil(shown.length / pageSize);
    page = Math.max(0, Math.min(page, total - 1));
    pages.hidden = total < 2;
    prev.disabled = page === 0;
    next.disabled = page + 1 >= total;
    pageLabel.textContent = (page + 1) + ' / ' + total;
    tbody.replaceChildren(...shown.slice(page * pageSize, (page + 1) * pageSize).map(entryRow));
    count.textContent = term ? '匹配 ' + shown.length + ' / ' + entries.length + ' 项' : entries.length + ' 项';
    blank.hidden = !!shown.length || !loaded;
    if (!blank.hidden) blank.replaceChildren(term ?
      empty('search', '没有匹配项', '换个关键词，或显示全部文件。', button('清空筛选', null, () => { query.value = ''; draw(); })) :
      empty('folder', '目录为空', has('fs_upload') ? '将文件拖到这里，或使用上方按钮新建文件。' : '可切换目录或显示隐藏项。'));
    sync();
  }
  function entryRow(entry) {
    const dir = entry.type === 'dir', file = entry.type === 'file';
    const name = button(entry.name, dir ? 'folder' : file ? 'file' : 'link', () =>
      dir ? list(pathOf(entry.name)) : preview(entry), 'file-item quiet ' + (dir ? 'is-dir' : ''));
    name.title = entry.name;
    name.disabled = disconnected || !dir && (!file || !has('fs_download') && !has('fs_read'));
    const when = new Date(entry.mtime);
    const actions = group('work-actions');
    if (file && has('fs_download')) actions.append(glyphButton('下载 ' + entry.name, 'down', () => download(entry)));
    if (has('fs_move')) actions.append(glyphButton('重命名或移动 ' + entry.name, 'edit', () => move(entry)));
    if (has('fs_delete')) actions.append(glyphButton('删除 ' + entry.name, 'trash', () => remove(entry), 'file-delete'));
    for (const b of actions.children) b.disabled = disconnected;
    const meta = Number.isNaN(when.getTime()) ? '—' : date.format(when);
    const summary = el('small', 'file-meta', [file ? size(entry.size) : dir ? '文件夹' : '链接', meta].join(' · '));
    return el('tr', '', el('td', '', name, summary), el('td', '', file ? size(entry.size) : dir ? '—' : '链接'),
      el('td', '', meta), el('td', '', actions));
  }

  // Coalesce changes from the terminal and tool tester until this pane is
  // visible. Preserve the selection context and avoid polling idle devices.
  function refreshIfNeeded() {
    if (!stale || root.hidden || busy || !address.hidden || editorDisconnected || disconnected || signal.aborted) return;
    stale = false;
    list(dir?.full || '.', false, true);
  }
  async function operate(action, transfer = false) {
    if (busy || disconnected || signal.aborted) return;
    busy = new AbortController();
    busy.transfer = transfer;
    sync();
    announce(feedback);
    progress.removeAttribute('value');
    progressNote.textContent = '准备传输…';
    try {
      await action(busy.signal);
    } catch (err) {
      if (!signal.aborted) announce(feedback, err.name === 'AbortError' ? '已取消传输，请刷新目录核对文件状态。' : err.message, true);
    } finally {
      busy = null;
      sync();
      refreshIfNeeded();
    }
  }
  async function readDirectory(target, preserveScroll = false) {
    const result = await invoke('fs_list', { path: target, depth: 1, show_hidden: hidden.checked });
    if (!Array.isArray(result.entries) || typeof result.resolved_path !== 'string') throw new Error('目录数据不完整，请重新连接设备。');
    const nextDir = devicePath(result.resolved_path);
    if (nextDir.full !== dir?.full) { query.value = ''; page = 0; }
    entries = result.entries.filter(item => typeof item.name === 'string' && item.name && !item.name.includes('/') && !['.', '..'].includes(item.name));
    dir = nextDir;
    if (target === '.') work = dir.full;
    loaded = true;
    const top = preserveScroll ? scroll.scrollTop : 0;
    draw();
    scroll.scrollTop = top;
  }
  function list(target, toggled, preserveScroll) {
    return operate(async () => {
      refresh.classList.add('spinning');
      try {
        await readDirectory(target, preserveScroll);
        if (!preserveScroll) finishPath();
      } catch (err) {
        if (toggled) hidden.checked = !hidden.checked;
        if (!address.hidden) requestAnimationFrame(() => address.focus());
        if (err.code === 'invalid_cwd') throw new Error('无法打开该目录，请检查路径和设备上的访问权限。');
        throw err;
      }
      finally { refresh.classList.remove('spinning'); }
    });
  }
  function editPath() {
    if (busy || disconnected || !loaded) return;
    trail.hidden = jump.hidden = true;
    address.hidden = cancel.hidden = go.hidden = false;
    address.value = dir.full;
    address.placeholder = dir.drive ? 'C:\\Projects' : '/完整目录路径';
    sync();
    announce(feedback);
    address.focus();
    address.select();
  }
  function finishPath(focus = false) {
    address.hidden = go.hidden = cancel.hidden = true;
    trail.hidden = jump.hidden = false;
    trail.scrollLeft = trail.scrollWidth;
    sync();
    if (focus) { announce(feedback); jump.focus(); refreshIfNeeded(); }
  }
  function submitPath() {
    try { list(destination(dir, address.value)); }
    catch (err) { announce(feedback, err.message, true); address.focus(); }
  }
  async function changed(message) {
    toast(message);
    try { await readDirectory(dir.full); }
    catch { announce(feedback, message + '，目录刷新失败，请手动刷新。', true); }
  }
  function report(label) {
    return (done, total) => {
      progress.max = total || 1;
      progress.value = total ? done : 1;
      progressNote.textContent = label + ' · ' + size(done) + ' / ' + size(total);
    };
  }
  async function create(folder) {
    const name = await promptAction({ title: folder ? '新建文件夹' : '新建文件', body: dir.full,
      field: folder ? '文件夹名称' : '文件名', validate: validName, label: '创建', signal });
    if (!name) return;
    await operate(async abort => {
      if (folder) {
        const reply = await invoke('fs_mkdir', { path: pathOf(name) });
        if (!reply.created) throw new Error('同名文件夹已存在。');
      } else {
        await send(invoke, pathOf(name), new File([], name), abort, () => {});
      }
      query.value = '';
      if (name.startsWith('.')) hidden.checked = true;
      await changed('已创建 ' + name);
    });
  }
  async function move(entry) {
    const before = pathOf(entry.name);
    const to = await promptAction({ title: '重命名或移动', body: '输入新名称，或填写包含名称的绝对路径。已有同名文件时会停止。',
      field: '新路径', value: before, validate: value => {
        if (!value) return '';
        try { destination(dir, value, true); return ''; }
        catch (err) { return err.message; }
      }, label: '保存', signal });
    if (!to || to === before) return;
    await operate(async () => {
      const target = destination(dir, to, true);
      if (target === before) return;
      await invoke('fs_move', { from: before, to: target, overwrite: false });
      await changed('已移动到 ' + target);
    });
  }
  async function remove(entry) {
    const dir = entry.type === 'dir';
    const confirm = await promptAction({ title: dir ? '删除整个文件夹？' : '删除文件？', danger: true, label: '确认删除',
      body: client.device.name + ' · ' + pathOf(entry.name) + (dir ? ' 及其所有内容将永久删除。' : ' 将永久删除。'),
      field: dir ? '输入文件夹名称确认' : null, match: entry.name, signal });
    if (!confirm) return;
    await operate(async () => {
      await invoke('fs_delete', { path: pathOf(entry.name), recursive: dir });
      await changed('已删除 ' + entry.name);
    });
  }
  function upload(files) {
    if (!files.length || !loaded || !address.hidden || !has('fs_upload')) return;
    return operate(async abort => {
      let done = 0;
      try {
        for (const file of files) {
          if (!file.name || validName(file.name)) throw new Error('文件名称无效。');
          await send(invoke, pathOf(file.name), file, abort, report('上传 ' + file.name));
          if (file.name.startsWith('.')) hidden.checked = true;
          done++;
        }
      } catch (error) {
        if (error.name === 'AbortError') throw error;
        throw new Error('已上传 ' + done + ' 个文件。' + files[done].name + ' · ' + error.message);
      } finally {
        if (done) { query.value = ''; await changed('上传完成 ' + done + ' 个文件'); }
      }
    }, true);
  }
  function download(entry) {
    return operate(async abort => {
      if (entry.size > fileLimit) throw tooLarge();
      const { file } = await receive(invoke, pathOf(entry.name), abort, report('下载 ' + entry.name));
      if (!abort.aborted && !signal.aborted) saveAs(file, entry.name);
    }, true);
  }
  card.addEventListener('dragover', event => {
    if (!event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    card.classList.toggle('dragging', has('fs_upload') && address.hidden && !busy && !disconnected);
  });
  card.addEventListener('dragleave', event => { if (!card.contains(event.relatedTarget)) card.classList.remove('dragging'); });
  card.addEventListener('drop', event => {
    event.preventDefault();
    card.classList.remove('dragging');
    if (!address.hidden) announce(feedback, '请先确认目标目录。', true);
    else if (has('fs_upload')) upload([...event.dataTransfer.files]);
    else announce(feedback, '当前设备未开放上传。', true);
  });

  function preview(entry) {
    operate(async abort => {
      if (entry.size > editorLimit) throw new Error('预览支持 512 KiB 以内的文件，请下载后查看。');
      const path = pathOf(entry.name);
      if (!has('fs_download')) {
        const data = await invoke('fs_read', { path });
        if (typeof data.content !== 'string') throw new Error('请启用下载工具后查看此文件。');
        return showEditor(entry, { text: data.content }, null, data.truncated ? '部分内容 · 只读' : '带行号 · 只读');
      }
      const { file, hash } = await receive(invoke, path, abort, report('读取 ' + entry.name), editorLimit);
      if (signal.aborted || abort.aborted) return;
      const text = textFile(file);
      if (!text) throw new Error('这是二进制或非 UTF-8 文件，请下载后查看。');
      showEditor(entry, text, hash, text.mixed ? '混合换行 · 只读' : 'UTF-8');
    });
  }
  function showEditor(entry, text, originalHash, note) {
    if (signal.aborted) return;
    let saving = false;
    const path = pathOf(entry.name);
    const editable = !!originalHash && has('fs_write') && !text.mixed;
    const input = el('textarea', 'file-content');
    input.value = text.text;
    const initial = input.value;
    input.readOnly = !editable;
    input.spellcheck = false;
    input.setAttribute('aria-label', '文件内容');
    const status = el('p', 'work-feedback');
    const caption = el('small', 'work-note', note + (editable || note.includes('只读') ? '' : ' · 只读'));
    const close = () => {
      if (!saving && (!dirty || window.confirm('放弃未保存的编辑？'))) dialog.close();
    };
    const save = button('保存修改', 'check', commit, 'primary');
    const draft = button('下载草稿', 'down', () => saveAs(text.encode(input.value), entry.name), 'quiet');
    draft.hidden = true;
    save.hidden = !editable;
    save.disabled = true;
    const dialog = el('dialog', 'work-dialog editor-dialog',
      group('work-row', el('h2', '', entry.name), glyphButton('关闭预览', 'close', close)),
      el('code', 'editor-path', path), input, status, group('work-row editor-footer', caption, group('work-actions', draft, button('关闭', null, close), save)));
    dialog.setAttribute('aria-label', '预览 ' + entry.name);
    status.hidden = true;
    input.addEventListener('input', () => {
      dirty = input.value !== initial;
      draft.hidden = !editable || !dirty;
      save.disabled = !dirty || disconnected;
    });
    input.addEventListener('keydown', event => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') { event.preventDefault(); save.click(); }
    });
    dialog.addEventListener('cancel', event => { event.preventDefault(); close(); });
    const end = () => dialog.close();
    editorDisconnected = () => {
      save.disabled = true;
      announce(status, dirty ? '连接已断开，可下载草稿，重新连接后继续编辑。' : '设备已断开，当前内容仅供查看。', true);
      if (!dirty) input.readOnly = true;
    };
    dialog.addEventListener('close', () => {
      dirty = false;
      editorDisconnected = undefined;
      signal.removeEventListener('abort', end);
      dialog.remove();
      refreshIfNeeded();
    }, { once: true });
    signal.addEventListener('abort', end, { once: true });
    document.body.append(dialog);
    dialog.showModal();
    input.focus();
    input.setSelectionRange(0, 0);
    async function commit() {
      if (!editable || saving || !dirty || disconnected || signal.aborted) return;
      saving = input.readOnly = save.disabled = true;
      save.setAttribute('aria-busy', 'true');
      try {
        const content = text.encode(input.value);
        if (new TextEncoder().encode(content).length > editorLimit) throw new Error('编辑内容超过 512 KiB。');
        await invoke('fs_write', { path, content, expected_sha256: originalHash });
        dirty = false;
        dialog.close();
        await operate(() => changed('已保存 ' + entry.name));
      } catch (error) {
        announce(status, error.code === 'conflict' ? '设备上的文件已变化。请下载草稿，重新打开文件后合并。' : error.message, true);
      } finally {
        saving = input.readOnly = false;
        save.disabled = disconnected || !dirty;
        save.removeAttribute('aria-busy');
      }
    }
  }
  signal.addEventListener('abort', () => busy?.abort(), { once: true });
  draw();
  list('.');
  return {
    activate: refreshIfNeeded,
    invalidate() { stale = true; refreshIfNeeded(); },
    warning: () => dirty ? '文件有未保存的编辑' : busy?.transfer && '文件正在传输',
    disconnect() { disconnected = true; busy?.abort(); editorDisconnected?.(); draw(); },
  };
}
