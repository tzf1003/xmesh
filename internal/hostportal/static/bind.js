// The only copy of the active link stays in module memory. In particular, keep
// it out of DOM attributes, form values and normal browser navigation URLs.
let link = '';
let deadline = 0;
let timer;
const handoff = location.pathname === '/bind';
const maxLifetime = 10 * 60 * 1000;
const $ = id => document.getElementById(id);

function parseLink(raw) {
  if (location.protocol !== 'https:' || typeof raw !== 'string' || raw.length > 2048) return;
  const native = 'xmesh://bind?';
  const web = `${location.origin}/bind#`;
  const isNative = raw.startsWith(native);
  if (!isNative && !raw.startsWith(web)) return;
  const params = new URLSearchParams(raw.slice(isNative ? native.length : web.length));
  if (params.size !== (isNative ? 4 : 3)) return;
  if (isNative && params.get('server') !== location.origin) return;
  const token = params.get('token');
  const fp = params.get('fp');
  // Match hostwire's 32-byte, unpadded base64url token and SPKI SHA-256 pin.
  if (params.get('v') !== '1' || !/^xmb1_[\w-]{42}[AEIMQUYcgkosw048]$/.test(token) || !/^[a-f0-9]{64}$/.test(fp)) return;
  return { fp, url: `${native}v=1&server=${encodeURIComponent(location.origin)}&token=${token}&fp=${fp}` };
}

export function clearBinding() {
  link = '';
  deadline = 0;
  clearInterval(timer);
  $('open-bind').disabled = true;
  $('bind-status').hidden = false;
  $('bind-status').textContent = '';
  if (handoff) {
    $('handoff').hidden = true;
    $('fingerprint').textContent = '';
  } else {
    $('copy-bind').disabled = $('copy-web').disabled = true;
    $('remaining').textContent = '';
    $('expires').textContent = '';
  }
}

function active() {
  if (!link) return false;
  const seconds = Math.ceil((deadline - Date.now()) / 1000);
  if (seconds <= 0) {
    clearBinding();
    $('bind-status').textContent = '链接已过期，请重新生成。';
    if (!handoff) $('renew').hidden = false;
    return false;
  }
  if (!handoff) $('remaining').textContent = `剩余 ${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`;
  return true;
}

export function prepareBinding(raw, expiresAt) {
  clearBinding();
  const parsed = parseLink(raw);
  const expiry = Date.parse(expiresAt);
  if (!parsed || (!handoff && !Number.isFinite(expiry))) return false;
  link = parsed.url;
  deadline = Date.now() + maxLifetime;
  $('bind-host').textContent = location.origin;
  $('open-bind').disabled = false;
  if (handoff) {
    $('fingerprint').textContent = `证书指纹（SHA-256） ${parsed.fp}`;
    $('handoff').hidden = false;
  } else {
    deadline = Math.min(expiry, deadline);
    $('expires').textContent = `有效至 ${new Date(deadline).toLocaleString('zh-CN', { hour12: false })}`;
    $('copy-bind').disabled = $('copy-web').disabled = false;
    $('renew').hidden = true;
  }
  if (active()) timer = setInterval(active, 1000);
  return true;
}

function readFragment() {
  const url = new URL(location.href);
  try {
    history.replaceState(null, '', '/bind');
    if (prepareBinding(url.href)) return;
  } catch {
    // A failed history replacement must leave the handoff disabled.
  }
  clearBinding();
  $('bind-status').textContent = '绑定链接无效，请从控制台重新生成。';
}

if (handoff) {
  readFragment();
  window.addEventListener('hashchange', readFragment);
  window.addEventListener('pageshow', event => { if (event.persisted) readFragment(); });
} else {
  $('binding').addEventListener('close', clearBinding);
  for (const id of ['copy-bind', 'copy-web']) $(id).addEventListener('click', async () => {
    if (!active()) return;
    const issued = deadline;
    let message;
    try {
      // The alternate URL keeps both the token and the pin after the '#'.
      const fields = new URL(link).searchParams;
      fields.delete('server');
      await navigator.clipboard.writeText(id === 'copy-web' ? `${location.origin}/bind#${fields}` : link);
      message = '链接已复制，请在目标设备上打开。';
    } catch {
      message = '复制失败，请允许浏览器访问剪贴板后重试。';
    }
    if (issued === deadline && active()) $('bind-status').textContent = message;
  });
}

$('open-bind').addEventListener('click', () => {
  if (!active()) return;
  $('bind-status').textContent = '若客户端未打开，请检查 xmesh 是否已安装并允许浏览器打开应用。';
  try {
    location.assign(link);
  } catch {
    $('bind-status').textContent = '浏览器无法打开 xmesh，请检查应用权限。';
  }
});
window.addEventListener('pagehide', clearBinding);
document.addEventListener('visibilitychange', active);
