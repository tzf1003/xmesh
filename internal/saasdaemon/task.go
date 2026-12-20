package saasdaemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
)

// Keep all variable data on stdin. The ASCII envelope preserves Unicode paths
// across Windows PowerShell console code pages.
type taskRequest struct {
	Op        operation
	Name      string
	User      string
	Path      string
	Arguments string
}

func (s service) task(ctx context.Context, op operation) (bool, error) {
	request := taskRequest{op, s.name, s.user, s.executable, "connector run --server " + s.origin}
	data, err := json.Marshal(request)
	if err != nil {
		return false, errConfig
	}
	out, err := s.run(ctx, s.tool, base64.StdEncoding.EncodeToString(data), "-NoProfile", "-NonInteractive", "-Command", taskScript)
	if err != nil {
		return false, errService
	}
	switch out {
	case "other":
		return false, errOther
	case "absent", "ok", "1", "2", "3": // disabled, queued or ready
		return false, nil
	case "4": // TASK_STATE_RUNNING
		return true, nil
	default:
		return false, errService
	}
}

// Schedule.Service provides a language-independent state and supports an
// interactive-token logon trigger for the current SID at least privilege.
const taskScript = `
$ErrorActionPreference = 'Stop'
$bytes = [Convert]::FromBase64String([Console]::In.ReadToEnd())
$p = [Text.Encoding]::UTF8.GetString($bytes) | ConvertFrom-Json
$scheduler = New-Object -ComObject Schedule.Service
$scheduler.Connect()
$folder = $scheduler.GetFolder('\')
$task = $null
try {
    $task = $folder.GetTask($p.Name)
} catch {
    $cause = $_.Exception.GetBaseException()
    if ($cause.HResult -ne -2147024894) { throw }
}
if ($task) {
    $old = $task.Definition
    if ($old.RegistrationInfo.Source -ne $p.Name -or $old.Actions.Count -ne 1 -or
        $old.Actions.Item(1).Arguments -cne $p.Arguments) {
        [Console]::Write('other'); exit 0
    }
} elseif ($p.Op -ne 'enable') {
    [Console]::Write('absent'); exit 0
}
if ($p.Op -in @('startup', 'startup_off', 'startup_on')) {
    if ($p.Op -ne 'startup') { $task.Enabled = ($p.Op -eq 'startup_on') }
    if ($task.Enabled) { [Console]::Write('on') } else { [Console]::Write('off') }
    exit 0
}
if ($p.Op -eq 'status') {
    [Console]::Write([int]$task.State); exit 0
}
if ($p.Op -eq 'disable') {
    $active = $task.State -in @(2, 4)
    $task.Enabled = $false
    if ($active) { $task.Stop(0) }
    $folder.DeleteTask($p.Name, 0)
    [Console]::Write('ok'); exit 0
}
if ($p.Op -ne 'enable') { exit 1 }
$definition = $scheduler.NewTask(0)
$definition.RegistrationInfo.Source = $p.Name
$definition.Principal.UserId = $p.User
$definition.Principal.LogonType = 3
$definition.Principal.RunLevel = 0
$trigger = $definition.Triggers.Create(9)
$trigger.UserId = $p.User
$trigger.Enabled = $true
$settings = $definition.Settings
$settings.MultipleInstances = 2
$settings.DisallowStartIfOnBatteries = $false
$settings.StopIfGoingOnBatteries = $false
$settings.StartWhenAvailable = $true
$settings.ExecutionTimeLimit = 'PT0S'
$settings.RestartInterval = 'PT1M'
$settings.RestartCount = 999
$settings.Enabled = $true
$action = $definition.Actions.Create(0)
$action.Path = $p.Path
$action.Arguments = $p.Arguments
$flags = 2
if ($task) {
    $flags = 4
    if ($old.Actions.Item(1).Path -ne $p.Path -and $task.State -in @(2, 4)) { $task.Stop(0) }
}
$registered = $folder.RegisterTaskDefinition($p.Name, $definition, $flags, $p.User, $null, 3)
if ($registered.State -notin @(2, 4)) { $null = $registered.Run($null) }
[Console]::Write('ok')
`
