package saasdaemon

import (
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func currentUser() (service, error) {
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return service{}, err
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return service{}, err
	}
	return service{
		user: token.User.Sid.String(),
		tool: filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe"),
	}, nil
}

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
