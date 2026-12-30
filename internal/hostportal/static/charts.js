// Small charts and formatting for the console. The page's CSP refuses inline
// style attributes, so sizes are set through element.style and SVG attributes.
import { el } from './kit.js';

const NS = 'http://www.w3.org/2000/svg';
const whole = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 0 });
const hourMinute = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false });
const monthDay = new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit' });

export const number = value => whole.format(value);
export const clock = at => hourMinute.format(new Date(at));
export const day = at => monthDay.format(new Date(at)).replace('/', '-');
// A time today needs no date.
export function when(at) {
  const date = new Date(at);
  return date.toDateString() === new Date().toDateString() ? clock(date) : `${day(date)} ${clock(date)}`;
}
export function percent(value) {
  return value == null ? '—' : `${Math.round(value)}%`;
}
export function bytes(value) {
  if (!Number.isFinite(value) || value < 0) return '—';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let i = 0;
  while (value >= 1024 && i < units.length - 1) { value /= 1024; i++; }
  return `${value.toLocaleString('zh-CN', { maximumFractionDigits: value < 100 && i ? 1 : 0 })} ${units[i]}`;
}
export const speed = value => value == null ? '—' : `${bytes(value)}/s`;
export function duration(ms) {
  if (!Number.isFinite(ms) || ms < 0) return '—';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} 秒`;
  const seconds = Math.round(ms / 1000);
  if (seconds < 3600) return `${Math.floor(seconds / 60)} 分 ${String(seconds % 60).padStart(2, '0')} 秒`;
  return `${Math.floor(seconds / 3600)} 小时 ${Math.floor(seconds % 3600 / 60)} 分`;
}
export function age(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return '—';
  if (seconds < 3600) return `${Math.max(1, Math.floor(seconds / 60))} 分钟`;
  if (seconds < 86_400) return `${Math.floor(seconds / 3600)} 小时`;
  return `${Math.floor(seconds / 86_400)} 天 ${Math.floor(seconds % 86_400 / 3600)} 小时`;
}

export function svg(tag, attributes = {}, ...children) {
  const node = document.createElementNS(NS, tag);
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value);
  node.append(...children);
  return node;
}

// A disk this full needs the owner's attention.
export const DISK_WARNING = 80;

export function bar(fraction, warn) {
  const fill = el('i');
  fill.style.width = `${Math.max(0, Math.min(1, fraction || 0)) * 100}%`;
  return el('span', warn ? 'xm-bar warn' : 'xm-bar', fill);
}
export function meter(value, warnAt) {
  if (value == null) return el('span', 'xm-none', '—');
  return el('span', 'xm-meter', el('b', '', percent(value)), bar(value / 100, warnAt != null && value >= warnAt));
}
export function chip(label, tone = '') {
  return el('span', `xm-chip ${tone}`.trim(), label);
}
const runStates = {
  succeeded: ['成功', 'ok'], failed: ['失败', 'bad'], running: ['运行中', 'busy'],
  cancelled: ['已取消', ''], unknown: ['结果未知', 'warn'],
};
export function runChip(status) {
  return chip(...(runStates[status] || [status, '']));
}

// Gaps in the values stay gaps in the line.
function path(values, max, width, height, close) {
  const step = values.length > 1 ? width / (values.length - 1) : 0;
  let out = '', from = null;
  const end = to => {
    if (close && from != null) out += `L${(to * step).toFixed(1)} ${height}L${(from * step).toFixed(1)} ${height}Z`;
    from = null;
  };
  values.forEach((value, i) => {
    if (value == null) return end(i - 1);
    const x = (i * step).toFixed(1), y = (height - Math.min(value, max) / max * height).toFixed(1);
    // A lone reading still shows as a short mark.
    out += from == null ? `M${x} ${y}h.1` : `L${x} ${y}`;
    from ??= i;
  });
  end(values.length - 1);
  return out;
}

export function spark(values, label) {
  if (!values?.some(v => v != null)) return el('span', 'xm-none', '—');
  const max = Math.max(40, ...values.filter(v => v != null));
  return svg('svg', { class: 'xm-spark', viewBox: '0 0 100 26', preserveAspectRatio: 'none', role: 'img', 'aria-label': label },
    svg('path', { class: 'area', d: path(values, max, 100, 24, true) }),
    svg('path', { class: 'line', d: path(values, max, 100, 24) }));
}

const dotStates = { up: '全程在线', partial: '短暂离线', down: '离线超过 1 小时', '': '暂无记录' };
export function dots(states, label, className = '') {
  const box = el('span', `xm-dots ${className}`.trim(), ...states.map(state => el('i', state || 'none')));
  const counts = Object.entries(dotStates).map(([key, name]) => [name, states.filter(s => s === key).length]).filter(([, n]) => n);
  box.setAttribute('role', 'img');
  box.setAttribute('aria-label', `${label}：${counts.map(([name, n]) => `${name} ${n}`).join('，') || '暂无记录'}`);
  return box;
}

function axis(max, format) {
  return [1, .5, 0].flatMap(k => {
    const top = `${(1 - k) * 100}%`;
    const text = el('span', 'xm-y', format(max * k)), line = el('span', 'xm-grid');
    text.style.top = line.style.top = top;
    return [text, line];
  });
}
function xLabels(count, time, format) {
  if (count < 2) return el('div', 'xm-x');
  return el('div', 'xm-x', ...[0, .25, .5, .75, 1].map(k => el('span', '', format(time(Math.round(k * (count - 1)))))));
}

// Both charts share one hover layer, which the arrow keys can also walk.
function explore(plot, count, place) {
  const tip = el('div', 'xm-tip');
  tip.hidden = true;
  plot.append(tip);
  plot.tabIndex = 0;
  let index = null;
  function show(i) {
    index = i;
    tip.hidden = i == null;
    const { left = 0, lines = [] } = i == null ? {} : place(i);
    place.mark?.(i);
    if (i == null) return;
    tip.replaceChildren(...lines.map((line, n) => el(n ? 'b' : 'span', '', line)));
    tip.style.left = left > 60 ? '' : `calc(${left}% + 10px)`;
    tip.style.right = left > 60 ? `calc(${100 - left}% + 10px)` : '';
  }
  plot.addEventListener('pointermove', event => {
    const box = plot.getBoundingClientRect();
    show(Math.max(0, Math.min(count - 1, Math.floor((event.clientX - box.left) / box.width * count))));
  });
  plot.addEventListener('pointerleave', () => show(null));
  plot.addEventListener('blur', () => show(null));
  plot.addEventListener('keydown', event => {
    const move = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
    if (!move) return;
    event.preventDefault();
    show(Math.max(0, Math.min(count - 1, index == null ? count - 1 : index + move)));
  });
}

// lines: [{ name, values, strong }]. The strong line is the one being read.
export function trend({ lines, time, format, timeFormat, max, warn, label }) {
  const count = Math.max(0, ...lines.map(l => l.values.length));
  if (!lines.some(l => l.values.some(v => v != null))) return el('p', 'xm-empty', '这段时间还没有采样数据。');
  max ??= niceMax(Math.max(...lines.flatMap(l => l.values.map(v => v ?? 0))));
  const chart = svg('svg', { viewBox: '0 0 1000 200', preserveAspectRatio: 'none', role: 'img', 'aria-label': label });
  for (const line of lines.filter(l => !l.strong)) chart.append(svg('path', { class: 'other', d: path(line.values, max, 1000, 200) }));
  for (const line of lines.filter(l => l.strong)) {
    chart.append(svg('path', { class: 'area', d: path(line.values, max, 1000, 200, true) }),
      svg('path', { class: 'line', d: path(line.values, max, 1000, 200) }));
  }
  const cursor = el('span', 'xm-cursor');
  cursor.hidden = true;
  const plot = el('div', 'xm-plot xm-trend', ...axis(max, format), chart, cursor);
  if (warn != null && warn < max) {
    const rule = el('span', 'xm-warnline', el('span', '', `告警线 ${format(warn)}`));
    rule.style.top = `${(1 - warn / max) * 100}%`;
    plot.append(rule);
  }
  const position = i => count > 1 ? i / (count - 1) * 100 : 0;
  const place = i => ({ left: position(i), lines: [timeFormat(time(i)),
    ...[...lines].sort((a, b) => !!b.strong - !!a.strong).filter(l => l.values[i] != null).map(l => `${l.name}  ${format(l.values[i])}`)] });
  place.mark = i => {
    cursor.hidden = i == null;
    if (i != null) cursor.style.left = `${position(i)}%`;
  };
  explore(plot, count, place);
  return el('div', 'xm-chart', plot, xLabels(count, time, timeFormat));
}

export function niceMax(value) {
  if (value <= 0) return 1;
  const unit = 10 ** Math.floor(Math.log10(value));
  return [1, 2, 4, 5, 10].map(k => k * unit).find(k => k >= value);
}

// items: [{ parts: [{ value, tone }], tip: [lines] }], parts listed from the top.
export function columns({ items, time, timeFormat, label }) {
  const top = Math.max(0, ...items.map(item => item.parts.reduce((sum, p) => sum + p.value, 0)));
  const max = Math.max(4, niceMax(top));
  const columnsBox = el('div', 'xm-cols');
  columnsBox.setAttribute('role', 'img');
  columnsBox.setAttribute('aria-label', label);
  for (const item of items) {
    columnsBox.append(el('div', '', ...item.parts.filter(p => p.value).map(part => {
      const segment = el('i', part.tone);
      segment.style.height = `${part.value / max * 100}%`;
      return segment;
    })));
  }
  const plot = el('div', 'xm-plot xm-bars', ...axis(max, number), columnsBox);
  const place = i => ({ left: (i + .5) / items.length * 100, lines: items[i].tip });
  place.mark = i => [...columnsBox.children].forEach((column, n) => column.classList.toggle('active', n === i));
  explore(plot, items.length, place);
  return el('div', 'xm-chart', plot, xLabels(items.length, time, timeFormat));
}

export function legend(...entries) {
  return el('span', 'xm-legend', ...entries.map(([tone, name]) => el('span', '', el('i', tone), name)));
}

// A segmented control. The pressed option carries aria-pressed.
export function segmented(label, options, value, change) {
  const box = el('div', 'xm-seg', ...options.map(([key, name]) => {
    const option = el('button', '', name);
    option.type = 'button';
    option.setAttribute('aria-pressed', String(key === value));
    option.addEventListener('click', () => {
      for (const other of box.children) other.setAttribute('aria-pressed', String(other === option));
      change(key);
    });
    return option;
  }));
  box.setAttribute('role', 'group');
  box.setAttribute('aria-label', label);
  return box;
}

export function panel(title, glyph, extra, ...body) {
  return el('section', 'xm-panel', el('div', 'xm-head', glyph, el('h2', '', title), el('span', 'xm-space'), ...[extra].flat()),
    ...body);
}
export const card = (...children) => el('div', 'xm-card', ...children);

export function table(columnsList, rows) {
  return el('div', 'xm-table', el('table', '',
    el('thead', '', el('tr', '', ...columnsList.map(([name, className]) => {
      const cell = el('th', className || '', name);
      cell.scope = 'col';
      return cell;
    }))),
    el('tbody', '', ...rows.map(cells => el('tr', '', ...cells.map((value, i) =>
      el('td', columnsList[i][1] || '', value)))))));
}
