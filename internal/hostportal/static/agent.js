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
  agent_unavailable: '管理通道暂不可用。请确认设备在线，旧版设备需升级到支持远程管理的 SaaS 客户端，再刷新状态。',
  agent_busy: '设备正在处理其他操作，请稍后重试。',
  request_id_conflict: '请求编号冲突，请刷新状态并核对设备记录。',
  result_cache_full: '平台暂时无法接收更多操作，请稍后重试。',
  invalid_request: '设备管理请求无效，请核对输入和客户端版本。',
  revision_conflict: '配置版本冲突。请刷新状态，核对最新配置后重新编辑。',
  invalid_config: '设备拒绝了配置，请检查工作区内的子目录是否存在、权限和保留天数是否有效。',
  apply_failed: '设备应用配置失败，请检查本机服务状态后刷新。',
  readonly_device: '设备本地策略限制了此操作，请在设备上检查权限。',
  audit_unavailable: '设备审计服务不可用，请检查本机审计目录和磁盘空间。',
  ci_unavailable: '设备上的 GitHub Actions 服务不可用，请检查运行器配置。',
  ci_not_allowed: '设备未授权此仓库，请核对私有仓库名称和设备上的允许列表。',
  ci_failed: '运行器操作失败，请检查仓库名称、设备上的 GitHub 授权和运行器状态。',
  pi_not_configured: '请先设置 Pi 的提供商和模型，并在设备上配置凭据。',
  pi_failed: 'Pi 请求失败，请检查设备上的模型、凭据和网络连接。',
  quota_unavailable: 'Pi 请求额度暂不可用，请检查本月用量和套餐。',
  relay_limit: '设备连接受限，请检查套餐的设备上限和平台准入设置。',
  agent_failed: '设备执行失败，请刷新状态并检查本机 Agent 日志。',
}));
const receipts = {
  'config.apply': '设备已接受配置', 'service.restart': '重启请求已接受',
  'ci.bind': '仓库已绑定，可刷新查看运行器状态', 'ci.unbind': '已提交移除请求',
  'pi.configure': '模型设置已保存', 'pi.reset': '已开始新对话',
};
const actions = {
  'config.apply': '应用配置', 'service.restart': '重启 Agent', 'ci.bind': '绑定仓库', 'ci.unbind': '移除仓库',
  'pi.configure': '保存模型', 'pi.chat': '发送消息', 'pi.reset': '新对话',
};
const requestID = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
const size = text => new TextEncoder().encode(text).length;
const string = value => typeof value === 'string';

// Match saaswire.Config and fs.ValidPath. The Agent resolves the actual workspace on the device.
function validDirectory(path) {
  return size(path) <= 512 && !/[\\:\0\r\n\t$]/.test(path) && !path.includes('%USERPROFILE%') &&
    (path === '.' || path.split('/').every(part => part !== '' && part !== '.' && part !== '..'));
}

function validStatus(status) {
  const config = status?.config;
  return status?.role === 'agent' && string(status.version) && string(status.route) &&
    string(status.started_at) && Number.isFinite(Date.parse(status.started_at)) &&
    Number.isSafeInteger(config?.revision) && config.revision > 0 && string(config.directory) && validDirectory(config.directory) &&
    ['readonly', 'developer'].includes(config.access) && Number.isInteger(config.retention_days) && config.retention_days >= 1 && config.retention_days <= 365 &&
    (status.runners === null || (Array.isArray(status.runners) && status.runners.every(r =>
      string(r?.repo) && string(r.status) && string(r.name)))) && string(status.pi?.provider) && string(status.pi.model);
}

function showConfig(config) {
  $('agent-directory').value = config.directory;
  $('agent-retention').value = config.retention_days;
  $('config-form').elements.access.value = config.access;
}

function readConfig(revision) {
  return {
    revision, directory: $('agent-directory').value, access: $('config-form').elements.access.value,
    retention_days: $('agent-retention').valueAsNumber,
  };
}

function configChanged(config) {
  const draft = readConfig(config.revision);
  return draft.access !== config.access || draft.directory !== config.directory || draft.retention_days !== config.retention_days;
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

export function setupAgent({ api, message, notice, renderTime, bytes, signOut }) {
  const dialog = $('agent'), confirmation = $('agent-confirm');
  const tabs = [...$('agent-tabs').querySelectorAll('[role=tab]')];
  const inFlight = new Set();
  // Keep only lookup metadata across dialog closes, scoped to the signed-in page.
  const pending = new Map();
  let current;

  function feedback(text = '', error = '') {
    $('agent-migrate').hidden = true;
    notice('agent-feedback', text);
    notice('agent-error', error);
  }

  function renderConnector(connector) {
    const path = paths.get(connector?.path);
    const info = path ? connector : {};
    $('connector-details').hidden = !path;
    $('connector-empty').hidden = !!path;
    notice('connector-path', path);
    const active = !!path && !['connecting', 'offline'].includes(info.path);
    const summary = renderHealth(info, active, notice);
    notice('device-path', path ? `连接器 · ${path}${summary}` : '');
    $('device-path').dataset.state = $('connector-path').dataset.state = path ? info.path : '';
    const url = localEndpoint(info.url);
    $('connector-url').textContent = url || '暂不可用';
    $('copy-connector-url').hidden = !url;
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
  for (const [id, source, label] of [['copy-connector-url', 'connector-url', '本地 MCP 地址'], ['copy-connector', 'connector-command', '启用命令']]) {
    $(id).addEventListener('click', async () => {
      const session = current, value = $(source).textContent;
      if (!session || !value || $(id).hidden) return;
      try {
        await navigator.clipboard.writeText(value);
        if (session === current) feedback(`已复制${label}`);
      } catch {
        if (session === current) feedback('', '复制失败，请选中文本手动复制。');
      }
    });
  }

  function selectTab(selected) {
    for (const tab of tabs) {
      tab.setAttribute('aria-selected', String(tab === selected));
      tab.tabIndex = tab === selected ? 0 : -1;
      $(tab.getAttribute('aria-controls')).hidden = tab !== selected;
    }
    $('agent-body').scrollTop = 0;
    feedback();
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
    const dirty = configChanged(current.status.config);
    $('config-conflict').hidden = !conflict;
    $('config-revert').textContent = conflict ? '载入最新配置' : '还原';
    const blocked = current.busy || pending.has(current.id);
    $('config-revert').disabled = blocked || (!dirty && !conflict);
    $('config-apply').disabled = blocked || conflict || !dirty;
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
    for (const control of dialog.querySelectorAll('button:not(.close), input, textarea')) control.disabled = busy;
    if (!busy) {
      const operation = pending.get(current.id);
      showPending(operation);
      if (operation) {
        for (const control of $('agent-body').querySelectorAll('form button, input, textarea, .unbind, #agent-restart, #pi-reset')) control.disabled = true;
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

  function render(status) {
    const previous = current.status;
    const { config, pi } = status;
    notice('recovered-reply');
    $('agent-version').textContent = status.version;
    $('agent-route').textContent = status.route === 'relay' ? '仅云端中继' : ['private-direct', 'auto'].includes(status.route) ? '自动连接（推荐）' : '—';
    renderConnector(status.connector);
    renderTime($('agent-started'), status.started_at);
    $('agent-revision').textContent = `版本 ${config.revision}`;
    // A repository or Pi update also reads status. Keep independent drafts and never
    // rebase an old access choice onto a different device revision automatically.
    if (!previous || current.accepted === 'config.apply' || (!current.conflict && !configChanged(previous.config))) {
      showConfig(config);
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
      $('pi-model').value = pi.model;
    }
    if (!previous || current.accepted === 'pi.configure') settings(!configured);
    current.status = status;
    current.accepted = null;
    $('agent-tabs').hidden = $('agent-body').hidden = false;
  }

  function active(session) {
    return current === session && dialog.open && !session.controller.signal.aborted;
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
    lock(true);
    try {
      if (navigator.locks) {
        await navigator.locks.request(`xmesh-agent:${session.id}`, { ifAvailable: true }, grant => {
          if (!active(session)) return;
          if (!grant) return feedback('', '其他页面正在管理这台设备，请稍后刷新状态。');
          return execute(session, action, input);
        });
      } else await execute(session, action, input);
    } catch {
      if (active(session)) feedback('', '设备管理暂不可用，请刷新状态核对操作结果。');
    } finally {
      inFlight.delete(session.id);
      if (active(session)) {
        lock(false);
        if (action === 'pi.chat') $('pi-text').focus();
      }
    }
  }

  function acknowledged(action, result) {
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
      throw Object.assign(new Error(), { code: error });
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

  async function execute(session, action, input) {
    let reading = action === 'status';
    feedback(reading ? '正在读取设备状态…' : action === 'pi.chat' ? '正在等待 Pi 回复…' : '设备正在处理请求…');
    try {
      if (!reading) {
        const operation = pending.get(session.id);
        const result = operation ? await lookup(session, operation) : await submit(session, action, input);
        if (!active(session) || !result) return;
        if (operation) action = operation.action;
        pending.delete(session.id);
        if (action === 'pi.chat') {
          selectTab($('tab-pi'));
          if ($('pi-text').value) appendMessage('你', $('pi-text').value);
          appendMessage('Pi', result.text);
          $('pi-text').value = '';
          if ($('agent-body').hidden) {
            notice('recovered-reply', result.text);
            return feedback('已找回 Pi 回复');
          }
          return feedback();
        }
        session.accepted = action;
        if (action === 'pi.reset') clearChat();
        if (action === 'ci.bind') $('repo').value = '';
        reading = true;
        feedback(`${receipts[action]}，正在刷新状态…`);
      }
      const { result } = await api('agent', { device_id: session.id, action: 'status', input: {} }, {
        signal: session.controller.signal, timeoutMs: 90000,
      });
      if (!active(session)) return;
      if (!validStatus(result)) {
        $('agent-tabs').hidden = $('agent-body').hidden = true;
        renderConnector();
        return feedback('', '设备状态不完整，请检查客户端版本后刷新。');
      }
      const receipt = receipts[session.accepted];
      render(result);
      feedback(receipt);
    } catch (error) {
      if (!active(session)) return;
      if (error.status === 401) return signOut('登录已过期，请重新登录。');
      if (error.code === 'unknown_device') pending.delete(session.id);
      if (!reading && pending.has(session.id)) {
        return feedback('', [404, 405, 501].includes(error.status)
          ? '当前平台暂不支持查询操作结果，请刷新状态并核对设备记录。'
          : '暂时无法查询操作结果，请检查网络后再次查询。');
      }
      if (error.code === 'pi_not_configured') settings(true);
      if (error.code === 'revision_conflict') session.conflict = true;
      const unsupported = [404, 405, 501].includes(error.status) && error.code !== 'unknown_device';
      const detail = unsupported ? '当前版本暂不支持设备管理，请升级平台和 SaaS 客户端后刷新。' : errors.get(error.code) || message(error);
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
  $('agent-refresh').addEventListener('click', () => run());
  $('check-result').addEventListener('click', () => run('lookup'));
  $('dismiss-result').addEventListener('click', () => confirmAction('结束结果跟踪？',
    '请先确认设备上的执行记录。结束跟踪后，本页将清除查询编号，已提交的操作可能仍在执行。', '结束跟踪', 'dismiss'));
  $('config-form').addEventListener('input', configControls);
  $('config-revert').addEventListener('click', () => {
    showConfig(current.status.config);
    current.conflict = false;
    configControls();
    feedback();
  });
  $('config-form').addEventListener('submit', event => {
    event.preventDefault();
    if ($('config-apply').disabled) return;
    const config = readConfig(current.status.config.revision);
    if (!config.directory.trim() || !validDirectory(config.directory)) return invalid('agent-directory', '请输入工作区内的相对路径，如 src/api 或 .，最长 512 字节。');
    if (!$('agent-retention').validity.valid) return invalid('agent-retention', '审计保留天数应为 1 到 365 的整数。');
    void run('config.apply', config);
  });
  $('agent-restart').addEventListener('click', () => confirmAction('重启 Agent？',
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
      return invalid('pi-model', '请填写有效的模型标识，最多 160 个字符。');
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
    current?.controller.abort();
    if (current?.busy) lock(false);
    current = null;
    confirmation.close();
    dialog.close();
    $('agent-tabs').hidden = $('agent-body').hidden = true;
    for (const form of dialog.querySelectorAll('form')) form.reset();
    for (const id of ['agent-name', 'agent-id', 'agent-version', 'agent-route', 'agent-revision', 'runner-count', 'pi-current', 'confirm-text']) {
      $(id).textContent = '';
    }
    $('agent-id').removeAttribute('title');
    $('agent-started').textContent = '';
    $('agent-started').removeAttribute('datetime');
    $('agent-started').removeAttribute('title');
    $('runners').replaceChildren();
    notice('recovered-reply');
    renderConnector();
    showPending();
    clearChat();
    feedback();
  }
  dialog.addEventListener('close', () => { if (!dialog.open && current) close(); });
  window.addEventListener('pagehide', close);
  return {
    hasPending: id => pending.has(id),
    open(id, name, shortID, online) {
      if (current?.id === id && dialog.open) return;
      if (current) close();
      current = { id, controller: new AbortController() };
      showPending(pending.get(id));
      $('agent-name').textContent = name;
      $('agent-id').textContent = shortID;
      $('agent-id').title = id;
      selectTab(tabs[0]);
      dialog.showModal();
      if (online) void run();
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
