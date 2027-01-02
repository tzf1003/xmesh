// Renders conversation text and tool activity. Model and device output only ever
// becomes text nodes inside known elements, including partial streamed Markdown.
import { el, icon, size as sizeText } from './kit.js';

export const operations = new Map(Object.entries({
  sys_info: '查询系统信息', fs_list: '列出目录', fs_stat: '查询文件信息', fs_read: '读取文件',
  fs_glob: '查找文件', fs_grep: '搜索内容', fs_sha256: '计算文件摘要', fs_write: '写入文件',
  fs_edit: '编辑文件', fs_mkdir: '创建目录', fs_move: '移动文件', fs_delete: '删除文件', exec_run: '运行命令',
  attachment_read: '读取附件', attachment_search: '搜索附件', show_file: '展示文件',
}));
export const operationStates = new Map(Object.entries({
  approval: '等待确认', running: '正在执行', done: '已完成', error: '执行失败', denied: '已拒绝', unknown: '结果待核对',
}));
const marks = new Map(Object.entries({ done: 'check', error: 'warning', denied: 'close', unknown: 'warning' }));

function inline(parent, text) {
  const re = /(`[^`\n]+`|\*\*[^*\n]+\*\*|\[[^\]\n]+\]\(https?:\/\/[^\s)]+\))/g;
  for (const part of text.split(re)) {
    if (part.startsWith('`') && part.endsWith('`') && part.length > 2) parent.append(el('code', '', part.slice(1, -1)));
    else if (part.startsWith('**') && part.endsWith('**') && part.length > 4) parent.append(el('strong', '', part.slice(2, -2)));
    else {
      const link = /^\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)$/.exec(part);
      if (!link) parent.append(part);
      else {
        const a = el('a', '', link[1]);
        a.href = link[2];
        a.rel = 'noreferrer noopener';
        a.target = '_blank';
        parent.append(a);
      }
    }
  }
}
export function copyButton(text, label = '复制') {
  const b = el('button', 'quiet', label);
  b.type = 'button';
  b.addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(typeof text === 'function' ? text() : text); b.textContent = '已复制'; }
    catch { b.textContent = '请手动复制'; }
    setTimeout(() => { b.textContent = label; }, 1600);
  });
  return b;
}
function codeBlock(text, language) {
  const code = el('code');
  const tokens = /(\/\/[^\n]*|#[^\n]*|"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|\b(?:import|from|export|const|let|var|function|func|def|class|return|if|else|while|for|in|async|await|true|false|null|package|new|type|interface|struct|\d+)\b)/g;
  text.split(tokens).forEach((part, i) => {
    if (i % 2) code.append(el('span', /^['"]/.test(part) ? 'st-str' : /^[#/]/.test(part) ? 'st-comment' : 'st-keyword', part));
    else code.append(part);
  });
  return el('div', 'st-code', el('div', 'st-bar', language || '代码', copyButton(text, '复制代码')), el('pre', '', code));
}
const cells = line => line.trim().replace(/^\||\|$/g, '').split('|').map(c => c.trim());
function tableRow(tag, line, width) {
  const values = cells(line);
  return el('tr', '', ...Array.from({ length: width }, (_, i) => {
    const cell = el(tag);
    inline(cell, values[i] || '');
    return cell;
  }));
}
export function markdown(text) {
  const body = el('div', 'st-prose');
  const source = text.split(/\r?\n/);
  let lines, language, list;
  for (let i = 0; i < source.length; i++) {
    const line = source[i];
    if (/^\s*```/.test(line)) {
      if (lines) { body.append(codeBlock(lines.join('\n'), language)); lines = null; }
      else { lines = []; language = line.trim().slice(3, 35); list = null; }
    } else if (lines) lines.push(line);
    else if (line.trim().startsWith('|') && /^\s*\|?(\s*:?-+:?\s*\|)+(\s*:?-+:?\s*)?$/.test(source[i + 1] || '')) {
      const width = cells(line).length;
      const rows = el('tbody');
      const head = el('thead', '', tableRow('th', line, width));
      for (i += 2; i < source.length && source[i].trim().startsWith('|'); i++) rows.append(tableRow('td', source[i], width));
      i--;
      list = null;
      body.append(el('div', 'st-table', el('table', '', head, rows)));
    } else if (/^\s*(-{3,}|\*{3,})\s*$/.test(line)) {
      list = null;
      body.append(el('hr'));
    } else {
      const match = /^(#{1,6}|>|[-+*]|\d+\.)\s+(.*)/.exec(line);
      const marker = match?.[1] || '';
      const listTag = /^\d/.test(marker) ? 'ol' : /^[-+*]/.test(marker) ? 'ul' : '';
      if (listTag && list?.localName !== listTag) { list = el(listTag); body.append(list); }
      if (!listTag) list = null;
      const part = el(list ? 'li' : marker === '>' ? 'blockquote' : marker ? 'h4' : 'p');
      inline(part, match ? match[2] : line);
      (list || body).append(part);
    }
  }
  if (lines) body.append(codeBlock(lines.join('\n'), language));
  return body;
}
// Invisible and direction-changing characters could disguise what will run.
export const visible = value => (typeof value === 'string' ? value : JSON.stringify(value, null, 2))
  .replace(/[\u200b-\u200f\u2028-\u202e\u2066-\u2069\ufeff]/g, ch => '\\u' + ch.charCodeAt(0).toString(16).padStart(4, '0'));
const subject = args => {
  const value = args?.command ?? args?.path ?? args?.file ?? args?.pattern ?? args?.source ?? '';
  return visible(Array.isArray(value) ? value.join(' ') : String(value)).split('\n')[0];
};

const openable = new Set(['fs_read', 'fs_write', 'fs_edit']);
function fileActions(files, path, cwd) {
  const act = (label, run) => {
    const b = el('button', 'quiet', label);
    b.type = 'button';
    b.setAttribute('aria-label', `${label} ${visible(path)}`);
    b.addEventListener('click', () => run(b));
    return b;
  };
  return el('div', 'st-row st-file-actions', act('预览', () => files.preview(path, cwd)),
    act('下载', button => files.download(path, cwd, button)));
}
// The device answers show_file with where the file is and how large it is.
function shownFile(files, part) {
  let found = {};
  try { found = JSON.parse(part.output) ?? {}; } catch {}
  const path = typeof found.path === 'string' ? found.path : part.args?.path;
  if (typeof path !== 'string' || !path) return null;
  const name = visible(path.split(/[\\/]/).filter(Boolean).at(-1) || path);
  const box = el('div', 'st-tool st-shown', el('span', 'st-art', icon('file')),
    el('span', 'st-file-text', el('strong', '', name),
      el('small', '', [Number.isFinite(found.size) ? sizeText(found.size) : '', visible(path)].filter(Boolean).join(' · '))),
    fileActions(files, path, typeof found.path === 'string' ? undefined : part.args?.cwd));
  box.dataset.state = part.state;
  box.dataset.tool = part.name;
  return box;
}

// One assistant turn: text and tool calls in the order they happened. A live
// turn feeds it events, history feeds it the saved blocks. decide answers a
// pending confirmation and returns a promise. files opens what a call named.
export function reply({ decide, device, model, files } = {}) {
  const node = el('div', 'st-reply');
  const waiting = el('p', 'st-note', '正在等待设备回复…');
  const parts = [], calls = new Map();
  function append(part) {
    waiting.remove();
    parts.push(part);
    node.append(part.node);
    return part;
  }
  function text(delta) {
    if (!delta) return;
    let part = parts.at(-1);
    if (part?.source === undefined) part = append({ source: '', node: el('div') });
    part.source += delta;
    const next = markdown(part.source);
    part.node.replaceWith(next);
    part.node = next;
  }
  function card(part) {
    const name = operations.get(part.name);
    const allow = el('button', 'primary', '允许这一次'), deny = el('button', '', '拒绝');
    const answer = value => async () => {
      allow.disabled = deny.disabled = true;
      try { await decide(part.call_id, value); }
      catch { allow.disabled = deny.disabled = false; }
    };
    allow.type = deny.type = 'button';
    allow.addEventListener('click', answer(true));
    deny.addEventListener('click', answer(false));
    const box = el('section', 'st-ask', el('b', '', `要在 ${device} 上${name}吗？`), el('pre', '', visible(part.args)),
      part.cwd ? el('p', 'st-note', '默认目录 ' + part.cwd) : null,
      part.name === 'exec_run' ? el('p', 'st-note', '命令以设备当前系统用户身份运行，可访问工作区外的文件和程序。') : null,
      el('p', 'st-note', `执行结果将发送给当前模型 ${model}。`), el('div', 'st-row', allow, deny));
    box.setAttribute('aria-label', '等待你确认');
    return box;
  }
  function row(part) {
    const card = files && part.name === 'show_file' && part.state === 'done' && shownFile(files, part);
    if (card) return card;
    const state = operationStates.get(part.state);
    const mark = el('span', 'st-mark', marks.has(part.state) ? icon(marks.get(part.state)) : null);
    const summary = el('summary', '', mark, el('span', 'st-op', operations.get(part.name)),
      el('code', '', subject(part.args)), el('span', 'st-state', state));
    const box = el('details', 'st-tool', summary,
      part.args !== undefined ? el('pre', '', visible(part.args)) : null,
      part.output ? el('pre', '', visible(part.output)) : null,
      files && openable.has(part.name) && part.state === 'done' && typeof part.args?.path === 'string' ?
        fileActions(files, part.args.path, part.args.cwd) : null);
    box.dataset.state = part.state;
    box.dataset.tool = part.name;
    box.open = !!part.node.open;
    return box;
  }
  function tool(event) {
    if (!operations.has(event.name) || !operationStates.has(event.state)) return;
    const key = event.call ?? calls.size + 1;
    let part = calls.get(key);
    if (!part) calls.set(key, part = append({ name: event.name, node: el('details') }));
    // A confirmation names the permission; what runs after it names the tool.
    part.name = event.name;
    part.state = event.state;
    part.args = event.arguments ?? part.args;
    part.output = event.output || part.output;
    part.call_id = event.call_id;
    part.cwd = event.cwd || part.cwd;
    const next = part.state === 'approval' && decide ? card(part) : row(part);
    part.node.replaceWith(next);
    part.node = next;
  }
  return {
    node, text, tool,
    get value() { return parts.map(p => p.source).filter(v => v !== undefined).join('\n\n'); },
    get empty() { return !parts.length; },
    wait() { if (!parts.length) node.append(waiting); },
    load(blocks) {
      for (const block of blocks) {
        if (block.type === 'text') { parts.push({ node: markdown(block.text), source: block.text }); node.append(parts.at(-1).node); }
        else tool(block);
      }
      this.settle();
    },
    // A turn that ended leaves no call waiting or running.
    settle() {
      waiting.remove();
      for (const [call, part] of calls) {
        if (['approval', 'running'].includes(part.state)) tool({ call, name: part.name, state: 'unknown' });
      }
    },
  };
}
