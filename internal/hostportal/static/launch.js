// A command identifies the public server only. Pairing happens on the two devices after launch.
const $ = id => document.getElementById(id);
const binaries = new Map([
  ['darwin-arm64', 'macOS · Apple 芯片'], ['darwin-amd64', 'macOS · Intel'],
  ['linux-amd64', 'Linux · x86_64'], ['linux-arm64', 'Linux · ARM64'],
  ['windows-amd64', 'Windows · x64 PowerShell'], ['windows-arm64', 'Windows · ARM64 PowerShell'],
]);

async function currentPlatform() {
  const hints = navigator.userAgentData;
  const os = hints?.platform || navigator.platform;
  if (hints?.mobile || /Android|iPhone|iPad/.test(navigator.userAgent) || (/Mac/.test(os) && navigator.maxTouchPoints > 1)) return;
  const platform = /Mac/i.test(os) ? 'darwin' : /Win/i.test(os) ? 'windows' : /Linux/i.test(os) ? 'linux' : '';
  if (!platform) return;
  let arch;
  try {
    const info = await hints?.getHighEntropyValues(['architecture', 'bitness']);
    if (info?.bitness === '32') return;
    arch = info?.architecture;
  } catch { /* Some browsers restrict architecture hints. */ }
  if (!arch && !/Mac/i.test(os)) arch = navigator.platform;
  if (arch && /arm|aarch/i.test(arch)) return `${platform}-arm64`;
  if (arch && /x86|amd64|win/i.test(arch)) return `${platform}-amd64`;
  return platform;
}

function portable(origin, target, version, sha, extra, saas) {
  const windows = target.startsWith('windows-');
  const program = saas ? 'xmesh-saas' : 'xmesh';
  const url = `${origin}/${saas ? 'saas' : 'client'}/${version}/${program}-${target}${windows ? '.exe' : ''}`;
  if (windows) return `& { $ErrorActionPreference='Stop'; $p=Join-Path ([IO.Path]::GetTempPath()) ("${program}-"+[Guid]::NewGuid()+".exe"); try { Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 '${url}' -OutFile $p; if ((Get-FileHash -Algorithm SHA256 $p).Hash -ne '${sha}') { throw 'SHA-256 mismatch' }; & $p connect --server '${origin}'${extra} } finally { Remove-Item -LiteralPath $p -ErrorAction SilentlyContinue } }`;
  const hash = target.startsWith('darwin-') ? 'shasum -a 256' : 'sha256sum';
  return `(set -e; d=$(mktemp -d); trap 'rm -f "$d/${program}"; rmdir "$d"' EXIT; curl -qfsS --retry 3 --connect-timeout 15 --max-time 300 '${url}' -o "$d/${program}"; (cd "$d" && echo '${sha}  ${program}' | ${hash} -c -); chmod 700 "$d/${program}"; "$d/${program}" connect --server '${origin}'${extra})`;
}

// The verified release mirror exposes installers only when both understand
// the switch option. Each installer verifies the signed client before use.
function installCommand(origin, { version, installers, github }, windows, relay, switchNode, background) {
  const file = windows ? 'install-saas.ps1' : 'install-saas.sh';
  const url = `${origin}/saas/${version}/${file}`, sha = installers[file];
  const fallback = `https://github.com/tzf1003/xmesh/releases/download/saas-${version}/${file}`;
  if (windows) {
    const primary = `Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -TimeoutSec 120 '${url}' -OutFile $p`;
    const download = github ? `try { ${primary} } catch { Invoke-WebRequest -UseBasicParsing -TimeoutSec 120 '${fallback}' -OutFile $p }` : primary;
    return `& { $ErrorActionPreference='Stop'; $p=Join-Path ([IO.Path]::GetTempPath()) ("xmesh-"+[Guid]::NewGuid()+".ps1"); try { ${download}; if ((Get-FileHash -Algorithm SHA256 -LiteralPath $p).Hash -ne '${sha}') { throw 'SHA-256 mismatch' }; & $p -Server '${origin}' -Version '${version}'${switchNode ? ' -SwitchNode' : ''}${background ? ' -Background' : ''}${relay ? ' -Relay' : ''} } finally { Remove-Item -LiteralPath $p -ErrorAction SilentlyContinue } }`;
  }
  const options = '--retry 2 --connect-timeout 15 --max-time 120';
  const retry = github ? ` || curl -qfsSL --proto '=https' --proto-redir '=https' ${options} '${fallback}' -o "$f"` : '';
  return `(set -e; f=$(mktemp); trap 'rm -f "$f"' EXIT; curl -qfsS ${options} '${url}' -o "$f"${retry}; test "$(openssl dgst -sha256 -r "$f" | cut -d' ' -f1)" = '${sha}' || { echo 'SHA-256 mismatch' >&2; exit 1; }; bash "$f" --server '${origin}' --version '${version}'${switchNode ? ' --switch' : ''}${background ? ' --background' : ''}${relay ? ' --relay' : ''})`;
}

export const saasVersion = /^v(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)-saas\.(?:0|[1-9]\d*)$/;
const classicVersion = /^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$/;

export function setupLaunch({ approve, refresh }) {
  const dialog = $('connect'), target = $('client-target'), copy = $('copy-command');
  const commands = new Map();
  const origin = location.origin;
  // Never interpolate arbitrary URL characters, server-provided filenames or option values into a shell.
  if (!/^https:\/\/(?:[a-z0-9.-]+|\[[a-f0-9:]+\])(?::[0-9]{1,5})?$/.test(origin)) {
    $('launch').hidden = $('connector-open').hidden = true;
    $('connector-command').parentElement.hidden = true;
    return;
  }
  const link = `xmesh://connect?server=${encodeURIComponent(origin)}`;
  commands.set('saas', extra => `xmesh-saas connect --server '${origin}'${extra}`);
  const connector = `xmesh-saas connector enable --server '${origin}'`;
  commands.set('connector', () => $('saas-route').value === 'relay' ? `${connector} --route relay` : connector);
  $('connector-command').textContent = connector;
  commands.set('mac', () => `open -a /Applications/xmesh.app '${link}'`);
  commands.set('cli', extra => `xmesh connect --server '${origin}'${extra}`);
  target.value = 'saas';
  const isSaaS = () => target.value === 'saas' || target.value.startsWith('saas-');
  // Only the installed client has a durable executable path for a login service.
  const background = () => (target.value === 'saas' || installing()) && $('launch-background').checked;
  let distribution, migrationShortcut;
  const switching = () => isSaaS() && $('switch-node').checked;
  const supportsInstall = () => target.value.startsWith('saas-') && distribution?.takeover;
  const installing = () => supportsInstall() && !switching() && !$('migrate').checked && !$('temporary').checked;
  const canRollback = () => switching() || installing();
  const windows = () => target.value.startsWith('saas-windows-');
  const rollback = () => {
    const program = target.value === 'saas' ? 'xmesh-saas' : windows()
      ? String.raw`& (Join-Path $env:LOCALAPPDATA 'Programs\xmesh-saas\xmesh-saas.exe')` : '"$HOME/.local/bin/xmesh-saas"';
    return `${program} rollback --server '${origin}'`;
  };
  const selected = () => {
    const route = $('saas-route').value === 'relay' ? 'relay' : 'private-direct';
    if (canRollback()) {
      if (target.value === 'saas') return `xmesh-saas switch --server '${origin}' --route ${route}`;
      if (!distribution?.installers) return;
      return installCommand(origin, distribution, windows(), route === 'relay', switching(), installing() && background());
    }
    const extra = isSaaS()
      ? ` --route ${route}${$('migrate').checked ? ' --migrate' : ''}${background() ? ' --background' : ''}`
      : ($('forget').checked ? ' --forget' : '');
    return commands.get(target.value)?.(extra);
  };
  function render() {
    const saas = isSaaS(), local = target.value === 'connector';
    const downloadable = target.value.startsWith('saas-');
    const canInstall = downloadable && !!distribution?.installers;
    $('switch-option').hidden = target.value !== 'saas' && !canInstall;
    if (switching() && $('switch-option').hidden) $('migrate').checked = true;
    const automatic = switching();
    $('temporary-option').hidden = !supportsInstall();
    if (!supportsInstall() && $('temporary').checked) $('saas-mode').querySelector('[value=connect]').checked = true;
    $('switch-label').textContent = supportsInstall() ? '仅切换' : '自动切换';
    $('connect-mode-label').textContent = supportsInstall() ? '安装 SaaS' : '接入设备';
    const install = installing();
    $('copy-rollback').hidden = !canRollback();
    $('saas-portable').label = automatic ? '安装并切换 · 校验安装程序和签名' : install ? '安装 SaaS · 检测经典版' : 'SaaS 免安装 · 下载并校验 SHA-256';
    for (const option of $('saas-portable').children) {
      const label = binaries.get(option.value.slice(5)).replace(' PowerShell', '');
      option.textContent = (automatic ? '安装并切换 · ' : install ? '安装 SaaS · ' : 'SaaS 免安装 · ') + label;
    }
    $('pairing').hidden = local;
    $('saas-mode').hidden = !saas;
    const installed = target.value === 'saas' && !automatic;
    $('launch-options').hidden = $('launch-background-option').hidden = !installed && !install;
    $('route-option').hidden = !saas && !local;
    $('saas-download').hidden = !downloadable;
    if (downloadable) $('saas-download').textContent = automatic || install
      ? `${distribution.version} · 核对安装脚本的 SHA-256，验签后安装到当前用户目录。`
      : `${distribution.version} · 从当前平台下载并校验 SHA-256，退出后清理临时程序。`;
    $('migration-refresh').hidden = !saas || !($('migrate').checked || automatic);
    $('forget-option').hidden = saas || local || target.value === 'mac' || !$('connect-full').hidden;
    $('launch-advanced').hidden = $('route-option').hidden && $('forget-option').hidden && $('launch-options').hidden;
    $('launch-summary').textContent = [
      !$('route-option').hidden && ($('saas-route').value === 'relay' ? '仅云端中继' : '自动连接'),
      !$('launch-options').hidden && (background() ? '登录时启动' : '前台运行'),
      !$('forget-option').hidden && ($('forget').checked ? '清除旧绑定并重新配对' : '重新配对设置'),
    ].filter(Boolean).join(' · ');
    const command = selected();
    copy.disabled = !command;
    $('launch-command').textContent = command || '';
    $('command-feedback').textContent = '';
    $('download-mac').hidden = target.value !== 'mac' || !$('download-mac').hasAttribute('href');
    if (local) {
      $('launch-hint').textContent = '在已安装 xmesh-saas 的设备上运行，按提示完成授权。从侧栏打开「连接器」查看本地 MCP 地址与实际路径。';
    } else if (saas) {
      const shell = target.value.startsWith('saas-windows-') ? '在 PowerShell 中运行。' : '';
      const access = '新工作区默认只读。新版首次绑定默认允许控制台浏览工作区外的目录。切换为「开发」后可编辑文件并以当前用户身份使用终端。';
      if (install) {
        const mode = background() ? '新设备登录后自动启动。' : '新设备默认前台运行，按 Ctrl+C 停止。';
        $('launch-hint').textContent = shell + '用原用户在独立终端运行。检测到经典版 Agent 会先询问是否接管。确认后旧节点及其网关、入口将停止。SaaS 上线后卸载旧服务和独占程序，保留共享程序与回退备份。' + mode + access;
        return;
      }
      if (automatic) {
        const installed = downloadable ? '' : '请使用支持 switch 的 xmesh-saas。';
        $('launch-hint').textContent = shell + installed + '适用于含 Agent 角色的经典版用户服务。先完成旧任务，用原用户在本机独立终端运行。确认后旧服务及网关、入口会停止，原安装保留。看到「SaaS 管理连接在线」后核对设备。切换失败时自动尝试恢复。' + access;
        return;
      }
      const mode = $('migrate').checked
        ? `先停止旧版节点，再在同一设备上运行。迁移会保留原安装与备份，后续启动选择「${supportsInstall() ? '临时运行' : '接入设备'}」。`
        : '首次连接从主目录下的 XMesh Share 开始。';
      $('launch-hint').textContent = shell + mode + access + (background()
        ? '登录后自动启动 Agent，MCP 连接器单独授权。'
        : '按 Ctrl+C 停止。');
    } else $('launch-hint').textContent = target.value === 'mac'
      ? '适用于已安装的新版 xmesh。完成本机设置后，在桌面弹窗中获取配对码。'
      : '启动独立只读节点，共享主目录下的 XMesh Share。按 Ctrl+C 停止。';
  }
  const loading = new Set();
  let autoSelect = false, preferred;
  async function loadDownloads(saas) {
    const group = $(saas ? 'saas-portable' : 'portable');
    if (loading.has(group) || group.childElementCount) return;
    loading.add(group);
    try {
      const path = saas ? '/saas/manifest.json' : '/client/manifest.json';
      const result = await fetch(path, { mode: 'same-origin', credentials: 'omit', redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(8000) });
      if (!result.ok) throw new Error();
      const { version, sha256, installers, takeover, github_fallback } = await result.json();
      if (typeof version !== 'string' || version.length > 80 || !(saas ? saasVersion : classicVersion).test(version)) throw new Error();
      const valid = key => typeof sha256?.[key] === 'string' && /^[a-f0-9]{64}$/.test(sha256[key]);
      const platform = saas && await currentPlatform();
      if (saas) {
        const verified = ['install-saas.sh', 'install-saas.ps1'].every(name =>
          typeof installers?.[name] === 'string' && /^[a-f0-9]{64}$/.test(installers[name]));
        distribution = { version, installers: verified ? installers : null, takeover: verified && takeover === true, github: github_fallback === true };
      }
      for (const [key, label] of binaries) {
        if (!valid(key)) continue;
        const value = saas ? `saas-${key}` : key;
        commands.set(value, extra => portable(origin, key, version, sha256[key], extra, saas));
        group.append(new Option(saas ? `SaaS 免安装 · ${label.replace(' PowerShell', '')}` : label, value));
        if (platform && !preferred && (key === platform || key.startsWith(`${platform}-`))) preferred = value;
      }
      group.hidden = !group.childElementCount;
      if (saas) {
        if (autoSelect && preferred && dialog.open && (!switching() || distribution.installers)) {
          target.value = preferred;
          if (migrationShortcut && distribution.installers) $('saas-mode').querySelector(distribution.takeover ? '[value=connect]' : '[value=switch]').checked = true;
          render();
        }
        return;
      }
      if (valid('mac-dmg')) $('download-mac').href = `/client/${version}/xmesh-mac-arm64.dmg`;
      if (group.hidden && !valid('mac-dmg')) throw new Error();
      $('download-hint').hidden = true;
      $('download-mac').hidden = target.value !== 'mac' || !valid('mac-dmg');
    } catch {
      if (saas) return; // Distribution is optional. The installed CLI remains available.
      $('download-hint').textContent = '经典版 xmesh 下载列表暂不可用，可使用已安装的客户端。';
      $('download-hint').hidden = false;
    } finally { loading.delete(group); }
  }
  function open(mode) {
    migrationShortcut = mode === 'migrate';
    autoSelect = mode !== 'connector';
    target.value = autoSelect ? preferred || 'saas' : 'connector';
    $('forget').checked = false;
    $('launch-advanced').open = false;
    $('launch-background').checked = false;
    $('saas-route').value = 'private-direct';
    const selectedMode = migrationShortcut && !supportsInstall() ? (distribution?.installers ? 'switch' : 'migrate') : 'connect';
    $('saas-mode').querySelector(`[value=${selectedMode}]`).checked = true;
    render();
    $('launch-done').hidden = true;
    $('launch-form').hidden = false;
    $('connect-error').hidden = true;
    $('device-code').value = '';
    dialog.showModal();
    void loadDownloads(true);
    void loadDownloads(false);
  }
  $('launch').addEventListener('click', () => open('connect'));
  $('connector-open').addEventListener('click', () => open('connector'));
  $('agent-migrate').addEventListener('click', () => {
    $('agent').querySelector('.close').click();
    open('migrate');
  });
  target.addEventListener('change', () => { autoSelect = false; $('forget').checked = false; render(); });
  target.addEventListener('pointerdown', () => { autoSelect = false; });
  $('saas-mode').addEventListener('change', () => { autoSelect = false; render(); });
  $('launch-options').addEventListener('change', () => { autoSelect = false; render(); });
  $('saas-route').addEventListener('change', render);
  $('forget').addEventListener('change', render);
  $('copy-rollback').addEventListener('click', async () => {
    if (!canRollback()) return;
    autoSelect = false;
    const command = rollback();
    try {
      await navigator.clipboard.writeText(command);
      if (canRollback() && command === rollback()) $('command-feedback').textContent = '已复制回退命令。请先结束 SaaS 任务，再用原用户在原机器上运行。';
    } catch { $('command-feedback').textContent = command; }
  });
  copy.addEventListener('click', async () => {
    autoSelect = false;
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
  $('migration-refresh').addEventListener('click', event => {
    if ($('approve-code').disabled) event.stopImmediatePropagation();
    else refresh();
  });
}
