//go:build !windows

package saaspi

import "os/exec"

func hideWindow(*exec.Cmd) {}
