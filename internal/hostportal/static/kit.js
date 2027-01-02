// Build UI from plain text, including device-provided names, schemas and output.
export function el(tag, className, ...children) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  element.append(...children.filter(c => c != null));
  return element;
}
export const group = (style, ...children) => el('div', style, ...children);
export function icon(name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  const use = document.createElementNS(svg.namespaceURI, 'use');
  svg.setAttribute('class', 'icon');
  svg.setAttribute('aria-hidden', 'true');
  use.setAttribute('href', '/portal/icons.svg#' + name);
  svg.append(use);
  return svg;
}
export function button(label, glyph, action, style = '') {
  const b = el('button', style, glyph ? icon(glyph) : null, label);
  b.type = 'button';
  if (action) b.addEventListener('click', action);
  return b;
}
export function glyphButton(label, glyph, action, style = '') {
  const b = button(null, glyph, action, 'work-icon quiet ' + style);
  b.setAttribute('aria-label', label);
  b.title = label;
  return b;
}
export function search(label) {
  const box = el('input');
  box.type = 'search';
  box.placeholder = label;
  box.setAttribute('aria-label', label);
  box.autocomplete = 'off';
  return el('label', 'work-search', icon('search'), box);
}
export function empty(glyph, title, help, ...actions) {
  return group('work-empty', group('work-avatar', icon(glyph)), el('h3', '', title),
    el('p', '', help), actions.length ? group('work-actions', ...actions) : null);
}
export function size(value) {
  if (!Number.isFinite(value) || value < 0) return '—';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let i = 0;
  while (value >= 1024 && i < units.length - 1) { value /= 1024; i++; }
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 1 }) + ' ' + units[i];
}
export function announce(elem, text = '', error = false) {
  elem.replaceChildren(text);
  elem.classList.toggle('is-error', error);
  elem.hidden = !text;
  elem.setAttribute('role', error ? 'alert' : 'status');
}
export async function copy(value, toast) {
  try {
    await navigator.clipboard.writeText(value);
    toast('已复制到剪贴板');
  } catch {
    toast('请选中文字手动复制。', 'error');
  }
}

// Native modal focus trapping, Escape and return-to-trigger behavior.
export function promptAction({ title, body, label, danger, field, secret, value = '', match, validate, signal }) {
  return new Promise(resolve => {
    if (signal?.aborted) return resolve(null);
    const input = el('input', 'work-input');
    if (secret) input.type = 'password';
    input.value = value;
    input.autocomplete = 'off';
    input.spellcheck = false;
    const cancel = button('取消', null, () => dialog.close());
    const submit = button(label, null, null, danger ? 'danger' : 'primary');
    submit.type = 'submit';
    const warning = el('p', 'work-feedback');
    const form = el('form', 'work-prompt', el('h2', '', title), el('p', '', body),
      field ? el('label', 'work-field', field, input) : null, warning, group('work-actions', cancel, submit));
    const dialog = el('dialog', 'work-dialog', form);
    dialog.setAttribute('aria-label', title);
    const stop = () => dialog.close();
    const check = () => {
      const error = field && validate ? validate(input.value) : '';
      announce(warning, error || '', true);
      submit.disabled = !!error || !!field && (!input.value.trim() || match != null && input.value !== match);
    };
    input.addEventListener('input', check);
    check();
    form.addEventListener('submit', event => {
      event.preventDefault();
      if (!submit.disabled) dialog.close('approved');
    });
    dialog.addEventListener('close', () => {
      signal?.removeEventListener('abort', stop);
      dialog.remove();
      resolve(!signal?.aborted && dialog.returnValue === 'approved' ? field ? input.value : true : null);
    }, { once: true });
    signal?.addEventListener('abort', stop, { once: true });
    document.body.append(dialog);
    dialog.showModal();
    if (field) { input.focus(); input.select(); }
    else cancel.focus();
  });
}

const messages = new Map(Object.entries({
  login_required: '登录已过期，请重新登录。', device_limit: '设备超出套餐范围，请在 Dashboard 中查看用量。',
  unknown_device: '设备已移除，请返回 Dashboard。', device_unavailable: '设备连接已断开，请检查 Agent 后重新连接。',
  workspace_busy: '当前设备正在处理多项请求，请稍后重试。', tool_unavailable: '此设备当前未开放该工具，请检查权限并重新连接。',
  terminal_unavailable: '终端会话已结束，请重新打开终端。', call_interrupted: '调用已中断，请先核对设备上的执行结果。',
  quota_unavailable: '调用额度不足或暂时不可用，请检查套餐用量。', conflict: '目标已存在或内容已变化，请刷新后核对。',
  invalid_cwd: '路径不可用，请检查名称和目录访问权限。', invalid_args: '参数不符合工具要求，请检查必填项和类型。',
  policy_denied: '设备或平台策略限制了这次操作，请检查权限和调用配额。', unauthorized: '此设备尚未授权该工具。',
  too_large: '文件大小超过设备限制。', binary_rejected: '请下载文件后使用本机应用打开。',
  session_not_found: '会话已结束。', not_owner: '当前会话无法继续写入。', pty_limit: '终端数量已达上限，请先关闭闲置会话。',
}));
export function failure(code, fallback) {
  return Object.assign(new Error(messages.get(code) || fallback || '操作未完成，请核对设备状态。'), { code });
}
export function payload(result) {
  if (result?.structuredContent != null) return result.structuredContent;
  const text = result?.content?.filter(c => c.type === 'text').map(c => c.text).join('\n');
  try { return JSON.parse(text); } catch { return text || result?.content || {}; }
}
export function checked(result) {
  const body = payload(result);
  if (result?.isError) throw failure(body?.error);
  return body;
}
// Waits, or returns at once when the signal aborts.
export const sleep = (ms, signal) => new Promise(resolve => {
  if (signal.aborted) return resolve();
  const done = () => { clearTimeout(timer); signal.removeEventListener('abort', done); resolve(); };
  const timer = setTimeout(done, ms);
  signal.addEventListener('abort', done, { once: true });
});
