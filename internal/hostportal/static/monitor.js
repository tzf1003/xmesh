// The device drawer's monitoring view. Configuration and maintenance stay with
// agent.js, and the two share the drawer under a toggle.
import { el, icon } from './kit.js';
import {
  DISK_WARNING, age, bar, bytes, card, chip, clock, dots, meter, panel, percent, segmented, speed, table, trend, when,
} from './charts.js';
import { callsTable, exactTime, fullestDisk, ranges, runsTable, share, timeline } from './dashboard.js';

const $ = id => document.getElementById(id);

export function setupMonitor({ api, signOut, cached, close }) {
  const panelElement = $('agent'), box = $('agent-monitor'), mask = $('drawer-mask');
  let current = null, range = '24h', metric = 'cpu';

  function view(name) {
    panelElement.dataset.view = name;
    for (const option of $('agent-view').querySelectorAll('button')) option.setAttribute('aria-pressed', String(option.dataset.view === name));
    if (name === 'monitor') void load();
  }
  for (const option of $('agent-view').querySelectorAll('button')) option.addEventListener('click', () => view(option.dataset.view));
  mask.addEventListener('click', close);
  $('agent-refresh').addEventListener('click', () => {
    if (panelElement.dataset.view === 'monitor') void load();
  });
  panelElement.addEventListener('keydown', event => {
    if (event.key === 'Escape' && current && !document.querySelector('dialog[open]')) close();
  });

  const gauge = (title, value, fraction, note, warn) => panel(title, null, [],
    card(el('strong', 'xm-big', value), bar(fraction, warn), el('p', 'xm-sub', note)));

  function parameters(metrics, device) {
    const host = metrics.host || {};
    const rows = [
      ['系统', host.os], ['内核', [host.kernel, host.arch].filter(Boolean).join(' · ')], ['处理器', host.chip], ['逻辑核心', host.cores],
      ['内存', metrics.mem_total && bytes(metrics.mem_total)],
      ['交换空间', metrics.swap_total ? `${bytes(metrics.swap_used || 0)} / ${bytes(metrics.swap_total)}` : '未启用'],
      ['平均负载', metrics.load?.length ? metrics.load.map(n => n.toFixed(2)).join(' · ') : '此系统不提供'],
      ['已运行', age(metrics.uptime)], ['Agent', device.report?.version], ['采样时间', metrics.sampled_at && when(metrics.sampled_at)],
      ['绑定时间', device.bound_at && new Date(device.bound_at).toLocaleString('zh-CN', { dateStyle: 'short', timeStyle: 'short' })],
    ];
    return el('dl', 'xm-params', ...rows.filter(([, value]) => value).map(([name, value]) => el('div', '', el('dt', '', name), el('dd', '', String(value)))));
  }

  function chart(data) {
    const values = metric === 'net' ? data.trend.rx.map((rx, i) => rx == null ? null : rx + (data.trend.tx[i] || 0)) : data.trend[metric];
    const name = { cpu: 'CPU', mem: '内存', disk: '磁盘', net: '网络' }[metric];
    return trend({
      lines: [{ name, values, strong: true }], time: timeline(data), timeFormat: exactTime(data.range),
      format: metric === 'net' ? speed : percent, max: metric === 'net' ? null : 100, warn: metric === 'disk' ? DISK_WARNING : null,
      label: `过去 ${ranges.find(([k]) => k === data.range)?.[1]}的${name}走势，左右方向键可逐点查看`,
    });
  }

  function show(data) {
    const { device } = current;
    const metrics = data.metrics, live = !!device.online;
    const sections = [];
    if (metrics) {
      const memory = share(metrics.mem_used, metrics.mem_total), disk = fullestDisk(metrics);
      const used = disk && share(disk.used, disk.total);
      const throughput = metrics.net_rx + metrics.net_tx;
      if (!live) sections.push(el('p', 'xm-note', `设备离线。下面是 ${when(metrics.sampled_at)} 最后一次上报的数据。`));
      sections.push(el('div', 'xm-gauges',
        gauge('CPU', percent(metrics.cpu), metrics.cpu / 100, metrics.host?.cores ? `${metrics.host.cores} 核` : '占用率'),
        gauge('内存', percent(memory), memory / 100, `${bytes(metrics.mem_used)} / ${bytes(metrics.mem_total)}`),
        gauge('磁盘', percent(used), used / 100, disk ? `${disk.mount} 剩余 ${bytes(disk.total - disk.used)}` : '暂无数据', used >= DISK_WARNING),
        gauge('网络', speed(throughput), throughput / (20 * 1024 * 1024), `↓ ${speed(metrics.net_rx)}　↑ ${speed(metrics.net_tx)}`)));
      const slot = el('div');
      const draw = () => slot.replaceChildren(chart(data));
      draw();
      sections.push(panel('走势', icon('history'), [
        segmented('指标', [['cpu', 'CPU'], ['mem', '内存'], ['disk', '磁盘'], ['net', '网络']], metric, key => { metric = key; draw(); }),
        segmented('时间范围', ranges, range, key => { range = key; void load(); })], card(slot)));
      sections.push(panel('服务器参数', icon('tune'), [], card(parameters(metrics, device))));
      if (metrics.disks?.length) {
        sections.push(panel('磁盘分区', icon('folder'), [], card(...metrics.disks.map(d => {
          const full = share(d.used, d.total);
          return el('div', 'xm-disk', el('p', '', el('b', 'xm-mono', d.mount), el('small', '', `${bytes(d.used)} / ${bytes(d.total)}`), el('b', '', percent(full))),
            bar(full / 100, full >= DISK_WARNING));
        }))));
      }
      if (live && metrics.procs?.length) {
        sections.push(panel('占用最高的进程', icon('play'), [], table([['进程'], ['CPU'], ['内存']],
          metrics.procs.map(p => [el('b', 'xm-mono', p.name), percent(p.cpu), bytes(p.mem)]))));
      }
    } else {
      sections.push(el('p', 'xm-note', live ? '这台设备还没有上报资源数据。请在「管理」的「日志与更新」里更新 Agent。' : '这台设备离线，还没有上报过资源数据。'));
    }
    sections.push(panel('在线记录', icon('history'), [el('span', 'xm-sub', '近 30 天，每点 1 天')], card(dots(data.days, '过去 30 天在线情况', 'days large'),
      el('p', 'xm-legend', ...[['up', '全天在线'], ['partial', '短暂离线'], ['down', '离线超过 1 小时'], ['none', '暂无记录']]
        .map(([tone, name]) => el('span', '', el('i', tone), name))))));
    sections.push(panel('最近调用', icon('play'), [], callsTable(data.calls, { device: false })));
    sections.push(panel('CI 运行', icon('workflow'), [], runsTable(data.runs, { device: false })));
    box.replaceChildren(...sections);
  }

  async function load() {
    const opened = current, wanted = range;
    if (!opened) return;
    if (!box.childElementCount) box.replaceChildren(el('p', 'xm-empty', '正在读取监控数据…'));
    try {
      const data = await api(`devices/${encodeURIComponent(opened.device.device_id)}/history?range=${wanted}`);
      if (current !== opened || wanted !== range) return;
      if (!Array.isArray(data.calls) || !Array.isArray(data.runs) || !Array.isArray(data.days) || !data.trend) throw new Error();
      show(data);
    } catch (error) {
      if (current !== opened) return;
      if (error.status === 401) return signOut('登录已过期，请重新登录。');
      const retry = el('button', '', '重新读取');
      retry.type = 'button';
      retry.addEventListener('click', () => { box.replaceChildren(); void load(); });
      box.replaceChildren(el('p', 'error', '监控数据暂时读取失败。'), retry);
    }
  }

  function hide() {
    current = null;
    box.replaceChildren();
    panelElement.classList.remove('drawer');
    delete panelElement.dataset.view;
    $('agent-view').hidden = mask.hidden = true;
  }
  panelElement.addEventListener('close', hide);

  return {
    // Monitoring opens first only when there is something to show and the owner
    // did not come to change the configuration or read a pending result.
    open(device, { managing = false, watching = false } = {}) {
      const same = current?.device.device_id === device.device_id;
      current = { device };
      panelElement.classList.add('drawer');
      // Watching offers no management view: there is no channel to manage over.
      $('agent-view').hidden = watching;
      mask.hidden = false;
      if (same && panelElement.dataset.view && (!watching || panelElement.dataset.view === 'monitor')) return;
      box.replaceChildren();
      view(watching || (!managing && cached(device.device_id)) ? 'monitor' : 'manage');
    },
    hide,
  };
}
