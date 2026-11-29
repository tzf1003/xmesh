package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"

	"github.com/kardianos/service"
)

// userSystemdScript is the unit the service library writes for a node, with one change: the library
// hardcodes WantedBy=multi-user.target, which exists only in the system manager. The per-user manager
// has no such target, so `systemctl --user enable` links the unit under a target that is never reached
// and the node does not start at boot or login. default.target is the user manager's own boot target.
const userSystemdScript = `[Unit]
Description={{Description}}
ConditionFileIsExecutable={{Path | cmdEscape}}
{{range Dependencies}}{{.}}
{{end}}
[Service]
StartLimitInterval=5
StartLimitBurst=10
ExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}
{{if ChRoot}}RootDirectory={{ChRoot | cmd}}
{{end}}{{if WorkingDirectory}}WorkingDirectory={{WorkingDirectory | cmdEscape}}
{{end}}{{if UserName}}User={{UserName}}
{{end}}{{if ReloadSignal}}ExecReload=/bin/kill -{{ReloadSignal}} "$MAINPID"
{{end}}{{if PIDFile}}PIDFile={{PIDFile | cmd}}
{{end}}{{if OutputFileSupport}}StandardOutput=file:{{LogDirectory}}/{{Name}}.out
StandardError=file:{{LogDirectory}}/{{Name}}.err
{{end}}{{if LimitNOFILE}}LimitNOFILE={{LimitNOFILE}}
{{end}}{{if Restart}}Restart={{Restart}}
{{end}}{{if SuccessExitStatus}}SuccessExitStatus={{SuccessExitStatus}}
{{end}}RestartSec=120
EnvironmentFile=-/etc/sysconfig/{{Name}}

{{range EnvVars}}{{.}}
{{end}}[Install]
WantedBy=default.target
`

// useUserSystemdScript points a Linux user-service config at the user manager's boot target. Other
// systems are left to the library's own templates.
func useUserSystemdScript(c *service.Config, goos string) {
	if goos != "linux" {
		return
	}
	if c.Option == nil {
		c.Option = service.KeyValue{}
	}
	c.Option["SystemdScript"] = userSystemdScript
}

// lingerDisabled reports whether the current user's services stop at logout and do not start at boot
// until someone logs in. It returns false when that cannot be determined.
func lingerDisabled(goos string, show func(name string) ([]byte, error)) bool {
	if goos != "linux" {
		return false
	}
	u, err := user.Current()
	if err != nil {
		return false
	}
	out, err := show(u.Username)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "no"
}

func showLinger(name string) ([]byte, error) {
	return exec.Command("loginctl", "show-user", name, "--property=Linger", "--value").Output()
}

// printLingerHint tells the user why an autostart service may still not come up at boot: a user manager
// only exists once the user logged in, unless lingering is on.
func printLingerHint(w io.Writer, goos string, show func(string) ([]byte, error)) {
	if !lingerDisabled(goos, show) {
		return
	}
	fmt.Fprintln(w, "提示: 当前用户未启用 linger，服务要等到该用户登录后才会启动，退出登录后也会停止。")
	fmt.Fprintln(w, "如需开机即启动，请执行: loginctl enable-linger "+currentUserOrPlaceholder())
}

func currentUserOrPlaceholder() string {
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return "$USER"
}
