// The call log and the CI run history, read from what the platform recorded.
import { el, icon } from './kit.js';
import { short } from './control.js';
import { card, columns, day, duration, legend, number, panel, segmented } from './charts.js';
import { callName, callsTable, ranges, runsTable } from './dashboard.js';

function select(label, entries, value, change) {
  const field = el('select', 'xm-select', ...entries.map(([key, name]) => new Option(name, key)));
  field.setAttribute('aria-label', label);
  field.value = value;
  field.addEventListener('change', () => change(field.value));
  return field;
}
function heading(title, description, ...actions) {
  return el('div', 'control-heading', el('div', '', el('h1', '', title), el('p', '', description)), el('div', 'actions', ...actions));
}

export function callsPage({ root, api, read, signal }) {
  let range = '24h', device = '', result = '', rows = [], next = 0, generation = 0;
  const body = el('div'), more = el('button', 'xm-more', '加载更多');
  more.type = 'button';
  const show = () => {
    body.replaceChildren(callsTable(rows));
    more.hidden = !next;
  };
  async function load(older) {
    const current = ++generation;
    const query = new URLSearchParams({ range });
    if (device) query.set('device', device);
    if (result) query.set('result', result);
    if (older) query.set('before', next);
    else body.replaceChildren(el('p', 'xm-empty', '正在读取调用记录…'));
    more.disabled = true;
    try {
      const data = await read(`calls?${query}`);
      if (signal.aborted || current !== generation) return;
      rows = older ? rows.concat(data.items) : data.items;
      next = data.next;
      show();
    } catch (error) {
      if (signal.aborted || current !== generation) return;
      const retry = el('button', '', '重新读取');
      retry.type = 'button';
      retry.addEventListener('click', () => void load(older));
      body.replaceChildren(el('p', 'error', api.message(error)), retry);
      more.hidden = true;
    } finally {
      more.disabled = false;
    }
  }
  more.addEventListener('click', () => void load(true));
  const devices = api.devices().map(d => [d.device_id, d.name || short(d.device_id)]);
  root.replaceChildren(heading('调用记录', '每次工具调用的来源、耗时和结果。只记录工具名称，不记录参数和输出，保留 30 天。',
    segmented('时间范围', ranges, range, key => { range = key; void load(); }),
    select('按设备筛选', [['', '全部设备'], ...devices], device, key => { device = key; void load(); }),
    segmented('结果', [['', '全部'], ['failed', '只看失败']], result, key => { result = key; void load(); })),
  panel('记录', icon('history'), [], body), more);
  more.hidden = true;
  return load();
}

const spans = [['7d', '7 天'], ['14d', '14 天'], ['30d', '30 天']];

// Groups hours into the viewer's own days. A rolling range of N days also
// covers part of the day before, so that day is listed too.
export function localDays(hours, count, now = Date.now()) {
  const days = [], at = new Date(now - count * 86400000);
  for (at.setHours(0, 0, 0, 0); at.getTime() <= now; at.setDate(at.getDate() + 1)) {
    days.push({ at: new Date(at), ok: 0, failed: 0, cancelled: 0, other: 0 });
  }
  const index = new Map(days.map(d => [d.at.toDateString(), d]));
  for (const hour of hours) {
    const target = index.get(new Date(hour.at * 1000).toDateString());
    if (target) for (const key of ['ok', 'failed', 'cancelled', 'other']) target[key] += hour[key];
  }
  return days;
}

// The statistics sit above the runner list and the history below it.
export function runHistory({ above, below, read, signal, message }) {
  let range = '14d', project = '', failed = false, data, generation = 0;
  const list = el('div'), chart = el('div'), summary = el('p', 'xm-summary');
  const projects = el('span');
  function filtered() {
    const rows = data.items.filter(r => (!project || r.target === project) && (!failed || r.status === 'failed'));
    list.replaceChildren(runsTable(rows.slice(0, 100), { device: true }));
    if (rows.length > 100) list.append(el('p', 'xm-sub xm-pad', `只显示最近 100 次，共 ${number(rows.length)} 次。`));
  }
  const stat = (title, glyph, value, note) => panel(title, icon(glyph), [], card(el('strong', 'xm-big', value), el('p', 'xm-sub', note)));
  function show() {
    const s = data.summary, finished = s.ok + s.failed;
    const change = s.previous_avg_ms && s.avg_ms ? s.avg_ms - s.previous_avg_ms : null;
    above.replaceChildren(el('div', 'xm-stats',
      stat('运行次数', 'workflow', number(s.total), `成功 ${s.ok}，失败 ${s.failed}，取消 ${s.cancelled}`),
      stat('正在运行', 'play', number(s.running), s.running ? '任务进行中' : '当前没有任务'),
      stat('成功率', 'check', finished ? `${(s.ok / finished * 100).toFixed(1)}%` : '—', '按成功和失败的任务计算'),
      stat('平均耗时', 'history', s.avg_ms ? duration(s.avg_ms) : '—',
        change == null ? '上一周期没有记录' : `比上一周期${change <= 0 ? '快' : '慢'} ${duration(Math.abs(change))}`)));
    const count = parseInt(range, 10), days = localDays(data.hours, count);
    chart.replaceChildren(columns({
      items: days.map(d => ({ parts: [{ value: d.cancelled + d.other, tone: 'off' }, { value: d.failed, tone: 'bad' }, { value: d.ok, tone: 'good' }],
        tip: [day(d.at), `${d.ok + d.failed + d.cancelled + d.other} 次`, `成功 ${d.ok} · 失败 ${d.failed} · 其他 ${d.cancelled + d.other}`] })),
      time: i => days[i].at, timeFormat: day, label: `过去 ${count} 天每日 CI 运行次数，左右方向键可逐天查看`,
    }));
    const names = [...new Set(data.items.map(r => r.target))].sort();
    if (!names.includes(project)) project = '';
    projects.replaceChildren(select('按项目筛选', [['', '全部项目'], ...names.map(n => [n, n])], project, key => { project = key; filtered(); }));
    filtered();
  }
  async function load() {
    const current = ++generation;
    try {
      const next = await read(`ci/runs?range=${range}`);
      if (signal.aborted || current !== generation) return;
      if (!Array.isArray(next.items) || !Array.isArray(next.hours) || !next.summary) throw new Error();
      data = next;
      show();
    } catch (error) {
      if (signal.aborted || current !== generation) return;
      list.replaceChildren(el('p', 'error', message(error)));
    }
  }
  below.replaceChildren(
    panel('每日运行', icon('history'), [legend(['good', '成功'], ['bad', '失败'], ['off', '取消']),
      segmented('时间范围', spans, range, key => { range = key; void load(); })], card(chart)),
    panel('运行历史', icon('history'), [projects, segmented('结果', [[false, '全部'], [true, '只看失败']], failed, key => { failed = key; if (data) filtered(); })], list));
  return load();
}
