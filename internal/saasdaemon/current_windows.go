package saasdaemon

import (
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func currentUser() (service, error) {
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return service{}, err
	}
	sid := token.User.Sid
	return service{user: sid.String(), scheduler: runWindowsTask, matchesUser: func(value string) bool {
		// Some versions of the scheduler return the resolved account in XML.
		account, domain, _, err := sid.LookupAccount("")
		return err == nil && domain != "" && account != "" && strings.EqualFold(domain+"\\"+account, value)
	}}, nil
}

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
