// A command identifies the public server only. Pairing happens on the two devices after launch.
const $ = id => document.getElementById(id);
const binaries = new Map([
  ['darwin-arm64', 'macOS · Apple 芯片'], ['darwin-amd64', 'macOS · Intel'],
  ['linux-amd64', 'Linux · x86_64'], ['linux-arm64', 'Linux · ARM64'],
  ['windows-amd64', 'Windows · x64 PowerShell'], ['windows-arm64', 'Windows · ARM64 PowerShell'],
]);

function portable(origin, target, version, sha, extra) {
  const windows = target.startsWith('windows-');
  const url = `${origin}/client/${version}/xmesh-${target}${windows ? '.exe' : ''}`;
  if (windows) return `& { $ErrorActionPreference='Stop'; $p=Join-Path ([IO.Path]::GetTempPath()) ("xmesh-"+[Guid]::NewGuid()+".exe"); try { Invoke-WebRequest -UseBasicParsing '${url}' -OutFile $p; if ((Get-FileHash -Algorithm SHA256 $p).Hash -ne '${sha}') { throw 'SHA-256 mismatch' }; & $p connect --server '${origin}'${extra} } finally { Remove-Item -LiteralPath $p -ErrorAction SilentlyContinue } }`;
  const hash = target.startsWith('darwin-') ? 'shasum -a 256' : 'sha256sum';
  return `(set -e; d=$(mktemp -d); trap 'rm -f "$d/xmesh"; rmdir "$d"' EXIT; curl -qfsS --retry 3 --connect-timeout 15 --max-time 300 '${url}' -o "$d/xmesh"; (cd "$d" && echo '${sha}  xmesh' | ${hash} -c -); chmod 700 "$d/xmesh"; "$d/xmesh" connect --server '${origin}'${extra})`;
}

export function setupLaunch({ approve, refresh }) {
  const dialog = $('connect'), target = $('client-target'), copy = $('copy-command');
  const commands = new Map();
  const origin = location.origin;
  // Never interpolate arbitrary URL characters, server-provided filenames or option values into a shell.
  if (!/^https:\/\/(?:[a-z0-9.-]+|\[[a-f0-9:]+\])(?::[0-9]{1,5})?$/.test(origin)) {
    $('launch').hidden = true;
    return;
  }
  const link = `xmesh://connect?server=${encodeURIComponent(origin)}`;
  commands.set('mac', () => `open -a /Applications/xmesh.app '${link}'`);
  commands.set('cli', extra => `xmesh connect --server '${origin}'${extra}`);
  target.value = /Mac/.test(navigator.platform) ? 'mac' : 'cli';
  const selected = () => commands.get(target.value)?.($('forget').checked ? ' --forget' : '');
  function render() {
    $('forget-option').hidden = target.value === 'mac' || !$('connect-full').hidden;
    const command = selected();
    copy.disabled = !command;
    $('launch-command').textContent = command || '';
    $('command-feedback').textContent = '';
    $('download-mac').hidden = target.value !== 'mac' || !$('download-mac').hasAttribute('href');
    $('launch-hint').textContent = target.value === 'mac'
      ? '适用于已安装的新版 xmesh。完成本机设置后，在桌面弹窗中获取配对码。'
      : '启动独立只读节点，共享主目录下的 XMesh Share。按 Ctrl+C 停止。';
  }
  let loading = false;
  async function loadDownloads() {
    if (loading || commands.size > 2) return;
    loading = true;
    try {
      const result = await fetch('/client/manifest.json', { credentials: 'omit', redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(8000) });
      if (!result.ok) throw new Error();
      const { version, sha256 } = await result.json();
      if (typeof version !== 'string' || !/^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$/.test(version)) throw new Error();
      const valid = key => typeof sha256?.[key] === 'string' && /^[a-f0-9]{64}$/.test(sha256[key]);
      for (const [key, label] of binaries) {
        if (!valid(key)) continue;
        commands.set(key, extra => portable(origin, key, version, sha256[key], extra));
        $('portable').append(new Option(label, key));
      }
      if (valid('mac-dmg')) $('download-mac').href = `/client/${version}/xmesh-mac-arm64.dmg`;
      $('portable').hidden = commands.size === 2;
      if (commands.size === 2 && !valid('mac-dmg')) throw new Error();
      $('download-hint').hidden = true;
      $('download-mac').hidden = target.value !== 'mac' || !valid('mac-dmg');
    } catch {
      $('download-hint').textContent = '暂时无法获取下载列表，可使用已安装的客户端。';
      $('download-hint').hidden = false;
    } finally { loading = false; }
  }
  $('launch').addEventListener('click', () => {
    $('forget').checked = false;
    render();
    $('launch-done').hidden = true;
    $('launch-form').hidden = false;
    $('connect-error').hidden = true;
    $('device-code').value = '';
    dialog.showModal();
    void loadDownloads();
  });
  target.addEventListener('change', () => { $('forget').checked = false; render(); });
  $('forget').addEventListener('change', render);
  copy.addEventListener('click', async () => {
    const command = selected();
    if (!command) return;
    try {
      await navigator.clipboard.writeText(command);
      if (selected() === command) $('command-feedback').textContent = '命令已复制，请在目标设备的终端中运行。';
    } catch { $('command-feedback').textContent = '请选中上方命令，手动复制。'; }
  });
  $('approve-form').addEventListener('submit', event => {
    event.preventDefault();
    const raw = $('device-code').value.trim();
    if (!/^[A-Za-z0-9]{5}[- ]?[A-Za-z0-9]{5}$/.test(raw)) {
      $('connect-error').textContent = '请输入设备上显示的 10 位配对码。';
      $('connect-error').hidden = false;
      $('device-code').focus();
      return;
    }
    void approve(raw.replace(/[- ]/, '').toUpperCase());
  });
  dialog.addEventListener('cancel', event => { if ($('approve-code').disabled) event.preventDefault(); });
  dialog.querySelector('.close').addEventListener('click', event => {
    if ($('approve-code').disabled) event.stopImmediatePropagation();
  });
  dialog.addEventListener('close', () => { $('device-code').value = ''; });
  $('launch-refresh').addEventListener('click', refresh);
}
