package main

import (
	"os"
	"os/exec"
)

// Windows has no execve. Hand off to a fresh process in the same job.
func replaceProcess(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
