//go:build !windows

package sysinfo

// Network mounts are recognised by their file system type here.
func remoteDrive(string) bool { return false }
