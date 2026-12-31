package sysinfo

import "golang.org/x/sys/windows"

// remoteDrive reports a mapped network drive, which carries the remote file
// system's name and so cannot be told apart by it.
func remoteDrive(mount string) bool {
	root, err := windows.UTF16PtrFromString(mount + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_REMOTE
}
