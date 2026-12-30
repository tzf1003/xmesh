import { ciFailure, requestID } from './control.js';
import { connectorStates, profile, profileData, updateStatus, validUpdate, diagnostic } from './device.js';
import { editor, validConfig, differences, choiceInput, modelShortcuts } from './config.js';
import { browseFolders } from './workspace.js';

const $ = id => document.getElementById(id);
const paths = new Map(Object.entries({
  lan: '直连 · 局域网', ipv6: '直连 · IPv6', udp: '直连 · UDP', relay: '云端中继 · WSS',
  https: '兼容模式 · HTTPS', connecting: '连接中', offline: '目标离线',
}));
const qualities = new Map(Object.entries({
  healthy: '良好', degraded: '下降', probing: '探测中', cooldown: '冷却中',
}));
const fallbackReasons = new Map(Object.entries({
  timeout: '连接超时', direct_timeout: '直连超时', udp_blocked: 'UDP 受限', stun_failed: '地址发现失败',
  no_candidates: '暂无可用直连地址', direct_failed: '直连未成功', direct_unavailable: '直连暂不可用',
  relay_only: '仅使用中继', target_offline: '目标离线', network_changed: '网络已变更',
  probing: '正在探测直连路径', udp_unavailable: 'UDP 暂不可用', link_lost: '直连已中断',
  weak_network: '直连网络质量不佳', setup_timeout: '直连票据确认超时', stream_stalled: '数据传输停滞超时',
  local_device: '目标为本机', capacity: '直连数量已达上限', agent_unavailable: '目标设备暂不可用', relay_unavailable: '中继暂不可用',
}));
const runnerLabels = new Map(Object.entries({
  installing: '安装中', registering: '注册中', starting: '启动中', idle: '空闲', busy: '运行中',
  backoff: '等待重试', stopping: '停止中', stopped: '已停止', broken: '异常', removing: '移除中',
}));
const errors = new Map(Object.entries({
  keyring_unavailable: '系统凭据存储暂不可用。请在设备上解锁钥匙串，连接器会自动重试。也可点击运行诊断立即重试。',
  authorization_storage_failed: '设备未能保存本次授权。请先在设备上解锁系统钥匙串，再重新授权。',
  invalid_credentials: '本机保存的连接器凭据无效，请重新授权。',
  authorization_required: '授权已失效，请重新授权。',
  authorization_failed: '授权未完成，请检查平台连接和设备上的系统凭据存储，再重新授权。',
  platform_unavailable: '暂时无法连接平台，连接器会自动重试。',
  listen_failed: '无法启动本机回环监听，请检查端口是否已被占用。',
  listener_closed: '本机回环监听已关闭，请重新启用连接器。',
  invalid_settings: '本机连接器设置与当前设备登记不匹配，请核对后重新启用。',
  save_failed: '无法保存本机连接器设置，请检查状态目录权限和磁盘空间。',
  update_failed: '更新失败，请检查设备网络、SaaS 发布版本与签名。',
  agent_unavailable: '管理通道暂不可用。请确认设备在线，旧版设备需升级到支持远程管理的 SaaS 客户端，再刷新状态。',
  agent_busy: '设备正在处理其他操作，请稍后重试。',
  request_id_conflict: '请求编号冲突，请刷新状态并核对设备记录。',
  result_cache_full: '平台暂时无法接收更多操作，请稍后重试。',
  invalid_request: '设备管理请求无效，请核对输入和客户端版本。',
  revision_conflict: '配置版本冲突。请刷新状态，核对最新配置后重新编辑。',
  invalid_config: '设备拒绝了配置，请检查工作区内的子目录是否存在、权限和保留天数是否有效。',
  apply_failed: '设备应用配置失败，请检查本机服务状态后刷新。',
  readonly_device: '请在「日志与更新」中更新 Agent，再切换到开发模式。',
  audit_unavailable: '设备审计服务不可用，请检查本机审计目录和磁盘空间。',
  ci_unavailable: '设备上的 GitHub Actions 服务不可用，请检查运行器配置。',
  ci_failed: '运行器操作失败，请检查仓库名称、设备上的 GitHub 授权和运行器状态。',
  pi_not_configured: '请先设置 Pi 的提供商和模型，并在设备上配置凭据。',
  pi_failed: 'Pi 请求失败，请检查设备上的模型、凭据和网络连接。',
  quota_unavailable: 'Pi 请求额度暂不可用，请检查本月用量和套餐。',
  relay_limit: '设备连接受限，请检查套餐的设备上限和平台准入设置。',
  upgrade_required: '请更新 SaaS 客户端。',
  connector_failed: '连接器启动失败，请检查本机服务和回环端口。', connector_unavailable: '连接器暂不可用，请检查本机服务。',
  authorization_required: '请先完成连接器授权。', restart_required: '配置已暂存，请重启进程。',
  agent_failed: '设备执行失败，请刷新状态并检查本机 Agent 日志。',
}));
const receipts = {
  'service.startup': '已更新登录自启设置',
  'update.apply': '已收到更新回执',
  'connector.enable': '已提交启用请求', 'connector.disable': '已提交停用请求',
  'connector.reauthorize': '已请求重新授权', 'connector.diagnose': '诊断完成',
  'config.rollback': '已提交回滚请求', 'config.preview': '已校验配置', 'service.relaunch': '已提交进程重启请求', 'service.reload': '内核已重载',
  'config.apply': '设备已接受配置', 'service.restart': '重启请求已接受',
  'ci.bind': '仓库已绑定，可刷新查看运行器状态', 'ci.unbind': '已提交移除请求',
  'pi.configure': '模型设置已保存', 'pi.reset': '已开始新对话',
};
const actions = {
  'service.startup': '更新登录自启',
  'update.apply': '更新客户端',
  'connector.enable': '启用连接器', 'connector.disable': '停用连接器',
  'connector.reauthorize': '重新授权连接器', 'connector.diagnose': '诊断连接器',
  'config.rollback': '回滚配置', 'config.preview': '校验配置', 'service.relaunch': '重启进程', 'service.reload': '重载内核',
  'config.apply': '应用配置', 'service.restart': '重启 Agent', 'ci.bind': '绑定仓库', 'ci.unbind': '移除仓库',
  'pi.configure': '保存模型', 'pi.chat': '发送消息', 'pi.reset': '新对话',
};
const size = text => new TextEncoder().encode(text).length;
const string = value => typeof value === 'string';

function supportsStudio(status, kind) {
  return ['ci', 'pi'].includes(kind) && Array.isArray(status?.capabilities) && status.capabilities.includes(kind + '.v2');
}
function validStatus(status) {
  const config = status?.config;
  return status?.role === 'agent' && string(status.version) && string(status.route) &&
    string(status.started_at) && Number.isFinite(Date.parse(status.started_at)) &&
    Number.isSafeInteger(config?.revision) && config.revision > 0 && validConfig(config) &&
    (!status.pending_config || (validConfig(status.pending_config) && status.pending_config.revision === config.revision + 1)) &&
    (status.runners === null || (Array.isArray(status.runners) && status.runners.every(r =>
      string(r?.repo) && string(r.status) && string(r.name)))) && string(status.pi?.provider) && string(status.pi.model);
}

function clearChat(keepDraft = false) {
  $('pi-messages').replaceChildren();
  $('pi-empty').hidden = false;
  if (!keepDraft) $('pi-text').value = '';
}

function appendMessage(author, text) {
  const entry = document.createElement('div');
  const label = document.createElement('strong');
  const body = document.createElement('p');
  label.textContent = author;
  body.dir = 'auto';
  body.textContent = text;
  entry.className = author === 'Pi' ? 'reply' : 'question';
  entry.append(label, body);
  $('pi-empty').hidden = true;
  $('pi-messages').append(entry);
  $('pi-history').scrollTop = $('pi-history').scrollHeight;
}

function settings(visible) {
  $('pi-form').hidden = !visible;
  $('pi-settings').setAttribute('aria-expanded', String(visible));
}

// Only a bare loopback MCP endpoint is useful here. Reject credentials, query
// strings, arbitrary paths and non-canonical host spellings before display or copy.
function localEndpoint(value) {
  if (!string(value)) return '';
  const match = /^https?:\/\/(?:127\.0\.0\.1|localhost|\[::1\]):([1-9]\d{0,4})\/mcp$/.exec(value);
  return match && Number(match[1]) <= 65535 ? value : '';
}

const validCount = n => Number.isSafeInteger(n) && n >= 0;
const milliseconds = n => `${n} ms`;
const latency = n => n === 0 ? '<1 ms' : milliseconds(n);
const duration = n => n < 1000 ? milliseconds(n) : `${n / 1000} 秒`;

function sampledLoss(pct, packets) {
  if (!validCount(packets)) return '—';
  if (!packets) return '未采样';
  if (!Number.isFinite(pct) || pct < 0 || pct > 100) return '—';
  let loss = pct.toLocaleString('zh-CN', { maximumFractionDigits: 2 });
  if (pct > 0 && pct < 0.01) loss = '<0.01';
  if (pct > 99.99 && pct < 100) loss = '>99.99';
  return `${loss}% · ${packets.toLocaleString('zh-CN')} 包`;
}

function metric(id, value, format = n => n.toLocaleString('zh-CN')) {
  $(`connector-${id}`).textContent = validCount(value) ? format(value) : '—';
}

function renderHealth(info, active, notice) {
  const quality = active && qualities.has(info.quality) ? info.quality : '';
  const retry = quality === 'cooldown' && validCount(info.retry_after_ms) ? info.retry_after_ms : null;
  $('connector-health').hidden = !quality && !validCount(info.timeouts) && !validCount(info.stall_ms);
  $('connector-health').dataset.state = quality;
  $('connector-quality').textContent = retry === 0 ? '待重试' : qualities.get(quality) || '—';
  notice('connector-retry', retry ? `上报时冷却剩余 ${duration(retry)}` : '');
  metric('stall', active && info.stall_ms ? info.stall_ms : null, duration);
  metric('timeouts', info.timeouts);

  // A failed initial probe also reports zeroes, but has no latency measurement.
  const measured = quality === 'healthy' || quality === 'degraded';
  const sample = measured || (quality && [info.quic_rtt_ms, info.jitter_ms, info.sampled_packets].some(n => validCount(n) && n > 0));
  metric('quic-rtt', sample ? info.quic_rtt_ms : null, latency);
  metric('jitter', sample ? info.jitter_ms : null, latency);
  $('connector-loss').textContent = quality ? sampledLoss(info.loss_pct, info.sampled_packets) : '—';

  // The last QUIC sample can outlive the direct route.
  const direct = measured && ['lan', 'ipv6', 'udp'].includes(info.path);
  return direct && validCount(info.quic_rtt_ms) ? `　RTT ${latency(info.quic_rtt_ms)}` : '';
}

export function setupAgent({ api, message, notice, renderTime, bytes, signOut, saveTemplate, tenant, metadataSaved, updates }) {
  const workspace = editor($('config-form'));
  function legacyModels(model = '') {
    const examples = modelShortcuts.get($('pi-provider').value) || [];
    choiceInput($('pi-model'), [['', '选择模型'], ...examples.map(id => [id, id])], model, '自定义模型…');
  }
  $('pi-provider').onchange = () => legacyModels();
  const panel = $('agent'), confirmation = $('agent-confirm');
  const tabs = [...$('agent-tabs').querySelectorAll('[role=tab]')];
  const services = new Map([['connector', '连接器'], ['ci', 'GitHub Actions'], ['pi', 'Pi 对话']]);
  const inFlight = new Set();
  // Keep only lookup metadata across device views, scoped to the signed-in page.
  const pending = new Map();
  let current, currentPoll;

  function feedback(text = '', error = '') {
    $('agent-migrate').hidden = true;
    notice('agent-feedback', text);
    notice('agent-error', error);
  }

  function recoveredReply(text = '') {
    notice('recovered-reply', text);
    $('reply-receipt').hidden = !text;
  }
  $('dismiss-reply').addEventListener('click', () => recoveredReply());

  function consentURL(target) {
    const url = new URL(target);
    const query = url.searchParams;
    const issuer = `${location.origin}/t/${tenant()}`;
    if (url.origin + url.pathname === `${issuer}/oauth/authorize` && !url.username && !url.password && !url.hash &&
        query.size === 7 && query.get('redirect_uri') === `${location.origin}/v1/connector/${tenant()}/callback` &&
        query.get('resource') === `${issuer}/mcp` && query.get('code_challenge_method') === 'S256' &&
        query.get('response_type') === 'code' && /^[A-Za-z0-9._~-]{1,512}$/.test(query.get('client_id') || '') &&
        ['state', 'code_challenge'].every(key => /^[A-Za-z0-9_-]{43}$/.test(query.get(key)))) return url.href;
  }

  function renderConnector(connector, supported = false) {
    const enabled = connector?.enabled === true;
    const state = connectorStates.get(connector?.state);
    $('connector-controls').hidden = !supported;
    $('connector-state').textContent = supported ? [state || '状态待确认', connector?.running ? '运行中' : '未运行',
      connector?.authorized ? '已授权' : '待授权'].join(' · ') : '';
    $('connector-enable').hidden = enabled;
    $('connector-disable').hidden = $('connector-reauthorize').hidden = !enabled;
    const consent = $('connector-consent');
    const link = consent.querySelector('a');
    consent.hidden = true;
    link.removeAttribute('href');
    consent.querySelector('span').textContent = '';
    let detail = '';
    if (supported) {
      if (connector?.error) detail = errors.get(connector.error) || '请运行诊断并检查设备上的连接器记录。';
      if (connector?.state === 'authorizing') {
        const expiry = Date.parse(connector.expires_at);
        let target;
        try { target = consentURL(connector.authorization_url); } catch { /* Invalid URL. */ }
        if (target && (!connector.expires_at || expiry > Date.now())) {
          link.href = target;
          consent.hidden = false;
          consent.querySelector('span').textContent = Number.isFinite(expiry) ? `有效至 ${new Date(expiry).toLocaleTimeString('zh-CN')}，授权后将自动刷新。` : '授权后将自动刷新。';
        } else detail = '授权链接不可用，请重新授权。';
      }
    }
    notice('connector-notice', detail);
    const path = paths.get(connector?.path);
    const info = path ? connector : {};
    $('connector-details').hidden = !path;
    $('connector-empty').hidden = !!path || supported;
    notice('connector-path', path);
    const active = !!path && !['connecting', 'offline'].includes(info.path);
    const summary = renderHealth(info, active, notice);
    notice('device-path', path ? `连接器 · ${path}${summary}` : '');
    $('device-path').dataset.state = $('connector-path').dataset.state = path ? info.path : '';
    const url = localEndpoint(info.url);
    $('connector-url').textContent = url || '暂不可用';
    $('copy-connector-url').hidden = !url;
    $('copy-connector-config').hidden = !url || !supported || connector?.state !== 'ready';
    // The relay comes online before the first ticket. Older agents omit stall_ms.
    const connected = active && info.stall_ms !== 0;
    metric('connect', connected ? info.connect_ms : null, milliseconds);
    metric('rtt', connected ? info.rtt_ms : null, milliseconds);
    $('connector-backup').textContent = ['wss', 'https'].includes(info.backup) ? info.backup.toUpperCase() : '—';
    metric('direct', info.direct_bytes, bytes);
    metric('relay', info.relay_bytes, bytes);
    metric('reconnects', info.reconnects);
    metric('fallbacks', info.fallbacks);
    metric('rx', info.rx_bytes, bytes);
    metric('tx', info.tx_bytes, bytes);
    const reason = fallbackReasons.get(info.reason);
    notice('connector-reason', info.reason ? `路径说明 · ${reason || '其他连接问题'}` : '');
    const trace = string(info.trace_id) && /^(?:[a-f0-9]{32}|[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12})$/i.test(info.trace_id);
    notice('connector-trace', trace ? `Trace ID · ${info.trace_id}` : '');
  }
  for (const [id, source, label] of [
    ['copy-connector-config', 'connector-url', 'MCP 配置，请在已安装 xmesh-saas 的连接器设备上使用'],
    ['copy-connector-url', 'connector-url', '本地 MCP 地址'],
    ['copy-connector', 'connector-command', '启用命令'],
  ]) {
    $(id).addEventListener('click', async () => {
      const session = current, value = $(source).textContent;
      if (!session || !value || $(id).hidden) return;
      try {
        const content = id === 'copy-connector-config' ? JSON.stringify({ mcpServers: { xmesh: { command: 'xmesh-saas', args: ['connector', 'stdio', '--server', location.origin] } } }, null, 2) : value;
        await navigator.clipboard.writeText(content);
        if (session === current) feedback(`已复制${label}`);
      } catch {
        if (session === current) feedback('', '复制失败，请选中文本手动复制。');
      }
    });
  }

  function selectTab(selected) {
    current.tab = selected;
    for (const tab of tabs) {
      tab.setAttribute('aria-selected', String(tab === selected));
      tab.tabIndex = tab === selected ? 0 : -1;
      $(tab.getAttribute('aria-controls')).hidden = tab !== selected || current.section !== 'device';
    }
    $('agent-body').scrollTop = 0;
    if (!current.busy) feedback();
  }
  // Being manageable is not being connected: a device with a saved report can be opened while offline.
  function showState(live) {
    $('agent-state').textContent = live ? '在线' : '离线';
    $('agent-state').hidden = false;
    panel.classList.toggle('online', live);
  }
  function showSection(section) {
    confirmation.close();
    current.section = section;
    if (section === 'pi' && !$('agent-body').hidden) recoveredReply();
    $('agent-title').textContent = services.get(section) || '设备详情';
    panel.querySelector('.close').setAttribute('aria-label', section === 'connector' ? '返回连接器列表' : '返回设备列表');
    $('agent-tabs').hidden = section !== 'device' || $('agent-body').hidden;
    $('agent-links').hidden = section !== 'device' || !current.live;
    for (const key of services.keys()) $('agent-' + key).hidden = key !== section;
    selectTab(current.tab || tabs[0]);
  }
  for (const tab of tabs) tab.addEventListener('click', () => selectTab(tab));
  $('agent-tabs').addEventListener('keydown', event => {
    const i = tabs.indexOf(event.target);
    const next = { ArrowLeft: i - 1, ArrowRight: i + 1, Home: 0, End: tabs.length - 1 }[event.key];
    if (!Number.isInteger(next)) return;
    event.preventDefault();
    const tab = tabs[(next + tabs.length) % tabs.length];
    selectTab(tab);
    tab.focus();
  });

  function configControls() {
    if (!current?.status) return;
    const conflict = current.conflict;
    const dirty = workspace.changed(current.status.config);
    const changes = $('device-changes');
    changes.hidden = !dirty || conflict;
    changes.textContent = changes.hidden ? '' : differences(current.status.config, workspace.read()).join('\n');
    $('config-conflict').hidden = !conflict;
    $('config-revert').textContent = conflict ? '载入最新配置' : '还原';
    const blocked = current.busy || pending.has(current.id);
    updateStatus(current, blocked);
    updates.detail(current, blocked);
    const staged = !!current.status.pending_config;
    $('device-rollback').disabled = blocked || dirty || (!staged && current.status.config.revision <= 1);
    $('service-startup').disabled = blocked || dirty || !current.status.startup?.supported;
    $('service-relaunch').disabled = blocked || dirty || current.ciBusy || !!current.restart;
    const developer = $('config-form').querySelector('[value=developer]');
    // Only older Agents report a local ceiling. Updating keeps their
    // effective mode read-only until the owner explicitly applies a change.
    const legacy = current.status.readonly_lock === true;
    developer.disabled = blocked || legacy;
    $('access-help').hidden = !legacy;
    $('access-update').disabled = blocked;
    if (legacy) developer.setAttribute('aria-describedby', 'access-help');
    else developer.removeAttribute('aria-describedby');
    $('config-revert').disabled = blocked || (!dirty && !conflict);
    $('config-apply').disabled = blocked || staged || conflict || !dirty;
  }

  function showPending(operation) {
    $('agent-pending').hidden = !operation;
    if (!operation) return notice('pending-state');
    const running = operation.state === 'running';
    const detail = running ? '正在执行，请稍后查询结果。' : operation.state === 'unknown'
      ? '结果未知。请稍后查询，或刷新状态并核对设备记录，避免重复提交。'
      : '结果待确认。请查询上次操作的结果，避免重复提交。';
    notice('pending-state', `「${actions[operation.action]}」${detail}`);
    $('dismiss-result').hidden = running;
  }

  function lock(busy) {
    current.busy = busy;
    for (const control of panel.querySelectorAll('button:not(.close), input, textarea, select')) control.disabled = busy;
    if (!busy) {
      const operation = pending.get(current.id);
      showPending(operation);
      if (operation) {
        for (const control of $('agent-body').querySelectorAll('form button, input, textarea, select, #connector-controls button, .unbind, #agent-restart, #pi-reset')) control.disabled = true;
      }
    }
    if (busy) $('agent-refresh').setAttribute('aria-busy', 'true');
    else $('agent-refresh').removeAttribute('aria-busy');
    configControls();
  }

  function confirmAction(title, text, label, action, input = {}) {
    current.confirmation = { action, input };
    $('confirm-title').textContent = title;
    $('confirm-text').textContent = text;
    $('agent-continue').textContent = label;
    confirmation.showModal();
  }
  $('agent-continue').addEventListener('click', () => {
    if (!confirmation.open || !current?.confirmation || current.busy) return;
    const { action, input } = current.confirmation;
    current.confirmation = null;
    confirmation.close();
    if (action === 'dismiss') {
      pending.delete(current.id);
      lock(false);
      feedback('已结束结果跟踪，请按设备的实际状态继续操作。');
      return;
    }
    void run(action, input);
  });

  function runnerRow({ repo, name, status }) {
    const row = $('runner-row').content.firstElementChild.cloneNode(true);
    row.querySelector('strong').textContent = repo;
    row.querySelector('small').textContent = name;
    const state = row.querySelector('.runner-state');
    state.textContent = runnerLabels.get(status) || status || '状态未知';
    state.title = status;
    state.classList.toggle('healthy', /^(online|running|idle|ready|busy)$/i.test(status));
    state.classList.toggle('problem', ['broken', 'backoff'].includes(status));
    const button = row.querySelector('.unbind');
    button.hidden = status === 'removing';
    button.setAttribute('aria-label', `移除 ${repo}`);
    button.addEventListener('click', () => confirmAction('移除仓库绑定？',
      `移除后，${repo} 将不能再通过此绑定向这台设备分配工作流。`, '确认移除', 'ci.unbind', { repo }));
    return row;
  }

  function renderSettings(status, supported) {
    current.v2 = supported;
    $('browse-folders').hidden = !supported || !current.device.online || !status.workspace || !Array.isArray(status.tools) || !status.tools.includes('fs.list');
    current.ciBusy = status.runners?.some(r => ['busy', 'running'].includes(r.status)) || false;
    $('device-settings').hidden = $('device-scope').hidden = !supported;
    if (supported && status.pending_config) $('device-settings').open = true;
    if (!supported) return;
    $('device-platform').textContent = [status.platform, status.arch].filter(string).join(' · ') || '—';
    $('device-root').textContent = status.workspace || '—';
    $('device-fingerprint').textContent = status.certificate_fingerprint || '—';
    const startup = status.startup;
    $('service-startup').hidden = !startup?.supported;
    $('service-startup').textContent = startup?.enabled ? '关闭登录自启' : '开启登录自启';
    $('startup-status').textContent = startup?.supported
      ? `登录自启${startup.enabled ? '已开启' : '已关闭'} · ${startup.recovery ? '异常自动恢复' : '手动恢复'}`
      : startup ? '由外部启动项管理' : '状态未知';
    $('device-files').textContent = status.device_files ? '当前用户可访问的目录' : '工作区内';
    $('device-terminal').textContent = status.terminal_allowed ? '开发模式已启用' :
      status.terminal_approved ? '切换到开发后可用' :
      status.terminal_approved === false ? '本机未授权' : status.terminal_allowed === false ? '未启用' : '请更新 Agent';
    const staged = status.pending_config;
    $('device-rollback').textContent = staged ? '撤销待重启配置' : '回滚配置';
    notice('staged-changes', staged ? `待重启版本 ${staged.revision} · 当前生效版本 ${status.config.revision}\n${differences(status.config, staged).join('\n')}` : '');
    $('service-note').textContent = current.ciBusy ? 'CI 作业执行中，作业完成后刷新再重启。' : '重启进程会短暂中断连接。';
  }

  function render(status) {
    const previous = current.status;
    const { config, pi } = status;
    $('agent-version').textContent = status.version;
    $('agent-route').textContent = status.route === 'relay' ? '仅云端中继' : ['private-direct', 'auto'].includes(status.route) ? '自动连接（推荐）' : '—';
    const capabilities = Array.isArray(status.capabilities) ? status.capabilities : [];
    renderConnector(status.connector, capabilities.includes('connector.v2'));
    $('config-form').querySelector('.advanced').hidden = !capabilities.includes('config.v2');
    renderSettings(status, capabilities.includes('config.v2'));
    renderTime($('agent-started'), status.started_at);
    $('agent-revision').textContent = `版本 ${config.revision}`;
    // A repository or Pi update also reads status. Keep independent drafts and never
    // rebase an old access choice onto a different device revision automatically.
    if (!previous || current.accepted === 'config.apply' || (!current.conflict && !workspace.changed(previous.config))) {
      workspace.show(config);
      current.conflict = false;
    } else if (config.revision !== previous.config.revision) {
      current.conflict = true;
    }
    const runners = status.runners ?? [];
    $('runners').replaceChildren(...runners.map(runnerRow));
    $('runner-count').textContent = `${runners.length} 个仓库`;
    $('runner-empty').hidden = runners.length > 0;
    const configured = pi.provider && pi.model;
    if (previous && (previous.pi.provider !== pi.provider || previous.pi.model !== pi.model)) clearChat(true);
    $('pi-current').textContent = configured ? `${pi.provider} / ${pi.model}` : '待配置模型';
    if (!previous || current.accepted === 'pi.configure' ||
        ($('pi-provider').value === previous.pi.provider && $('pi-model').value === previous.pi.model)) {
      $('pi-provider').value = pi.provider;
      legacyModels(pi.model);
    }
    if (!previous || current.accepted === 'pi.configure') settings(!configured);
    current.status = status;
    current.accepted = null;
    $('agent-tabs').hidden = current.section !== 'device';
    $('agent-body').hidden = false;
  }

  function active(session) {
    return current === session && !session.controller.signal.aborted;
  }

  // Hold the device lock through the status readback. Reject concurrent clicks
  // and other tabs immediately, since queuing a second write could replay it.
  async function run(action = 'status', input = {}) {
    const session = current;
    if (!session || session.busy || !active(session)) return;
    if (action === 'lookup' && !pending.has(session.id)) return;
    if (action !== 'status' && action !== 'lookup' && ($('agent-body').hidden || pending.has(session.id))) return;
    if (inFlight.has(session.id)) return feedback('', errors.get('agent_busy'));
    inFlight.add(session.id);
    // A preview is relevant only to the view that requested it, including time
    // spent waiting for the cross-tab lock. Device mutations keep their receipts.
    const view = session.view;
    const stalePreview = () => action === 'config.preview' && session.view !== view;
    lock(true);
    try {
      if (navigator.locks) {
        await navigator.locks.request(`xmesh-agent:${session.id}`, { ifAvailable: true }, grant => {
          if (!active(session) || stalePreview()) return;
          if (!grant) return feedback('', '其他页面正在管理这台设备，请稍后刷新状态。');
          return execute(session, action, input, stalePreview);
        });
      } else await execute(session, action, input, stalePreview);
    } catch {
      if (active(session) && !stalePreview()) feedback('', '设备管理暂不可用，请刷新状态核对操作结果。');
    } finally {
      inFlight.delete(session.id);
      if (active(session)) {
        lock(false);
        if (action === 'pi.chat') $('pi-text').focus();
      }
    }
  }

  function acknowledged(action, result) {
    if (action === 'service.startup') return result?.supported === true && typeof result.enabled === 'boolean';
    if (action === 'update.apply') return validUpdate(result);
    if (action === 'service.relaunch') return result?.ok === true && result.restarting === true;
    if (action.startsWith('connector.')) return result?.ok === true || connectorStates.has(result?.connector?.state ?? result?.state);
    return action === 'pi.chat' ? string(result?.text) && !!result.text.trim() : result?.ok === true;
  }

  async function lookup(session, operation) {
    feedback('正在查询上次操作的结果…');
    const { state, result, error } = await api('agent/result', {
      device_id: session.id, request_id: operation.request_id,
    }, { signal: session.controller.signal });
    if (!active(session)) return;
    if (state === 'running' || state === 'unknown') {
      operation.state = state;
      feedback();
      return;
    }
    if (state === 'complete' && string(error) && error && result == null) {
      pending.delete(session.id);
      throw Object.assign(new Error(), { code: error, action: operation.action });
    }
    if (state !== 'complete' || error || !acknowledged(operation.action, result)) {
      feedback('', '平台返回的操作结果不完整，请稍后再次查询。');
      return;
    }
    return result;
  }

  // Submit each mutation once. An interruption can only trigger a receipt lookup.
  async function submit(session, action, input) {
    const operation = { action, request_id: requestID() };
    pending.set(session.id, operation);
    try {
      const { result } = await api('agent', { device_id: session.id, ...operation, input }, {
        signal: session.controller.signal, timeoutMs: 90000,
      });
      if (acknowledged(action, result)) return result;
    } catch (error) {
      if (!active(session)) return;
      const interrupted = !error.status || error.status >= 500 || error.status === 408 || ['request_running', 'result_unknown'].includes(error.code);
      if (!interrupted) {
        pending.delete(session.id);
        throw error;
      }
    }
    if (active(session)) return lookup(session, operation);
  }

  async function preview(session, input, stalePreview) {
    const { result } = await api('agent', { device_id: session.id, action: 'config.preview', request_id: requestID(), input }, {
      signal: session.controller.signal, timeoutMs: 90000,
    });
    if (!active(session)) return;
    if (stalePreview()) return feedback();
    if (result?.ok !== true) return feedback('', '请重新校验配置。');
    if (result.mode === 'unchanged') return feedback('设备已使用这份配置。');
    const stage = result.mode === 'process_restart';
    if ((!stage && result.mode !== 'runtime_reload') || result.revision !== input.revision + 1 || result.restart_required !== stage) {
      return feedback('', '设备返回的变更计划不完整，请刷新状态后重试。');
    }
    feedback();
    let effect = stage ? '暂存后需单独重启进程才能生效。' : '应用时将重载内核。';
    if (session.status.config.access !== input.access) {
      effect += '生效时将断开已有工具连接和终端会话。';
      if (input.access === 'developer') {
        effect += '获授权的 MCP 客户端可直接以设备当前用户身份运行命令，不逐次询问。';
        if (session.status.device_files) effect += '文件管理可编辑当前用户有权限的其他目录。';
        if (session.status.terminal_approved) effect += '平台允许时，终端将以设备当前用户身份运行 Shell。';
      }
    }
    confirmAction(`${stage ? '暂存' : '应用'}配置版本 ${result.revision}？`,
      [effect, ...differences(session.status.config, input)].join('\n'), stage ? '确认暂存' : '确认应用', 'config.apply', input);
  }

  // A relaunch receipt precedes the process exit. Poll only status, never the mutation.
  async function readStatus(session, relaunch) {
    const signal = session.controller.signal;
    for (let attempt = 0; active(session); attempt++) {
      if (attempt) await new Promise(resolve => setTimeout(resolve, 1200));
      signal.throwIfAborted();
      const last = !relaunch || attempt >= 7;
      try {
        const { result } = await api('agent', { device_id: session.id, action: 'status', input: {} }, {
          signal, timeoutMs: relaunch ? 4000 : 90000,
        });
        if (last || result?.started_at !== session.restart?.started) return result;
      } catch (error) {
        if (last || (error.status && !['agent_unavailable', 'agent_busy'].includes(error.code))) throw error;
      }
    }
  }

  function readback(session, status) {
    const { restart, plan } = session;
    if (restart) {
      if (status.started_at === restart.started) return feedback('', '进程重启尚未确认，请稍后刷新状态。');
      session.restart = null;
      if (restart.version && status.version !== restart.version) {
        return feedback('', `设备已上线，当前版本 ${status.version}，请核对目标版本 ${restart.version}。`);
      }
      if (status.config.revision !== restart.config.revision || differences(restart.config, status.config).length || status.pending_config) {
        return feedback('', `设备已重新上线，当前配置版本 ${status.config.revision}，请核对目标版本 ${restart.config.revision} 和设备记录。`);
      }
      if (restart.version) return feedback(`更新完成，已确认版本 ${status.version}。`);
      return feedback(`进程已重启，已确认配置版本 ${status.config.revision}。`);
    }
    if (plan) {
      session.plan = null;
      const target = status.pending_config || status.config;
      if (target.revision !== plan.revision || (plan.input && differences(plan.input, target).length)) {
        return feedback('', '设备回读与变更计划不一致，请核对生效配置及设备记录。');
      }
      return feedback(status.pending_config ? `已暂存版本 ${target.revision}，请重启进程。` : `已确认生效配置版本 ${target.revision}。`);
    }
    feedback(receipts[session.accepted]);
  }

  async function execute(session, action, input, stalePreview) {
    let reading = action === 'status';
    feedback(reading ? '正在读取设备状态…' : action === 'pi.chat' ? '正在等待 Pi 回复…' : '设备正在处理请求…');
    try {
      if (action === 'update.check') {
        session.release = null;
        const { result } = await api('agent', { device_id: session.id, action, request_id: requestID(), input: updates.checkInput(session) }, {
          signal: session.controller.signal, timeoutMs: 90000,
        });
        if (!active(session)) return;
        if (!validUpdate(result) || result.restarting || result.current !== session.status.version) {
          return feedback('', '请核对发布签名与设备版本，再检查更新。');
        }
        session.release = result;
        return feedback('设备已验证 SaaS 发布签名。');
      }
      if (action === 'config.preview') return await preview(session, input, stalePreview);
      if (!reading) {
        const operation = pending.get(session.id);
        const result = operation ? await lookup(session, operation) : await submit(session, action, input);
        if (!active(session) || !result) return;
        if (operation) action = operation.action;
        if (action === 'pi.chat') {
          if ($('pi-text').value) appendMessage('你', $('pi-text').value);
          appendMessage('Pi', result.text);
          $('pi-text').value = '';
          if (operation && (session.section !== 'pi' || $('agent-body').hidden)) {
            recoveredReply(result.text);
            feedback();
          } else feedback(session.section === 'pi' ? '' : 'Pi 已回复，可在对话中查看。');
          pending.delete(session.id);
          return;
        }
        pending.delete(session.id);
        session.accepted = action;
        if (action === 'update.apply') {
          session.release = null;
          if (!result.restarting) {
            session.accepted = null;
            return feedback('', '更新尚未重启，请刷新状态并核对版本。');
          }
        }
        if (['service.relaunch', 'update.apply'].includes(action) && session.status) {
          session.restart = { started: session.status.started_at, config: session.status.pending_config || session.status.config,
            version: action === 'update.apply' ? result.latest : null };
        }
        if (session.v2 && ['config.apply', 'config.rollback'].includes(action)) {
          session.plan = { revision: result.revision, input: action === 'config.apply' && !operation ? input : null };
        }
        if (action === 'pi.reset') clearChat();
        if (action === 'ci.bind') $('repo').value = '';
        reading = true;
        feedback(`${receipts[action]}，正在刷新状态…`);
      }
      const result = await readStatus(session, ['service.relaunch', 'update.apply'].includes(action) && !!session.restart);
      if (!active(session)) return;
      if (!validStatus(result)) {
        $('agent-tabs').hidden = $('agent-body').hidden = true;
        renderConnector();
        return feedback('', '设备状态不完整，请检查客户端版本后刷新。');
      }
      readback(session, result);
      render(result);
      // A direct service link may arrive before we know the Agent's capabilities.
      if (supportsStudio(result, session.section)) session.view.open(session.section, session.id);
    } catch (error) {
      if (!active(session)) return;
      if (error.status === 401) return signOut('登录已过期，请重新登录。');
      if (stalePreview()) return feedback();
      if (error.code === 'unknown_device') pending.delete(session.id);
      if (!reading && pending.has(session.id)) {
        return feedback('', [404, 405, 501].includes(error.status)
          ? '当前平台暂不支持查询操作结果，请刷新状态并核对设备记录。'
          : '暂时无法查询操作结果，请检查网络后再次查询。');
      }
      if (error.code === 'pi_not_configured') settings(true);
      if (error.code === 'revision_conflict') session.conflict = true;
      const unsupported = [404, 405, 501].includes(error.status) && error.code !== 'unknown_device';
      const detail = unsupported ? '当前版本暂不支持设备管理，请升级平台和 SaaS 客户端后刷新。'
        : ciFailure(error.code, error.action || action) || errors.get(error.code) || message(error);
      if (reading || unsupported || ['unknown_device', 'agent_unavailable', 'revision_conflict'].includes(error.code)) {
        $('agent-tabs').hidden = $('agent-body').hidden = true;
        renderConnector();
      }
      const prefix = session.accepted ? `${receipts[session.accepted]}，状态尚未同步。` : '';
      feedback('', prefix + detail);
      $('agent-migrate').hidden = !!session.status || pending.has(session.id) || error.code !== 'agent_unavailable' || $('launch').hidden;
    }
  }

  function invalid(field, reason) {
    feedback('', reason);
    $(field).focus();
  }
  for (const [op, hint] of Object.entries({
    enable: '设备将启用本地 MCP 服务，按提示完成账号授权。',
    disable: '正在使用此连接器的本地客户端会断开连接。',
    reauthorize: '设备将重新申请账号授权，现有连接可能中断。',
    diagnose: '',
  })) {
    const action = `connector.${op}`;
    $(`connector-${op}`).addEventListener('click', () => {
      if (hint) confirmAction(`${actions[action]}？`, `${$('agent-name').textContent} · ${hint}`, '确认', action);
      else void run(action);
    });
  }
  $('profile-form').addEventListener('submit', async event => {
    event.preventDefault();
    const session = current;
    if (!session || session.busy) return;
    const { device, view } = session;
    const revision = device.metadata?.revision || 0;
    lock(true);
    try {
      const data = profileData();
      const { item } = await view.control({ op: 'metadata', id: session.id, revision, data }, session.controller.signal);
      if (!active(session)) return;
      if (item?.revision !== revision + 1) throw new Error();
      device.metadata = item;
      device.name = item.name || session.originalName || session.id;
      $('agent-name').textContent = device.name;
      profile(device, view.devices());
      metadataSaved(device);
      feedback(`已保存资料版本 ${item.revision}。`);
    } catch (error) {
      if (active(session)) {
        if (error instanceof RangeError) $('profile-form').querySelector('details').open = true;
        feedback('', error.code === 'revision_conflict' ? '设备资料已更新。请保留草稿，返回列表刷新后重新编辑。'
          : error instanceof RangeError ? error.message : view.message(error));
      }
    } finally {
      if (active(session)) lock(false);
    }
  });
  $('device-audit').addEventListener('click', () => current.view.open('audit', current.id));
  $('diagnostic-export').addEventListener('click', () => diagnostic(current.status));
  $('access-update').addEventListener('click', () => {
    selectTab($('tab-maintenance'));
    $('update-check').focus();
  });
  $('update-check').addEventListener('click', () => run('update.check'));
  $('update-apply').addEventListener('click', () => updates.single(current) || confirmAction('安装最新签名版本？',
    `${$('agent-name').textContent} · 当前 ${current.status.version}，检查到 ${current.release.latest}。设备将重新验签、安装最新发布版本并重启。`,
    '确认更新', 'update.apply'));
  $('agent-refresh').addEventListener('click', () => {
    if (panel.dataset.view !== 'monitor') void run();
  });
  $('agent-links').addEventListener('click', event => {
    const kind = event.target.closest('[data-open]')?.dataset.open;
    if (kind && current?.live) current.view.open(kind, current.id);
  });
  $('check-result').addEventListener('click', () => run('lookup'));
  $('dismiss-result').addEventListener('click', () => confirmAction('结束结果跟踪？',
    '请先确认设备上的执行记录。结束跟踪后，本页将清除查询编号，已提交的操作可能仍在执行。', '结束跟踪', 'dismiss'));
  $('config-form').addEventListener('input', configControls);
  $('browse-folders').addEventListener('click', () => {
    const session = current;
    browseFolders(session.id, session.status, session.controller.signal, path => {
      if (!active(session) || session.section !== 'device') return;
      workspace.chooseDirectory(path, session.status.config.directory);
      configControls();
    }, signOut);
  });
  $('config-revert').addEventListener('click', () => {
    workspace.show(current.status.config);
    current.conflict = false;
    configControls();
    feedback();
  });
  function withConfig(apply) {
    const problem = workspace.validate();
    if (problem) {
      feedback('', problem[1]);
      return problem[0].focus();
    }
    apply(workspace.read());
  }
  $('config-copy').addEventListener('click', () => withConfig(saveTemplate));
  $('config-form').addEventListener('submit', event => {
    event.preventDefault();
    if ($('config-apply').disabled) return;
    withConfig(config => run(current.v2 ? 'config.preview' : 'config.apply', { revision: current.status.config.revision, ...config }));
  });
  $('device-rollback').addEventListener('click', () => {
    const { config, pending_config } = current.status;
    confirmAction(pending_config ? '撤销待重启配置？' : '回滚配置？', pending_config
      ? `撤销暂存版本 ${pending_config.revision}，保留当前生效版本 ${config.revision}。`
      : `将上一个版本的设置恢复为新版本。网络与连接器设置可能需要重启进程。`, '确认', 'config.rollback', { revision: config.revision });
  });
  $('service-startup').addEventListener('click', () => {
    const startup = current?.status?.startup;
    if (!startup?.supported) return;
    const label = $('service-startup').textContent;
    confirmAction(`${label}？`, '下次登录系统时生效，当前连接保持运行。', label, 'service.startup', { enabled: !startup.enabled });
  });
  $('service-relaunch').addEventListener('click', () => confirmAction('重启后台进程？',
    `${$('agent-name').textContent} 将短暂离线。重新上线后将核对配置版本 ${(current.status.pending_config || current.status.config).revision}。`,
    '确认重启', 'service.relaunch'));
  $('agent-restart').addEventListener('click', () => current.v2
    ? confirmAction('重载内核？', '将使用当前生效配置重新加载运行内核，已暂存的配置仍需重启进程。', '确认重载', 'service.reload')
    : confirmAction('重启 Agent？',
    `设备 ${$('agent-name').textContent} 的连接可能短暂中断。重启将使用已应用的配置。`, '确认重启', 'service.restart'));
  $('repo-form').addEventListener('submit', event => {
    event.preventDefault();
    const repo = $('repo').value.trim();
    if (!/^[a-z\d](?:[a-z\d-]{0,37}[a-z\d])?\/[\w.-]{1,100}$/i.test(repo) || /\/\.{1,2}$|\.git$/i.test(repo) || repo.split('/')[0].includes('--')) {
      return invalid('repo', '请输入 owner/repo 格式的 GitHub 仓库名，省略 .git 后缀。');
    }
    void run('ci.bind', { repo });
  });
  $('pi-settings').addEventListener('click', () => settings($('pi-form').hidden));
  $('pi-form').addEventListener('submit', event => {
    event.preventDefault();
    const provider = $('pi-provider').value.trim(), model = $('pi-model').value.trim();
    if (!/^[a-z\d-]{1,64}$/i.test(provider) || provider.startsWith('sk-')) return invalid('pi-provider', '请填写设备支持的提供商标识，如 openai。');
    if (!/^[a-z\d][\w.-]*(?:[/:][a-z\d][\w.-]*)*$/i.test(model) || model.startsWith('sk-') || model.length > 160) {
      return invalid($('pi-model').closest('.custom-value').hidden ? 'pi-model-choice' : 'pi-model', '请选择模型或填写有效的模型标识，最多 160 个字符。');
    }
    void run('pi.configure', { provider, model });
  });
  $('pi-reset').addEventListener('click', () => confirmAction('开始新对话？',
    '这会重置设备上 Pi 的对话上下文，并清空本页消息和草稿。', '开始新对话', 'pi.reset'));
  $('pi-text').addEventListener('keydown', event => {
    if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
      event.preventDefault();
      $('chat-form').requestSubmit();
    }
  });
  $('chat-form').addEventListener('submit', event => {
    event.preventDefault();
    const text = $('pi-text').value;
    if (!text.trim() || size(text) > 16384) return invalid('pi-text', '请输入消息，单条消息最多 16 KiB。');
    void run('pi.chat', { text });
  });

  function close() {
    if (!current) return;
    current.controller.abort();
    if (current?.busy) lock(false);
    current = null;
    confirmation.close();
    panel.hidden = true;
    panel.dispatchEvent(new Event('close'));
    $('agent-tabs').hidden = $('agent-body').hidden = $('agent-links').hidden = $('agent-state').hidden = true;
    for (const form of panel.querySelectorAll('form')) form.reset();
    for (const id of ['agent-name', 'agent-id', 'agent-version', 'agent-route', 'agent-revision', 'runner-count', 'pi-current', 'confirm-text']) {
      $(id).textContent = '';
    }
    $('agent-id').removeAttribute('title');
    $('agent-started').textContent = '';
    $('agent-started').removeAttribute('datetime');
    $('agent-started').removeAttribute('title');
    for (const id of ['profile-id', 'profile-revision', 'log-retention', 'active-tools', 'update-current', 'update-latest', 'update-note', 'update-signature', 'device-changes', 'device-platform', 'device-root', 'device-terminal', 'device-files', 'staged-changes', 'service-note']) $(id).textContent = '';
    clearInterval(currentPoll);
    for (const details of panel.querySelectorAll('details')) details.open = false;
    for (const select of panel.querySelectorAll('select[name$="_choice"]')) select.replaceChildren();
    $('profile-tags').replaceChildren();
    $('access-help').hidden = true;
    $('config-form').querySelector('[value=developer]').removeAttribute('aria-describedby');
    $('runners').replaceChildren();
    recoveredReply();
    renderConnector();
    showPending();
    clearChat();
    feedback();
  }

  window.addEventListener('pagehide', close);
  return {
    hasPending: id => pending.has(id),
    needsPanel: (id, kind) => current?.id !== id || !supportsStudio(current.status, kind),
    // The studio owns its own requests. Keep the device form and pending receipts
    // alive until the user leaves this device, even while its panel is hidden.
    suspend(id, view) {
      if (current?.id !== id) return close();
      confirmation.close();
      current.section = 'studio';
      current.view = view;
      panel.hidden = true;
    },
    open(id, name, shortID, online, section, device, view, focus) {
      if (current?.id === id) {
        const refresh = panel.hidden || $('agent-body').hidden;
        panel.hidden = false;
        current.view = view;
        current.live = !!device.online;
        showState(current.live);
        showSection(section);
        if (online && !current.busy && refresh) void run();
        return;
      }
      if (current) close();
      current = { id, device, view, live: !!device.online, originalName: device.metadata?.name ? null : device.name, controller: new AbortController() };
      profile(device, view.devices());
      showPending(pending.get(id));
      $('agent-name').textContent = name;
      $('agent-id').textContent = shortID;
      $('agent-id').title = id;
      showState(current.live);
      showSection(section);
      panel.hidden = false;
      if (online) {
        void run().then(() => {
          if (focus !== 'access' || current?.view !== view || panel.hidden || $('agent-config').hidden || pending.has(id)) return;
          const access = $('config-form').querySelector('[name=access]:checked:enabled');
          if (!access || !access.getClientRects().length) return;
          access.focus({ preventScroll: true });
          access.closest('fieldset').scrollIntoView({ block: 'center' });
        });
        currentPoll = setInterval(() => {
          if (!document.hidden && !panel.hidden && current.section === 'connector' && !confirmation.open && !$('connector-controls').hidden &&
              !current.busy && !pending.has(current.id)) void run();
        }, 15000);
      }
      else {
        lock(false);
        feedback('设备已离线，可向平台查询上次操作的结果。');
      }
    },
    clearRequests(id) {
      if (id) pending.delete(id);
      else pending.clear();
    },
    close,
  };
}
