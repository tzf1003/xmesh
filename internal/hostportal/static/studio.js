// The portal owns navigation and authentication. Each mount owns its DOM and requests.
import { ciFailure, recordFailure, requestID, reselectSource, short, showCIAlerts, takeoverTitle } from './control.js';
import { agentAtLeast } from './updates.js';
import { modelShortcuts, presetInput } from './config.js';

const protocols = {
  'openai-completions': 'OpenAI Chat', 'openai-responses': 'OpenAI Responses',
  'anthropic-messages': 'Anthropic Messages', 'google-generative-ai': 'Gemini 原生',
};
const presets = {
  openai: ['OpenAI', 'https://api.openai.com/v1'],
  anthropic: ['Anthropic', 'https://api.anthropic.com', 'anthropic-messages'],
  google: ['Gemini', 'https://generativelanguage.googleapis.com', 'google-generative-ai'],
  deepseek: ['DeepSeek', 'https://api.deepseek.com/v1'],
  openrouter: ['OpenRouter', 'https://openrouter.ai/api/v1'],
  qwen: ['Qwen', 'https://dashscope.aliyuncs.com/compatible-mode/v1'],
  moonshot: ['Moonshot', 'https://api.moonshot.cn/v1'],
  xai: ['xAI', 'https://api.x.ai/v1'], groq: ['Groq', 'https://api.groq.com/openai/v1'],
  mistral: ['Mistral', 'https://api.mistral.ai/v1'], local: ['本机服务', 'http://127.0.0.1:11434/v1'],
  custom: ['自定义网关', ''],
};
const vendors = { github: 'GitHub Actions', gitlab: 'GitLab Runner', gitea: 'Gitea Actions', forgejo: 'Forgejo Actions' };
const protocolName = key => Object.hasOwn(protocols, key) ? protocols[key] : key;
const vendorName = key => Object.hasOwn(vendors, key) ? vendors[key] : key;
const bytes = value => new TextEncoder().encode(value).length;
const words = text => [...new Set(text.trim().split(/[\s,，]+/).filter(Boolean))];
const modelName = (p, id) => p.model_names && Object.hasOwn(p.model_names, id) ? `${p.model_names[id]} · ${id}` : id;
const deviceName = d => d.name || d.device_id;
const version = item => ({ id: item.id, revision: item.revision });
const time = value => {
  if (!value) return '';
  const date = new Date(typeof value === 'number' && value < 1e12 ? value * 1000 : value);
  return Number.isNaN(+date) ? '' : date.toLocaleString('zh-CN', { hour12: false });
};
const errors = new Map(Object.entries({
  upgrade_required: '请先升级设备客户端。',
  request_id_conflict: '请求内容已变化，请重新预览。', not_found: '记录已移除，请刷新列表。',
  revision_conflict: '配置版本已变更，请刷新后核对最新内容。', invalid_request: '请核对填写内容和设备版本。',
  agent_busy: '设备正在处理其他操作，请稍后再试。', agent_unavailable: '设备管理通道暂不可用，请检查连接和客户端版本。',
  readonly_device: '请更新设备上的 Agent，再切换到开发模式。', pi_failed: 'Pi 请求失败，请检查模型地址、凭据和设备运行环境。',
  pi_not_configured: '请先向这台设备下发可用的 Pi 配置。', quota_unavailable: '请检查本月 Pi 用量和套餐。',
  pi_tools_unavailable: '当前设备没有可用的授权工具，请检查设备权限并刷新。',
  pi_mode_changed: '执行模式已变更，请刷新页面核对这台设备的设置。',
  pi_approval_expired: '本次确认已过期，请核对设备操作记录。',
  pi_tool_limit: '已达到本轮操作上限，请先核对设备操作记录。', pi_cancelled: '已停止本轮任务。',
  source_unavailable: '请检查运行器来源是否已启用、凭据是否过期。',
  ci_failed: '请检查来源授权、目标和运行器状态。', invalid_response: '服务返回的数据不完整，请刷新核对结果。',
  in_use: '此配置仍有设备或任务在使用。', credential_required: '请重新输入凭据。', unknown_device: '设备列表已变更，请刷新。',
  interrupted: '回复已中断，请刷新设备会话核对结果。',
}));
class Hint extends Error {}
function check(condition, message, field) {
  if (condition) return;
  if (field) {
    for (let d = field.closest('details'); d; d = d.parentElement.closest('details')) d.open = true;
    const custom = field.closest('.custom-value');
    if (custom?.hidden) field = custom.parentElement.querySelector('select');
  }
  const error = new Hint(message || errors.get('invalid_response'));
  error.field = field;
  throw error;
}
function failure(err) {
  if (err instanceof Hint) return err.message;
  if (err?.status === 401) return '登录已过期，请重新登录。';
  return ciFailure(err?.code) || errors.get(err?.code) || '操作暂时未完成，请刷新核对状态。';
}
function el(tag, cls, ...children) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  node.append(...children.filter(v => v != null && typeof v !== 'boolean'));
  return node;
}
const row = (...nodes) => el('div', 'st-row', ...nodes);
const stack = (...nodes) => el('div', 'st-stack', ...nodes);
const panel = (...nodes) => el('section', 'st-panel', ...nodes);
const grid = (...nodes) => el('div', 'st-grid', ...nodes);
const bar = (...nodes) => el('div', 'st-bar', ...nodes);
const disclosure = (label, ...children) => el('details', 'st-import', el('summary', '', label), stack(...children));
const title = text => el('h3', '', text);
const note = text => el('p', 'st-note', text);
const pill = (text, tone = '') => el('span', `st-pill ${tone}`, text);
const empty = (heading, text) => el('div', 'st-empty', title(heading), note(text));
function button(text, handler, cls = '') {
  const b = el('button', cls, text);
  b.type = 'button';
  b.addEventListener('click', handler);
  return b;
}
function field(label, input, description) {
  return el('label', 'st-field', el('span', '', label), input, description && note(description));
}
function input(name, value = '', type = 'text', hint = '') {
  const control = el(type === 'textarea' ? 'textarea' : 'input');
  if (type !== 'textarea') control.type = type;
  control.name = name;
  control.autocomplete = 'off';
  control.spellcheck = false;
  control.value = value;
  control.placeholder = hint;
  return control;
}
function options(select, entries, current) {
  select.replaceChildren(...entries.map(([value, label]) => new Option(label, value)));
  if (entries.some(([key]) => key === current)) select.value = current;
  return select;
}
function select(name, entries, current) {
  const node = el('select');
  node.name = name;
  return options(node, Array.isArray(entries) ? entries : Object.entries(entries), current);
}
function toggle(label, checked = false) {
  const box = input('', '', 'checkbox');
  box.checked = checked;
  return { box, label: el('label', 'st-check', box, label) };
}
function validURL(value, pi) {
  let url;
  try { url = new URL(value); } catch { return false; }
  const loop = /^(localhost|127(?:\.\d+){3}|\[::1\])$/.test(url.hostname);
  return !url.username && !url.password && !/[\s?#%\\@]/.test(value) &&
    (url.protocol === 'https:' || (pi && loop && url.protocol === 'http:'));
}
function validBaseURL(value, pi) {
  if (!validURL(value, pi)) return false;
  const match = /^https?:\/\/(\[[a-fA-F0-9:.]+\]|[a-zA-Z0-9.-]+)(?::(\d+))?((?:\/[a-zA-Z0-9_-][a-zA-Z0-9._-]*)*\/?)$/.exec(value);
  if (!match || (match[2] && !Number(match[2]))) return false;
  const host = match[1];
  if (host.startsWith('[')) return true;
  return new URL(value).hostname === host.toLowerCase() && host.length <= 253 &&
    host.split('.').every(label => /^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/.test(label));
}
function devicePicker(devices, local) {
  // A single device needs no choice. Preselect it and leave the box editable.
  const only = !local && devices.length === 1;
  const choices = (local ? [local] : devices).map(d => {
    const { box, label } = toggle(`${deviceName(d)} · ${d.online ? '在线' : '离线，等待上线'}`, !!local || only);
    box.value = d.device_id;
    box.disabled = !!local;
    label.title = d.device_id;
    return { d, box, label };
  });
  const all = toggle('全选');
  all.box.onchange = () => choices.forEach(c => { c.box.checked = all.box.checked; });
  const selected = () => choices.filter(c => c.box.checked).map(c => c.d);
  const node = el('div', 'st-pick', ...choices.map(c => c.label));
  node.onchange = () => {
    const n = selected().length;
    all.box.checked = n === choices.length;
    all.box.indeterminate = n > 0 && n < choices.length;
  };
  return { selected, node: stack(bar(title('目标设备'), local || only ? null : all.label), choices.length ? node : note('请先绑定设备。')) };
}

// Only construct text nodes and known elements, including for partial streamed Markdown.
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
function copyButton(text, label = '复制') {
  const b = button(label, async () => {
    try { await navigator.clipboard.writeText(text); b.textContent = '已复制'; }
    catch { b.textContent = '请手动复制'; }
    setTimeout(() => { b.textContent = label; }, 1600);
  }, 'quiet');
  return b;
}
function codeBlock(text, language) {
  const code = el('code');
  const tokens = /(\/\/[^\n]*|#[^\n]*|"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|\b(?:import|from|export|const|let|var|function|func|def|class|return|if|else|while|for|in|async|await|true|false|null|package|new|type|interface|struct|\d+)\b)/g;
  text.split(tokens).forEach((part, i) => {
    if (i % 2) code.append(el('span', /^['"]/.test(part) ? 'st-str' : /^[#/]/.test(part) ? 'st-comment' : 'st-keyword', part));
    else code.append(part);
  });
  return el('div', 'st-code', bar(language || '代码', copyButton(text, '复制代码')), el('pre', '', code));
}
function markdown(text) {
  const body = el('div', 'st-prose');
  let lines, language, list;
  for (const line of text.split(/\r?\n/)) {
    if (/^\s*```/.test(line)) {
      if (lines) { body.append(codeBlock(lines.join('\n'), language)); lines = null; }
      else { lines = []; language = line.trim().slice(3, 35); list = null; }
    } else if (lines) lines.push(line);
    else {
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
async function chatStream(body, signal, delta, tool) {
  const res = await fetch('/v1/pi/chat', {
    method: 'POST', credentials: 'same-origin', mode: 'same-origin', cache: 'no-store', redirect: 'error',
    referrerPolicy: 'strict-origin', headers: { 'Content-Type': 'application/json', Accept: 'application/x-ndjson' },
    body: JSON.stringify(body), signal,
  });
  if (!res.ok) throw { status: res.status, code: (await res.json().catch(() => null))?.error };
  check(res.body);
  const reader = res.body.getReader();
  const decoder = new TextDecoder('utf-8', { fatal: true });
  let buffer = '';
  try {
    while (true) {
      const { done, value } = await reader.read();
      signal.throwIfAborted();
      buffer += decoder.decode(value, { stream: !done });
      const lines = buffer.split('\n');
      buffer = done ? '' : lines.pop();
      for (const line of lines) {
        if (!line.trim()) continue;
        const packet = JSON.parse(line);
        if (packet.error) throw { code: packet.error };
        if (packet.result) return packet.result;
        if (packet.tool) {
          check(body.input.device_mode && typeof packet.tool.name === 'string');
          await tool(packet.tool);
          signal.throwIfAborted();
          continue;
        }
        check(typeof packet.delta === 'string');
        delta(packet.delta);
      }
      if (done) throw { code: 'interrupted' };
    }
  } finally { await reader.cancel().catch(() => {}); }
}

async function agent(device_id, action, input, signal) {
  const controller = new AbortController();
  const stop = () => controller.abort();
  signal.throwIfAborted();
  signal.addEventListener('abort', stop, { once: true });
  const timer = setTimeout(stop, 90000);
  try {
    const res = await fetch('/v1/agent', {
      method: 'POST', mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error',
      referrerPolicy: 'strict-origin', headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      signal: controller.signal, body: JSON.stringify({ device_id, action, input, request_id: requestID() }),
    });
    const body = await res.json().catch(() => null);
    signal.throwIfAborted();
    if (res.status !== 200 || body?.error) throw { status: res.status, code: body?.error };
    check(body?.result != null);
    return body.result;
  } finally {
    clearTimeout(timer);
    signal.removeEventListener('abort', stop);
  }
}

function mount({ root, kind, id, api, signal, takeover, rejected, summary }) {
  if (signal.aborted) return;
  const pi = kind === 'pi';
  const center = pi ? 'Pi 模型中心' : 'CI 运行器';
  const device = () => api.devices().find(d => d.device_id === id);
  const local = id && device();
  const back = button(`返回${center}`, () => api.open(kind));
  if (id && !local) return root.replaceChildren(empty('设备已移除', '请选择其它设备。'), back);
  const heading = local ? `${deviceName(local)} · ${pi ? 'Pi 对话' : center}` : center;
  const page = stack(), alert = el('p', 'error'), status = pill('');
  const stop = button('停止生成', () => stream?.abort(), 'st-danger');
  const progress = el('span', 'st-note');
  let busy = false, stream, online = local?.online;
  alert.setAttribute('role', 'alert');
  progress.setAttribute('role', 'status');
  stop.hidden = alert.hidden = true;
  root.classList.add('st-root');
  root.replaceChildren(bar(row(el('h1', '', heading), local ? status : null),
    row(local ? back : null, button('任务记录', () => api.open('tasks')), button('刷新', () => api.open(kind, id)))),
    ...summary ? [summary] : [], alert, bar(progress, stop), page);
  function connectivity() {
    status.textContent = online ? '在线' : '离线';
    status.classList.toggle('st-good', !!online);
  }
  connectivity();
  function report(error) {
    if (signal.aborted) return;
    alert.textContent = failure(error);
    alert.hidden = false;
    alert.scrollIntoView({ block: 'nearest' });
  }
  async function run(work, message = '处理中…') {
    if (busy || signal.aborted) return;
    busy = page.inert = alert.hidden = true;
    progress.textContent = message;
    let invalid;
    try { await work(); } catch (err) {
      report(err);
      if (err instanceof Hint) invalid = err.field;
    }
    finally {
      progress.textContent = '';
      busy = page.inert = false;
      invalid?.focus();
    }
  }
  const act = (label, work, cls) => button(label, () => run(work), cls);
  const control = async (op, extra) => {
    const result = await api.control({ op, kind, ...extra });
    signal.throwIfAborted();
    return result;
  };
  const list = async () => {
    const result = await control('list');
    check(Array.isArray(result.items));
    return result.items;
  };
  const send = async (action, input = {}, target = id) => {
    check(api.devices().find(d => d.device_id === target)?.online, '请等待设备上线后重试。');
    return agent(target, action, input, signal);
  };
  async function chat(input, delta, onTool) {
    stream = new AbortController();
    stop.textContent = input.device_mode === 'full' ? '停止任务' : '停止生成';
    stop.hidden = false;
    stop.scrollIntoView({ block: 'nearest' });
    try {
      const request_id = requestID();
      return await chatStream({ action: 'pi.send', device_id: id, request_id, input }, stream.signal, delta, async event => {
        onTool(event);
        if (event.state !== 'approval') return;
        check(input.device_mode === 'ask' && event.call_id && event.arguments);
        const allow = await confirmPiCall(deviceName(local), input.model, event, stream);
        stream.signal.throwIfAborted();
        await agent(id, 'pi.approve', { request_id, call_id: event.call_id, allow }, stream.signal);
      });
    } catch (error) {
      if (stream.signal.reason instanceof Hint) throw stream.signal.reason;
      if (stream.signal.aborted) throw new Hint('已停止生成，请刷新会话核对设备记录。');
      throw error;
    } finally { stream = null; stop.hidden = true; }
  }
  const view = { pi, api, local, signal, page, run, act, control, list, send, chat, report, rejected,
    clearError: () => { alert.hidden = true; } };
  function home() {
    delete page.dataset.editor;
    if (!local) return catalog(view);
    if (!device()?.online) {
      page.replaceChildren(panel(empty('等待设备上线', '连接恢复后将自动刷新。离线期间可以提交下发任务。'),
        act(pi ? '下发配置' : '添加运行器', () => deploy(view), 'primary')));
      return;
    }
    if (pi) return conversations(view);
    const target = takeover;
    takeover = null;
    return runners(view, target);
  }
  view.home = home;
  const poll = local && setInterval(() => {
    const next = !!device()?.online;
    if (next === online) return;
    if (!next) stream?.abort();
    if (busy) return;
    online = next;
    connectivity();
    if (page.dataset.editor !== 'true') run(home);
  }, 2000);
  signal.addEventListener('abort', () => {
    clearInterval(poll);
    stream?.abort();
    root.replaceChildren();
  }, { once: true });
  return run(home, '正在读取…');
}

function describe(item, pi) {
  const source = !pi && sourceStatus(item);
  const badges = [pill(`版本 ${item.revision}`)];
  if (source?.disabled) badges.push(pill('已禁用'));
  if (source?.expired) badges.push(pill(source.invalidExpiry ? '到期时间无效' : '已过期'));
  else if (source?.expiresAt) badges.push(pill(`到期 · ${time(source.expiresAt)}`));
  return stack(bar(title(item.name), row(...badges)),
    note(`${pi ? protocolName(item.protocol) : vendorName(item.provider)} · ${item.base_url}`),
    pi ? row(...item.models.map(m => pill(modelName(item, m)))) : note([scopes[item.provider]?.[item.scope] || (item.repo ? '仓库' : '绑定时选择目标'), item.target || item.repo, credentials[item.provider]?.[item.auth_type]].filter(Boolean).join(' · ')),
    source?.blocked ? note('此来源已禁用或过期，无法新建绑定。') : null,
    note(item.has_secret ? '凭据已保存' : '未设置凭据'));
}
function sourceStatus(source, now = Date.now()) {
  const disabled = source.disabled === true;
  const hasExpiry = source.expires_at !== undefined && source.expires_at !== null && source.expires_at !== '';
  const expiresAt = hasExpiry && typeof source.expires_at === 'string' ? Date.parse(source.expires_at) : NaN;
  const invalidExpiry = hasExpiry && !Number.isFinite(expiresAt);
  const expired = invalidExpiry || (hasExpiry && expiresAt <= now);
  return { disabled, expired, invalidExpiry, expiresAt: Number.isFinite(expiresAt) ? expiresAt : 0, blocked: disabled || expired };
}
function localDateTime(value) {
  if (!value) return '';
  const timestamp = Date.parse(value);
  if (!Number.isFinite(timestamp)) return '';
  const date = new Date(timestamp);
  return new Date(timestamp - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}
// The platform keeps each project's device list. Reading the online devices
// first lets it record what they run now.
async function readRunners(v) {
  const failed = new Set();
  // The server holds a result slot for every command in flight, so read a few devices at a time.
  const listRunners = async d => {
    for (let attempt = 0; ; attempt++) {
      try { return await v.send('ci.list', {}, d.device_id); }
      catch (error) {
        if (error.code !== 'result_cache_full' || attempt >= 2 || v.signal.aborted) throw error;
        await new Promise(done => setTimeout(done, 400 * (attempt + 1)));
      }
    }
  };
  const devices = v.api.devices().filter(d => d.online);
  let cursor = 0;
  const read = async d => {
    try {
      await listRunners(d);
    } catch (error) {
      if (v.signal.aborted || error.status === 401) throw error;
      failed.add(d.device_id);
    }
  };
  await Promise.all(Array.from({ length: Math.min(6, devices.length) }, async () => {
    while (cursor < devices.length) await read(devices[cursor++]);
  }));
  return failed;
}
async function roster(v) {
  const data = await v.control('projects');
  check(Array.isArray(data.items));
  return data;
}
const memberStates = {
  offline: '设备离线', removed: '设备已移除', missing: '运行器缺失', pending: '等待安装', unconfirmed: '安装结果待确认', failed: '安装失败', unread: '读取失败',
};
// A device that could not be read just now cannot be called healthy.
function withReadFailures(p, failed) {
  const devices = p.devices.map(m => failed.has(m.device_id) && ['ok', 'unhealthy', 'missing'].includes(m.state) ? { ...m, state: 'unread' } : m);
  const ok = devices.filter(m => m.state === 'ok').length;
  return { ...p, devices, ok, alert: devices.some(m => !['ok', 'pending'].includes(m.state)) };
}
// A source may have been edited since a runner was added. Offer it for a project
// only while it still reaches the same service and is not fixed to another target.
function fitsProject(s, p) {
  const scope = s.scope || (s.repo ? 'repo' : '');
  return s.provider === p.provider && s.base_url === p.base_url &&
    (!scope || (scope === p.scope && (s.target || s.repo || '') === (p.target || '')));
}
function projectCard(v, items, p) {
  const { api, act } = v;
  const { total } = p;
  const identity = { provider: p.provider, base_url: p.base_url, scope: p.scope, target: p.target };
  const known = new Map(api.devices().map(d => [d.device_id, d]));
  const rows = p.devices.flatMap(m => {
    const d = known.get(m.device_id);
    const name = d ? deviceName(d) : m.name || short(m.device_id);
    const stale = ['offline', 'removed', 'unread'].includes(m.state);
    const forget = ['offline', 'removed', 'unread', 'missing', 'unconfirmed', 'failed'].includes(m.state) && act('从项目移除', async () => {
      if (!confirm(`从项目「${p.target || p.base_url}」移除「${name}」？设备上的运行器保持原样，下次读到时会重新列出。`)) return;
      await v.control('forget', { devices: [m.device_id], data: identity });
      return v.home();
    }, 'quiet');
    return (m.runners.length ? m.runners : [null]).map((r, i) => bar(
      stack(row(title(name), memberStates[m.state] ? pill(memberStates[m.state], 'st-warn') : stateBadge(r.status)),
        r && note([r.name || short(r.id), r.mode === 'isolated' ? '隔离环境' : '本机环境', r.labels?.join('、'),
          stale && `上次状态 · ${states.get(r.status) || '待确认'}`].filter(Boolean).join(' · '))),
      row(!i && forget, !i && d && button('管理', () => api.open('ci', m.device_id)))));
  });
  const source = items.find(s => s.id === p.source_id && fitsProject(s, p));
  return panel(bar(stack(title(p.target || p.base_url), note([vendorName(p.provider), scopes[p.provider]?.[p.scope], p.target && p.base_url].filter(Boolean).join(' · '))),
    row(pill(p.ok === total ? `${total} 台全部正常` : `${p.ok} / ${total} 台正常`, p.ok === total ? 'st-good' : 'st-warn'),
      act('添加设备', () => deploy(v, source, null, null, identity)))),
    el('div', 'st-fleet', ...rows));
}
async function catalog(v) {
  const { pi, api, page, act } = v;
  const items = await v.list();
  const cards = el('div', 'st-cards');
  for (const item of items) {
    cards.append(panel(describe(item, pi), row(
      act('编辑', () => editor(v, items, item)),
      pi ? act('测试连接', () => testProfile(v, item)) : canProbe(item) ? act('验证连接', () => testSource(v, item)) : null,
      act('关联任务', () => related(v, item)),
      pi ? act('撤销', () => revokeProfile(v, item), 'st-danger') : null,
      act(pi ? '下发' : '用此来源添加', () => deploy(v, item), pi ? 'primary' : ''))));
  }
  const devices = stack();
  const search = input('devices', '', 'search', '按设备名称或 ID 搜索');
  search.setAttribute('aria-label', '搜索设备');
  function filter() {
    const q = search.value.trim().toLowerCase();
    const results = api.devices().filter(d => `${d.name} ${d.device_id}`.toLowerCase().includes(q));
    devices.replaceChildren(...results.map(d => bar(stack(row(title(deviceName(d)), pill(d.online ? '在线' : '离线', d.online ? 'st-good' : '')), note(d.device_id)),
      button(pi ? '打开对话' : '管理实例', () => api.open(pi ? 'pi' : 'ci', d.device_id)))));
    if (!results.length) devices.append(note(q ? '没有匹配的设备。' : '请先绑定设备。'));
  }
  search.oninput = filter;
  filter();
  const label = pi ? '模型配置' : '运行器来源';
  search.hidden = api.devices().length <= 5;
  const create = act(`新建${label}`, () => editor(v, items), pi ? 'primary' : '');
  const sources = [bar(title(`${label} · ${items.length}`), create),
    items.length ? cards : panel(empty(`添加首个${label}`, pi ? '配置接口和模型后，选择要使用这些模型的设备。'
      : '保存 GitHub、GitLab、Gitea 或 Forgejo 的凭据，然后选择设备和仓库。点「添加运行器」一次完成。'))];
  const byDevice = panel(bar(title(pi ? '设备对话与配置' : '设备实例与接管'), search), devices);
  if (pi) return page.replaceChildren(...sources, byDevice);
  // Sources and device links need only the central list. Project status arrives
  // separately, so a busy or slow device never holds back the rest of the page.
  const heading = title('项目'), body = stack(note('正在读取各设备的运行器…'));
  page.replaceChildren(bar(heading, act('添加运行器', () => deploy(v), 'primary')), body, ...sources, byDevice);
  const live = () => !v.signal.aborted && body.isConnected;
  function show(data, failed, reading) {
    const projects = data.items.map(p => withReadFailures(p, failed))
      .sort((a, b) => (a.ok === a.total) - (b.ok === b.total));
    const alerts = projects.filter(p => p.alert);
    heading.textContent = `项目 · ${projects.length}`;
    body.replaceChildren(...projects.map(p => projectCard(v, items, p)));
    if (alerts.length) {
      const warning = el('p', 'st-alert', `${alerts.length} 个项目缺台或异常：${alerts.map(p => p.target || p.base_url).join('、')}`);
      warning.setAttribute('role', 'alert');
      body.prepend(warning);
    }
    if (reading) return body.prepend(note('正在读取各设备的运行器…'));
    showCIAlerts(alerts.length);
    if (!projects.length) body.append(panel(empty('还没有项目', '给设备添加运行器后，这里按仓库列出每台设备的运行器状态。')));
    // Devices the platform has never heard from may hold runners it cannot list yet.
    const listed = new Set([...data.reported || [], ...projects.flatMap(p => p.devices.map(m => m.device_id))]);
    const unknown = api.devices().filter(d => !listed.has(d.device_id) && (!d.online || failed.has(d.device_id)));
    if (unknown.length) body.append(note(`${unknown.map(deviceName).join('、')} ${unknown.every(d => failed.has(d.device_id)) ? '读取失败' : '离线'}，暂时看不到其上的运行器。`));
  }
  // The saved list shows at once. Reading the online devices then brings it up to date.
  let current = false;
  roster(v).then(data => { if (!current && live() && data.items.length) show(data, new Set(), true); }).catch(() => {});
  readRunners(v).then(async failed => {
    const data = await roster(v);
    current = true;
    if (live()) show(data, failed);
  }).catch(error => {
    if (!live()) return;
    if (error.status === 401) return v.report(error);
    body.replaceChildren(note('暂时无法读取项目状态，请刷新重试。'));
  });
}
function validateModel(m, protocol) {
  return m.length <= 160 && !/^sk-|^\d+\.\d+\.\d+\.\d+(:|$)/.test(m) &&
    /^[a-zA-Z0-9][a-zA-Z0-9._-]*([/:][a-zA-Z0-9][a-zA-Z0-9._-]*)*$/.test(m) &&
    (protocol !== 'google-generative-ai' || !/[/:]/.test(m));
}

// Parse a single registration invocation into values. Never evaluate command text.
function registration(text, provider) {
  const message = '请粘贴一条包含服务地址和令牌的官方注册命令，或手动填写字段。';
  const line = text.trim().replace(/\\\r?\n/g, ' ');
  check(line.length <= 12000 && !/[\r\n;&|`$<>\x00]/.test(line), message);
  const command = {
    github: /^(?:\.\/|\.\\)?config\.(?:sh|cmd)\s+/,
    gitlab: /^(?:sudo\s+)?gitlab-runner\s+register\s+/,
    gitea: /^(?:\.\/)?act_runner\s+register\s+/,
    forgejo: /^(?:\.\/)?forgejo-runner\s+register\s+/,
  }[provider];
  check(command?.test(line), message);
  let tail = line.replace(command, '').trim();
  const values = new Map();
  while (tail) {
    const flag = /^--(unattended|non-interactive)(?:\s+|$)/.exec(tail);
    if (flag) { tail = tail.slice(flag[0].length); continue; }
    const part = /^--(url|instance|token|registration-token|name|description|labels|tag-list)(?:=|\s+)(?:"([^"\\]*)"|'([^']*)'|([^\s'"\\]+))(?:\s+|$)/.exec(tail);
    check(part, message);
    const key = ({ instance: 'url', 'registration-token': 'token', description: 'name', 'tag-list': 'labels' })[part[1]] || part[1];
    check(!values.has(key), message);
    values.set(key, part[2] ?? part[3] ?? part[4]);
    tail = tail.slice(part[0].length);
  }
  const { url, token, name, labels } = Object.fromEntries(values);
  check(url && validBaseURL(url, false) && token && !/\s/.test(token), message);
  const parsed = new URL(url);
  const repo = provider === 'github' ? parsed.pathname.replace(/^\/|\/$/g, '') : '';
  return { base_url: repo ? parsed.origin : url, repo, token, name, labels };
}

function modelPicker(items, provider, url, protocol, models, aliases, preferred, updateSummary) {
  const defaultField = field('默认模型', preferred);
  const list = el('div', 'st-choices');
  const custom = disclosure('自定义模型 ID', field('模型列表', models, '每行一个 ID，最多 32 个。'));
  const removed = new Map();
  function updateDefault(current) {
    const ids = words(models.value);
    options(preferred, ids.map(m => [m, m]), current);
    defaultField.hidden = ids.length < 2;
    updateSummary();
  }
  list.onchange = event => {
    const { checked, value: id } = event.target;
    const ids = new Set(words(models.value));
    const key = provider.value + '\n' + id;
    const lines = aliases.value.split('\n');
    const matches = line => line.split('=')[0].trim() === id;
    if (checked) {
      ids.add(id);
      if (removed.has(key) && !lines.some(matches)) aliases.value = [...lines, removed.get(key)].filter(Boolean).join('\n');
    } else {
      ids.delete(id);
      if (lines.some(matches)) removed.set(key, lines.find(matches));
      else removed.delete(key);
      aliases.value = lines.filter(line => !matches(line)).join('\n');
    }
    models.value = [...ids].join('\n');
    updateDefault(preferred.value);
  };
  function refresh(current = preferred.value) {
    const ids = words(models.value);
    const saved = items.filter(p => p.provider === provider.value && p.base_url === url.value.trim());
    const suggestions = modelShortcuts.get(provider.value) || [];
    const choices = new Set([...saved.flatMap(p => p.models), ...suggestions, ...ids]);
    list.replaceChildren();
    for (const id of choices) {
      if (!validateModel(id, protocol.value)) continue;
      const { box, label } = toggle(id, ids.includes(id));
      box.value = id;
      list.append(label);
    }
    if (!list.childElementCount) custom.open = true;
    updateDefault(current);
  }
  models.oninput = () => refresh();
  preferred.onchange = updateSummary;
  const node = stack(bar(title('选择模型'), note('可多选，按账号或本机实际可用模型选择。')), list, defaultField, custom);
  return { node, custom, refresh };
}

function editor(v, items, item, next) {
  const { pi, api, act, page, home } = v;
  const noun = pi ? '模型配置' : '运行器来源';
  const choices = pi ? Object.entries(presets).map(([key, [label]]) => [key, label]) : Object.entries(vendors);
  if (item && !choices.some(([key]) => key === item.provider)) choices.push([item.provider, item.provider]);
  const provider = select('provider', choices, item?.provider);
  const name = input('name', item?.name);
  const protocol = select('protocol', protocols, item?.protocol);
  const url = input('base_url', item?.base_url, 'url', 'https://');
  const secret = input('secret', '', 'password', item?.has_secret ? '留空保留，输入新值轮换' : '输入凭据');
  secret.autocomplete = 'new-password';
  const models = input('models', item?.models?.join('\n'), 'textarea', '每行一个模型 ID');
  const preferred = select('default_model', []);
  const repo = input('repo', item?.repo, 'text', 'owner/repo');
  const settings = pi && piSettings(item, models, protocol);
  const picker = pi && modelPicker(items, provider, url, protocol, models, settings.aliases, preferred, updateSummary);
  const storedNames = new Set(items.map(i => i.name));
  const auth = select('auth_type', []);
  const scope = select('scope', []);
  const repoField = field('授权目标', repo);
  const endpoint = field('服务地址', url);
  const address = stack(), customAddress = stack();
  const endpointHint = note('');
  const summary = note('');
  const vendorURLs = { github: 'https://github.com', gitlab: 'https://gitlab.com' };
  const keyField = field(pi ? 'API Key' : '访问令牌或注册凭据', secret);
  const rotate = item?.has_secret && disclosure('更换已保存的凭据', keyField);
  const optionalKey = pi && !rotate && disclosure('API Key（可选）');
  const keySlot = stack();
  const providerRow = grid(field('厂商', provider), pi ? null : field('凭据类型', auth));
  const uuid = input('uuid', item?.uuid);
  const disabled = !pi ? toggle('禁用此来源', item?.disabled === true) : null;
  if (disabled) disabled.box.name = 'disabled';
  const expires = !pi ? input('expires_at', localDateTime(item?.expires_at), 'datetime-local') : null;
  const uuidField = field('运行器 UUID', uuid, '请使用 Forgejo 预生成的 UUID 及配套共享密钥。');
  auth.onchange = () => {
    uuidField.hidden = auth.value !== 'runner_secret';
    secret.value = '';
  };
  function ciOptions(source) {
    options(auth, Object.entries(credentials[provider.value]), source?.auth_type);
    auth.onchange();
    options(scope, [['', '绑定时选择'], ...Object.entries(scopes[provider.value])], source?.scope || (source?.repo ? 'repo' : ''));
    repo.value = source?.target || source?.repo || '';
    scope.onchange();
  }
  scope.onchange = () => {
    repo.disabled = !scope.value || scope.value === 'instance';
    repoField.hidden = repo.disabled;
    if (repo.disabled) repo.value = '';
    repo.placeholder = repo.disabled ? '' : scope.value === 'repo' ? 'owner/repo' : provider.value === 'gitlab' ? '数字 ID' : '名称';
  };
  const command = input('command', '', 'password', '粘贴完整的注册命令');
  command.autocomplete = 'new-password';
  const preview = stack();
  let imported;
  function clearImport() {
    imported = null;
    preview.replaceChildren();
    command.value = '';
  }
  function defaults(draft) {
    const key = provider.value;
    if (pi) {
      const preset = Object.hasOwn(presets, key) ? presets[key] : null;
      protocol.value = draft?.protocol || preset?.[2] || 'openai-completions';
      url.value = draft?.base_url ?? preset?.[1] ?? '';
      models.value = draft?.ids || '';
      settings.aliases.value = draft?.aliases || '';
      picker.custom.open = !!draft?.open;
    } else {
      url.value = draft?.base_url ?? vendorURLs[key] ?? '';
      uuid.value = draft?.uuid || '';
      ciOptions(draft);
    }
    secret.value = '';
    clearImport();
  }
  if (!item) defaults();
  else if (!pi) ciOptions(item);
  function arrangeEndpoint() {
    const builtin = pi ? Object.hasOwn(presets, provider.value) && presets[provider.value][1] : vendorURLs[provider.value];
    (builtin ? customAddress : address).append(endpoint);
    // Enter a custom endpoint before its key. Changing the endpoint clears credentials.
    if (pi) (builtin ? providerRow : address).append(keySlot);
    if (optionalKey && provider.value === 'local') {
      optionalKey.querySelector('.st-stack').append(keyField);
      keySlot.replaceChildren(optionalKey);
    } else keySlot.replaceChildren(rotate || keyField);
  }
  function updateSummary() {
    const key = provider.value;
    const vendor = pi ? choices.find(([id]) => id === key)[1] : vendorName(key);
    const target = pi ? preferred.value : repo.value.trim();
    let base = target && (!pi || validateModel(target, protocol.value)) ? `${vendor} · ${target}` : vendor;
    if (bytes(base) > 112) base = vendor;
    let suggestion = base;
    for (let n = 2; storedNames.has(suggestion); n++) suggestion = `${base} ${n}`;
    name.placeholder = suggestion;
    const extra = pi ? protocolName(protocol.value) : scopes[key][scope.value] || '绑定时选择目标';
    endpointHint.textContent = [extra, !pi && target, validBaseURL(url.value.trim(), pi) && url.value.trim()].filter(Boolean).join(' · ');
    summary.textContent = ['名称 · ' + (name.value.trim() || suggestion), disabled?.box.checked && '已禁用', expires?.value && `到期 ${expires.value.replace('T', ' ')}`].filter(Boolean).join(' · ');
    if (rotate && (key !== item.provider || url.value.trim() !== item.base_url ||
        (pi ? protocol.value !== item.protocol : auth.value !== item.auth_type || uuid.value !== (item.uuid || '')))) rotate.open = true;
  }
  const drafts = new Map();
  let lastProvider = provider.value;
  provider.onchange = () => {
    drafts.set(lastProvider, { base_url: url.value, ...(pi
      ? { protocol: protocol.value, ids: models.value, aliases: settings.aliases.value, preferred: preferred.value, open: picker.custom.open }
      : { auth_type: auth.value, scope: scope.value, target: repo.value, uuid: uuid.value }) });
    lastProvider = provider.value;
    const draft = drafts.get(lastProvider);
    defaults(draft);
    arrangeEndpoint();
    if (pi) picker.refresh(draft?.preferred);
    else updateSummary();
  };
  url.oninput = protocol.onchange = () => {
    secret.value = '';
    if (imported) clearImport();
    if (pi) picker.refresh();
    else updateSummary();
  };
  for (const field of [name, repo, expires, disabled?.box, uuid]) if (field) field.oninput = updateSummary;
  scope.addEventListener('change', () => {
    repo.value = '';
    updateSummary();
  });
  for (const field of [auth, scope, repo]) field.addEventListener('input', () => {
    if (!imported) return;
    secret.value = '';
    clearImport();
  });
  auth.addEventListener('change', updateSummary);
  secret.oninput = () => { if (imported) clearImport(); };
  arrangeEndpoint();
  if (pi) picker.refresh(item?.default_model);
  else updateSummary();
  const parse = act('解析命令', () => {
    const value = command.value;
    clearImport();
    secret.value = '';
    imported = registration(value, provider.value);
    url.value = imported.base_url;
    auth.value = provider.value === 'gitlab' ? 'runner_token' : 'registration_token';
    auth.onchange();
    secret.value = imported.token;
    scope.value = imported.repo ? (imported.repo.startsWith('enterprises/') ? 'enterprise' : imported.repo.includes('/') ? 'repo' : 'org') : '';
    scope.onchange();
    repo.value = imported.repo.replace(/^enterprises\//, '');
    if (!name.value) name.value = imported.name || imported.repo || new URL(url.value).hostname;
    preview.replaceChildren(note(`已提取凭据 · ${url.value} · ${repo.value || '实例范围'}`),
      note(`运行器 ${imported.name || '自动命名'} · 标签 ${imported.labels || '默认'}`));
    delete imported.token;
    updateSummary();
  });
  const importBox = el('details', 'st-import', el('summary', '', '从官方注册命令导入'), stack(
    field('注册命令', command, '在本地解析地址、令牌、名称及标签。请核对目标后保存。'), row(parse), preview));
  const persist = async proceed => {
    const data = { name: name.value.trim() || name.placeholder, provider: provider.value, base_url: url.value.trim() };
    check(data.name && bytes(data.name) <= 128 && !/\p{Cc}/u.test(data.name), '请填写有效的名称。', name);
    check(validBaseURL(data.base_url, pi) && bytes(data.base_url) <= (pi ? 1024 : 512),
      pi ? '请填写 HTTPS 服务地址，本机回环地址也可使用 HTTP。' : '请填写 HTTPS 服务地址。', url);
    const changed = item && (data.provider !== item.provider || data.base_url !== item.base_url || (pi ? item.protocol !== protocol.value : item.auth_type !== auth.value));
    check(!changed || !item.has_secret || secret.value, '服务地址、协议或厂商变更后，请重新输入对应凭据。', secret);
    if (secret.value) {
      check(bytes(secret.value) <= (pi ? 4096 : 8192) && /^[!-~]+$/.test(secret.value), '请检查凭据的长度和空白字符。', secret);
      data.secret = secret.value;
    }
    if (pi) {
      const all = words(models.value);
      check(all.length, '请至少选择一个模型，也可自定义模型 ID。');
      check(all.length <= 32 && all.every(m => validateModel(m, protocol.value)), '请选择 1 至 32 个符合协议的模型 ID。', models);
      data.protocol = protocol.value;
      data.models = all;
      data.default_model = preferred.value;
      settings.read(data);
    } else {
      check(!command.value, '请先解析注册命令。', command);
      check(auth.value && (data.secret || item?.has_secret), '请选择凭据类型并填写凭据。', secret);
      data.disabled = disabled.box.checked;
      check(expires.validity.valid, '请检查到期时间。', expires);
      if (expires.value) {
        data.expires_at = expires.value === localDateTime(item?.expires_at) ? item.expires_at : new Date(expires.value).toISOString();
      } else delete data.expires_at;
      if (data.provider === 'github') check(new URL(data.base_url).pathname === '/', 'GitHub 服务地址只填写站点根地址，仓库在授权目标中填写。', url);
      data.auth_type = auth.value;
      if (auth.value === 'runner_secret') {
        data.uuid = uuid.value.trim();
        check(/^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i.test(data.uuid), '请填写有效的运行器 UUID。');
        check(data.uuid === item?.uuid || data.secret, '更新 UUID 时请重新输入共享密钥。', secret);
      }
      if (scope.value) {
        data.scope = scope.value;
        data.target = repo.value.trim();
        validateTarget(data.scope, data.target, repo);
        if (scope.value === 'repo') data.repo = data.target;
      }
      if (imported) check(data.base_url === imported.base_url, '服务地址已变更，请重新导入匹配的命令。');
    }
    const result = await v.control('save', { ...(item && version(item)), data });
    check(result.item?.id);
    secret.value = '';
    api.toast(`${noun}已保存`);
    if (imported || proceed) return deploy(v, result.item, null, imported);
    return home();
  };
  // A new source exists to add a runner. Continue to the device and repository without a detour.
  const proceed = !pi && !item && act('保存并添加运行器', () => persist(true), 'primary');
  const save = act('保存', () => persist(false), proceed ? '' : 'primary');
  const remove = item && act('删除', async () => {
    if (!confirm(`确认删除${noun}「${item.name}」？请核对已下发的设备及上游凭据。`)) return;
    await v.control('delete', version(item));
    api.toast(`已删除${noun}`);
    return home();
  }, 'st-danger');
  const more = disclosure(pi ? '高级选项 · 名称、接口与模型参数' : '高级选项 · 名称、地址与授权范围',
    grid(field('名称', name, '留空自动命名。'), customAddress),
    pi ? field('接口协议', protocol) : grid(field('授权范围', scope), repoField),
    pi ? settings.node : grid(field('到期时间（本地时间）', expires, '留空表示长期有效。'), row(disabled.label)));
  page.replaceChildren(panel(bar(title(`${item ? '编辑' : '新建'}${noun}`), item && pill(`版本 ${item.revision}`)),
    next ? note('第 1 步，共 2 步：保存 Git 平台的凭据。下一步选择设备和仓库。') : null,
    providerRow, address, endpointHint,
    pi ? picker.node : stack(uuidField, keySlot, importBox),
    pi && item ? discovery(v, item, models, picker.refresh, settings.aliases) : null,
    more, bar(summary, row(remove, act('取消', home), save, proceed))));
}

function testProfile(v, item) {
  const device = select('device', v.api.devices().filter(d => d.online).map(d => [d.device_id, deviceName(d)]));
  const model = select('model', item.models.map(m => [m, modelName(item, m)]), item.default_model);
  const result = note('');
  model.onchange = device.onchange = () => { result.textContent = ''; };
  const test = v.act('发起测试', async () => {
    result.textContent = '';
    check(device.value, '请选择在线设备。');
    const { profiles } = await v.send('pi.profiles', {}, device.value);
    const active = profiles?.find(p => p.id === item.id);
    check(active?.revision === item.revision && active.models.includes(model.value), '请先向该设备下发当前版本和选中的模型。');
    result.textContent = await testConnection(v, active, model.value, device.value);
  }, 'primary');
  v.page.replaceChildren(panel(describe(item, true), grid(field('在线设备', device), field('测试模型', model)),
    note('由该设备直接请求模型服务，可能产生用量。'), result, row(v.act('返回', v.home), test)));
}
async function testConnection(v, profile, model, device) {
  const result = await v.send('pi.test', { profile_id: profile.id, model }, device);
  check(result.ok !== false, '模型测试未通过，请核对地址和凭据。');
  const label = `${model} 连接成功${Number.isFinite(result.latency_ms) ? ` · ${result.latency_ms} 毫秒` : ''}`;
  v.api.toast(label);
  return label;
}
async function related(v, item) {
  const { items } = await v.control('tasks', { id: item.id });
  const devices = new Map(v.api.devices().map(d => [d.device_id, deviceName(d)]));
  const rows = items.filter(task => task.ref === item.id && task.kind === (v.pi ? 'pi' : 'ci'));
  v.page.replaceChildren(panel(bar(title(`${item.name} · 关联任务`), v.act('返回', v.home)),
    note('显示最近任务中的下发与撤销记录。设备当前状态可在详情中查看。'),
    rows.length ? stack(...rows.map(t => bar(stack(title(devices.get(t.device_id) || t.device_id),
      note(`${t.action === 'ci.takeover' ? takeoverTitle(t) : t.action} · 版本 ${t.revision} · ${time(t.updated_at)}`),
      t.error ? note(recordFailure(t)) : null), stateBadge(t.state),
      button('设备详情', () => v.api.open(t.kind, t.device_id))))) : note('暂无关联任务。')));
}
function singleRunner(source) {
  return ['registration_token', 'runner_secret'].includes(source.auth_type);
}
function canProbe(source) {
  return ['pat', 'app_token', 'api_token'].includes(source.auth_type);
}
async function probe(v, op, source, device, input) {
  check(v.api.devices().some(d => d.device_id === device && d.online), '请先选择一台在线设备。');
  const { item } = await v.control(op, { ...version(source), devices: [device], ...(input && { input }) });
  check(item && item.ok !== false, '请核对来源授权和设备环境。');
  return item;
}
function testSource(v, source) {
  const device = select('device', v.api.devices().filter(d => d.online).map(d => [d.device_id, deviceName(d)]));
  const result = note('');
  device.onchange = () => { result.textContent = ''; };
  const test = v.act('发起验证', async () => {
    result.textContent = '';
    await probe(v, 'test', source, device.value);
    result.textContent = '来源连接成功';
  }, 'primary');
  v.page.replaceChildren(panel(describe(source, false), field('验证设备', device),
    note('所选设备将使用此来源的凭据访问厂商服务。'), result, row(v.act('返回', v.home), test)));
}
function sameSource(binding, source) {
  const repo = (binding.target || binding.repo)?.toLowerCase();
  const service = url => url?.replace(/\/+$/, '').toLowerCase();
  return binding.provider === 'github' && (!binding.scope || binding.scope === 'repo') &&
    source?.provider === 'github' && ['pat', 'app_token'].includes(source.auth_type) &&
    !!source.id && Number.isSafeInteger(source.revision) && source.revision > 0 &&
    source.has_secret === true && !sourceStatus(source).blocked &&
    !!binding.base_url && service(binding.base_url) === service(source.base_url) &&
    !!repo && (!source.scope || source.scope === 'repo') &&
    [binding.repo, source.target, source.repo].every(value => !value || value.toLowerCase() === repo);
}
function takeoverSources(sources, runner) {
  const ids = new Map();
  for (const s of sources) ids.set(s.id, (ids.get(s.id) || 0) + 1);
  return sources.filter(s => ids.get(s.id) === 1 && sameSource(runner, s));
}
function preferredSource(sources, runner, rejected) {
  if (!sources.length) return;
  const owner = (runner.target || runner.repo).split('/')[0].toLowerCase();
  const candidates = [], successes = [];
  for (const s of sources) {
    if (rejected.has(`${runner.id}:${s.id}`)) continue;
    const attempts = (runner.history || []).filter(t => t.ref === s.id &&
      (!t.runner_name || t.runner_name === runner.name) && (t.revision == null || t.revision === s.revision));
    const success = Math.max(...attempts.filter(t => t.state === 'succeeded' && !t.error)
      .map(t => Date.parse(t.updated_at) || 0));
    if (attempts.some(t => t.state === 'failed' && reselectSource(t.error) &&
      (Date.parse(t.updated_at) || Infinity) >= success)) continue;
    candidates.push(s);
    if (success > -Infinity) successes.push({ id: s.id, time: success });
  }
  const latest = Math.max(...successes.map(s => s.time));
  const recent = successes.filter(s => s.time === latest);
  if (recent.length === 1) return { id: recent[0].id, reason: '此实例曾用该来源成功接管。' };
  const scoped = candidates.filter(s => s.target || s.repo);
  if (scoped.length === 1) return { id: scoped[0].id, reason: '来源限定到此仓库。' };
  const named = (scoped.length ? scoped : candidates).filter(s => s.name.trim().toLowerCase() === owner);
  if (named.length === 1) return { id: named[0].id, reason: '来源名与仓库所有者相同。' };
  if (candidates.length === 1 && sources.length === 1) return { id: candidates[0].id, reason: '' };
}
const supportsTakeoverCheck = device => agentAtLeast(device, 'v0.1.0-saas.27');
const takeoverDevice = v => v.api.devices().find(d => d.device_id === v.local?.device_id);
function verifyTakeover(v, runner, source, checked) {
  const device = takeoverDevice(v);
  check(device?.online, '请等待设备上线后重新发现运行器。');
  check(checked === supportsTakeoverCheck(device), '设备版本已变化，请重新发现运行器。');
  check(runner.id && !takeoverStatus(runner).blocked, '请核对原实例的接管状态。');
  check(sameSource(runner, source), '请核对来源是否可用，并确认服务地址和仓库匹配。');
}
async function previewTakeover(v, runner, source, checked = supportsTakeoverCheck(takeoverDevice(v) || v.local)) {
  verifyTakeover(v, runner, source, checked);
  const device_id = v.local.device_id;
  const input = { id: runner.id, mode: 'host', preserve_registration: true };
  if (runner.name && ciWord.test(runner.name)) input.runner_name = runner.name;
  if (checked) {
    try {
      const result = await v.control('takeover_check', { ...version(source), devices: [device_id], input: { id: input.id } });
      const code = result?.error || result?.item?.error;
      if (code) throw { code };
      check(result?.item?.ok === true && Object.keys(result.item).length === 1, '只读预检未通过，请核对来源权限和原注册后重新预览。');
    } catch (error) {
      if (reselectSource(error.code)) v.rejected.add(`${input.id}:${source.id}`);
      throw error;
    }
    verifyTakeover(v, runner, source, checked);
  }
  return { runner, source, checked, device_id, input, request_id: requestID() };
}
async function submitTakeover(v, plan) {
  const { runner, source, checked, device_id, input, request_id } = plan;
  check(device_id === v.local?.device_id && input.id === runner.id, '目标已变化，请重新预览。');
  verifyTakeover(v, runner, source, checked);
  try {
    return await v.control('deploy', { ...version(source), request_id, takeover: true, devices: [device_id], input });
  } catch (error) {
    if (reselectSource(error.code)) v.rejected.add(`${input.id}:${source.id}`);
    throw error;
  }
}
function takeoverStatus(r) {
  if (r.managed || r.adopted) return { label: '已托管', blocked: true, hint: '请在托管实例中查看运行状态。' };
  if (r.busy || ['busy', 'draining'].includes(r.status) || r.takeover_state === 'busy') {
    return { label: '忙碌', blocked: true, hint: ciFailure('ci_busy') };
  }
  switch (r.takeover_state) {
    case 'discovery_only': return { label: '仅发现', blocked: true, hint: '已发现 Windows 上的外部运行器。请在 Dashboard 更新 Agent，然后重新发现运行器。' };
    case 'classic_ready': return { label: '可接管', hint: 'Windows 经典版运行器已停止。接管会保留 GitHub 注册、标签、工作目录和缓存。', step: '复核经典节点的独占锁和原进程状态' };
    case 'classic_source': return { label: '待核对节点', blocked: true, hint: '当前 Agent 未能核验原节点的独占锁。请确认这台设备已从对应的经典节点切换到 SaaS，再重新发现。' };
    case 'external_path': return { label: '仅发现', blocked: true, hint: 'Windows 支持接管经典节点 CI 目录中的编号实例。请核对运行器的安装位置。' };
    case 'windows_service': return { label: '服务托管中', blocked: true, hint: '检测到原 Windows 服务登记或服务进程。请先核对原服务的托管方式，保留 GitHub 注册。' };
    case 'windows_active': return { label: '原进程运行中', blocked: true, hint: '请在原管理端暂停调度，等作业完成并停止原监听进程后重新发现。' };
    case 'transferring': return { label: '交接中', blocked: true, hint: '正在等待 GitHub 会话切换，请在下发任务中查看结果。' };
    case 'standalone': return { label: '独立运行', hint: '检测到独立运行的 Runner。接管前请暂停新作业调度。', step: '停止原独立进程并等待它退出' };
    case 'service': return { label: '服务启动', hint: '检测到原启动服务。接管前请暂停新作业调度。', step: '停止原启动服务并等待进程退出' };
    case 'stopped': return { label: '已停止', hint: '接管时将从原工作目录启动 Runner。', step: '再次确认原进程已退出' };
    case 'unverified': return { label: '无法核验', blocked: true, hint: ciFailure('ci_runner_unverified') };
    case 'unavailable': return { label: '服务不可用', blocked: true, hint: ciFailure('ci_service_unavailable') };
    case undefined: return { label: states.get(r.status) || '外部运行器', hint: '设备未上报启动方式。在 macOS 上接管独立运行的 Runner 前，建议先升级设备客户端并重新发现运行器。',
      step: '确认原启动项和进程已停止' };
    default: return { label: '状态待核验', blocked: true, hint: '无法识别启动状态，请升级控制台和设备客户端后重新发现运行器。' };
  }
}
function takeoverPlan(r) {
  const { label, hint, step } = takeoverStatus(r);
  if (r.takeover_state === 'classic_ready') {
    return stack(row(title('云端接管步骤'), pill(label)), note(hint),
      note(`设备将${step}，确认 GitHub 端空闲且离线后，在原目录启动此实例。监听进程就绪且 GitHub 确认在线后，SaaS 将保存托管记录并随 Agent 启动。`),
      note('若接管失败，设备会等已接收的作业完成，再恢复到停止状态。'), note(`绑定 ${r.id}`));
  }
  return stack(row(title('云端接管步骤'), pill(label)), note(hint),
    note(`设备会核对运行器身份和作业状态。确认空闲后，设备将${step}，再由 SaaS 启动并接管。保留原注册和工作目录。等待 GitHub 释放会话可能需要几分钟。`),
    note(`绑定 ${r.id}`));
}
const ciWord = /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/;
function validateTarget(scope, target, field) {
  if (scope === 'instance') return check(!target, '实例范围请留空目标。', field);
  if (scope === 'repo') return check(/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}\/[A-Za-z0-9_.-]{1,100}$/.test(target) &&
    !/\/(?:\.|\.\.)$|\.git$/i.test(target), '请按 owner/repo 填写仓库。', field);
  if (['project', 'group'].includes(scope)) return check(/^[1-9][0-9]{0,17}$/.test(target), '请填写项目或群组的数字 ID。', field);
  check(ciWord.test(target), '请检查目标名称。', field);
}
async function deploy(v, item, external, imported, preset) {
  const { pi, local, page, act, home, api } = v;
  let items = item ? [item] : external ? takeoverSources(await v.list(), external) : await v.list();
  const stored = items.length;
  if (preset) items = items.filter(s => fitsProject(s, preset));
  const noun = pi ? '模型配置' : '运行器来源';
  const back = act('返回', home);
  if (!stored && !pi && !external) {
    // Keep the unsaved credential when the device reconnects.
    page.dataset.editor = 'true';
    return editor(v, items, null, true);
  }
  if (!items.length) {
    page.replaceChildren(panel(empty(external || preset ? '暂无匹配的运行器来源' : `请先创建${noun}`, preset ? '已保存的来源不再指向这个项目。请新建或修改来源后重试。' : external ? '请核对来源是否已启用、凭据有效期、服务地址和仓库授权。' : `在中心保存${noun}后即可选择。`),
      row(back, button(`管理${noun}`, () => api.open(pi ? 'pi' : 'ci')))));
    return;
  }
  page.dataset.editor = 'true';
  const picker = devicePicker(api.devices(), local);
  const preferredCI = external && preferredSource(items, external, v.rejected);
  const sourceLabel = s => external && items.some(other => other !== s && other.name === s.name)
    ? `${s.name} · ${short(s.id)}` : s.name;
  const source = select('source', items.map(s => [s.id, sourceLabel(s)]), preferredCI?.id);
  const selected = () => items.find(s => s.id === source.value);
  const detail = stack(), modelList = row(), preferred = select('default_model', []);
  const defaultField = field('默认模型', preferred);
  const binding = !pi && !external && bindingSettings();
  const usage = note('');
  const precheck = external && supportsTakeoverCheck(takeoverDevice(v) || local);
  const legacyHint = '设备将在执行接管时核对仓库权限和原注册。预检需 Agent v0.1.0-saas.27 或更高版本。';
  function clearSource() {
    if (source.options[0].value) source.prepend(new Option('请选择 GitHub 来源', ''));
    source.value = '';
    populate();
  }
  let choices;
  function populate() {
    const s = selected();
    if (external) {
      v.clearError();
      preview.disabled = !s;
      detail.replaceChildren();
      usage.textContent = '请选择有权读取此仓库运行器列表的 GitHub 来源。';
      if (!s) return;
      const reason = s.id === preferredCI?.id && !v.rejected.has(`${external.id}:${s.id}`) ? preferredCI.reason : '';
      detail.append(note(`${s.base_url} · ${credentials.github[s.auth_type]} · 版本 ${s.revision}`));
      usage.textContent = reason + (precheck
        ? `点击预览后，设备将仅使用「${sourceLabel(s)}」的凭据，只读核对仓库权限和原注册。`
        : `接管将使用「${sourceLabel(s)}」。${legacyHint}`);
      return;
    }
    detail.replaceChildren(pi ? stack(bar(title(s.name), pill(`版本 ${s.revision}`)), note(`${protocolName(s.protocol)} · ${s.base_url}`)) : describe(s, false));
    if (pi) {
      choices = s.models.map(m => ({ ...toggle(modelName(s, m), true), m }));
      modelList.replaceChildren(...choices.map(c => choices.length === 1 ? pill(modelName(s, c.m)) : c.label));
      updateDefault(s.default_model);
    } else {
      binding.populate(s);
      if (preset && !s.scope && !s.repo) binding.choose(preset);
      if (singleRunner(s)) detail.append(note('此凭据仅限一台设备、一个并发。再次绑定前请轮换凭据。'));
    }
  }
  const picked = () => choices.filter(c => c.box.checked).map(c => c.m);
  function updateDefault(value) {
    const ids = picked();
    options(preferred, ids.map(m => [m, m]), value);
    defaultField.hidden = ids.length < 2;
  }
  source.onchange = populate;
  modelList.onchange = () => updateDefault(preferred.value);
  if (!external) populate();
  const externalName = external && (external.name || short(external.id));
  const form = panel(bar(title(pi ? '下发模型' : external ? '接管外部运行器' : '添加运行器'), back),
    external || items.length > 1 ? field(noun, source) : null, detail);
  if (pi) form.append(stack(modelList, defaultField));
  if (external) {
    form.append(stack(title(externalName), note(`仓库 · ${external.target || external.repo} · 本机环境`),
      external.account && note(`执行账户 · ${external.account}`), note(`标签 · ${external.labels?.join('、') || '保留原标签'}`),
      takeoverPlan(external)));
  }
  form.append(picker.node);
  const validation = note('');
  const actions = row();
  let installInput;
  if (binding) {
    const name = input('name', imported?.name || '');
    name.placeholder = 'xmesh-' + requestID().slice(0, 8);
    const labels = input('labels', imported?.labels || '', 'text', '如 macos, arm64');
    const mode = select('mode', { isolated: '隔离环境', host: '本机环境' }, 'isolated');
    const host = note('本机作业可以使用运行器账户的文件和工具链。请只绑定受信任的目标。');
    mode.onchange = () => { host.hidden = mode.value !== 'host'; };
    mode.onchange();
    const advanced = disclosure('高级选项 · 名称、标签与运行策略',
      grid(field('运行器名称', name, '留空自动命名。'), field('标签', labels)), binding.advanced);
    installInput = () => {
      check(selected().has_secret, '请先在来源中设置凭据。');
      const values = words(labels.value);
      const runnerName = name.value.trim() || name.placeholder;
      check(ciWord.test(runnerName), '运行器名称可用字母、数字、下划线、点和短横线，最多 64 个字符。', name);
      check(values.length <= 32 && values.every(l => ciWord.test(l)), '最多 32 个标签，每项最多 64 个字母、数字、下划线、点或短横线。', labels);
      return { name: runnerName, mode: mode.value, labels: values, ...binding.read() };
    };
    const results = stack();
    const device = () => {
      const devices = picker.selected();
      check(devices.length === 1 && devices[0].online, '探测时请仅选择一台在线设备。');
      return devices[0].device_id;
    };
    const read = act('读取授权目标', async () => {
      results.replaceChildren();
      const s = selected();
      const data = await probe(v, 'targets', s, device());
      const targets = arrayField(data, 'targets').filter(t => Object.hasOwn(scopes[s.provider], t.scope) &&
        (!s.scope || s.scope === t.scope) && (!(s.repo || s.target) || (s.repo || s.target) === t.target));
      const search = input('filter', '', 'search', '搜索仓库或项目');
      const choices = el('div', 'st-pick');
      search.oninput = () => {
        const query = search.value.trim().toLowerCase();
        choices.replaceChildren(...targets.filter(t => t.target.toLowerCase().includes(query)).map(t =>
          act(`${scopes[s.provider][t.scope]} · ${t.target}`, () => {
            binding.choose(t);
            validation.textContent = '';
            results.replaceChildren();
          })));
        if (!choices.childElementCount) choices.append(note('暂无匹配目标，可以手动填写。'));
      };
      search.oninput();
      results.replaceChildren(choices);
      if (targets.length > 5) results.prepend(field('搜索授权目标', search));
    });
    const verify = act('验证配置', async () => {
      validation.textContent = '';
      const data = await probe(v, 'validate', selected(), device(), installInput());
      check(data.mode === mode.value && data.account);
      validation.textContent = `验证通过 · ${mode.selectedOptions[0].text} · 执行账户 ${data.account}`;
    });
    form.addEventListener('input', e => {
      if (e.target.name !== 'filter') validation.textContent = '';
      if (e.target === source || picker.node.contains(e.target)) results.replaceChildren();
    });
    const hint = note('');
    function targetHint() {
      read.hidden = !binding.canRead();
      hint.textContent = read.hidden ? '绑定后将按来源授权接收作业，请核对目标范围。' : '选择一台在线设备后，可读取有权限的仓库或项目。';
    }
    targetHint();
    source.addEventListener('change', targetHint);
    form.append(stack(bar(field('执行环境', mode), read), host, hint, results, binding.node), advanced, validation);
    actions.append(verify);
  }
  const preview = act('预览变更', async () => {
    const s = selected();
    const devices = picker.selected();
    check(devices.length && devices.length <= 256, '请选择 1 至 256 台设备。');
    let input, summary, plan;
    if (pi) {
      check(picked().includes(preferred.value), '请至少选择一个模型并指定默认模型。');
      input = { models: picked(), default_model: preferred.value };
      summary = stack(note(`下发 ${input.models.join('、')}`), title(`默认模型 · ${input.default_model}`));
    } else {
      check(s?.has_secret, '请选择已设置凭据的来源。');
      if (external) {
        check(local && devices.length === 1 && devices[0].device_id === local.device_id && external.id, '请核对原实例和目标设备。');
        try {
          plan = await previewTakeover(v, external, s, precheck);
        } catch (error) {
          if (reselectSource(error.code)) clearSource();
          if (error.status === 401 || error instanceof Hint) throw error;
          const reason = ciFailure(error.code, 'ci.takeover') || errors.get(error.code);
          throw new Hint(reason ? `「${sourceLabel(s)}」预检未通过。${reason}` : '只读预检未完成，请核对设备连接、来源权限和原注册后重新预览。');
        }
        check(s === selected(), '来源已变化，请重新预览。');
        input = plan.input;
      } else {
        check(!singleRunner(s) || devices.length === 1, '此凭据仅支持一台设备。');
        input = installInput();
      }
      const settings = external || input;
      const values = settings.labels || [];
      summary = stack(title(`${externalName || input.name} · ${input.mode === 'host' ? '本机环境' : '隔离环境'}`),
        note(`${scopes[s.provider][settings.scope || 'repo']} · ${settings.target || settings.repo || s.base_url}`),
        external ? note(plan.checked ? `已使用「${sourceLabel(s)}」通过只读预检，接管时将再次核对。` : legacyHint) : null,
        external?.account ? note(`执行账户 · ${external.account}`) : null,
        note(`标签 · ${values.join('、') || (external ? '保留原标签' : '默认')}`), external ? takeoverPlan(external) :
          note(`并发 ${settings.concurrency} · 开机启动${settings.autostart ? '开启' : '关闭'} · 忙碌防休眠${settings.keep_awake ? '开启' : '关闭'}`),
        validation.textContent ? note(validation.textContent) : null,
        input.mode === 'host' ? note('作业将使用本机账户权限。') : null);
    }
    const request_id = plan?.request_id || requestID();
    const modify = act('返回修改', () => page.replaceChildren(form));
    const submit = act(external ? '确认接管' : pi ? '确认下发' : '确认绑定', async () => {
      if (submit.disabled) return;
      submit.disabled = true;
      try {
        const result = plan ? await submitTakeover(v, plan) :
          await v.control('deploy', { ...version(s), request_id, devices: devices.map(d => d.device_id), input });
        api.toast(external ? `已提交「${externalName}」的接管任务。` : '已提交，请查看各设备的任务状态。');
        api.open('tasks', external ? result.items?.[0]?.id : '');
      } catch (error) {
        if (external && reselectSource(error.code)) {
          modify.replaceWith(act('重新选择来源', () => deploy(v, null, external)));
          throw new Hint(ciFailure(error.code, 'ci.takeover') || failure(error));
        }
        const reason = external && ciFailure(error.code, 'ci.takeover');
        const unknown = external && !(error instanceof Hint) && (!error.status || error.status >= 500 || error.status === 408 ||
          ['request_running', 'result_unknown'].includes(error.code));
        if (reason || unknown) {
          modify.replaceWith(unknown || error.code === 'ci_takeover_pending' ?
            button('查看接管任务', () => api.open('tasks', external.id)) : act('返回设备', home));
          throw new Hint(reason || '接管请求结果待确认，请先在任务记录中核对该运行器的状态。');
        }
        submit.disabled = false;
        throw error;
      }
    }, 'primary');
    page.replaceChildren(panel(title(`确认变更 · ${devices.length} 台设备`), title(`${sourceLabel(s)} · 版本 ${s.revision}`),
      note(external ? s.base_url : `${s.base_url} ${s.repo || ''}`), summary, ...devices.map(d => bar(note(`${deviceName(d)} · ${d.device_id}`),
        pill(d.online ? '在线' : '等待上线'))), row(modify, submit)));
  }, 'primary');
  if (external) {
    if (preferredCI) populate();
    else clearSource();
    form.append(usage);
  }
  actions.append(preview);
  form.append(actions);
  page.replaceChildren(form);
}

const piOperations = new Map(Object.entries({
  sys_info: '查询系统信息', fs_list: '列出目录', fs_stat: '查询文件信息', fs_read: '读取文件',
  fs_glob: '查找文件', fs_grep: '搜索内容', fs_sha256: '计算文件摘要', fs_write: '写入文件',
  fs_edit: '编辑文件', fs_mkdir: '创建目录', fs_move: '移动文件', fs_delete: '删除文件', exec_run: '运行命令',
}));
const operationStates = new Map(Object.entries({
  approval: '等待确认', running: '正在执行', done: '已完成', error: '执行失败', denied: '已拒绝', unknown: '结果待核对',
}));
function confirmPiAccess(device, access, signal) {
  return new Promise(resolve => {
    const dialog = el('dialog', 'st-approval');
    const cancel = button('取消', () => dialog.close());
    cancel.autofocus = true;
    const heading = '开启完整访问';
    dialog.setAttribute('aria-label', heading);
    dialog.append(stack(el('h2', '', heading), title(deviceName(device)),
      el('p', '', '这台设备的所有 Pi 对话都会自动执行已授权的操作。此设置会一直保留，直到你切回「逐次确认执行」。'),
      note('当前权限 · ' + access),
      note('授权运行命令后，Pi 可用当前系统用户的身份访问工作区外的文件和程序。文件内容和命令输出等工具结果会发送给所选模型。'),
      row(cancel, button('开启完整访问', () => dialog.close('full'), 'primary'))));
    const abort = () => dialog.close();
    signal.addEventListener('abort', abort, { once: true });
    dialog.onclose = () => {
      signal.removeEventListener('abort', abort);
      dialog.remove();
      resolve(!signal.aborted && dialog.returnValue === 'full');
    };
    document.body.append(dialog);
    dialog.showModal();
  });
}
function confirmPiCall(device, model, event, stream) {
  check(Number.isSafeInteger(event.timeout_ms) && event.timeout_ms > 0 && event.timeout_ms <= 75000);
  return new Promise(resolve => {
    const dialog = el('dialog', 'st-approval');
    const reject = button('拒绝', () => dialog.close('deny'));
    reject.autofocus = true;
    const argumentsText = JSON.stringify(event.arguments, null, 2).replace(/[\u200b-\u200f\u2028-\u202e\u2066-\u2069\ufeff]/g,
      ch => '\\u' + ch.charCodeAt(0).toString(16).padStart(4, '0'));
    const heading = '确认' + piOperations.get(event.name);
    dialog.setAttribute('aria-label', heading);
    dialog.append(stack(el('h2', '', heading), row(pill(device), pill(event.name)),
      event.cwd && note('默认目录 ' + event.cwd),
      note(event.name === 'exec_run' ? '命令以设备当前系统用户身份运行，可访问工作区外的文件和程序。' : '请核对本次操作的路径和参数。'),
      el('pre', '', argumentsText), note('执行结果将发送给当前模型 ' + model + '。'),
      bar(button('停止任务', () => stream.abort(), 'quiet'), row(reject, button('允许这一次', () => dialog.close('allow'), 'primary')))));
    const stop = () => dialog.close('stop');
    const timeout = setTimeout(() => stream.abort(new Hint(errors.get('pi_approval_expired'))), Math.max(0, event.timeout_ms - 600));
    stream.signal.addEventListener('abort', stop, { once: true });
    dialog.onclose = () => {
      clearTimeout(timeout);
      stream.signal.removeEventListener('abort', stop);
      dialog.remove();
      resolve(dialog.returnValue === 'allow');
    };
    document.body.append(dialog);
    dialog.showModal();
  });
}
function receipts(calls) {
  if (!Array.isArray(calls)) return null;
  const list = row();
  list.classList.add('st-receipts');
  if (!calls.length) list.append(note('本轮模型未调用设备工具。'));
  for (const { name, state } of calls) {
    check(piOperations.has(name) && operationStates.has(state));
    const badge = pill(piOperations.get(name) + ' · ' + operationStates.get(state),
      state === 'done' ? 'st-good' : ['error', 'unknown'].includes(state) ? 'st-danger' : '');
    badge.title = name;
    list.append(badge);
  }
  return list;
}
function message(role, text, calls) {
  const user = role === 'user';
  return el('article', `st-message ${user ? 'st-user' : ''}`,
    bar(title(user ? '你' : 'Pi'), copyButton(text)), !user && receipts(calls), user ? el('div', 'st-plain', text) : markdown(text));
}
function sessionID(s) { return s.session_id || s.id; }
function arrayField(result, key) {
  const value = Array.isArray(result) ? result : result[key];
  if (value === null) return [];
  check(Array.isArray(value));
  return value;
}
async function conversations(v) {
  const { api, page, send, act, run } = v;
  const catalog = await send('pi.profiles');
  const profiles = arrayField(catalog, 'profiles');
  const tools = catalog.device_tools?.filter(name => piOperations.has(name)) || [];
  const validMode = item => ['ask', 'full'].includes(item?.device_mode) && /^[0-9a-f]{32}$/.test(item.mode_revision);
  const persistent = validMode(catalog);
  let savedMode = persistent ? catalog.device_mode : tools.length ? 'ask' : '';
  let revision = catalog.mode_revision, uncertain = false;
  const modes = [['ask', '逐次确认执行']];
  if (persistent) modes.push(['full', '完整访问']);
  const mode = select('device_mode', modes, savedMode);
  mode.autocomplete = 'off';
  const scope = note('');
  const permissions = savedMode ? bar(field('执行模式', mode), scope) : note(catalog.device_tools ?
    '设备工具已关闭，可在设备权限中查看。' : '升级此设备的 Agent 后可使用设备工具。');
  permissions.classList.add('st-permissions');
  const files = catalog.device_files ? '设备授权目录' : '工作区';
  const modify = tools.some(name => ['fs_write', 'fs_edit', 'fs_mkdir', 'fs_move', 'fs_delete'].includes(name));
  const access = [tools.includes('sys_info') && '系统信息', tools.some(name => name.startsWith('fs_')) &&
    (files + (modify ? '可修改文件' : '文件只读')), tools.includes('exec_run') ? '可运行命令' : '命令未授权'].filter(Boolean).join(' · ');
  function describeMode() {
    mode.value = savedMode;
    mode.disabled = !persistent || (!tools.length && savedMode !== 'full');
    permissions.classList.toggle('st-full-access', savedMode === 'full');
    scope.textContent = tools.length ? access + '。' +
      (savedMode === 'full' ? '这台设备的所有对话将自动执行，直到手动切回。' : '每次操作由你确认。') +
      '工具结果将发送给当前模型。' + (persistent ? '' : '升级 Agent 可开启完整访问。') :
      '设备工具已关闭，请检查设备权限。' + (savedMode === 'full' ? '恢复授权后将自动执行。' : '');
  }
  function requireModeRefresh() {
    uncertain = mode.disabled = true;
    mode.selectedIndex = -1;
    scope.textContent = '请刷新页面核对执行模式后再发送。';
    update();
  }
  mode.onchange = () => {
    const next = mode.value;
    mode.value = savedMode;
    if (!persistent || uncertain || next === savedMode || (next === 'full' && !tools.length)) return;
    run(async () => {
      if (next === 'full' && !await confirmPiAccess(v.local, access, v.signal)) return;
      try {
        const { item } = await v.control('pi_mode', { id: v.local.device_id, request_id: requestID(),
          data: { device_mode: next, mode_revision: revision } });
        check(validMode(item) && item.device_mode === next && item.mode_revision !== revision);
        savedMode = next;
        revision = item.mode_revision;
        describeMode();
      } catch (err) {
        requireModeRefresh();
        throw err;
      }
    }, '正在切换执行模式…');
  };
  describeMode();
  let sessions, hasMore, index = 0;
  const pageSize = 12;
  const profile = select('profile', profiles.map(p => [p.id, p.name]));
  const model = select('model', []);
  const active = () => profiles.find(p => p.id === profile.value);
  const sessionList = stack();
  const search = input('search', '', 'search', '搜索对话');
  search.setAttribute('aria-label', '搜索对话');
  const history = el('div', 'st-history');
  const thread = el('div', 'st-thread');
  const caption = title('新对话');
  const text = input('text', '', 'textarea', '输入消息，Enter 发送，Shift + Enter 换行');
  text.setAttribute('aria-label', '消息');
  const submit = button('发送', () => generate(text.value), 'primary');
  const regenerate = button('重新生成', () => generate(last, true));
  regenerate.title = '仅重新生成文字回复，保留已有设备操作记录';
  const earlier = act('加载更早消息', () => loadHistory(current, before), 'quiet');
  const unavailable = note('该会话的配置或模型当前不可用。选择已下发的模型即可新建对话。');
  const info = note('');
  let current, parent, before, last;
  async function fetchList(next) {
    const query = search.value.trim();
    check(bytes(query) <= 240, '搜索内容最多 240 字节。');
    const offset = next * pageSize;
    const result = await send('pi.sessions', { query, offset, limit: pageSize });
    sessions = arrayField(result, 'sessions');
    index = next;
    hasMore = result.has_more ?? (result.total != null ? offset + sessions.length < result.total : sessions.length === pageSize);
    showList();
  }
  function showList() {
    const results = sessions;
    sessionList.replaceChildren(...results.map(s => {
      const b = act('', () => loadHistory(s), 'st-session');
      b.append(el('strong', '', s.title || '未命名对话'), el('small', '', `${s.model || ''} · ${time(s.updated_at)}`));
      if (current && sessionID(s) === sessionID(current)) b.setAttribute('aria-current', 'true');
      return b;
    }));
    if (!results.length) sessionList.append(note(search.value ? '未找到匹配的对话。' : '设备上暂无对话。'));
    if (index || hasMore) {
      const prev = act('上一页', () => fetchList(index - 1), 'quiet');
      const next = act('下一页', () => fetchList(index + 1), 'quiet');
      prev.disabled = index === 0;
      next.disabled = !hasMore;
      sessionList.append(bar(prev, note(`第 ${index + 1} 页`), next));
    }
  }
  search.onkeydown = e => {
    if (e.key === 'Enter' && !e.isComposing) run(() => fetchList(0));
  };
  const find = act('搜索', () => fetchList(0));
  const rename = act('重命名', async () => {
    const value = prompt('对话名称', current.title)?.trim();
    if (value == null || value === current.title) return;
    check(value && bytes(value) <= 240 && !/[\x00-\x1f]/.test(value), '对话名称应为 1 到 240 字节。');
    await send('pi.rename', { session_id: sessionID(current), title: value });
    caption.textContent = current.title = value;
    showList();
  }, 'quiet');
  const remove = act('删除对话', async () => {
    if (!confirm(`确认从设备删除「${current.title}」及其全部消息？`)) return;
    await send('pi.delete', { session_id: sessionID(current) });
    sessions = sessions.filter(s => sessionID(s) !== sessionID(current));
    start();
  }, 'quiet st-danger');
  const test = act('测试连接', () => testConnection(v, active(), model.value));
  const runtime = stack();
  const inspect = act('检查运行环境', async () => {
    runtime.replaceChildren();
    const data = await send('pi.runtime');
    check(typeof data.ok === 'boolean');
    runtime.replaceChildren(row(pill(data.ok ? '环境就绪' : '需要更新环境', data.ok ? 'st-good' : ''),
      note(`Node.js ${data.node_version || '未检测到'} · 最低版本 ${data.minimum_node} · Pi 组件${data.bundle ? '已安装' : '缺失'}`)));
    if (!data.ok) {
      const link = el('a', '', '下载 Node.js');
      link.href = 'https://nodejs.org/en/download';
      link.target = '_blank';
      link.rel = 'noreferrer noopener';
      runtime.append(data.bundle ? link : note('请先更新设备客户端。'));
    }
  });
  const revoke = act('撤销配置', async () => {
    const item = (await v.list()).find(p => p.id === active().id);
    check(item, '该配置已从中心移除，请核对撤销任务。');
    return revokeProfile(v, item);
  }, 'st-danger');
  function setModels(value) {
    const p = active();
    options(model, (p?.models || []).map(m => [m, modelName(p, m)]), value || p?.default_model);
    if (value && model.value !== value) model.selectedIndex = -1;
  }
  function update() {
    rename.hidden = remove.hidden = !current;
    earlier.hidden = !before;
    const ready = !!active() && !!model.value && (!current || (current.model === model.value && current.profile_id === profile.value));
    unavailable.hidden = ready || !current;
    test.disabled = !ready;
    text.disabled = submit.disabled = !ready || uncertain || (persistent && !tools.length);
    revoke.disabled = !active();
    regenerate.hidden = !current || !ready || !last;
    regenerate.disabled = submit.disabled;
    caption.textContent = current ? current.title || '未命名对话' : '新对话';
    info.textContent = active() ? `${active().base_url || ''} · 版本 ${active().revision}` : '';
    showList();
  }
  function start(origin = null) {
    history.querySelector('details')?.remove();
    parent = origin;
    current = before = last = null;
    text.value = '';
    if (!active() && profiles.length) profile.selectedIndex = 0;
    if (!model.value || !active()?.models.includes(model.value)) setModels();
    thread.replaceChildren(parent ? empty('关联新对话', `关联「${parent.title}」，只向新模型发送新消息。`) : profiles.length ? empty('开始对话', '由设备直接请求模型服务，历史记录保存在设备上。') :
      empty('先下发模型配置', '在模型中心创建配置，或选择现有配置下发到本设备。'));
    update();
  }
  function change(event) {
    if (event.target === profile) setModels();
    const origin = current || parent;
    if (origin && origin.model === model.value && origin.profile_id === profile.value) return run(() => loadHistory(origin));
    start(origin);
  }
  profile.onchange = model.onchange = change;
  async function loadHistory(s, cursor) {
    const input = { session_id: sessionID(s), limit: 32 };
    if (cursor) input.before = cursor;
    const data = await send('pi.history', input);
    const messages = arrayField(data, 'messages');
    const rows = messages.map(m => { check(typeof m.text === 'string'); return message(m.role, m.text, m.calls); });
    const oldHeight = history.scrollHeight;
    if (!cursor) {
      history.querySelector('details')?.remove();
      current = s;
      parent = null;
      profile.value = s.profile_id;
      setModels(s.model);
      text.value = '';
      last = messages.findLast(m => m.role === 'user')?.text;
      thread.replaceChildren(...rows);
    } else thread.prepend(...rows);
    before = data.next_before;
    update();
    history.scrollTop = cursor ? history.scrollTop + history.scrollHeight - oldHeight : history.scrollHeight;
  }
  function generate(value, retry = false) {
    run(async () => {
      check(value?.trim() && bytes(value) <= 16384 && !value.includes('\0'), '请输入消息，最多 16384 字节。');
      check(!submit.disabled, '请先选择有效的配置和模型。');
      const input = { profile_id: profile.value, model: model.value, text: value };
      if (retry) Object.assign(input, { regenerate: true, text: '' });
      else if (savedMode && tools.length) {
        Object.assign(input, { device_mode: savedMode, profile_revision: active().revision });
        if (savedMode === 'full') input.mode_revision = revision;
      }
      if (current || parent) input.session_id = sessionID(current || parent);
      if (!current) thread.replaceChildren();
      history.querySelector('details')?.remove();
      const draft = text.value;
      text.disabled = submit.disabled = true;
      const partial = el('div', 'st-plain', '正在等待设备回复…');
      const activity = el('div');
      activity.setAttribute('role', 'status');
      const response = el('article', 'st-message', title('Pi'), activity, partial);
      const calls = [];
      const question = !retry && message('user', value);
      if (question) thread.append(question);
      thread.append(response);
      history.scrollTop = history.scrollHeight;
      text.value = '';
      let output = '', result;
      try {
        result = await v.chat(input, chunk => {
          const follow = history.scrollHeight - history.clientHeight - history.scrollTop < 80;
          if (!output) partial.replaceChildren();
          partial.append(chunk);
          output += chunk;
          if (follow) history.scrollTop = history.scrollHeight;
        }, ({ name, state }) => {
          check(tools.includes(name) && operationStates.has(state));
          const last = calls.at(-1);
          if (last?.name === name && ['approval', 'running'].includes(last.state)) last.state = state;
          else calls.push({ name, state });
          activity.replaceChildren(receipts(calls));
          history.scrollTop = history.scrollHeight;
        });
        const id = result.session_id || result.session?.id;
        check(id && (!input.session_id || id === input.session_id || result.session?.parent_id === input.session_id), '请刷新会话查看设备保存的回复。');
        const answer = result.text || result.reply || output;
        check(typeof answer === 'string' && answer);
        if (retry && response.previousElementSibling?.matches('.st-message:not(.st-user)')) response.previousElementSibling.remove();
        if (current && sessionID(current) !== id) {
          thread.replaceChildren(message('user', value), response);
          before = null;
        }
        parent = null;
        last = value;
        if (retry) text.value = draft;
        response.replaceWith(message('assistant', answer, result.calls || (input.device_mode ? calls : null)));
        if (result.receipt_error) v.report(new Hint('回复已保存，设备操作记录暂时无法保存或读取。请核对设备实际状态。'));
        history.scrollTop = history.scrollHeight;
        current = result.session || { id, profile_id: input.profile_id, model: input.model, updated_at: Date.now(),
          title: result.session?.title || current?.title || value.slice(0, 60) };
        const refresh = index > 0 || search.value;
        hasMore ||= sessions.length >= pageSize && !sessions.some(s => sessionID(s) === id);
        sessions = [current, ...sessions.filter(s => sessionID(s) !== id)].slice(0, pageSize);
        index = 0;
        search.value = '';
        if (refresh) await fetchList(0).catch(v.report);
      } catch (error) {
        if (question) question.remove();
        if (error?.code === 'pi_mode_changed') requireModeRefresh();
        response.remove();
        text.value = retry ? draft : value;
        if (calls.length) {
          for (const call of calls) if (['running', 'approval'].includes(call.state)) call.state = 'unknown';
          const interrupted = el('details', 'st-import', el('summary', '', '任务中断，请先核对设备操作再重试'), receipts(calls));
          interrupted.open = true;
          history.append(interrupted);
          history.scrollTop = history.scrollHeight;
        } else if (output) {
          const interrupted = el('details', 'st-import', el('summary', '', '查看中断前的回复'), el('div', 'st-plain', output));
          history.querySelector('details')?.remove();
          history.append(interrupted);
        }
        throw error;
      } finally { update(); }
    }, 'Pi 正在生成回复…');
  }
  text.onkeydown = event => {
    if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
      event.preventDefault();
      generate(text.value);
    }
  };
  history.append(earlier, thread);
  await fetchList(0);
  const sidebar = panel(act('新建对话', start, 'primary'), el('div', 'st-search', search, find), sessionList);
  const body = panel(grid(field('配置', profile), field('模型', model)),
    bar(info, row(inspect, test, revoke, act('下发配置', () => deploy(v)))), runtime,
    bar(caption, row(rename, remove)), unavailable, history,
    permissions, el('div', 'st-compose', text, row(regenerate, submit)));
  page.replaceChildren(el('div', 'st-chat', sidebar, body));
  start();
}

const credentials = {
  github: { pat: '个人访问令牌', registration_token: '注册令牌', app_token: 'GitHub App 令牌' },
  gitlab: { runner_token: '运行器认证令牌', api_token: 'API 令牌' },
  gitea: { registration_token: '注册令牌', api_token: 'API 令牌' },
  forgejo: { registration_token: '注册令牌', runner_secret: '预生成 UUID 与共享密钥' },
};
const scopes = {
  github: { repo: '仓库', org: '组织', enterprise: '企业' },
  gitlab: { project: '项目', group: '群组', instance: '实例' },
  gitea: { repo: '仓库', org: '组织', instance: '实例' },
  forgejo: { repo: '仓库', user: '用户', org: '组织', instance: '实例' },
};
function bindingSettings() {
  const scope = select('scope', []);
  const target = input('target');
  const targetField = field('目标', target);
  const count = select('concurrency', Array.from({ length: 8 }, (_, i) => [String(i + 1), String(i + 1)]));
  const countField = field('并发数量', count);
  const auto = toggle('开机启动', true);
  const awake = toggle('忙碌时防休眠', true);
  const advanced = grid(countField, row(auto.label, awake.label));
  const manual = disclosure('手动指定目标', grid(field('绑定类型', scope), targetField));
  const chosen = note('');
  let source;
  function change() {
    targetField.hidden = scope.value === 'instance';
    if (targetField.hidden) target.value = '';
    target.placeholder = { repo: 'owner/repo', org: '组织名', project: '项目 ID', group: '群组 ID', user: '用户名', enterprise: '企业名' }[scope.value] || '';
    const value = target.value.trim();
    chosen.hidden = manual.hidden || (!value && !targetField.hidden);
    chosen.textContent = `${scopes[source.provider][scope.value]} · ${value || source.base_url}`;
  }
  scope.onchange = () => { target.value = ''; change(); };
  target.oninput = change;
  const canRead = () => !manual.hidden && canProbe(source);
  function populate(s) {
    source = s;
    manual.hidden = !!(s.scope || s.repo);
    manual.open = !manual.hidden;
    countField.hidden = count.disabled = singleRunner(s);
    if (count.disabled) count.value = '1';
    target.value = s.target || s.repo || '';
    options(scope, Object.entries(scopes[s.provider]), s.scope || (s.repo ? 'repo' : ''));
    change();
  }
  function read() {
    const value = target.value.trim();
    check(manual.hidden || value || scope.value === 'instance', '请选择授权目标或手动指定目标。', target);
    validateTarget(scope.value, value, target);
    check(Number.isInteger(+count.value) && +count.value >= 1 && +count.value <= 8, '并发数量应为 1 至 8 的整数。', count);
    return { scope: scope.value, target: value, concurrency: +count.value, autostart: auto.box.checked, keep_awake: awake.box.checked };
  }
  function choose(t) {
    validateTarget(t.scope, t.target);
    scope.value = t.scope;
    target.value = t.target;
    manual.open = false;
    change();
  }
  return { node: stack(chosen, manual), advanced, populate, read, choose, canRead };
}
const states = new Map(Object.entries({
  starting: '启动中', busy: '忙碌', running: '运行中', active: '运行中', online: '在线', idle: '空闲', offline: '离线', paused: '已暂停',
  draining: '排空中', stopped: '已停止', registered: '已注册', installed: '已安装', failed: '失败', error: '异常',
  succeeded: '已完成', success: '成功', completed: '已完成', cancelled: '已取消', queued: '排队中', external: '外部运行器', unknown: '结果未知',
}));
function stateBadge(state) {
  return pill(states.get(state) || '待确认', ['idle', 'online', 'success', 'succeeded'].includes(state) ? 'st-good' : '');
}
function jobRow(job) {
  const link = job.log_url || job.url;
  let logs;
  if (link && validURL(link, false)) {
    logs = el('a', '', '厂商日志');
    logs.href = link;
    logs.rel = 'noreferrer noopener';
    logs.target = '_blank';
  }
  return stack(bar(title(job.name || job.id), stateBadge(job.status || job.state)),
    note([job.source_name || vendorName(job.provider) || job.source_id, job.target || job.repo, job.runner_name || job.runner_id].filter(Boolean).join(' · ')),
    row(note(time(job.started_at || job.created_at)), job.duration_ms != null ? note(`${job.duration_ms / 1000} 秒`) : null, logs));
}
async function batchTakeover(v, entries) {
  const { act, api, page, local } = v;
  const sources = await v.list();
  page.dataset.editor = 'true';
  const fields = entries.map(r => {
    const available = takeoverSources(sources, r);
    const preferred = preferredSource(available, r, v.rejected);
    const { box, label } = toggle(r.name || short(r.id), !!preferred);
    const choice = select('source-' + r.id, [['', '选择 GitHub 来源'], ...available.map(s =>
      [s.id, `${s.name} · 版本 ${s.revision} · ${short(s.id)}`])], preferred?.id);
    const selected = () => available.find(s => s.id === choice.value);
    choice.disabled = !available.length;
    box.disabled = !selected();
    choice.onchange = () => {
      box.checked = !!selected();
      box.disabled = !box.checked;
    };
    return { r, box, selected, node: grid(stack(label, note([r.target || r.repo, r.account].filter(Boolean).join(' · '))),
      available.length ? field('运行器来源', choice) : note('请先添加匹配此仓库的 GitHub 来源。')) };
  });
  const form = panel(bar(title('批量接管 · ' + deviceName(local)), act('返回设备', v.home)),
    note('已勾选有推荐来源的停止实例。请核对仓库和来源。预检时，设备会逐项使用所选来源读取 GitHub 注册和作业状态。'),
    ...fields.map(f => f.node));
  const preview = act('批量预检', async () => {
    const selected = fields.filter(f => f.box.checked).map(f => ({ r: f.r, source: f.selected() }));
    check(selected.length, '请勾选至少一个实例。');
    const ready = [], rows = [], progress = note('');
    form.append(progress);
    for (const { r, source: s } of selected) {
      v.signal.throwIfAborted();
      progress.textContent = `正在预检 ${rows.length + 1} / ${selected.length}`;
      let state;
      try {
        ready.push(await previewTakeover(v, r, s, true));
        state = pill('可接管', 'st-good');
      } catch (error) {
        if (v.signal.aborted || error.status === 401) throw error;
        state = note(ciFailure(error.code, 'ci.takeover') || failure(error));
      }
      rows.push(stack(title(r.name || short(r.id)), note([r.target || r.repo, r.account, s.name, short(s.id)].filter(Boolean).join(' · ')), state));
    }
    progress.remove();
    const confirm = act('确认批量接管', async () => {
      if (confirm.disabled) return;
      confirm.disabled = true;
      const summary = note('正在提交…'), receipts = stack();
      page.replaceChildren(panel(title('批量接管 · ' + deviceName(local)), summary, receipts));
      let submitted = 0;
      for (const plan of ready) {
        v.signal.throwIfAborted();
        const label = plan.runner.name || short(plan.runner.id);
        try {
          const result = await submitTakeover(v, plan);
          const task = result.items?.[0];
          if (!task?.id || task.binding !== plan.input.id || task.device_id !== plan.device_id || task.action !== 'ci.takeover') {
            throw { code: 'result_unknown' };
          }
          submitted++;
          receipts.append(bar(note(label), button('查看任务', () => api.open('tasks', task.id))));
        } catch (error) {
          if (v.signal.aborted || error.status === 401) throw error;
          const uncertain = !(error instanceof Hint) && (!error.status || error.status >= 500 || error.status === 408 ||
            ['request_running', 'result_unknown'].includes(error.code));
          receipts.append(note(label + ' · ' + (uncertain ? '结果待核对，请在下发任务中查看。' : failure(error))));
          if (uncertain) break;
        }
      }
      summary.textContent = `已收到 ${submitted} / ${ready.length} 个任务回执。请在下发任务中核对执行结果。`;
      receipts.append(row(act('返回设备', v.home), button('下发任务', () => api.open('tasks'))));
    }, 'primary');
    confirm.disabled = !ready.length;
    page.replaceChildren(panel(title(`预检通过 ${ready.length} / ${rows.length} · ${deviceName(local)}`),
      note('仅提交通过预检的实例。设备将依次接管，保留原注册、标签和工作目录。GitHub 作业将使用本机账户权限。'),
      ...rows, row(act('返回修改', () => page.replaceChildren(form)), confirm)));
  }, 'primary');
  form.append(row(preview));
  page.replaceChildren(form);
}

async function runners(v, requested) {
  const { act, send, api, page, home } = v;
  const data = await send('ci.list');
  const all = data.runners || data.bindings || [];
  const managed = all.filter(r => r.managed !== false);
  const managedIDs = new Set(managed.map(r => r.id));
  const external = stack(), jobs = stack();
  let resume;
  async function showExternal(list) {
    list = list.filter(r => !managedIDs.has(r.id));
    const pending = new Map();
    const history = new Map();
    if (!list.length) return external.replaceChildren(note('暂无已发现的外部实例。'));
    try {
      const tasks = arrayField(await v.control('tasks'), 'items');
      for (const task of tasks) {
        if (task.action !== 'ci.takeover' || task.device_id !== v.local.device_id || !task.binding) continue;
        if (!history.has(task.binding)) history.set(task.binding, []);
        history.get(task.binding).push(task);
        if (['queued', 'running', 'unknown'].includes(task.state) || task.error === 'result_unknown') pending.set(task.binding, task);
      }
    } catch (error) {
      if (v.signal.aborted || error.status === 401) throw error;
      external.replaceChildren(note('暂时无法核对已有接管任务，请重新发现运行器。'), ...list.map(r => card(r, { unchecked: true })));
      return;
    }
    external.replaceChildren(...list.map(r => card(r, { pending: pending.get(r.id), history: history.get(r.id) || [] })));
    if (supportsTakeoverCheck(v.local)) {
      const eligible = list.filter(r => r.id && !pending.has(r.id) && !takeoverStatus(r).blocked &&
        ['classic_ready', 'stopped'].includes(r.takeover_state) && r.provider === 'github');
      const entries = Array.from(new Map(eligible.map(r => [r.id, { ...r, history: history.get(r.id) || [] }])).values());
      if (entries.length > 1) external.prepend(row(act('批量接管', () => batchTakeover(v, entries)), note(`可预检 ${entries.length} 个实例`)));
    }
  }
  function showJobs(list) {
    jobs.replaceChildren(...list.map(jobRow));
    if (!list.length) jobs.append(note('设备暂无作业记录。'));
  }
  function card(r, discovery) {
    const busy = ['busy', 'draining'].includes(r.status) || r.busy;
    const status = discovery && takeoverStatus(r);
    const actions = row();
    if (discovery) {
      const { pending, unchecked } = discovery;
      const start = () => deploy(v, null, { ...r, history: discovery.history });
      const takeover = act('接管', start, 'primary');
      takeover.disabled = !!(status.blocked || pending || unchecked || !r.id);
      if (!takeover.disabled && requested?.binding === r.id) resume = start;
      actions.append(takeover);
      if (pending) actions.append(stateBadge(pending.state), button('查看接管任务', () => api.open('tasks', pending.id)));
    } else {
      function action(key, label) {
        const b = act(label, async () => {
          let impact = '';
          if (key === 'unbind') {
            impact = r.adopted ? '停止 SaaS 管理并保留原注册目录。原启动项需手动恢复。'
              : '将停止运行器并删除本机托管目录及其工作文件。';
            impact += r.provider === 'gitlab'
              ? '只注销本机的 Runner Manager，其他设备仍可使用共享 Runner。'
              : '厂商侧的注册记录会保留，可在厂商后台单独移除。';
          }
          if (!confirm(`确认${label}「${r.name}」？${impact}`)) return;
          await send(`ci.${key}`, { id: r.id });
          api.toast(`已提交${label}操作`);
          return home();
        }, key === 'unbind' ? 'st-danger' : '');
        b.disabled = !!busy && key !== 'drain';
        actions.append(b);
      }
      if (['paused', 'failed', 'stopped'].includes(r.status)) action('resume', '恢复');
      else action('pause', '暂停');
      if (r.status !== 'draining') action('drain', '排空');
      action('restart', '重启');
      action('repair', '修复');
      if (!r.adopted) action('upgrade', '升级');
      action('unbind', '解绑');
    }
    const target = r.target || r.repo || r.source?.repo;
    return panel(bar(title(r.name || r.id), discovery ? pill(status.label) : stateBadge(r.status)),
      note([vendorName(r.provider), r.base_url, scopes[r.provider]?.[r.scope], target, r.source?.name || r.source_id].filter(Boolean).join(' · ')),
      note([r.mode === 'isolated' ? '隔离环境' : '本机环境', r.account, r.adopted && '已接管', r.concurrency && `并发 ${r.concurrency}`,
        r.autostart && '开机启动', r.keep_awake && '忙碌时防休眠', (discovery || r.adopted) && r.name && r.id && `绑定 ${short(r.id)}`].filter(Boolean).join(' · ')),
      r.labels?.length ? row(...r.labels.map(l => pill(l))) : null,
      discovery ? note(status.hint) : busy ? note('请等待当前作业完成后再变更实例。') : null,
      discovery?.pending ? note(ciFailure('ci_takeover_pending')) : null, actions);
  }
  const scan = act('发现运行器', async () => {
    external.replaceChildren();
    await showExternal((await send('ci.discover')).external || []);
  });
  const refreshJobs = act('读取作业', async () => showJobs((await send('ci.jobs')).jobs || []));
  const discovered = data.external || [];
  await showExternal([...discovered, ...all.filter(r => r.managed === false && !discovered.some(e => e.id === r.id))]);
  showJobs(data.jobs || []);
  page.replaceChildren(bar(title(`托管实例 · ${managed.length}`), act('添加运行器', () => deploy(v), 'primary')),
    managed.length ? el('div', 'st-cards', ...managed.map(r => card(r))) :
      panel(empty('此设备暂无 SaaS 托管实例', '选择已保存的来源添加实例，或发现设备上已有的运行器。')),
    panel(bar(title('外部运行器'), scan), external), panel(bar(title('作业记录'), refreshJobs), jobs));
  if (requested?.binding) {
    if (requested.ref) v.rejected.add(`${requested.binding}:${requested.ref}`);
    if (resume) return resume();
    external.prepend(note(`绑定 ${short(requested.binding)} 暂不可接管，请核对实例状态或重新发现运行器。`));
  }
}

function piSettings(item, models, protocol) {
  const aliases = input('model_names', Object.entries(item?.model_names || {}).map(([id, label]) => `${id}=${label}`).join('\n'),
    'textarea', '模型 ID=显示名称');
  const limits = {
    temperature: ['温度', 2, [0, 0.2, 0.5, 0.7, 1]],
    max_tokens: ['最大输出 Token', 32768, [1024, 2048, 4096, 8192, 16384, 32768]],
    context_window: ['上下文长度', 2097152, [8192, 32768, 65536, 131072, 262144, 1048576]],
    timeout_seconds: ['超时秒数', 75, [15, 30, 45, 60, 75]],
  };
  const controls = Object.entries(limits).map(([key, [label, max, values]]) => {
    const node = input(key, item?.[key] ?? '', 'number', `最高 ${max}`);
    node.min = '0'; node.max = String(max);
    if (key === 'temperature') node.step = 'any';
    const wrapper = presetInput(node, label, values, '服务默认');
    wrapper.className = 'st-field st-preset';
    return { key, label, node, wrapper };
  });
  const counts = Array.from({ length: 8 }, (_, i) => [String(i + 1), String(i + 1)]);
  const parallel = select('concurrency', [[item?.concurrency === 0 ? '0' : '', '服务默认'], ...counts], String(item?.concurrency));
  const reasoning = select('reasoning', { '': '服务默认', off: '关闭', minimal: '最低', low: '低', medium: '中', high: '高', xhigh: '最高' }, item?.reasoning);
  const stream = select('stream', { '': '服务默认', true: '开启', false: '关闭' }, String(item?.stream));
  const node = el('details', 'st-import', el('summary', '', '显示名称、推理参数与请求策略'), stack(
    field('显示名称', aliases, '每行填写一组模型 ID 和显示名称，用等号分隔。'),
    grid(...controls.map(c => c.wrapper), field('并发限制', parallel), field('推理强度', reasoning), field('流式输出', stream))));
  function read(data) {
    const names = [];
    for (const line of aliases.value.split('\n').filter(s => s.trim())) {
      const i = line.indexOf('='), id = line.slice(0, i).trim(), label = line.slice(i + 1).trim();
      check(i > 0 && words(models.value).includes(id) && label && bytes(label) <= 240, '请核对模型 ID 和对应的显示名称。', aliases);
      names.push([id, label]);
    }
    if (names.length) data.model_names = Object.fromEntries(names);
    for (const { key, label, node } of controls) {
      check(node.validity.valid && !(key === 'temperature' && +node.value > 1 && protocol.value === 'anthropic-messages'), `请核对${label}的取值范围。`, node);
      if (node.value) data[key] = +node.value;
    }
    check(!data.context_window || data.context_window > (data.max_tokens || 2048) + 128, '上下文长度需比最大输出多 128 个 Token 以上。',
      controls.find(c => c.key === 'context_window').node);
    if (parallel.value) data.concurrency = +parallel.value;
    if (reasoning.value) data.reasoning = reasoning.value;
    if (stream.value) data.stream = stream.value === 'true';
  }
  return { node, read, aliases };
}

function revokeProfile(v, item) {
  v.page.dataset.editor = 'true';
  const picker = devicePicker(v.api.devices(), v.local);
  let request_id = requestID();
  picker.node.addEventListener('change', () => { request_id = requestID(); });
  const submit = v.act('确认撤销', async () => {
    const devices = picker.selected();
    check(devices.length && devices.length <= 256, '请选择 1 至 256 台设备。');
    if (!confirm(`从 ${devices.map(deviceName).join('、')} 撤销「${item.name}」？`)) return;
    await v.control('revoke', { ...version(item), request_id, devices: devices.map(d => d.device_id) });
    v.api.open('tasks');
  }, 'st-danger');
  v.page.replaceChildren(panel(title('撤销设备授权'), describe(item, true), picker.node,
    note('离线设备上线后执行撤销。如需彻底终止访问，请同时在供应商处轮换或吊销密钥。'), row(v.act('返回', v.home), submit)));
}
function discovery(v, item, models, update, aliases) {
  const device = select('device', v.api.devices().filter(d => d.online).map(d => [d.device_id, deviceName(d)]));
  const results = stack();
  const discover = v.act('获取模型', async () => {
    check(device.value, '请选择在线设备。');
    const result = await v.send('pi.discover', { profile_id: item.id }, device.value);
    const found = arrayField(result, 'models').filter(m => validateModel(m, item.protocol));
    const choices = found.map(m => ({ m, ...toggle(modelName(result, m), words(models.value).includes(m)) }));
    const add = v.act('添加所选模型', () => {
      const all = [...new Set([...words(models.value), ...choices.filter(c => c.box.checked).map(c => c.m)])];
      check(all.length <= 32, '每个配置最多 32 个模型。');
      const named = new Set(aliases.value.split('\n').map(line => line.split('=')[0].trim()));
      const extra = choices.filter(c => c.box.checked && !named.has(c.m) && Object.hasOwn(result.model_names || {}, c.m))
        .map(c => `${c.m}=${result.model_names[c.m]}`);
      aliases.value = [aliases.value, ...extra].filter(Boolean).join('\n');
      models.value = all.join('\n');
      update();
      results.replaceChildren();
    });
    results.replaceChildren();
    if (result.truncated) results.append(note('仅显示部分模型，其他模型可以手动添加。'));
    results.append(found.length ? stack(el('div', 'st-pick', ...choices.map(c => c.label)), row(add)) : note('此设备未返回可用模型。'));
  });
  return el('details', 'st-import', el('summary', '', '从已下发的配置获取模型'), stack(field('在线设备', device), row(discover), results));
}

window.xmeshStudio.mount('pi', mount);
window.xmeshStudio.mount('ci', mount);
