// The overview's live figures. portal.js owns the device rows, plan and MCP
// address from /v1/overview. This module fills in what the platform has recorded
// from /v1/dashboard: resource use, tool calls, CI runs and presence.
import { el, icon } from './kit.js';
import { short } from './control.js';
import {
  DISK_WARNING, age, bar, bytes, chip, clock, columns, day, dots, duration, meter,
  number, percent, runChip, segmented, spark, speed, table, trend, when,
} from './charts.js';

const $ = id => document.getElementById(id);
export const ranges = [['24h', '24 小时'], ['7d', '7 天'], ['30d', '30 天']];
const rangeName = key => ranges.find(([k]) => k === key)?.[1] || '';
export const callName = tool => tool || '本地连接器会话';
export const fullestDisk = metrics => (metrics?.disks || []).reduce((worst, disk) =>
  !worst || disk.used / disk.total > worst.used / worst.total ? disk : worst, null);
// Which devices exist and which of them can be reached.
const reachability = list => list.map(d => `${d.device_id}:${!!d.online}`).sort().join();
export const share = (used, total) => total > 0 ? used / total * 100 : null;
export const system = host => [host?.os, host?.cores && `${host.cores} 核`].filter(Boolean).join(' · ');

// Times in a series start at the range's beginning and advance one step each.
// A series always has 60 points across the range, whatever step the counts use.
export const timeline = data => {
  const start = Date.parse(data.start), size = (Date.parse(data.now) - start) / 60;
  return i => new Date(start + i * size);
};
export const timeLabel = range => range === '24h' ? clock : day;
export const exactTime = range => at => range === '24h' ? clock(at) : `${day(at)} ${clock(at)}`;

export function callsTable(calls, { device = true } = {}) {
  if (!calls.length) return el('p', 'xm-empty', '还没有调用记录。通过 MCP 或控制台调用工具后会显示在这里。');
  return table([['工具'], ['来源', 'wide'], ['耗时'], ['结果'], ['时间', 'wide']], calls.map(call => [
    el('span', 'xm-two', el('b', 'xm-mono', callName(call.tool)), device ? el('small', '', call.device || short(call.device_id || '')) : null),
    call.client || '—', duration(call.ms), chip(call.failed ? '失败' : '成功', call.failed ? 'bad' : 'ok'), when(call.at),
  ]));
}

export function runTitle(run) {
  return run.workflow ? `${run.workflow}${run.number ? ` #${run.number}` : ''}` : run.runner || '任务';
}
export function runsTable(runs, { device = true } = {}) {
  if (!runs.length) return el('p', 'xm-empty', '还没有 CI 运行记录。运行器接到任务后会显示在这里。');
  return table([['工作流'], [device ? '设备' : '运行器', 'wide'], ['耗时'], ['结果']], runs.map(run => [
    el('span', 'xm-two', el('b', '', runTitle(run)), el('small', '', [run.target, run.branch].filter(Boolean).join(' · '))),
    el('span', 'xm-two', el('span', '', (device ? run.device : run.runner) || '—'), device ? el('small', '', run.runner || '') : null),
    run.status === 'running' ? `已 ${duration(Date.now() - Date.parse(run.started_at))}` : run.finished_at ? duration(run.ms) : '—',
    runChip(run.status),
  ]));
}

export function setupDashboard({ api, signOut, stale, ciAlerts }) {
  let devices = [], data, range = '24h', metric = 'cpu', selected = '', filter = () => {}, generation = 0, timer;

  $('dash-range').append(segmented('时间范围', ranges, range, key => {
    range = key;
    void load();
  }));

  function byID() {
    return new Map((data?.devices || []).map(d => [d.device_id, d]));
  }

  function deviceName(device) {
    return device.metadata?.name || device.name || short(device.device_id);
  }

  function alerts() {
    const box = $('alerts'), usage = byID(), items = [];
    const entry = (tone, glyph, title, detail, href) => {
      const link = el('a', `xm-alert ${tone}`, el('span', 'xm-mark', icon(glyph)),
        el('span', 'xm-two', el('b', '', title), el('small', '', detail)));
      link.href = href;
      return link;
    };
    let runners = 0;
    for (const project of data?.projects || []) {
      for (const member of project.devices.filter(m => ['unhealthy', 'missing', 'failed', 'removed'].includes(m.state))) {
        const broken = (member.runners || []).find(r => !['online', 'idle', 'busy', 'running', 'active'].includes(r.status));
        const what = { unhealthy: `${broken?.name || '运行器'} 异常`, missing: '运行器缺失', failed: '运行器安装失败', removed: '设备已移除' }[member.state];
        items.push(entry('bad', 'workflow', `${member.name || short(member.device_id)}：${what}`,
          `${project.target || project.base_url}，${project.ok} / ${project.total} 台正常`, '#ci'));
        runners++;
      }
    }
    for (const device of devices) {
      const metrics = usage.get(device.device_id)?.metrics, disk = fullestDisk(metrics);
      const href = `#device/${encodeURIComponent(device.device_id)}`;
      if (!device.online) {
        items.push(entry('warn', 'warning', `${deviceName(device)} 离线`,
          device.last_seen ? `最近在线 ${when(device.last_seen)}` : '还没有上线记录', href));
      } else if (disk && share(disk.used, disk.total) >= DISK_WARNING) {
        items.push(entry('warn', 'warning', `${deviceName(device)} 的 ${disk.mount} 盘已用 ${percent(share(disk.used, disk.total))}`,
          `剩余 ${bytes(disk.total - disk.used)}`, href));
      }
    }
    box.replaceChildren(...items);
    // The summary from the overview stands in until the projects are listed.
    $('ci-alert').hidden = !$('ci-alert-text').textContent || runners > 0;
    $('alerts-count').textContent = items.length + ($('ci-alert').hidden ? 0 : 1);
    $('attention').hidden = !items.length && $('ci-alert').hidden;
  }

  function stats() {
    const usage = byID();
    const online = devices.filter(d => d.online).length;
    $('stat-online').replaceChildren(String(online), el('small', '', ` / ${devices.length}`));
    const rows = devices.slice(0, 8).map(d => usage.get(d.device_id)?.hours).filter(Boolean);
    $('stat-hours').replaceChildren(...rows.map((hours, i) => dots(hours, `${deviceName(devices[i])} 过去 24 小时`, 'hours')));

    const calls = data?.calls, ci = data?.ci;
    $('stat-calls-range').textContent = $('stat-ci-range').textContent = rangeName(data?.range || range);
    $('stat-calls').textContent = calls ? number(calls.total) : '—';
    const delta = calls?.previous ? Math.round((calls.total - calls.previous) / calls.previous * 100) : null;
    $('stat-calls-note').textContent = !calls ? '' : delta == null ? (calls.failed ? `失败 ${number(calls.failed)} 次` : '没有可比的上一周期')
      : `${delta >= 0 ? '+' : ''}${delta}% 比上一周期`;
    $('stat-calls-bars').replaceChildren(...(calls?.buckets || []).slice(-16).map(b => {
      const column = el('i');
      const top = Math.max(1, ...calls.buckets.map(x => x.ok + x.failed));
      column.style.height = `${Math.max(4, (b.ok + b.failed) / top * 100)}%`;
      return column;
    }));

    const finished = ci ? ci.ok + ci.failed : 0;
    $('stat-ci').textContent = finished ? `${(ci.ok / finished * 100).toFixed(1)}%` : '—';
    $('stat-ci-total').textContent = ci ? `共 ${number(ci.total)} 次` : '';
    const parts = [['ok', '成功', ci?.ok], ['bad', '失败', ci?.failed], ['busy', '运行中', ci?.running], ['off', '取消', ci?.cancelled]]
      .filter(([, , n]) => n);
    $('stat-ci-stack').replaceChildren(...parts.map(([tone, , n]) => {
      const part = el('i', tone);
      part.style.flexGrow = n;
      return part;
    }));
    $('stat-ci-legend').replaceChildren(...(parts.length ? parts.map(([tone, name, n]) => el('span', '', el('i', tone), `${name} ${number(n)}`))
      : [el('span', '', ci ? '这段时间没有任务' : '')]));
  }

  function metricCell(key, label, content) {
    const cell = el('div', `metric ${key}`, el('span', 'metric-label', label), content);
    return cell;
  }
  function decorate() {
    const usage = byID();
    for (const row of $('devices').children) {
      const id = row.querySelector('code').title;
      const device = devices.find(d => d.device_id === id);
      const entry = usage.get(id), metrics = entry?.metrics;
      const host = row.querySelector('.device-host');
      host.textContent = [system(metrics?.host), metrics?.mem_total && bytes(metrics.mem_total)].filter(Boolean).join(' · ');
      host.hidden = !host.textContent;
      const disk = fullestDisk(metrics);
      const live = !!device?.online;
      const box = row.querySelector('.device-metrics');
      row.dataset.alert = String(!!device && (!live || !!disk && share(disk.used, disk.total) >= DISK_WARNING));
      if (!data) {
        box.replaceChildren();
        continue;
      }
      if (!metrics) {
        box.replaceChildren(el('p', 'metric-none', live ? '更新 Agent 后显示资源占用' : '离线，暂无资源数据'));
        continue;
      }
      const now = value => live ? value : null;
      box.replaceChildren(
        metricCell('cpu', 'CPU', meter(now(metrics.cpu))),
        metricCell('mem', '内存', meter(now(share(metrics.mem_used, metrics.mem_total)))),
        metricCell('disk', '磁盘', meter(disk ? share(disk.used, disk.total) : null, DISK_WARNING)),
        metricCell('spark', 'CPU 走势', spark(entry.spark, `${device ? deviceName(device) : ''} 过去 24 小时 CPU 走势`)),
        metricCell('net', '网络', live ? el('span', 'xm-net', el('span', '', `↓ ${speed(metrics.net_rx)}`), el('span', '', `↑ ${speed(metrics.net_tx)}`)) : el('span', 'xm-none', '—')),
        metricCell('days', '30 天在线', dots(entry.days || [], '过去 30 天在线情况', 'days')),
        metricCell('uptime', '已运行', el('span', '', live ? age(metrics.uptime) : '—')),
      );
    }
    filter();
  }

  const metrics = [['cpu', 'CPU'], ['mem', '内存'], ['disk', '磁盘'], ['net', '网络']];
  $('trend-metric').append(segmented('指标', metrics, metric, key => {
    metric = key;
    resources();
  }));
  function resources() {
    const usage = byID();
    const shown = devices.filter(d => usage.get(d.device_id)?.metrics);
    $('trend-section').hidden = !shown.length;
    if (!shown.length) return;
    if (!shown.some(d => d.device_id === selected)) selected = (shown.find(d => d.online) || shown[0]).device_id;
    const values = id => {
      const t = usage.get(id).trend;
      return metric === 'net' ? t.rx.map((rx, i) => rx == null ? null : rx + (t.tx[i] || 0)) : t[metric];
    };
    const format = metric === 'net' ? speed : percent;
    $('trend-picks').replaceChildren(...shown.map(device => {
      const last = [...values(device.device_id)].reverse().find(v => v != null);
      const pick = el('button', 'xm-pick', el('i'), deviceName(device), el('small', '', last == null ? '—' : format(last)));
      pick.type = 'button';
      pick.setAttribute('aria-pressed', String(device.device_id === selected));
      pick.addEventListener('click', () => {
        selected = device.device_id;
        resources();
      });
      return pick;
    }));
    const name = metrics.find(([k]) => k === metric)[1];
    $('trend-chart').replaceChildren(trend({
      lines: shown.map(d => ({ name: deviceName(d), values: values(d.device_id), strong: d.device_id === selected })),
      time: timeline(data), timeFormat: exactTime(data.range), format,
      max: metric === 'net' ? null : 100, warn: metric === 'disk' ? DISK_WARNING : null,
      label: `各设备过去 ${rangeName(data.range)}的${name}走势，左右方向键可逐点查看`,
    }));
  }

  function activity() {
    const calls = data.calls, step = data.range === '24h' ? clock : data.range === '7d' ? at => `${day(at)} ${clock(at)}` : day;
    // The call buckets cover the range in equal parts.
    const size = (Date.parse(data.now) - Date.parse(data.start)) / calls.buckets.length;
    const time = i => new Date(Date.parse(data.start) + i * size);
    $('call-summary').replaceChildren(el('b', '', `${number(calls.total)} 次`), el('span', 'xm-sub', calls.failed ? `其中失败 ${number(calls.failed)} 次` : '没有失败'));
    $('call-chart').replaceChildren(columns({
      items: calls.buckets.map((b, i) => ({ parts: [{ value: b.failed, tone: 'bad' }, { value: b.ok, tone: 'ok' }],
        tip: [step(time(i)), `${number(b.ok + b.failed)} 次`, ...b.failed ? [`失败 ${number(b.failed)} 次`] : []] })),
      time, timeFormat: timeLabel(data.range), label: `过去 ${rangeName(data.range)}共调用 ${calls.total} 次，左右方向键可逐段查看`,
    }));
    const top = Math.max(1, ...calls.tools.map(t => t.count));
    $('top-tools').replaceChildren(...(calls.tools.length ? calls.tools.flatMap(tool => [
      el('span', 'xm-mono', callName(tool.name)), bar(tool.count / top), el('b', '', number(tool.count)),
    ]) : [el('p', 'xm-empty', '这段时间没有调用。')]));
    $('call-timing').textContent = calls.total ? `平均耗时 ${duration(calls.avg_ms)}，95% 的调用在 ${duration(calls.p95_ms)}内完成` : '';
  }

  function lists() {
    $('recent-calls').replaceChildren(callsTable(data.recent_calls));
    $('recent-runs').replaceChildren(runsTable(data.recent_runs));
    const projects = (data.projects || []).map(project => {
      const link = el('a', 'xm-line', el('i', project.alert ? 'xm-dot bad' : 'xm-dot ok'), el('b', '', project.target || project.base_url),
        el('small', '', `${project.total} 台设备`), chip(`${project.ok} / ${project.total} 台正常`, project.ok === project.total ? 'ok' : 'bad'));
      link.href = '#ci';
      return link;
    });
    if (projects.length && data.ci.running) projects.push(el('p', 'xm-line', el('i', 'xm-dot busy'), `正在运行 ${data.ci.running} 个任务`));
    $('projects').replaceChildren(...(projects.length ? projects : [el('p', 'xm-empty', '添加 CI 运行器后，这里按仓库显示运行状态。')]));
    $('events').replaceChildren(...(data.events.length ? data.events.map(event => el('p', 'xm-line', el('i', `xm-dot ${event.online ? 'ok' : ''}`),
      el('span', '', `${event.device || short(event.device_id)} ${event.online ? '上线' : '离线'}`), el('time', '', when(event.at))))
      : [el('p', 'xm-empty', '设备上线或离线后会记录在这里。')]));
  }

  function render() {
    stats();
    decorate();
    alerts();
    $('insights').hidden = !data;
    if (!data) {
      $('trend-section').hidden = true;
      return;
    }
    resources();
    activity();
    lists();
  }

  async function load(polled) {
    const current = ++generation;
    clearTimeout(timer);
    try {
      const next = await api(`dashboard?range=${range}`);
      if (current !== generation) return;
      if (![next.devices, next.recent_calls, next.recent_runs, next.events, next.projects, next.calls?.buckets, next.calls?.tools].every(Array.isArray)) throw new Error();
      data = next;
      $('dash-error').hidden = true;
      // The overview supplied the count; only a poll can know a newer one.
      if (polled) ciAlerts(next.projects.filter(p => p.alert).length);
      render();
    } catch (error) {
      if (current !== generation) return;
      if (error.status === 401) return signOut('登录已过期，请重新登录。');
      $('dash-error').hidden = false;
      $('dash-error').textContent = data ? '运行数据暂时读取失败，当前显示上次读到的内容。' : '运行数据暂时读取失败，稍后会自动重试。';
    }
    schedule();
    // The device rows and their actions come from the overview, so it is read
    // again once a device has appeared, gone or changed reachability. Only a
    // poll asks: the load that follows an overview must not ask for another.
    if (polled && data && reachability(data.devices) !== reachability(devices)) stale();
  }
  // Keep the figures current while the owner is looking at them.
  function schedule() {
    clearTimeout(timer);
    timer = setTimeout(() => {
      if (document.hidden || $('overview-page').hidden) return schedule();
      void load(true);
    }, 30_000);
  }

  return {
    update(items) {
      devices = items;
      render();
      return load();
    },
    decorate,
    onFilter(apply) { filter = apply; },
    metrics: id => byID().get(id)?.metrics,
    reset() {
      generation++;
      clearTimeout(timer);
      devices = [];
      data = undefined;
      selected = '';
      for (const id of ['alerts', 'stat-hours', 'stat-calls-bars', 'stat-ci-stack', 'stat-ci-legend', 'trend-picks', 'trend-chart', 'call-summary', 'call-chart', 'top-tools', 'recent-calls', 'recent-runs', 'projects', 'events']) $(id).replaceChildren();
      for (const id of ['stat-online', 'stat-calls', 'stat-calls-note', 'stat-ci', 'stat-ci-total', 'call-timing']) $(id).textContent = '';
      $('attention').hidden = $('insights').hidden = $('trend-section').hidden = $('dash-error').hidden = true;
    },
  };
}
