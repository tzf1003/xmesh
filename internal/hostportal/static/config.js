// Keep these fields in sync with saaswire.Config. Omit unset v2 fields for v1 agents.
const readTools = ['sys.info', 'fs.read', 'fs.download', 'fs.list', 'fs.glob', 'fs.grep', 'fs.stat', 'fs.sha256'];
const writeTools = ['fs.write', 'fs.upload', 'fs.edit', 'fs.mkdir', 'fs.move', 'fs.delete'];
const tools = [...readTools, ...writeTools];
const labels = ['设备信息', '读取', '下载', '列目录', '查找文件', '搜索内容', '文件属性', '文件校验', '写入', '上传', '编辑', '创建目录', '移动', '删除'];
const levels = new Map([['', '默认（信息）'], ['debug', '调试'], ['info', '信息'], ['warn', '警告'], ['error', '错误']]);
const limits = [
  ['log_level', '日志级别', ''], ['ci_drain_seconds', 'CI 排空超时（秒）', 1, 75, 30],
  ['default_cwd', '默认工作目录', '工作子目录内的相对路径'],
  ['max_file_size', '单文件上限', '如 256MiB、1GiB'], ['max_call_duration', '单次调用时长', '1s 至 24h'],
  ['calls_per_hour', '每小时调用次数', 1, 1000000], ['max_concurrent', '最大并发数', 1, 1024],
];
const network = [
  ['route', '连接策略', ''], ['stun', 'STUN 地址', '公网主机:端口 或 off'], ['connector_port', '连接器回环端口', 1024, 65535],
  ['disable_udp', 'UDP 探测', ''],
];
const quality = [
  ['max_rtt_ms', '直连 RTT 上限（毫秒）', 50, 2000, 750], ['max_jitter_ms', '抖动上限（毫秒）', 10, 2000, 250],
  ['max_loss_pct', '丢包率上限（%）', 1, 25, 8], ['backoff_ms', '初始退避（毫秒）', 1000, 1800000, 15000],
  ['max_backoff_ms', '最大退避（毫秒）', 1000, 1800000, 300000],
  ['signal_timeout_ms', '信令超时（毫秒）', 1000, 30000], ['direct_timeout_ms', '直连超时（毫秒）', 250, 4000],
  ['relay_timeout_ms', '中继超时（毫秒）', 1000, 30000], ['stall_timeout_ms', '传输停滞超时（毫秒）', 1000, 45000],
];
const options = [...limits, ...network, ...quality];
const names = new Map([['directory', '工作子目录'], ['access', '访问权限'], ['retention_days', '审计保留天数'], ['disabled_tools', '禁用工具'], ...options]);
const routes = new Map([['', '使用默认策略'], ['private-direct', '自动直连'], ['relay', '仅中继']]);
function display(key, value) {
  if (Array.isArray(value)) return [...value].sort().join('、') || '无';
  if (key === 'disabled_tools') return '无';
  if (key === 'access') return value === 'readonly' ? '只读' : '开发';
  if (key === 'disable_udp') return value ? '关闭' : '开启';
  if (key === 'log_level') return levels.get(value || '');
  if (key === 'route') return routes.get(value || '');
  return value || '默认';
}
export function differences(before, after) {
  const lines = [];
  for (const [key, label] of names) {
    const a = display(key, before[key]), b = display(key, after[key]);
    if (a !== b) lines.push(`${label}  ${a} → ${b}`);
  }
  return lines;
}
function validDirectory(path) {
  return typeof path === 'string' && !!path.trim() && new TextEncoder().encode(path).length <= 512 &&
    !/[\\:$\p{Cc}]/u.test(path) && !path.includes('%USERPROFILE%') &&
    (path === '.' || path.split('/').every(part => part && part !== '.' && part !== '..'));
}
function validSize(value) {
  const match = /^([1-9]\d*)([KMGT]iB|B)?$/.exec(value);
  if (!match || value.length > 22) return false;
  const shift = 'KMGT'.indexOf(match[2]?.[0]) + 1;
  return (BigInt(match[1]) << BigInt(10 * shift)) < 2n ** 63n;
}
function validDuration(value) {
  const seconds = { ns: 1e-9, us: 1e-6, µs: 1e-6, ms: .001, s: 1, m: 60, h: 3600 };
  if (value.length > 32 || !/^(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+$/.test(value)) return false;
  let total = 0;
  for (const [, n, unit] of value.matchAll(/([\d.]+)([a-zµ]+)/g)) total += Number(n) * seconds[unit];
  return total >= 1 && total <= 86400;
}
function validStun(value) {
  if (value === 'off') return true;
  const match = /^(\[[\da-f:]+\]|[\w.-]+):([1-9]\d{3,4})$/i.exec(value);
  if (!match || +match[2] < 1024 || +match[2] > 65535) return false;
  const host = match[1];
  if (host.startsWith('[')) {
    try { return !!new URL(`https://${host}`).hostname && !/^\[(?:f[cd]|fe[89ab]|ff|::(?:1?\]|ffff:))/i.test(host); }
    catch { return false; }
  }
  if (/^[\d.]+$/.test(host)) {
    const parts = host.split('.');
    const [a, b] = parts.map(Number);
    return parts.length === 4 && parts.every(s => String(+s) === s && +s <= 255) &&
      ![10, 127].includes(a) && a < 224 && !(a === 169 && b === 254 || a === 172 && b >= 16 && b <= 31 || a === 192 && b === 168);
  }
  return host.length <= 253 && /\.[^.]*[a-z][^.]*$/i.test(host) && host.split('.').every(s => /^[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?$/i.test(s));
}
function issue(config) {
  if (!validDirectory(config.directory)) return ['directory', '请输入工作区内的相对路径，如 src/api 或 .，最长 512 字节。'];
  if (!Number.isInteger(config.retention_days) || config.retention_days < 1 || config.retention_days > 365) return ['retention_days', '审计保留天数应为 1 到 365 的整数。'];
  if (!['readonly', 'developer'].includes(config.access)) return ['access', '请选择访问权限。'];
  for (const [key, label, low, high] of options) {
    const value = config[key];
    if (key === 'disable_udp') {
      if (value !== undefined && typeof value !== 'boolean') return [key, '请核对 UDP 设置。'];
      continue;
    }
    if (value === undefined || value === '' || value === 0) continue;
    if (high) {
      if (!Number.isInteger(value) || value < low || value > high) return [key, `${label}应为 ${low} 到 ${high} 的整数。`];
    } else if (typeof value !== 'string' || !({ default_cwd: validDirectory, max_file_size: validSize, max_call_duration: validDuration, log_level: v => levels.has(v), route: v => routes.has(v), stun: validStun })[key](value)) {
      return [key, `请核对${label}。${low}`];
    }
  }
  if ((config.backoff_ms || 15000) > (config.max_backoff_ms || 300000)) return ['max_backoff_ms', '最大退避时间应大于或等于初始退避时间。'];
}
export function validConfig(config) {
  const disabled = config?.disabled_tools ?? [];
  return !!config && !issue(config) && Array.isArray(disabled) && disabled.every(t => tools.includes(t)) && new Set(disabled).size === disabled.length;
}
function advanced(container) {
  const details = document.createElement('details');
  details.className = 'advanced';
  const summary = document.createElement('summary');
  summary.textContent = '工具权限、调用限额与网络设置';
  details.append(summary);
  function section(title, hint) {
    const heading = document.createElement('h3'), text = document.createElement('p'), grid = document.createElement('div');
    heading.textContent = title;
    text.textContent = hint;
    details.append(heading, text, grid);
    return grid;
  }
  const grants = section('允许使用的工具 · 需要重载', '访问模式、本机授权和 OAuth 范围共同决定实际权限。扩大工作区或解除本机只读锁需要在设备上确认。');
  grants.className = 'grants';
  tools.forEach((tool, i) => {
    const label = document.createElement('label'), field = document.createElement('input');
    field.type = 'checkbox';
    field.value = label.title = tool;
    field.name = 'tool';
    label.append(field, labels[i]);
    grants.append(label);
  });
  for (const [title, hint, specs] of [
    ['目录与调用限额 · 需要重载', '留空使用设备默认值。文件大小可填字节数或使用 KiB、MiB、GiB、TiB。', limits],
    ['网络与连接器 · 需要重启', '未指定的参数沿用设备默认值。重启期间连接会短暂中断。', network],
    ['弱网与超时 · 需要重载', '留空使用设备默认值。初始退避时间应小于或等于最大退避时间。', quality],
  ]) {
    const grid = section(title, hint);
    grid.className = 'option-grid';
    for (const [key, label, low, high, fallback] of specs) {
      const wrapper = document.createElement('label');
      const choices = key === 'log_level' ? levels : key === 'route' ? routes : key === 'disable_udp' ? [['', '开启'], ['true', '关闭']] : null;
      const field = document.createElement(choices ? 'select' : 'input');
      field.name = key;
      if (choices) {
        for (const [value, text] of choices) field.add(new Option(text, value));
      } else {
        field.setAttribute('placeholder', fallback ? `默认 ${fallback}` : high ? `${low} – ${high}` : low);
        if (high) {
          field.type = 'number';
          field.min = low;
          field.max = high;
        }
      }
      wrapper.append(label, field);
      grid.append(wrapper);
    }
  }
  container.append(details);
}
export function editor(form) {
  const container = form.querySelector('.config-editor');
  if (!container.querySelector('.advanced')) advanced(container);
  const fields = form.elements;
  const boxes = [...fields.tool];
  function permissions() {
    for (const field of boxes) field.closest('label').hidden = fields.access.value !== 'developer' && writeTools.includes(field.value);
  }
  form.addEventListener('change', permissions);
  function read() {
    const config = { directory: fields.directory.value, access: fields.access.value, retention_days: fields.retention_days.valueAsNumber };
    const disabled = boxes.filter(field => !field.checked).map(field => field.value);
    if (disabled.length) config.disabled_tools = disabled;
    for (const [key,,, high] of options) {
      const field = fields[key];
      if (field.value || field.validity.badInput) config[key] = key === 'disable_udp' ? true : high ? field.valueAsNumber : field.value.trim();
    }
    return config;
  }
  function show(config) {
    fields.directory.value = config.directory;
    fields.access.value = config.access;
    fields.retention_days.value = config.retention_days;
    for (const field of boxes) field.checked = !config.disabled_tools?.includes(field.value);
    for (const [key] of options) fields[key].value = config[key] || '';
    permissions();
  }
  function validate() {
    const problem = issue(read());
    if (problem) {
      const field = problem[0] === 'access' ? fields.access[0] : fields[problem[0]];
      if (field.closest('details')) field.closest('details').open = true;
      return [field, problem[1]];
    }
    for (const [key, label, low, high] of options) {
      if (high && !fields[key].validity.valid) return [fields[key], `${label}应为 ${low} 到 ${high} 的整数。`];
    }
  }
  function changed(config) {
    return differences(config, read()).length > 0 || options.some(([key]) => !fields[key].validity.valid);
  }
  return { read, show, validate, changed };
}
