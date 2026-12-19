//go:build !windows

package saasdaemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
)

func currentUser() (service, error) {
	s := service{user: strconv.Itoa(os.Getuid())}
	switch runtime.GOOS {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return s, errFile
		}
		s.directory = filepath.Join(home, "Library", "LaunchAgents")
		s.tool = "/bin/launchctl"
	case "linux":
		dir, err := os.UserConfigDir()
		if err != nil || !filepath.IsAbs(dir) {
			return s, errFile
		}
		s.directory = filepath.Join(dir, "systemd", "user")
		s.tool = "/usr/bin/systemctl"
		if _, err := os.Stat(s.tool); os.IsNotExist(err) {
			s.tool = "/bin/systemctl"
		}
	}
	return s, nil
}

func configureCommand(*exec.Cmd) {}
