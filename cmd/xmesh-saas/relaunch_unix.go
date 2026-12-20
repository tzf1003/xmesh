//go:build !windows

package main

import (
	"os"
	"syscall"
)

func replaceProcess(exe string, args []string) error {
	return syscall.Exec(exe, append([]string{exe}, args...), os.Environ())
}
