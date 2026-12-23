import { saasVersion } from './launch.js';

const $ = id => document.getElementById(id);
const valid = v => typeof v === 'string' && v.length <= 80 && saasVersion.test(v);
const active = task => ['queued', 'running', 'unknown'].includes(task?.state);
const phases = new Map(Object.entries({
  waiting: '排队中', checking: '检查设备与版本', offline: '等待上线', ci_busy: '等待 CI 完成',
  agent_busy: '等待设备空闲', workspace_busy: '等待工作台会话结束', paused: '批次已暂停',
  preparing: '下载并校验', verifying: '校验文件', installing: '正在安装', reconnecting: '等待重启并核对版本',
  current: '已是最新', completed: '更新成功', rolled_back: '已回滚', failed: '更新失败',
  unconfirmed: '尚未确认', mismatch: '版本不符', expired: '已过期', cancelled: '已取消',
}));
const reasons = new Map(Object.entries({
  update_pending: '已有更新任务，请刷新查看进度。',
  device_offline: '部分设备已离线，请刷新后重新选择。',
  release_changed: '发布版本已变化，请重新检查更新。',
  update_failed: '安装失败，请检查设备网络、磁盘空间和安装目录权限。',
  update_check_failed: '设备无法验证发行版本，请检查发布源连接后重试。',
  update_unconfirmed: '未能确认新版本。请先查看设备状态，恢复连接后再重试。',
  update_rolled_back: '新版启动未通过检查，设备已恢复原版本。',
  version_mismatch: '运行版本与目标不符，请检查设备上的 Agent 版本。',
  restart_required: '请先到设备配置完成待生效的重启。',
  expired: '等待已超过 24 小时，可重新提交。',
  task_conflict: '任务状态已变化，请刷新查看。',
}));

export const updateFailure = code => reasons.get(code);
export const updateLabel = job => job.phase === 'downloading' ? `正在下载 ${job.percent}%` : phases.get(job.phase) || '正在核对';

const installed = d => valid(d.report?.version) ? d.report.version : valid(d.last_agent_version) ? d.last_agent_version : '';
function newer(a, b) {
  if (!valid(a) || !valid(b)) return false;
  const x = a.match(/\d+/g), y = b.match(/\d+/g);
  const i = x.findIndex((part, n) => part !== y[n]);
  return i >= 0 && BigInt(x[i]) > BigInt(y[i]);
}
export function agentAtLeast(device, minimum) {
  const version = installed(device);
  return version === minimum || newer(version, minimum);
}

export function setupUpdates({ api, notice, toast, message, requestID, tasks, check, busy, signOut }) {
  const dialog = $('update-confirm'), submit = $('update-submit'), offline = $('include-offline');
  const selected = new Set(), rows = new Map(), reconnecting = new Map();
  let connectionTimer;
  let jobs = new Map(), version, plan, timer, generation = 0, sending = false, detailSession;
  const online = d => !!d.report?.reported_at;
  const retryable = d => {
    const job = jobs.get(d.device_id);
    return job?.state === 'failed' && job.name === version && job.can_retry !== false && installed(d) !== version;
  };
  const eligible = d => (!d.online || online(d)) && !active(jobs.get(d.device_id)) && !retryable(d) && (newer(version, installed(d)) || (!installed(d) && !online(d) && !d.online));
  const entries = () => Array.from(rows.values(), e => e.device);
  const candidates = () => entries().filter(eligible);

  function reset(rendering = false) {
    generation++;
    clearTimeout(connectionTimer);
    if (!rendering) reconnecting.clear();
    clearTimeout(timer);
    plan = detailSession = version = null;
    sending = false;
    selected.clear();
    jobs.clear();
    rows.clear();
    dialog.close();
    $('update-plan').replaceChildren();
    $('updates').hidden = true;
    notice('update-notice');
    for (const bar of document.querySelectorAll('.device-update')) bar.hidden = true;
  }

  function attach(device, row) {
    const id = device.device_id;
    const box = row.querySelector('.device-update');
    rows.set(id, { device, box });
    const pick = box.querySelector('input');
    pick.setAttribute('aria-label', '选择更新 ' + (device.name || id));
    pick.onchange = () => {
      if (pick.checked) selected.add(id);
      else selected.delete(id);
      draw();
    };
    const report = row.querySelector('.device-report');
    if (report?.firstChild?.nodeType === Node.TEXT_NODE && installed(device)) {
      report.title = report.textContent;
      report.textContent = report.firstChild.data.split(' · ').at(-1);
    }
  }

  function drawRow({ box, device: d }) {
    const id = d.device_id, job = jobs.get(id);
    const pick = box.querySelector('input'), line = box.querySelector('.update-phase');
    const detail = box.querySelector('small'), progress = box.querySelector('progress'), action = box.querySelector('button');
    const can = eligible(d), current = installed(d);
    const failed = retryable(d);
    const running = active(job);
    if (!can) selected.delete(id);
    box.hidden = !current && !running && !failed && d.online;
    pick.hidden = !can || rows.size < 2;
    pick.checked = selected.has(id);
    box.classList.toggle('picked', pick.checked);
    box.dataset.state = failed ? 'failed' : running ? job.state : can ? 'ready' : 'current';
    box.querySelector('.update-installed').textContent = current ? (online(d) ? 'Agent ' : '上次上报 ') + current : '尚未上报版本';
    line.textContent = running || failed ? updateLabel(job) : !online(d) ? d.online ? '等待上报' : can ? '上线后检查' : '离线'
      : current === version ? (job?.phase === 'completed' && job.name === current ? '更新成功' : '已是最新')
        : can ? '可更新' : '高于发布版本';
    const feedback = failed ? updateFailure(job.error) || '查看任务记录了解详情。'
      : running && job.phase === 'paused' ? '同批有设备更新失败。重试失败任务可继续，也可取消排队。' : '';
    detail.textContent = feedback;
    detail.hidden = !feedback;
    progress.hidden = !running || !['downloading', 'checking', 'preparing', 'verifying', 'installing', 'reconnecting'].includes(job.phase);
    progress.setAttribute('aria-label', (d.name || id) + ' 更新进度');
    if (job?.phase === 'downloading') { progress.max = 100; progress.value = job.percent; }
    else progress.removeAttribute('value');
    action.hidden = !running && !can && !failed;
    action.textContent = running ? '查看任务' : failed ? '重试' : online(d) ? '立即更新' : '上线后更新';
    action.setAttribute('aria-label', action.textContent + ' ' + (d.name || id));
    action.onclick = () => {
      if (running) tasks(job.ref);
      else if (failed) preview([d], job);
      else preview([d]);
    };
  }

  function draw() {
    if (!version) return;
    for (const entry of rows.values()) drawRow(entry);
    const can = candidates(), count = can.filter(online).length;
    const paused = entries().filter(d => jobs.get(d.device_id)?.phase === 'paused').length;
    const failed = entries().filter(retryable).length;
    const pending = entries().filter(d => active(jobs.get(d.device_id))).length - paused;
    const off = can.length - count;
    const checking = entries().filter(d => d.online && !online(d) && !active(jobs.get(d.device_id)) && !retryable(d)).length;
    $('update-version').textContent = version;
    $('update-summary').textContent = [failed && `${failed} 台待重试`, paused && `${paused} 台暂停`, pending && `${pending} 台更新中`, count && `${count} 台可更新`, off && `${off} 台离线`,
      checking && `${checking} 台等待上报`].filter(Boolean).join(' · ') || '所有设备均已是最新版本';
    $('updates-tasks').hidden = !(pending || failed || paused);
    $('updates-batch').hidden = can.length === 0 || (rows.size === 1 && !selected.size);
    $('updates-batch').textContent = selected.size ? `更新所选（${selected.size}）` : '全部更新';
    $('updates-clear').hidden = !selected.size;
    if (detailSession && !detailSession.session.controller.signal.aborted) detail(detailSession.session, detailSession.blocked);
  }

  function render(data, displayed) {
    if (!valid(data.agent_release) || !data.devices.length) return reset();
    const picks = [...selected];
    reset(true);
    version = data.agent_release;
    data.devices.forEach((device, i) => attach(device, displayed[i].row));
    for (const id of picks) if (rows.has(id)) selected.add(id);
    $('updates').hidden = false;
    setJobs(data.agent_updates || []);
    followConnections();
  }

  // A successful install confirms the management channel. The tool link can
  // still be reconnecting, and its status only arrives in the overview.
  function followConnections() {
    const now = performance.now();
    let pending = false;
    for (const id of reconnecting.keys()) if (!rows.has(id)) reconnecting.delete(id);
    for (const [id, { device, box }] of rows) {
      const waiting = online(device) !== device.online && (online(device) || installed(device) || jobs.has(id));
      if (!waiting) { reconnecting.delete(id); continue; }
      if (!reconnecting.has(id)) reconnecting.set(id, now + 45000);
      if (reconnecting.get(id) <= now) continue;
      pending = true;
      if (!device.online) box.closest('li').querySelector('.status').textContent = '工作台连接中';
    }
    if (!pending) return;
    const run = generation;
    function refreshConnection() {
      if (run !== generation) return;
      if (document.hidden || $('overview-page').hidden || sending || busy() || document.querySelector('dialog[open]')) {
        connectionTimer = setTimeout(refreshConnection, 2000);
        return;
      }
      check();
    }
    connectionTimer = setTimeout(refreshConnection, 1500);
  }

  function setJobs(items) {
    if (!Array.isArray(items)) throw new Error();
    jobs = new Map(items.filter(j => rows.has(j.device_id)).map(j => [j.device_id, j]));
    draw();
    clearTimeout(timer);
    const activeJobs = [...jobs.values()].filter(active);
    if (activeJobs.length) timer = setTimeout(poll, activeJobs.every(j => ['paused', 'offline'].includes(j.phase)) ? 5000 : 1000);
  }

  async function poll() {
    if (!version) return;
    const run = generation;
    clearTimeout(timer);
    if (document.hidden || $('overview-page').hidden || sending || dialog.open) {
      timer = setTimeout(poll, 2000);
      return;
    }
    try {
      const data = await api('control', { op: 'updates' });
      if (run !== generation || sending) return;
      if (data.release !== version) return check();
      const done = data.items.some(j => active(jobs.get(j.device_id)) && !active(j));
      notice('update-notice');
      setJobs(data.items);
      if (done && !dialog.open && !busy()) check();
    } catch (err) {
      if (run !== generation) return;
      if (err.status === 401) return signOut('登录已过期，请重新登录。');
      notice('update-notice', '进度暂时无法获取，正在重新连接。');
      timer = setTimeout(poll, 4000);
    }
  }

  function detail(session, blocked) {
    if (!version || !rows.has(session.id)) return;
    detailSession = { session, blocked };
    const job = jobs.get(session.id);
    const current = session.status.version;
    if (!valid(current)) return;
    $('update-latest').textContent = version;
    const checked = session.release?.latest === version && session.release?.current === current;
    $('update-signature').textContent = checked ? '验签通过' : '安装前由设备验签';
    const reason = active(job) ? updateLabel(job) : session.status.pending_config ? '请先处理待重启配置。'
      : session.restart ? '等待进程重新上线。' : current === version ? '当前已是最新版本。'
        : newer(current, version) ? '当前版本高于发布版本。' : '';
    $('update-apply').disabled = blocked || !!reason;
    $('update-note').textContent = reason || '设备空闲后更新，重启后自动核对版本。';
  }

  function single(session) {
    if (!version || !rows.has(session.id)) return false;
    const d = rows.get(session.id).device;
    preview([{ ...d, report: { reported_at: true, version: session.status.version } }], null, true);
    return true;
  }

  function preview(devices, retry, fromDetail = false) {
    if (busy() || sending || dialog.open || !devices.length) return;
    plan = { devices, retry, fromDetail, request: requestID() };
    const disconnected = devices.filter(d => !online(d)).length;
    const multi = devices.length > 1;
    $('update-title').textContent = retry ? '重试 Agent 更新' : multi ? '批量更新 Agent' : '更新 Agent';
    $('update-target').textContent = '目标版本 ' + version;
    $('update-plan').replaceChildren(...devices.map(d => {
      const row = document.createElement('li'), name = document.createElement('strong'), before = document.createElement('span');
      name.dir = 'auto';
      name.textContent = d.name || d.device_id;
      before.textContent = online(d) ? installed(d) : '离线 · ' + (installed(d) || '上线后检查');
      row.append(name, before);
      return row;
    }));
    offline.checked = !multi && !!disconnected;
    $('defer-offline').hidden = !disconnected || !multi;
    $('defer-offline').querySelector('span').textContent = `同时更新 ${disconnected} 台离线设备（24 小时内上线时执行）`;
    const phased = multi ? '先更新一台，确认成功后每次最多更新两台。失败会暂停后续设备。' : '';
    const legacy = devices.some(d => newer('v0.1.0-saas.19', installed(d)));
    $('update-compat').hidden = !legacy;
    $('update-impact').textContent = [phased, retry && '重试成功后将继续本批次的排队任务。',
      !multi && disconnected && '任务保留 24 小时。', '设备空闲后会短暂重启，保留工作区权限和配置。可关闭网页，稍后在下发任务中查看结果。'].filter(Boolean).join('');
    notice('update-error');
    adjust();
    dialog.showModal();
  }

  const targets = () => plan.devices.filter(d => online(d) || offline.checked);
  function adjust() {
    const n = targets().length;
    submit.textContent = plan.retry ? '确认重试' : `确认更新${n ? ' ' + n + ' 台' : ''}`;
    submit.disabled = !n || sending;
    offline.disabled = $('update-cancel').disabled = sending;
    if (sending) submit.setAttribute('aria-busy', 'true');
    else submit.removeAttribute('aria-busy');
  }
  dialog.oncancel = e => { if (sending) e.preventDefault(); };
  $('update-cancel').onclick = () => dialog.close();
  offline.onchange = () => { plan.request = requestID(); adjust(); };
  submit.onclick = async () => {
    if (!plan || sending || !targets().length) return;
    const run = generation;
    sending = true;
    adjust();
    notice('update-error');
    try {
      const ids = targets().map(d => d.device_id);
      const cmd = plan.retry ? { op: 'retry', id: plan.retry.id }
        : { op: 'deploy', id: version, devices: ids, input: { include_offline: offline.checked } };
      const res = await api('control', { ...cmd, kind: 'update', request_id: plan.request });
      if (run !== generation) return;
      const batch = plan.retry?.ref || res.items?.[0]?.ref;
      if (!batch) throw new Error();
      if (plan.retry) jobs.set(ids[0], { ...plan.retry, phase: 'waiting', state: 'queued' });
      else for (const j of res.items) jobs.set(j.device_id, j);
      selected.clear();
      dialog.close();
      toast(`已提交 ${ids.length} 台设备的更新任务`);
      setJobs([...jobs.values()]);
      if (plan.fromDetail) tasks(batch);
    } catch (err) {
      if (run !== generation) return;
      if (err.status === 401) return signOut('登录已过期，请重新登录。');
      notice('update-error', updateFailure(err.code) || message(err));
    } finally {
      if (run === generation) {
        sending = false;
        adjust();
        if (dialog.open && [...jobs.values()].some(active)) { clearTimeout(timer); timer = setTimeout(poll, 1000); }
      }
    }
  };
  $('updates-refresh').onclick = check;
  $('updates-clear').onclick = () => { selected.clear(); draw(); };
  $('updates-batch').onclick = () => preview(candidates().filter(d => !selected.size || selected.has(d.device_id)));
  $('updates-tasks').onclick = () => tasks('');
  function checkInput(session) {
    return version && session.status.capabilities?.includes('update.v2') ? { version } : {};
  }
  return { reset, render, single, detail, checkInput, rename(device, row) { if (version) { attach(device, row); draw(); } } };
}
