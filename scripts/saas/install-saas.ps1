#requires -Version 5.1
# Check the published script's SHA-256 before invoking it.
[CmdletBinding()]
param(
    [string]$Version = '@@VERSION@@',
    [string]$Server,
    [string]$Offline,
    [string]$Source,
    [switch]$Migrate,
    [switch]$SwitchNode,
    [switch]$Relay,
    [switch]$ReadOnly,
    [switch]$Background,
    [switch]$NoLaunch
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$publisher = '@@PUBLISHER@@'
$root = '@@ROOT@@'
if ($Version -cne '@@VERSION@@' -or $publisher -cnotmatch '^[A-Za-z0-9+/]{68}$') { throw 'Use the pinned installer for this release.' }
if (!$NoLaunch -and $Server -cnotmatch '^https://([a-zA-Z0-9.-]+|\[[a-fA-F0-9:]+\])(:[1-9][0-9]{0,4})?/?$') { throw 'Supply an HTTPS origin using -Server.' }
if ($SwitchNode -and ($Migrate -or $Background -or $NoLaunch)) { throw 'Use -SwitchNode with -Server. Omit -Migrate, -Background and -NoLaunch.' }
if ($Source -and $NoLaunch) { throw '-Source requires launching the installer.' }
if ($NoLaunch -and ($Migrate -or $Background)) { throw '-Migrate and -Background require launching connect.' }
if ($env:OS -ne 'Windows_NT') { throw 'This installer requires Windows.' }
$native = $env:PROCESSOR_ARCHITEW6432
if (!$native) { $native = $env:PROCESSOR_ARCHITECTURE }
switch ($native) {
    'AMD64' { $platform = 'windows-amd64' }
    'ARM64' { $platform = 'windows-arm64' }
    default { throw 'Unsupported architecture.' }
}
$name = "xmesh-saas-$Version-$platform.exe"
$work = Join-Path ([IO.Path]::GetTempPath()) ('xmesh-saas-' + [guid]::NewGuid())
function Get-XMeshAssetDigest([string]$FilePath) {
    $digest = [System.Security.Cryptography.SHA256]::Create()
    try {
        $inputStream = [System.IO.File]::OpenRead($FilePath)
        try { return [System.BitConverter]::ToString($digest.ComputeHash($inputStream)).Replace('-', '').ToLowerInvariant() }
        finally { $inputStream.Dispose() }
    } finally { $digest.Dispose() }
}
function Get-Asset([string]$FileName, [long]$Limit) {
    $dest = Join-Path $work $FileName
    if ($Offline) {
        $item = Get-Item -LiteralPath (Join-Path $Offline $FileName)
        if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $item.Length -gt $Limit) { throw 'Invalid offline asset.' }
        Copy-Item -LiteralPath $item.FullName -Destination $dest
    } else {
        $downloaded = $false
        if ($Server) {
            $portalName = if ($FileName -ceq $name) { "xmesh-saas-$platform.exe" } else { $FileName }
            try {
                Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -TimeoutSec 600 -Uri "$($Server.TrimEnd('/'))/saas/$Version/$portalName" -OutFile $dest
                $downloaded = $true
            } catch { Write-Verbose 'Portal unavailable. Trying the release source.' }
        }
        if (!$downloaded) {
            Invoke-WebRequest -UseBasicParsing -TimeoutSec 600 -Uri "$root/saas-$Version/$FileName" -OutFile $dest
        }
    }
    if ((Get-Item -LiteralPath $dest).Length -gt $Limit) { throw 'Release asset exceeds size limit.' }
    return $dest
}
New-Item -ItemType Directory -Path $work | Out-Null
try {
    $manifest = Get-Asset 'saas-manifest.json' 65536
    $sig = Get-Asset 'saas-manifest.json.sig' 4096
    # The installer is pinned by the distribution command. Verify its embedded
    # client digest before the first invocation. The verified Go program then
    # authenticates the original manifest bytes and signature before publishing.
    $pins = @{
        'windows-amd64' = '@@WINDOWS_AMD64@@'
        'windows-arm64' = '@@WINDOWS_ARM64@@'
    }
    $pin = $pins[$platform]
    if ($pin -cnotmatch '^[a-f0-9]{64}$') { throw 'Missing pinned Windows client.' }
    $exe = Get-Asset $name 536870912
    if ((Get-XMeshAssetDigest $exe) -ne $pin) { throw 'Client SHA-256 mismatch.' }
    $expected = Join-Path $env:LOCALAPPDATA 'Programs\xmesh-saas\xmesh-saas.exe'
    $params = @('connect', '--server', $Server)
    if ($SwitchNode) { $params = @('switch', '--server', $Server) }
    elseif (!$NoLaunch -and !$Migrate) { $params = @('install', '--server', $Server, '--offline', $work) }
    if ($Relay) { $params += @('--route', 'relay') }
    if ($Migrate) { $params += '--migrate' }
    if ($Source) { $params += @('--source', $Source) }
    if ($ReadOnly) { $params += '--readonly' }
    if ($Background) { $params += '--background' }
    if ($params[0] -eq 'install') {
        & $exe @params
        if ($LASTEXITCODE -ne 0) { throw 'Installation ended. See the message above.' }
        return
    }
    if ($SwitchNode) {
        & $exe update --check --offline $work --version $Version | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Check the release signature and version.' }
        & $exe @params --dry-run | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Check the existing installation and selected node above.' }
    }
    & $exe update --install --offline $work --version $Version | Out-Null
    if ($LASTEXITCODE -ne 0 -or !(Test-Path -LiteralPath $expected -PathType Leaf) -or
        (Get-XMeshAssetDigest $expected) -ne $pin) { throw 'Check the installed client path and version.' }
} finally { Remove-Item -LiteralPath $work -Recurse -Force }
Write-Output "xmesh-saas $Version  $expected"
if (!$NoLaunch) {
    & $expected @params
    if ($LASTEXITCODE -ne 0) { throw 'Check the connection details above.' }
}
