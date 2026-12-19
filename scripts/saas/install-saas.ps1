#requires -Version 5.1
# Check the published script's SHA-256 before invoking it.
[CmdletBinding()]
param(
    [string]$Version = '@@VERSION@@',
    [string]$Server,
    [string]$Offline,
    [switch]$Migrate,
    [switch]$ReadOnly,
    [switch]$NoLaunch
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$publisher = '@@PUBLISHER@@'
$root = '@@ROOT@@'
if ($Version -cne '@@VERSION@@' -or $publisher -cnotmatch '^[A-Za-z0-9+/]{68}$') { throw 'Use the pinned installer for this release.' }
if (!$NoLaunch -and $Server -cnotmatch '^https://([a-zA-Z0-9.-]+|\[[a-fA-F0-9:]+\])(:[1-9][0-9]{0,4})?/?$') { throw 'Supply an HTTPS origin using -Server.' }
if ($NoLaunch -and $Migrate) { throw '-Migrate requires launching connect.' }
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
function Get-Asset([string]$FileName, [long]$Limit) {
    $dest = Join-Path $work $FileName
    if ($Offline) {
        $item = Get-Item -LiteralPath (Join-Path $Offline $FileName)
        if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $item.Length -gt $Limit) { throw 'Invalid offline asset.' }
        Copy-Item -LiteralPath $item.FullName -Destination $dest
    } else {
        Invoke-WebRequest -UseBasicParsing -TimeoutSec 600 -Uri "$root/saas-$Version/$FileName" -OutFile $dest
    }
    if ((Get-Item -LiteralPath $dest).Length -gt $Limit) { throw 'Release asset exceeds size limit.' }
    return $dest
}
New-Item -ItemType Directory -Path $work | Out-Null
try {
    $manifest = Get-Asset 'saas-manifest.json' 65536
    $sig = Get-Asset 'saas-manifest.json.sig' 4096
    $allowed = Join-Path $work 'allowed_signers'
    [IO.File]::WriteAllText($allowed, "publisher ssh-ed25519 $publisher`n", [Text.Encoding]::ASCII)
    # Preserve signed bytes across Windows PowerShell and PowerShell Core.
    $bytes = [IO.File]::ReadAllBytes($manifest)
    $verify = New-Object System.Diagnostics.Process
    try {
        $verify.StartInfo.FileName = (Get-Command ssh-keygen.exe -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
        $verify.StartInfo.Arguments = "-Y verify -f `"$allowed`" -I publisher -n xmesh-saas-update -s `"$sig`""
        $verify.StartInfo.UseShellExecute = $false
        $verify.StartInfo.RedirectStandardInput = $true
        $verify.StartInfo.RedirectStandardOutput = $true
        [void]$verify.Start()
        # Close the raw pipe itself. Closing the StreamWriter can append its
        # encoding preamble to the signed message on Windows PowerShell 5.1.
        $pipe = $verify.StandardInput.BaseStream
        try {
            $pipe.Write($bytes, 0, $bytes.Length)
            $pipe.Flush()
        } finally { $pipe.Dispose() }
        $verify.WaitForExit()
        if ($verify.ExitCode -ne 0) { throw 'Check the publisher signature and OpenSSH -Y support.' }
    } finally { $verify.Dispose() }
    $doc = [Text.Encoding]::UTF8.GetString($bytes) | ConvertFrom-Json
    $asset = $doc.clients.$platform
    if ($doc.schema_version -ne 1 -or $doc.product -cne 'xmesh-saas' -or $doc.channel -cne 'saas' -or
        $doc.version -cne $Version -or $doc.tag -cne "saas-$Version" -or $asset.name -cne $name -or
        $asset.size -lt 1 -or $asset.size -gt 536870912 -or $asset.sha256 -cnotmatch '^[a-f0-9]{64}$') { throw 'Release identity or platform mismatch.' }
    $exe = Get-Asset $name $asset.size
    if ((Get-Item -LiteralPath $exe).Length -ne $asset.size -or (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash -ne $asset.sha256) { throw 'Client size or SHA-256 mismatch.' }
    $expected = Join-Path $env:LOCALAPPDATA 'Programs\xmesh-saas\xmesh-saas.exe'
    & $exe update --install --offline $work --version $Version | Out-Null
    if ($LASTEXITCODE -ne 0 -or !(Test-Path -LiteralPath $expected -PathType Leaf) -or
        (Get-FileHash -LiteralPath $expected -Algorithm SHA256).Hash -ne $asset.sha256) { throw 'Check the installed client path and version.' }
} finally { Remove-Item -LiteralPath $work -Recurse -Force }
Write-Output "xmesh-saas $Version  $expected"
if (!$NoLaunch) {
    $params = @('connect', '--server', $Server)
    if ($Migrate) { $params += '--migrate' }
    if ($ReadOnly) { $params += '--readonly' }
    & $expected @params
    if ($LASTEXITCODE -ne 0) { throw 'Check the connection details above.' }
}
