package saasdaemon

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// Run the actual PowerShell logic with an in-memory scheduler. The script
// handed to pwsh contains no COM activation, including on Windows hosts.
func TestTaskScript(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh unavailable")
	}
	const fixture = `
$scheduler = [pscustomobject]@{}
$scheduler | Add-Member ScriptMethod Connect {}
$scheduler | Add-Member ScriptMethod GetFolder {
    if ($args[0] -ne '\') { throw 'folder' }
    return $this
}
$scheduler | Add-Member ScriptMethod GetTask {
    if ($p.Op -eq 'enable') { throw [IO.FileNotFoundException]::new() }
    $actions = [pscustomobject]@{Count=1}
    $actions | Add-Member ScriptMethod Item { return @{Arguments=$p.Arguments} }
    $t = [pscustomobject]@{Enabled=$true;State=4;Definition=@{RegistrationInfo=@{Source=$p.Name};Actions=$actions}}
    $t | Add-Member ScriptMethod Stop { $this.State = 3 }
    return $t
}
$scheduler | Add-Member ScriptMethod DeleteTask {
    if ($task.Enabled -or $task.State -ne 3 -or $args[0] -ne $p.Name) { throw 'stop before delete' }
}
$scheduler | Add-Member ScriptMethod NewTask {
    $actions = [pscustomobject]@{entry=@{}}
    $actions | Add-Member ScriptMethod Create { if ($args[0] -ne 0) {throw 'exec'}; return $this.entry }
    $triggers = [pscustomobject]@{entry=@{}}
    $triggers | Add-Member ScriptMethod Create { if ($args[0] -ne 9) {throw 'logon'}; return $this.entry }
    return @{RegistrationInfo=@{};Principal=@{};Settings=@{};Actions=$actions;Triggers=$triggers}
}
$scheduler | Add-Member ScriptMethod RegisterTaskDefinition {
    param($name,$d,$flags,$id,$credential,$logon)
    if ($name -ne $p.Name -or $flags -ne 2 -or $id -ne $p.User -or $null -ne $credential -or $logon -ne 3 -or
        $d.Principal.UserId -ne $id -or $d.Principal.RunLevel -ne 0 -or $d.Principal.LogonType -ne 3 -or
        $d.Triggers.entry.UserId -ne $id -or $d.Actions.entry.Path -cne $p.Path -or
        $d.Actions.entry.Arguments -cne 'connector run --server https://[::1]:8443' -or
        $d.Settings.MultipleInstances -ne 2 -or $d.Settings.ExecutionTimeLimit -ne 'PT0S') { throw 'task' }
    $result = [pscustomobject]@{State=3}
    $result | Add-Member ScriptMethod Run { [Console]::Write('started-') }
    return $result
}
`
	s := sample(t, "windows")
	s.executable = `C:\测试 & X\xmesh-saas.exe`
	for _, op := range []operation{enable, status, disable} {
		s.run = func(ctx context.Context, _ string, input string, args ...string) (string, error) {
			script := strings.Replace(args[3], "$scheduler = New-Object -ComObject Schedule.Service", fixture, 1)
			if strings.Contains(script, "-ComObject") || !strings.Contains(script, fixture) {
				t.Fatal("scheduler must be isolated")
			}
			args[3] = script
			cmd := exec.CommandContext(ctx, pwsh, args...)
			cmd.Stdin = strings.NewReader(input)
			cmd.Env = []string{"HOME=" + t.TempDir(), "POWERSHELL_TELEMETRY_OPTOUT=1", "POWERSHELL_UPDATECHECK=Off"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s fixture failed %v, %s", op, err, out)
			}
			if op == enable && string(out) != "started-ok" {
				t.Fatalf("unexpected start result %q", out)
			}
			return strings.TrimPrefix(string(out), "started-"), nil
		}
		if ok, err := s.manage(t.Context(), op); err != nil || ok != (op == status) {
			t.Fatalf("%s result %v, %v", op, ok, err)
		}
	}
}
