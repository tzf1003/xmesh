import { saasVersion } from './launch.js';
import { choiceInput } from './config.js';

const $ = id => document.getElementById(id);
export const connectorStates = new Map(Object.entries({
  disabled: '已停用', starting: '启动中', authorizing: '等待授权', ready: '已就绪', expired: '授权过期', error: '运行异常',
}));

export function reportLine(device, renderTime) {
  const { report, online } = device;
  const label = document.createElement('small');
  label.className = 'device-report';
  if (!report?.reported_at) {
    label.textContent = online ? '在线 · 尚未上报' : '暂无上报记录';
    return label;
  }
  const time = document.createElement('time');
  renderTime(time, report.reported_at);
  const state = connectorStates.get(report.connector_state) || '状态未知';
  label.append([report.version, report.protocol, `连接器${state}`].filter(Boolean).join(' · '), ' ', document.createElement('br'), '最近上报 ', time);
  return label;
}

const fields = ['name', 'alias', 'group', 'tags', 'notes'];
const splitTags = text => [...new Set(text.split(/[,，]/).map(s => s.trim()).filter(Boolean))];
export function profile(device, devices) {
  const form = $('profile-form');
  const meta = device.metadata;
  $('profile-id').textContent = `设备 ID · ${device.device_id}`;
  $('profile-revision').textContent = `资料版本 ${meta?.revision || 0}`;
  for (const key of fields) form.elements[key].value = key === 'tags' ? meta?.tags?.join('，') || '' : meta?.[key] || '';
  const groups = new Set(devices.map(d => d.metadata?.group).filter(Boolean));
  choiceInput(form.elements.group, [['', '未分组'], ...[...groups].sort().map(g => [g, g])], meta?.group || '', '新建分组…');
  const tags = form.elements.tags;
  const choices = new Set([...(meta?.tags || []), ...devices.flatMap(d => d.metadata?.tags || [])]);
  const list = $('profile-tags');
  list.replaceChildren();
  for (const tag of choices) {
    const label = document.createElement('label'), box = document.createElement('input');
    box.type = 'checkbox';
    box.value = tag;
    box.onchange = () => {
      const values = new Set(splitTags(tags.value));
      if (box.checked) values.add(tag);
      else values.delete(tag);
      tags.value = [...values].join('，');
    };
    label.append(box, tag);
    list.append(label);
  }
  tags.oninput = () => {
    const values = new Set(splitTags(tags.value));
    for (const box of list.querySelectorAll('input')) box.checked = values.has(box.value);
  };
  tags.oninput();
}
export function profileData() {
  const form = $('profile-form');
  const data = Object.fromEntries(fields.map(key => [key, form.elements[key].value.trim()]));
  const bytes = value => new TextEncoder().encode(value).length;
  data.tags = splitTags(data.tags);
  if (bytes(data.name) > 128 || bytes(data.alias) > 96 || bytes(data.group) > 96 || bytes(data.notes) > 2048) {
    throw new RangeError('显示名称限 128 字节，别名和分组各限 96 字节，备注限 2048 字节。');
  }
  if (data.tags.length > 32 || data.tags.some(tag => bytes(tag) > 64)) throw new RangeError('最多 32 个标签，每个标签限 64 字节。');
  return data;
}

const validVersion = v => typeof v === 'string' && v.length <= 80 && saasVersion.test(v);
export function validUpdate(result) {
  if (result?.verified !== true || typeof result.restarting !== 'boolean' || !validVersion(result.current) || !validVersion(result.latest)) return false;
  const current = result.current.match(/\d+/g), latest = result.latest.match(/\d+/g);
  const diff = latest.findIndex((part, index) => part !== current[index]);
  return diff === -1 || BigInt(latest[diff]) > BigInt(current[diff]);
}
export function updateStatus(session, blocked) {
  const { status, ciBusy, restart } = session;
  if (session.release?.current !== status.version) session.release = null;
  const release = session.release;
  $('update-current').textContent = status.version;
  $('update-latest').textContent = release?.latest || '—';
  $('update-signature').textContent = release ? '验签通过' : '待检查';
  $('update-check').disabled = blocked || !!restart;
  const reason = restart ? '等待进程重新上线。' : status.pending_config ? '请先处理待重启配置。' : ciBusy ? '请等待 CI 作业完成后刷新。'
    : !release ? '检查更新时由设备验证发布签名。' : release.latest === status.version ? '当前已是最新版本。' : '';
  $('update-note').textContent = reason || '更新后将重启进程并核对版本。';
  $('update-apply').disabled = blocked || !!reason;
  $('log-retention').textContent = `设备审计保留 ${status.config.retention_days} 天`;
  $('active-tools').textContent = `设备允许的工具 · ${Array.isArray(status.tools) ? status.tools.join('、') || '无' : '待上报'}`;
}

// Export only known enums and measurements. Device paths, labels and free text stay local.
export function diagnostic(status) {
  const { connector, config, version, platform, arch } = status;
  const summary = {
    version: validVersion(version) ? version : undefined,
    platform: ['darwin', 'linux', 'windows', 'freebsd'].includes(platform) ? platform : undefined,
    arch: ['amd64', 'arm64', '386', 'arm'].includes(arch) ? arch : undefined,
    revision: config.revision, pending_revision: status.pending_config?.revision,
    access: config.access, retention_days: config.retention_days,
    tool_count: Array.isArray(status.tools) ? status.tools.length : undefined,
  };
  if (connector) {
    const info = summary.connector = {};
    if (connectorStates.has(connector.state)) info.state = connector.state;
    if (['lan', 'ipv6', 'udp', 'relay', 'https', 'offline', 'connecting'].includes(connector.path)) info.path = connector.path;
    for (const key of ['quic_rtt_ms', 'jitter_ms', 'sampled_packets', 'loss_pct', 'connect_ms', 'rtt_ms', 'timeouts', 'stall_ms',
      'direct_bytes', 'relay_bytes', 'reconnects', 'fallbacks', 'retry_after_ms']) {
      if (Number.isFinite(connector[key]) && connector[key] >= 0) info[key] = connector[key];
    }
  }
  const anchor = document.createElement('a');
  anchor.download = 'xmesh-diagnostic.json';
  anchor.href = URL.createObjectURL(new Blob([JSON.stringify(summary, null, 2)], { type: 'application/json' }));
  anchor.click();
  setTimeout(() => URL.revokeObjectURL(anchor.href), 1000);
}
