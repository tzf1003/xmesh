import { bytes } from './charts.js';
import { reportLine } from './device.js';
import { clearBinding, prepareBinding } from './bind.js';
import { setupLaunch } from './launch.js';
import { canManage, setupControl, requestID, showCIAlerts } from './control.js';
import { setupUpdates } from './updates.js';
import { setupAgent } from './agent.js';
import { setupDashboard } from './dashboard.js';

const $ = id => document.getElementById(id);
const clock = new Intl.DateTimeFormat('zh-CN', { timeStyle: 'medium', hour12: false });
const timestamp = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short', hour12: false });
const count = new Intl.NumberFormat('zh-CN');
let signup = false;
let account;
let selectedID;
let knownDevices = new Set();
let pairingPoll;
let toastTimer;
let passwordTimer;

// Do not echo untrusted error bodies (which can contain request data or URLs).
const messages = new Map(Object.entries({
  invalid_connect_code: '配对码无效、已使用或已过期，请核对设备上显示的配对码。',
  invalid_credentials: '邮箱或密码不正确，请重新输入。',
  invalid_email_or_password: '请检查邮箱格式，密码至少需要 8 个字符。',
  invalid_signup_code: '请填写有效的注册码。',
  email_in_use: '该邮箱已注册，请直接登录。',
  rate_limited: '请求过于频繁，请稍后重试。',
  invalid_origin: '请求来源校验失败，请使用控制台的 HTTPS 地址。',
  tenant_unavailable: '当前工作区暂时不可用，请稍后重试。',
  storage_unavailable: '数据服务暂时不可用，请稍后重试。',
  device_limit: '已达到设备上限，请先撤销闲置设备或升级套餐。',
  pending_link_limit: '待使用的绑定链接过多，请等待旧链接到期。',
  unknown_device: '设备已移除，请关闭窗口并刷新状态。',
  trust_unavailable: '设备权限同步失败，请刷新状态并联系管理员。',
  billing_unavailable: '计费服务暂时不可用，请稍后重试。',
  billing_failed: '无法创建计费会话，请稍后重试。',
  billing_disabled: '管理员尚未启用在线计费。',
}));

class APIError extends Error {
  constructor(message, status, code) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

function message(error) {
  return error instanceof APIError ? error.message : '处理响应时出错，请刷新后重试。';
}

async function api(path, body, { signal, timeoutMs = 12000 } = {}) {
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (signal?.aborted) abort();
  else signal?.addEventListener('abort', abort, { once: true });
  const timeout = setTimeout(abort, timeoutMs);
  try {
    const init = {
      signal: controller.signal, mode: 'same-origin', credentials: 'same-origin',
      redirect: 'error', cache: 'no-store', headers: { Accept: 'application/json' },
    };
    if (body !== undefined) {
      init.method = 'POST';
      init.headers['Content-Type'] = 'application/json';
      // Preserve the Origin required by the server's POST check.
      init.referrerPolicy = 'strict-origin';
      init.body = JSON.stringify(body);
    }
    const response = await fetch(`/v1/${path}`, init);
    const raw = await response.text();
    let data;
    try {
      if (raw) data = JSON.parse(raw);
    } catch {
      // Report the HTTP status even if a proxy returned a non-JSON error page.
    }
    const completed = path === 'agent/result' && data?.state === 'complete';
    const management = path === 'agent' || path === 'agent/result';
    if (!response.ok || (data?.error && !completed) || (management && response.status !== 200)) {
      const fallback = response.status >= 500 ? 'API 服务暂时不可用' : '请求失败';
      throw new APIError(messages.get(data?.error) || `${fallback}（HTTP ${response.status}），请稍后重试。`, response.status, data?.error);
    }
    if (!raw && (path === 'logout' || path === 'revoke')) return;
    if (!data || typeof data !== 'object' || Array.isArray(data)) throw new APIError('API 返回的内容无效，请检查服务状态。');
    return data;
  } catch (error) {
    if (error instanceof APIError) throw error;
    throw new APIError(controller.signal.aborted ? 'API 响应超时，请检查网络后重试。' : '无法连接 API，请检查网络或服务状态。');
  } finally {
    clearTimeout(timeout);
    signal?.removeEventListener('abort', abort);
  }
}

function notice(id, text = '') {
  $(id).textContent = text;
  $(id).hidden = !text;
}

function toast(text, type) {
  $('toast').classList.toggle('failure', type === 'error');
  clearTimeout(toastTimer);
  notice('toast', text);
  toastTimer = setTimeout(() => notice('toast'), 3000);
}

function show(page) {
  for (const id of ['startup', 'auth', 'console']) $(id).hidden = id !== page;
}

function passwordVisible(visible) {
  clearTimeout(passwordTimer);
  if (visible) passwordTimer = setTimeout(() => passwordVisible(false), 10000);
  $('password').type = visible ? 'text' : 'password';
  $('toggle-password').setAttribute('aria-label', visible ? '隐藏密码' : '显示密码');
  $('toggle-password').querySelector('use').setAttribute('href', `/portal/icons.svg#${visible ? 'hidden' : 'eye'}`);
}

function setSignup(enabled) {
  signup = enabled;
  $('auth-title').textContent = signup ? '创建账号' : '登录控制台';
  $('switch-hint').textContent = signup ? '已有账号？' : '还没有账号？';
  $('switch').textContent = signup ? '直接登录' : '注册账号';
  $('signin').querySelector('span').textContent = signup ? '注册并登录' : '登录';
  $('password').autocomplete = signup ? 'new-password' : 'current-password';
  $('password').placeholder = signup ? '至少 8 个字符' : '请输入密码';
  $('code-field').hidden = !signup;
  $('code-field').open = false;
  $('signup-code').disabled = !signup;
  $('signup-code').value = $('password').value = '';
  passwordVisible(false);
  notice('auth-error');
}

function resetOverview({ keepData = false } = {}) {
  clearTimeout(pairingPoll);
  updates.reset();
  control.reset();
  dashboard.reset();
  for (const button of $('devices').querySelectorAll('.manage, [data-work]')) button.disabled = true;
  $('binding').close();
  $('connect').close();
  clearBinding();
  for (const id of ['add', 'first-device', 'first-launch', 'quick-launch', 'renew', 'launch', 'connector-open', 'approve-code', 'checkout', 'portal']) $(id).disabled = true;
  if (keepData) return;
  selectedID = null;
  $('device-search').value = $('device-status').value = '';
  displayedDevices = [];
  document.title = 'xmesh · 云控制台';
  knownDevices.clear();
  $('revoke').close();
  $('oauth').close();
  $('devices').replaceChildren();
  $('overview').hidden = $('quickstart').hidden = true;
  renderCIAlerts(0);
  for (const id of ['device-stats', 'plan', 'period', 'device-count', 'request-count', 'rx', 'tx']) $(id).textContent = '';
  for (const bar of document.querySelectorAll('progress')) bar.removeAttribute('value');
  for (const id of ['mcp-url', 'updated', 'revoke-name', 'revoke-id', 'toast', 'console-error', 'billing-error']) notice(id);
}

function signOut(reason) {
  account = null;
  agent.clearRequests();
  resetOverview();
  notice('account-email');
  notice('avatar');
  $('credentials').reset();
  setSignup(false);
  notice('auth-error', reason);
  $('auth-host').textContent = location.host;
  show('auth');
}

// Serialize mutations and refreshes so that a late overview cannot overwrite
// a successful revocation or the next account's state.
let busy = false;
async function perform(button, errorTarget, operation) {
  if (busy || button.disabled) return;
  busy = true;
  notice(errorTarget);
  button.setAttribute('aria-busy', 'true');
  button.disabled = true;
  try {
    await operation();
  } catch (error) {
    if (account && error.status === 401) signOut('登录已过期，请重新登录。');
    else notice(errorTarget, message(error));
  } finally {
    button.disabled = false;
    button.removeAttribute('aria-busy');
    busy = false;
  }
}

function text(value) {
  return typeof value === 'string' && value.trim() !== '';
}

function requireAccount(data) {
  if (!text(data.email) || !text(data.tenant_id)) throw new APIError('API 未返回有效账号信息，请重试。');
}

async function signedIn(data) {
  requireAccount(data);
  account = { email: data.email, tenant_id: data.tenant_id };
  $('credentials').reset();
  passwordVisible(false);
  notice('account-email', data.email);
  notice('avatar', Array.from(data.email)[0].toUpperCase());
  show('console');
  await refresh();
}

async function start() {
  show('startup');
  $('retry').hidden = true;
  if (location.protocol !== 'https:') {
    notice('startup-message', '请使用 HTTPS 地址访问 xmesh 控制台。');
    return;
  }
  notice('startup-message', '正在连接控制台…');
  busy = true;
  try {
    await signedIn(await api('me'));
  } catch (error) {
    if (error.status === 401) signOut();
    else {
      notice('startup-message', message(error));
      $('retry').hidden = false;
    }
  } finally {
    busy = false;
  }
}

$('retry').addEventListener('click', start);
$('switch').addEventListener('click', () => { if (!busy) setSignup(!signup); });
$('toggle-password').addEventListener('click', () => passwordVisible($('password').type === 'password'));
$('credentials').addEventListener('submit', event => {
  event.preventDefault();
  perform($('signin'), 'auth-error', async () => {
    const body = { email: $('email').value.trim(), password: $('password').value };
    if (signup && $('signup-code').value) body.signup_code = $('signup-code').value;
    passwordVisible(false);
    try {
      await signedIn(await api(signup ? 'signup' : 'login', body));
    } catch (error) {
      if (signup && error.code === 'invalid_signup_code') {
        $('code-field').open = true;
        $('signup-code').focus();
      }
      throw error;
    }
  });
});
$('logout').addEventListener('click', event => perform(event.currentTarget, 'console-error', async () => {
  if (!control.canLeave()) return;
  await api('logout', {});
  // Conversation pages remember what each device last showed.
  try {
    for (const key of Object.keys(localStorage)) if (key.startsWith('xmesh.pi.last.')) localStorage.removeItem(key);
  } catch {}
  signOut();
}));

function renderTime(element, raw) {
  if (!text(raw) || raw.startsWith('0001-') || !Number.isFinite(Date.parse(raw))) {
    element.textContent = '暂无记录';
    return;
  }
  const date = new Date(raw);
  element.dateTime = raw;
  element.textContent = timestamp.format(date);
  element.title = date.toLocaleString('zh-CN', { hour12: false });
}

const updates = setupUpdates({ api, message, notice, toast, signOut, requestID,
  check: () => perform($('updates-refresh'), 'console-error', () => refresh()),
  tasks: id => control.open('tasks', id), busy: () => busy,
});
const dashboard = setupDashboard({ api, signOut, ciAlerts: renderCIAlerts,
  stale: () => perform($('refresh'), 'console-error', () => refresh()) });
const agent = setupAgent({ api, message, notice, renderTime, bytes, signOut, updates,
  saveTemplate: config => control.fromDevice(config), tenant: () => account?.tenant_id,
  metadataSaved(device) {
    control.renamed(device);
    const index = displayedDevices.findIndex(entry => entry.row.querySelector('code').title === device.device_id);
    if (index < 0) return;
    const updated = displayEntry(device);
    displayedDevices[index].row.replaceWith(updated.row);
    displayedDevices[index] = updated;
    updates.rename(device, updated.row);
    dashboard.decorate();
  },
});
const control = setupControl({ api, agent, dashboard, message, toast, signOut, renderTime, reportLine,
  onReturn: signal => perform($('refresh'), 'console-error', () => refresh(signal)) });

// Only the automatic refresh after leaving a workspace belongs to the
// overview route. Opening a device aborts that request before it can render.
let overviewSignal;
const canNavigate = () => !busy || (overviewSignal && !overviewSignal.aborted);

let displayedDevices = [];
function displayEntry(device) {
  return {
    row: deviceRow(device), online: device.online,
    text: [device.name, device.device_id, device.metadata?.alias, device.metadata?.group, device.metadata?.tags].join(' ').toLocaleLowerCase(),
  };
}
function filterDevices() {
  const term = $('device-search').value.trim().toLocaleLowerCase();
  const state = $('device-status').value;
  let shown = 0;
  for (const { row, text, online } of displayedDevices) {
    const wanted = !state || (state === 'alert' ? row.dataset.alert === 'true' : (state === 'online') === online);
    row.hidden = !text.includes(term) || !wanted;
    if (!row.hidden) shown++;
  }
  $('device-unmatched').hidden = shown > 0 || !displayedDevices.length;
}
dashboard.onFilter(filterDevices);
$('device-search').addEventListener('input', filterDevices);
$('device-status').addEventListener('change', filterDevices);

function deviceRow(device) {
  const row = $('device-row').content.firstElementChild.cloneNode(true);
  const name = device.name || device.device_id;
  row.classList.toggle('online', device.online);
  row.querySelector('h3').textContent = name;
  const code = row.querySelector('code');
  const id = device.device_id;
  code.title = id;
  code.textContent = id.length > 26 ? `${id.slice(0, 13)}…${id.slice(-8)}` : id;
  row.querySelector('.status').textContent = device.online ? '在线' : canManage(device) ? '工作台离线' : '离线';
  const times = row.querySelectorAll('time');
  renderTime(times[0], device.last_seen);
  renderTime(times[1], device.bound_at);
  row.querySelector('.device-report').replaceWith(reportLine(device, renderTime));
  const manage = row.querySelector('.manage');
  function updateControl() {
    const lookup = !canManage(device) && agent.hasPending(id);
    manage.disabled = !canManage(device) && !lookup;
    manage.querySelector('span').textContent = lookup ? '查询结果' : '管理';
    manage.setAttribute('aria-label', lookup ? `查询 ${name} 的操作结果` : `管理 ${name}`);
    manage.title = manage.disabled ? '设备上线后可管理' : '';
  }
  updateControl();
  for (const entry of row.querySelectorAll('[data-work]')) {
    entry.disabled = !device.online;
    entry.title = device.online ? `${name} · ${entry.textContent}` : '设备上线后可使用';
    entry.addEventListener('click', () => {
      if (canNavigate() && device.online) control.open(entry.dataset.work, id);
    });
  }
  manage.addEventListener('click', () => {
    if (!canNavigate() || manage.disabled) return;
    if (!canManage(device)) $('agent').addEventListener('close', updateControl, { once: true });
    control.open('device', id);
  });
  const button = row.querySelector('.revoke');
  button.setAttribute('aria-label', `撤销 ${name} 的绑定`);
  button.addEventListener('click', () => {
    if (busy) return;
    selectedID = device.device_id;
    notice('revoke-name', name);
    notice('revoke-id', selectedID);
    notice('revoke-error');
    $('revoke').showModal();
  });
  return row;
}

// The first-run guide follows what the account has already done. It stays
// until the first tool request, or until the owner hides it in this browser.
const quickKey = () => `xmesh.quickstart.${account.tenant_id}`;
function quickHidden() {
  try {
    return localStorage.getItem(quickKey()) === 'hidden';
  } catch {
    return false;
  }
}
function renderQuickstart(devices, usage) {
  const done = [devices.length > 0, usage.requests > 0, usage.requests > 0];
  $('quickstart').hidden = done.every(Boolean) || quickHidden();
  const next = done.indexOf(false);
  for (const [i, id] of ['quick-device', 'quick-address', 'quick-call'].entries()) {
    const step = $(id);
    step.classList.toggle('done', done[i]);
    if (i === next) step.setAttribute('aria-current', 'step');
    else step.removeAttribute('aria-current');
    step.querySelector('button').classList.toggle('primary', i === next);
  }
  $('quick-progress').textContent = `已完成 ${done.filter(Boolean).length} / ${done.length} 步`;
}

function renderCIAlerts(count) {
  showCIAlerts(count);
  $('ci-alert').hidden = !count;
  $('ci-alert-text').textContent = count ? `${count} 个项目的 CI 运行器缺台或异常` : '';
}

function validUsage(usage) {
  if (!usage || !text(usage.period) || !/^\d{4}-(?:0[1-9]|1[0-2])$/.test(usage.period) ||
      typeof usage.checkout_enabled !== 'boolean' || typeof usage.portal_enabled !== 'boolean' ||
      ![usage.requests, usage.rx_bytes, usage.tx_bytes].every(n => Number.isInteger(n) && n >= 0)) return false;
  if (usage.plan === 'unlimited') {
    return usage.device_limit === -1 && usage.request_limit === -1 && usage.checkout_enabled === false;
  }
  return (usage.plan === 'free' || usage.plan === 'pro') &&
    [usage.device_limit, usage.request_limit].every(n => Number.isInteger(n) && n > 0);
}

function meter(type, value, max, unlimited) {
  $(`${type}-count`).textContent = `${count.format(value)} / ${unlimited ? '不限额' : count.format(max)}`;
  const bar = $(`${type}-meter`);
  bar.hidden = unlimited;
  bar.classList.toggle('full', !unlimited && value >= max);
  if (unlimited) {
    bar.removeAttribute('max');
    bar.removeAttribute('value');
    return;
  }
  bar.max = max;
  bar.value = Math.min(value, max);
}

function render(data) {
  requireAccount(data);
  if (data.tenant_id !== account.tenant_id || data.email !== account.email) {
    signOut('账号已切换，请重新登录。');
    return;
  }
  const { usage, devices } = data;
  if (!validUsage(usage) || !Array.isArray(devices) || devices.some(d => !d || !text(d.device_id) || typeof d.online !== 'boolean')) {
    throw new APIError('设备或用量数据无效。');
  }
  const unlimited = usage.plan === 'unlimited';
  for (const device of devices) if (device.metadata?.name) device.name = device.metadata.name;
  knownDevices = new Set(devices.map(d => d.device_id));
  displayedDevices = devices.map(displayEntry);
  const online = devices.filter(d => d.online).length;
  $('devices').replaceChildren(...displayedDevices.map(entry => entry.row));
  updates.render(data, displayedDevices);
  $('device-filter').hidden = devices.length < 2;
  if ($('device-filter').hidden) $('device-search').value = $('device-status').value = '';
  filterDevices();
  $('empty').hidden = devices.length > 0;
  $('device-stats').textContent = `${online} 台在线 · 共 ${devices.length} 台`;
  $('plan').textContent = usage.plan;
  $('period').textContent = usage.period;
  meter('device', devices.length, usage.device_limit, unlimited);
  meter('request', usage.requests, usage.request_limit, unlimited);
  $('traffic-hint').hidden = !unlimited;
  $('rx').textContent = bytes(usage.rx_bytes);
  $('tx').textContent = bytes(usage.tx_bytes);
  $('checkout').hidden = unlimited;
  $('checkout').disabled = !usage.checkout_enabled;
  $('portal').disabled = !usage.portal_enabled;
  $('portal').hidden = unlimited && !usage.portal_enabled;
  $('billing-hint').hidden = unlimited || usage.checkout_enabled || usage.portal_enabled;
  notice('billing-error');
  const validMCP = data.mcp_url === `${location.origin}/t/${account.tenant_id}/mcp`;
  notice('mcp-url', validMCP ? data.mcp_url : '专属地址暂不可用，请检查服务配置。');
  $('copy-mcp').disabled = !validMCP;
  const full = !unlimited && devices.length >= usage.device_limit;
  $('launch').disabled = $('connector-open').disabled = $('approve-code').disabled = false;
  $('connect-full').hidden = !full;
  $('approve-form').hidden = $('connect-guide').hidden = full;
  $('add').disabled = $('first-device').disabled = $('renew').disabled = full;
  $('limit-hint').hidden = !full;
  $('add').title = full ? '已达设备上限，请撤销闲置设备或升级套餐' : '';
  $('first-launch').disabled = $('quick-launch').disabled = false;
  renderQuickstart(devices, usage);
  renderCIAlerts(Number.isInteger(data.ci_alerts) ? data.ci_alerts : 0);
  $('overview').hidden = false;
  control.update(devices);
  void dashboard.update(devices);
  notice('updated', `更新于 ${clock.format(new Date())}`);
  return devices;
}

async function refresh(signal) {
  overviewSignal = signal;
  $('refresh').disabled = true;
  $('refresh').setAttribute('aria-busy', 'true');
  notice('console-error');
  if ($('overview').hidden) notice('updated', '正在读取设备状态…');
  let data;
  try {
    data = await api('overview', undefined, { signal });
    if (signal?.aborted) return;
    return render(data);
  } catch (error) {
    if (signal?.aborted) return;
    if (error.status === 401) return signOut('登录已过期，请重新登录。');
    // A failed fetch can leave the previous figures visible, never its permissions.
    resetOverview({ keepData: !data });
    const empty = $('overview').hidden;
    if (empty) notice('updated', '加载失败');
    notice('console-error', `${message(error)}${empty ? '' : ' 当前显示上次更新的数据。'} 请点击「刷新状态」重试。`);
  } finally {
    overviewSignal = undefined;
    $('refresh').disabled = false;
    $('refresh').removeAttribute('aria-busy');
  }
}

// Approval precedes local consent. Keep the device list current while the
// owner reviews access, including after an early click on the refresh button.
function followLaunch() {
  clearTimeout(pairingPoll);
  const before = knownDevices, owner = account, deadline = Date.now() + 120000;
  const check = async () => {
    if (account !== owner || Date.now() >= deadline) return;
    if (!busy && !document.hidden && !$('overview-page').hidden) {
      let devices;
      await perform($('refresh'), 'console-error', async () => { devices = await refresh(); });
      if (!devices || account !== owner) return;
      if (devices.some(d => d.online && !before.has(d.device_id))) {
        if ($('connect').open && !$('launch-done').hidden) $('connect').close();
        toast('设备列表已更新，有新设备上线');
        return;
      }
    }
    pairingPoll = setTimeout(check, 2500);
  };
  pairingPoll = setTimeout(check, 2500);
}

setupLaunch({
  approve: code => perform($('approve-code'), 'connect-error', async () => {
    const response = await api('connect/approve', { code });
    if (response.ok !== true) throw new APIError('未收到配对确认，请在设备上检查状态。');
    $('device-code').value = '';
    $('launch-form').hidden = true;
    $('launch-done').hidden = false;
    $('launch-refresh').focus();
    followLaunch();
  }),
  refresh: () => perform($('refresh'), 'console-error', refresh),
});

$('refresh').addEventListener('click', event => perform(event.currentTarget, 'console-error', refresh));
$('guide').addEventListener('click', () => $('oauth').showModal());
$('copy-mcp').addEventListener('click', async () => {
  try {
    await navigator.clipboard.writeText($('mcp-url').textContent);
    toast('已复制 MCP 地址');
  } catch {
    toast('复制失败，请选中地址手动复制。');
  }
});

for (const [id, target] of [['first-launch', 'launch'], ['quick-launch', 'launch'], ['quick-copy', 'copy-mcp'], ['quick-guide', 'guide']]) {
  $(id).addEventListener('click', () => $(target).click());
}
$('quick-dismiss').addEventListener('click', () => {
  $('quickstart').hidden = true;
  try {
    localStorage.setItem(quickKey(), 'hidden');
  } catch {
    // Private browsing can refuse storage. The guide returns after a reload.
  }
});

for (const id of ['add', 'first-device', 'renew']) {
  $(id).addEventListener('click', event => perform(event.currentTarget, id === 'renew' ? 'bind-status' : 'console-error', async () => {
    const result = await api('bootstrap', {});
    if (id === 'renew' && !$('binding').open) return;
    if (!prepareBinding(result.url, result.expires_at)) throw new APIError('绑定链接无效，请检查服务地址与签发配置。');
    if (!$('binding').open) $('binding').showModal();
  }));
}

for (const button of document.querySelectorAll('dialog .close')) {
  button.addEventListener('click', () => button.closest('dialog').close());
}
$('check-bind').addEventListener('click', () => perform($('refresh'), 'console-error', refresh));
$('revoke').addEventListener('cancel', event => { if (busy) event.preventDefault(); });
$('confirm-revoke').addEventListener('click', event => perform(event.currentTarget, 'revoke-error', async () => {
  const cancel = $('revoke').querySelector('.close');
  cancel.disabled = true;
  try {
    await api('revoke', { device_id: selectedID });
    agent.clearRequests(selectedID);
    $('revoke').close();
    toast('已撤销设备绑定');
    await refresh();
  } finally {
    cancel.disabled = false;
  }
}));

for (const action of ['checkout', 'portal']) {
  $(action).addEventListener('click', event => perform(event.currentTarget, 'billing-error', async () => {
    const result = await api(`billing/${action}`, {});
    let target;
    try {
      target = new URL(result.url);
    } catch {
      throw new APIError('计费服务未返回有效地址。');
    }
    if (target.protocol !== 'https:' || target.username || target.password) throw new APIError('计费地址未通过 HTTPS 校验。');
    location.assign(target.href);
  }));
}

window.addEventListener('pageshow', event => { if (event.persisted) location.reload(); });
document.addEventListener('visibilitychange', () => { if (document.hidden) passwordVisible(false); });
start();
