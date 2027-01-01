import { editor, validConfig, differences } from './config.js';
import { setupWorkspace, workModes } from './workspace.js';
import { updateLabel, updateFailure } from './updates.js';
import { setupMonitor } from './monitor.js';
import { callsPage, runHistory } from './history.js';

// The authenticated management channel can reconnect before the tool link.
export const canManage = device => !!(device?.online || device?.report?.reported_at);

export const requestID = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
const $ = id => document.getElementById(id);
const kinds = new Map([['template', '配置模板'], ['pi', 'Pi 模型'], ['ci', 'CI 运行器'], ['update', 'Agent 更新']]);
const states = new Map(Object.entries({
  queued: '排队中', running: '执行中', succeeded: '已完成', failed: '失败', cancelled: '已取消', unknown: '结果未知',
}));
const failures = new Map(Object.entries({
  revision_conflict: '版本已更新，请刷新后核对配置。', invalid_config: '配置无效，请核对工作区、权限和保留天数。',
  invalid_request: '请求参数无效，请核对输入。', agent_unavailable: '设备管理通道暂不可用。',
  readonly_device: '请更新设备上的 Agent，再切换到开发模式。', unknown_device: '设备已被移除。',
  apply_failed: '应用配置失败，请检查设备上的服务状态。', agent_busy: '设备正在处理其他操作。',
  ci_failed: '运行器执行失败，请核对设备记录。', source_unavailable: '请检查运行器来源是否已启用、凭据是否过期。',
  pi_unavailable: 'Pi 暂不可用，请检查设备上的系统凭据存储和 Pi 运行环境。',
  pi_failed: 'Pi 操作失败，请核对设备上的模型配置、凭据和网络连接。',
  config_rolled_back: '试运行失败，设备已恢复原配置。请检查连接器端口、工作目录和网络后重试。',
  verification_failed: '暂时无法核对生效状态，平台将继续回读设备。',
  result_unknown: '请在设备上核对执行结果。', superseded: '已由新任务替代。',
  upgrade_required: '请升级设备客户端。', restart_required: '请在设备详情中重启进程。',
  storage_unavailable: '存储服务暂不可用，请稍后刷新。', credential_required: '请重新填写凭据。',
  not_found: '记录已移除，请刷新列表。', task_conflict: '任务状态已变化，请刷新列表。',
}));
const ciFailures = new Map(Object.entries({
  ci_busy: '运行器忙碌，请等待当前作业结束后刷新状态。',
  ci_unavailable: '运行器服务暂不可用，请检查设备环境和网络连接后重试。',
  ci_source_mismatch: '来源与目标不符，请选择匹配 GitHub 服务和仓库的来源。',
  ci_source_unauthorized: 'GitHub 凭据已失效，请更新凭据或更换来源。',
  ci_source_forbidden: '此来源无权读取该仓库的运行器列表，请更换来源或核对仓库权限。',
  ci_registration_missing: '已读取运行器列表，原注册已失效。请在 GitHub 核对注册后重新发现运行器。',
  ci_runner_mismatch: '运行器注册编号或名称不符，请核对原注册后重新发现运行器。',
  ci_provider_limited: 'GitHub 请求已限流，请稍后重试。',
  ci_runner_unverified: '无法核验运行器的目录、程序或进程。请检查目录联接、账户权限和启动方式，再重新发现运行器。',
  ci_service_unavailable: '原启动服务不可用，请检查服务配置和设备账户权限。',
  ci_handoff_timeout: '等待原进程退出或 GitHub 释放会话超时。请核对原监听是否已恢复，再刷新设备状态。',
  ci_takeover_pending: '此运行器已有接管任务，请查看任务记录确认进度。',
}));
export function ciFailure(code, action) {
  if (code !== 'ci_not_allowed') return ciFailures.get(code);
  if (action === 'ci.takeover') return '接管未获允许，请核对来源的仓库权限、原注册和启动方式。';
  if (action === 'ci.bind') return '绑定未授权，请核对私有仓库名称和设备上的允许列表。';
  return '运行器操作未获允许，请核对来源权限、目标范围和设备策略。';
}
export function reselectSource(code) {
  return ['ci_not_allowed', 'ci_source_mismatch', 'ci_source_unauthorized', 'ci_source_forbidden',
    'source_unavailable', 'credential_required', 'revision_conflict'].includes(code);
}
export function recordFailure(item) {
  return updateFailure(item.error) || ciFailure(item.error, item.action) || failures.get(item.error) || '操作异常，请核对设备记录。';
}
function node(tag, text, className) {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (text != null) el.textContent = text;
  return el;
}
function button(label, action, style) {
  const el = node('button', label, style);
  el.type = 'button';
  el.addEventListener('click', action);
  return el;
}
function group(style, ...children) {
  const el = node('div', null, style);
  el.append(...children);
  return el;
}
export function header(title, description, ...actions) {
  return group('control-heading', group('', node('h1', title), node('p', description)), group('actions', ...actions));
}
function list(result) {
  if (!Array.isArray(result?.items)) throw new Error();
  return result.items;
}
function choice(label, entries) {
  const field = node('select');
  field.setAttribute('aria-label', label);
  field.add(new Option(label, ''));
  for (const [value, text] of entries) field.add(new Option(text, value));
  return field;
}
// The navigation entry carries the number of CI projects missing a device or
// holding a faulty one, so it shows from any page.
export function showCIAlerts(count) {
  const link = document.querySelector('#console-nav a[data-kind="ci"]');
  if (!link) return;
  if (count > 0) {
    link.dataset.alerts = count;
    link.setAttribute('aria-description', `${count} 个项目缺台或异常`);
  } else {
    delete link.dataset.alerts;
    link.removeAttribute('aria-description');
  }
}
export function short(id) {
  return id.length > 26 ? `${id.slice(0, 13)}…${id.slice(-8)}` : id;
}
export function takeoverTitle(item) {
  const runner = item.runner_name || (item.binding && short(item.binding));
  return runner ? `接管 Runner · ${runner}` : '接管外部运行器';
}
function identity(name, id) {
  const code = node('code', short(id));
  code.title = id;
  return group('record-title', node('strong', name), code);
}

export function setupControl({ api, agent, dashboard, toast, signOut, renderTime, message, reportLine, onReturn }) {
  const nav = $('console-nav'), page = $('control-page');
  const more = $('nav-more');
  const collapse = () => more.setAttribute('aria-expanded', 'false');
  more.addEventListener('click', () => more.setAttribute('aria-expanded', String(more.getAttribute('aria-expanded') !== 'true')));
  document.addEventListener('click', e => { if (!more.contains(e.target)) collapse(); });
  document.addEventListener('focusin', e => { if (!nav.contains(e.target)) collapse(); });
  nav.addEventListener('keydown', e => {
    if (e.key === 'Escape' && more.getAttribute('aria-expanded') === 'true') {
      collapse();
      more.focus();
    }
  });
  const links = [...nav.querySelectorAll('a')];
  // A wide sidebar lists CI and the call log right under conversations. A narrow
  // bar keeps them in the menu. Moving the links keeps the tab order as shown.
  const wide = matchMedia('(min-width: 1101px)');
  const [ciLink, callsLink] = ['ci', 'calls'].map(kind => nav.querySelector(`a[data-kind="${kind}"]`));
  const home = [ciLink, callsLink].map(link => ({ link, parent: link.parentElement, next: link.nextElementSibling }));
  function place() {
    if (wide.matches) nav.querySelector('a[data-kind="chat"]').after(ciLink, callsLink);
    else for (const { link, parent, next } of home) parent.insertBefore(link, next);
  }
  wide.addEventListener('change', place);
  place();
  const read = (path, signal) => api(path, undefined, { signal }).catch(error => {
    if (!signal.aborted && error.status === 401) signOut('登录已过期，请重新登录。');
    throw error;
  });
  const monitor = setupMonitor({ api, signOut, cached: id => dashboard?.metrics(id), close: () => open('overview') });
  const services = new Set(['connector', 'ci', 'pi']);
  function linkDevice(device, kind) {
    for (const link of links) {
      const key = link.dataset.kind;
      // Conversations belong to a device, while the model catalog never does.
      if (key === 'pi' || !workModes.has(key) && !services.has(key) && key !== 'chat') continue;
      // The active service links back to its catalog. Other entries follow the device.
      const scoped = device && key !== kind;
      const target = scoped && key === 'chat' ? 'pi' : key;
      link.setAttribute('href', '#' + target + (scoped ? '/' + encodeURIComponent(device.device_id) : ''));
      if (scoped) link.title = (device.name || short(device.device_id)) + ' · ' + link.textContent;
      else link.removeAttribute('title');
    }
  }
  const workspace = setupWorkspace({ open, api, toast, signOut });
  const renderers = new Map();
  // Read-only checks have no task record. Keep rejected choices scoped to this account and device.
  const rejectedSources = new Map();
  let devices = [], active, seed;
  // The device whose conversations the chat entry reopens.
  let chatDevice = '';
  function reset() {
    collapse();
    workspace.reset();
    active?.controller.abort();
    active = seed = undefined;
    chatDevice = '';
    rejectedSources.clear();
    devices = [];
    linkDevice();
    monitor.hide();
    agent.close();
    page.replaceChildren();
    page.hidden = nav.hidden = true;
    $('overview-page').hidden = $('overview-page').inert = false;
    if (location.hash) history.replaceState(null, '', location.pathname);
  }
  function open(kind, id = '', focus) {
    if (nav.hidden) return;
    const hash = `#${kind}${id ? '/' + encodeURIComponent(id) : ''}`;
    if (location.hash !== hash) history.pushState(null, '', hash);
    route(focus);
  }
  function mount(kind, render) {
    if (!['pi', 'ci'].includes(kind) || typeof render !== 'function') throw new TypeError('Studio view');
    renderers.set(kind, render);
    if (active?.kind === kind) route();
  }
  function describe(error) {
    return ciFailure(error.code) || failures.get(error.code) || message(error);
  }
  async function request(signal, payload) {
    if (!signal || signal.aborted) throw new DOMException('View closed', 'AbortError');
    try {
      const data = await api('control', payload, { signal, timeoutMs: 90000 });
      signal.throwIfAborted();
      return data;
    } catch (error) {
      if (!signal.aborted && error.status === 401) signOut('登录已过期，请重新登录。');
      throw error;
    }
  }
  const studio = Object.freeze({ mount, open, toast, control: payload => request(active?.controller.signal, payload),
    devices: () => devices.map(device => ({ ...device })), message: describe });
  window.xmeshStudio = studio;

  function route(focus) {
    if (nav.hidden) return;
    collapse();
    const [kind, raw] = location.hash.slice(1).split('/');
    let id = '';
    try { id = decodeURIComponent(raw || ''); } catch { /* Invalid fragment. */ }
    if (kind === 'chat') {
      // Reopen the last device while it is online, otherwise the first one that is.
      const last = devices.find(d => d.device_id === chatDevice);
      const target = last?.online ? last : devices.find(d => d.online) || last || devices[0];
      history.replaceState(null, '', target ? '#pi/' + encodeURIComponent(target.device_id) : '#pi');
      return route(focus);
    }
    if (kind === 'pi' && id) chatDevice = id;
    const device = id && devices.find(d => d.device_id === id);
    const scoped = kind === 'device' ? canManage(device) : device?.online && services.has(kind);
    const detail = kind === 'device' || (kind === 'connector' && id) || (scoped && agent.needsPanel(id, kind));
    const selected = kind === 'device' ? 'overview' : kind === 'pi' && id ? 'chat' : kind;
    if (kind && !links.some(link => link.dataset.kind === selected)) return open('overview');
    const work = workModes.has(kind);
    const previous = active?.kind;
    // The Agent panel may read capabilities and then reopen this same device in Studio.
    const takeover = kind === 'ci' && (focus?.binding ? focus : active?.id === id && active?.takeover);
    if (!workspace.navigate(kind, id, devices)) return;
    linkDevice(scoped ? device : null, kind);
    for (const link of links) {
      if (link.dataset.kind === (selected || 'overview')) {
        link.setAttribute('aria-current', 'page');
        if (nav.scrollWidth > nav.clientWidth) link.scrollIntoView({ block: 'nearest', inline: 'nearest' });
      }
      else link.removeAttribute('aria-current');
    }
    active?.controller.abort();
    if (!detail && !scoped) agent.close();
    const root = node('div');
    const view = active = { kind, id, controller: new AbortController() };
    const signal = view.controller.signal;
    const api = { ...studio, control: (payload, lifetime = signal) => request(lifetime, payload),
      open: (...args) => { if (!signal.aborted) open(...args); },
      toast: (...args) => { if (!signal.aborted) toast(...args); } };
    const draft = seed;
    seed = undefined;
    const overview = !kind || kind === 'overview';
    // A device opens in a drawer over the overview.
    $('overview-page').hidden = !overview && kind !== 'device';
    $('overview-page').inert = kind === 'device';
    if (kind !== 'device') monitor.hide();
    page.replaceChildren(root);
    page.hidden = overview || detail || work;
    document.title = `${kind === 'device' ? '设备详情' : nav.querySelector('[aria-current]')?.textContent || '云控制台'} · xmesh`;
    if (kind !== 'device' || !wide.matches) window.scrollTo(0, 0);
    if (overview && workModes.has(previous)) onReturn?.(signal);
    if (overview || work) return;
    if (detail) {
      // Recorded history stays readable when nothing can reach the device.
      const unreachable = !!device && !canManage(device) && !agent.hasPending(id);
      if (!device || (kind !== 'device' && unreachable)) {
        toast('请在设备上线后打开详情。', 'error');
        return open('overview');
      }
      view.takeover = takeover;
      agent.open(id, device.name || id, short(id), canManage(device), kind, device, api, focus);
      if (kind === 'device') {
        monitor.open(device, { managing: focus === 'access' || agent.hasPending(id), watching: unreachable });
        if (!$('agent').contains(document.activeElement)) $('agent').querySelector('.close').focus({ preventScroll: true });
      }
      return;
    }
    if (scoped) agent.suspend(id, api);
    root.append(node('p', '正在加载…', 'control-empty'));
    const render = renderers.get(kind) || { template: templates, connector: connectors, tasks: records, audit: records, calls: callsPage }[kind];
    if (!render) return root.replaceChildren(node('p', '正在加载工作区…', 'control-empty'));
    const context = { root, kind, id, api, signal, draft, renderTime, reportLine, takeover, read: path => read(path, signal) };
    if (kind === 'ci' && device) {
      if (!rejectedSources.has(id)) rejectedSources.set(id, new Set());
      context.rejected = rejectedSources.get(id);
    }
    if (renderers.has(kind)) root.replaceChildren();
    // The CI catalog shows recorded runs: figures under its title, history below it.
    if (kind === 'ci' && !id) {
      const below = node('div', null, 'xm-history');
      context.summary = node('div');
      page.append(below);
      void runHistory({ above: context.summary, below, read: context.read, signal, message: describe });
    }
    Promise.resolve().then(() => render(context)).catch(error => {
      if (!signal.aborted) root.replaceChildren(group('card control-empty', node('p', describe(error), 'error'), button('重新加载', route)));
    });
  }
  $('agent').querySelector('.close').addEventListener('click', () => open(active?.kind === 'connector' ? 'connector' : 'overview'));
  window.addEventListener('hashchange', route);
  window.addEventListener('pageshow', event => { if (event.persisted) route(); });
  window.addEventListener('pagehide', () => { active?.controller.abort(); workspace.reset(); });
  return {
    open, reset, canLeave: workspace.canLeave,
    renamed(device) { if (active?.id === device.device_id) linkDevice(device, active.kind); },
    fromDevice(config) { seed = config; open('template', 'new'); },
    update(items) {
      devices = items;
      nav.hidden = false;
      if (!active) route();
    },
  };
}

function connectors({ root, api, renderTime, reportLine }) {
  const rows = group('card control-list');
  for (const entry of api.devices()) {
    const { device_id: id, online, name, last_seen } = entry;
    const show = button('状态与控制', () => api.open('connector', id));
    show.disabled = !online;
    const device = identity(name || id, id);
    device.append(reportLine(entry, renderTime));
    if (!online && last_seen) {
      const time = node('time');
      renderTime(time, last_seen);
      device.append(group('', node('small', '最后在线 '), time));
    }
    rows.append(group('record', device, node('span', online ? '设备在线' : '设备离线', online ? 'badge good' : 'badge'), show));
  }
  if (!rows.childElementCount) rows.append(node('p', '请先在 Dashboard 中绑定设备。', 'control-empty'));
  root.replaceChildren(header('连接器', '选择在线设备查看本地 MCP 地址、连接路径和传输质量。',
    button('启用指南', () => $('connector-open').click())), rows);
}

async function templates(context) {
  const { root, api, id, draft } = context;
  const back = button('返回模板', () => api.open('template'));
  if (id === 'new') return editTemplate(context, back, null, draft);
  const items = list(await api.control({ op: 'list', kind: 'template' }));
  if (id) {
    const item = items.find(item => item.id === id);
    if (!item || !validConfig(item.config)) return root.replaceChildren(header('模板暂不可用', '请返回列表核对模板及版本。', back));
    return editTemplate(context, back, item, item.config);
  }
  const rows = group('card control-list');
  for (const { id, name, revision, config } of items) {
    const description = validConfig(config) ? `${config.directory} · ${config.access === 'readonly' ? '只读' : '开发'} · 审计 ${config.retention_days} 天` : '配置待核对';
    rows.append(group('record', group('record-title', node('strong', name), node('p', description)),
      node('span', `版本 ${revision}`, 'badge'), button('编辑与下发', () => api.open('template', id))));
  }
  if (!items.length) rows.append(node('p', '创建模板，或将设备配置另存为模板。', 'control-empty'));
  root.replaceChildren(header('配置模板', '集中管理工作区设置，按版本下发到一台或多台设备。',
    button('刷新', () => api.open('template')), button('新建模板', () => api.open('template', 'new'), 'primary')), rows);
}

function editTemplate({ root, api }, back, item, config = { directory: '.', access: 'readonly', retention_days: 30 }) {
  const form = node('form', null, 'card template-editor');
  form.autocomplete = 'off';
  form.noValidate = true;
  const label = node('label', '模板名称');
  const name = node('input');
  name.id = 'template-name';
  name.value = item?.name || '';
  label.append(name);
  const rename = node('details', null, 'template-rename');
  const caption = node('summary');
  rename.append(caption, label);
  const fields = $('config-form').querySelector('.config-editor').cloneNode(true);
  fields.querySelector('#browse-folders').remove();
  fields.querySelector('#device-scope').remove();
  fields.querySelector('[for=directory-choice]').htmlFor = 'template-directory-choice';
  fields.querySelector('#access-help').remove();
  fields.querySelector('[value=developer]').removeAttribute('aria-describedby');
  for (const field of fields.querySelectorAll('[id]')) field.id = `template-${field.id}`;
  for (const field of fields.querySelectorAll('[aria-describedby]')) field.setAttribute('aria-describedby', `template-${field.getAttribute('aria-describedby')}`);
  fields.querySelector('.advanced').hidden = false;
  for (const details of fields.querySelectorAll('details')) details.open = false;
  for (const field of fields.querySelectorAll('input, select, textarea')) field.disabled = false;
  const save = node('button', '保存模板', 'primary');
  const remove = button('删除模板', () => {
    if (confirm(`确认删除模板「${item.name}」？已下发的设备配置将保留。`)) submit('delete');
  }, 'quiet remove');
  remove.hidden = !item;
  const feedback = node('p', '', 'error');
  feedback.setAttribute('role', 'alert');
  feedback.hidden = true;
  form.append(rename, fields, group('actions config-actions', remove, save));
  const workspace = editor(form);
  workspace.show(config);
  function templateName() {
    const { directory, access, retention_days } = workspace.read();
    const path = directory === '.' ? '根目录' : [...directory].slice(0, 20).join('');
    name.placeholder = `${access === 'developer' ? '开发' : '只读'} · ${path} · ${retention_days || '—'} 天`;
    return name.value.trim() || name.placeholder;
  }
  let deploymentID;
  const targets = group('targets');
  const deploy = button('下发模板', () => {
    const selected = [...targets.querySelectorAll(':checked')];
    if (selected.length && confirm(`将「${item.name}」版本 ${item.revision} 应用到 ${selected.length} 台设备？\n${selected.map(input => input.title).join('、')}`)) {
      deploymentID ||= requestID();
      submit('deploy', { request_id: deploymentID, devices: selected.map(input => input.value) });
    }
  }, 'primary');
  const hint = node('p');
  const sidebar = group('card deployment', node('h2', '目标设备'), hint, targets, deploy);
  const side = group('', sidebar);
  const preview = node('p', '', 'differences');
  form.insertBefore(preview, form.lastChild);
  let restore;
  if (item) {
    const history = group('card history', node('h2', '版本历史'));
    const compare = button('查看版本差异', async () => {
      compare.disabled = true;
      try {
        const versions = list(await api.control({ op: 'versions', kind: 'template', id: item.id }))
          .filter(v => v.revision < item.revision && validConfig(v.config)).sort((a, b) => b.revision - a.revision);
        if (!versions.length) return compare.replaceWith(node('p', '当前是首个可用版本。'));
        const select = choice('选择历史版本', versions.map(v => [v.revision, `版本 ${v.revision} · ${v.name}`]));
        const diff = node('p', '', 'differences');
        const selected = () => versions.find(v => v.revision === Number(select.value));
        restore = button('恢复为新版本', () => {
          const version = selected();
          if (version && confirm(`将版本 ${version.revision} 的设置保存为新版本？已下发设备将保留原配置。`)) {
            submit('save', { data: { name: version.name, config: version.config } });
          }
        });
        function updateComparison() {
          const version = selected();
          const changes = differences(item.config, version.config);
          if (version.name !== item.name) changes.unshift(`名称  ${item.name} → ${version.name}`);
          diff.textContent = changes.length ? `版本 ${item.revision} → 版本 ${version.revision}\n${changes.join('\n')}` : '与当前版本相同。';
          restore.hidden = !changes.length;
          sync();
        }
        select.options[0].remove();
        select.addEventListener('change', updateComparison);
        compare.replaceWith(select, diff, restore);
        updateComparison();
      } catch (err) {
        compare.disabled = false;
        fail(api.message(err));
      }
    });
    history.append(node('p', '恢复会生成新版本，保存后可选择设备下发。'), compare);
    side.append(history);
  }
  const devices = api.devices();
  for (const { device_id, name, online } of devices) {
    const label = node('label');
    const field = node('input');
    field.type = 'checkbox';
    field.value = device_id;
    field.title = name || device_id;
    label.append(field, identity(field.title, device_id), node('small', online ? '在线' : '离线'));
    targets.append(label);
  }
  if (!devices.length) targets.append(node('p', '请先绑定设备。'));
  let busy = false;
  function sync() {
    const title = templateName();
    caption.textContent = '模板名称 · ' + title;
    const changed = !item || item.name !== title || workspace.changed(config);
    const count = targets.querySelectorAll(':checked').length;
    save.disabled = busy || !changed;
    preview.hidden = !item || !changed;
    if (!preview.hidden) {
      const changes = differences(config, workspace.read());
      if (item.name !== title) changes.unshift(`名称  ${item.name} → ${title}`);
      preview.textContent = changes.join('\n');
    }
    if (restore) restore.disabled = busy || changed;
    deploy.disabled = busy || changed || !count;
    deploy.textContent = count ? `下发到 ${count} 台设备` : '下发模板';
    hint.textContent = changed ? '保存模板后可下发当前设置。' : `下发版本 ${item.revision}，按各设备当前配置版本应用。`;
  }
  function fail(text) {
    feedback.textContent = text;
    feedback.hidden = false;
    feedback.scrollIntoView({ block: 'nearest' });
  }
  async function submit(op, extra) {
    if (busy) return;
    busy = true;
    feedback.hidden = true;
    form.inert = side.inert = true;
    sync();
    try {
      const ref = item ? { id: item.id, revision: item.revision } : {};
      const result = await api.control({ op, kind: 'template', ...ref, ...extra });
      if (op === 'save' && !result.item?.id) throw new Error();
      api.toast({ save: '已保存模板', delete: '已删除模板', deploy: '已提交下发，请查看任务进度' }[op]);
      if (op === 'deploy') api.open('tasks');
      else api.open('template', op === 'save' ? result.item.id : '');
    } catch (error) {
      fail(api.message(error));
    } finally {
      busy = false;
      form.inert = side.inert = false;
      sync();
    }
  }
  form.addEventListener('submit', event => {
    event.preventDefault();
    if (save.disabled) return;
    const title = templateName();
    const problem = new TextEncoder().encode(title).length > 128 ? [name, '模板名称最长 128 字节。'] : workspace.validate();
    if (problem) {
      if (problem[0] === name) rename.open = true;
      fail(problem[1]);
      return problem[0].focus();
    }
    submit('save', { data: { name: title, config: workspace.read() } });
  });
  targets.addEventListener('change', () => { deploymentID = null; sync(); });
  form.addEventListener('input', sync);
  sync();
  root.replaceChildren(header(item?.name || '新建模板', item ? `模板版本 ${item.revision}` : '设置工作区、访问权限与审计周期。', back),
    feedback, group('template-layout', form, side));
}

async function enrichAudit(items, api) {
  const events = items.filter(e => ['ci.takeover', 'retry', 'cancel'].includes(e.action) && !e.binding);
  if (!events.length) return;
  // An audit event retains the result of that attempt, even after a successful retry.
  const tasks = list(await api.control({ op: 'tasks' }));
  const byID = new Map(tasks.filter(t => t.action === 'ci.takeover').map(t => [t.id, t]));
  for (const event of events) {
    const task = byID.get(event.id);
    if (!task || (event.device_id && event.device_id !== task.device_id)) continue;
    event.device_id ||= task.device_id;
    event.runner_name ||= task.runner_name;
    event.binding = task.binding;
    event.name ||= task.name;
  }
}

async function records({ root, kind, id, api, signal, renderTime }) {
  const tasks = kind === 'tasks';
  const devices = new Map(api.devices().map(d => [d.device_id, d.name || d.device_id]));
  const category = choice('全部类型', kinds);
  category.hidden = !tasks;
  const state = choice('全部状态', states);
  const search = node('input');
  search.type = 'search';
  search.value = id;
  const hint = tasks ? '搜索名称、Runner、设备或任务编号' : '搜索操作、Runner、设备或记录编号';
  search.setAttribute('placeholder', hint);
  search.setAttribute('aria-label', hint);
  const count = node('span');
  const rows = group('control-list');
  const error = node('p', '', 'error');
  error.hidden = true;
  error.setAttribute('role', 'alert');
  const refresh = button('刷新', () => load());
  const filters = group('record-filters', search, category, state, count);
  const title = tasks ? header('下发任务', '查看各设备的执行结果。排队和执行中的任务会自动刷新。', refresh)
    : header('操作审计', '按时间查看操作记录、目标设备和执行结果。', refresh);
  let items = [], timer;
  signal.addEventListener('abort', () => clearTimeout(timer), { once: true });
  function draw() {
    const term = search.value.trim().toLowerCase();
    rows.replaceChildren();
    for (const item of items) {
      const { id, name, revision, device_id, action, updated_at } = item;
      const target = devices.get(device_id) || device_id || '控制台';
      const takeover = action === 'ci.takeover' || (!tasks && item.binding && ['retry', 'cancel'].includes(action));
      const update = tasks && item.kind === 'update';
      const label = update ? '更新至 ' + name : takeover ? takeoverTitle(item) : tasks ? name || kinds.get(item.kind) : action || '操作记录';
      const binding = takeover && item.binding ? short(item.binding) : '';
      if ((category.value && category.value !== item.kind) || (state.value && state.value !== item.state) ||
        ![id, item.ref, name, device_id, target, action, label, item.binding, binding, item.runner_name].join(' ').toLowerCase().includes(term)) continue;
      const title = identity(label, id);
      if (takeover) {
        title.append(node('small', [!tasks && action, name && `来源 ${name}`, revision && `版本 ${revision}`].filter(Boolean).join(' · ')));
        if (binding) {
          title.querySelector('strong').title = item.binding;
          if (item.runner_name) title.append(node('small', `绑定 ${binding}`));
        }
      } else if (update) title.append(node('small', item.previous ? '原版本 ' + item.previous : 'Agent 更新'));
      else if (tasks) title.append(node('small', `${kinds.get(item.kind) || '其他'} · 版本 ${revision}`));
      const time = node('time');
      renderTime(time, updated_at);
      const device = node(takeover && devices.has(device_id) ? 'a' : 'span', target);
      if (device.tagName === 'A') device.href = '#ci/' + encodeURIComponent(device_id);
      const info = group('record-title', device, time);
      info.title = device_id || '';
      const status = group('record-title', node('span', update ? updateLabel(item) : states.get(item.state) || '结果未知', 'badge'));
      if (states.has(item.state)) status.dataset.state = item.state;
      if (update && item.phase === 'downloading') {
        const bar = node('progress');
        bar.max = 100;
        bar.value = item.percent;
        bar.setAttribute('aria-label', target + ' 下载进度');
        status.append(bar);
      }
      if (item.error) status.append(node('small', recordFailure(item)));
      if (tasks && takeover && item.state === 'running') status.append(node('small', '设备正在交接运行器。GitHub 释放原会话可能需要几分钟，请等待回读确认。'));
      const controls = group('actions');
      if (tasks && kinds.has(item.kind)) {
        const cancel = item.state === 'queued';
        const uncertain = ['ci.install', 'ci.takeover'].includes(action) && ['ci_failed', 'result_unknown'].includes(item.error);
        const reselect = takeover && item.state === 'failed' && reselectSource(item.error);
        if (reselect && devices.has(device_id)) {
          controls.append(button('重新选择来源', () => api.open('ci', device_id, { binding: item.binding, ref: item.ref })));
        } else if (item.state === 'failed' && item.can_retry === false) {
          status.append(node('small', '此任务不可重试，请核对最新任务和设备状态。'));
        }
        if (cancel || (item.state === 'failed' && !reselect && item.can_retry !== false && !uncertain)) {
          const text = cancel ? '取消' : '重试';
          controls.append(button(text, () => {
            if (rows.inert) return;
            const detail = takeover ? [name, item.runner_name && binding].filter(Boolean).join(' · ') : '';
            if (confirm(`确认${text}「${label}」在 ${target} 上的任务？${detail ? '\n' + detail : ''}`)) {
              load({ op: cancel ? 'cancel' : 'retry', kind: item.kind, id, ...(!cancel && { request_id: requestID() }) });
            }
          }));
        }
      }
      rows.append(group('record event-row', title, info, status, controls));
    }
    count.textContent = `${rows.childElementCount} 条`;
    if (!rows.childElementCount) rows.append(node('p', items.length ? '没有匹配的记录，请调整筛选条件。' : '暂无记录', 'control-empty'));
  }
  async function load(command) {
    if (refresh.disabled || signal.aborted) return;
    clearTimeout(timer);
    refresh.disabled = rows.inert = true;
    error.hidden = true;
    try {
      if (command) {
        try {
          await api.control(command);
          api.toast(command.op === 'cancel' ? '已提交取消请求' : '已提交重试请求');
        } catch (err) {
          if (!['task_conflict', 'ci_takeover_pending'].includes(err.code)) throw err;
          error.textContent = err.code === 'task_conflict' ? '任务状态已变化，已重新读取任务列表。' : api.message(err);
          error.hidden = false;
        }
      }
      items = list(await api.control({ op: kind })).sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at));
      if (!tasks) {
        for (const entry of items) {
          if (entry.state === 'complete') entry.state = entry.error ? 'failed' : 'succeeded';
        }
        try { await enrichAudit(items, api); }
        catch (err) { if (signal.aborted || err.status === 401) throw err; } // Audit remains readable without task history.
      }
      draw();
      if (tasks && items.some(item => item.kind === 'update' && ['queued', 'running', 'unknown'].includes(item.state))) timer = setTimeout(() => load(), 1200);
      else if (tasks && items.some(item => ['queued', 'running'].includes(item.state))) timer = setTimeout(() => load(), 5000);
      else if (tasks && items.some(item => item.state === 'unknown')) timer = setTimeout(() => load(), 30000);
    } catch (err) {
      error.textContent = api.message(err);
      error.hidden = false;
      rows.replaceChildren();
      items = [];
      count.textContent = '';
    } finally {
      refresh.disabled = rows.inert = false;
    }
  }
  filters.addEventListener('input', draw);
  await load();
  root.replaceChildren(title, error, group('card', filters, rows));
}
