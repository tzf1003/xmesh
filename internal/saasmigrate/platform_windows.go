//go:build windows

package saasmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	winio "github.com/tailscale/go-winio"
	v2 "github.com/tzf1003/xmesh/api/control/v2"
	"golang.org/x/sys/windows"
)

const nonblock = 0

// privdir.Verify checks the directory owner and protected DACL.
func owned(os.FileInfo) bool { return true }

func safeAncestor(st os.FileInfo) bool {
	data, ok := st.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func protected(f *os.File, _ os.FileInfo) bool {
	h := windows.Handle(f.Fd())
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.NumberOfLinks != 1 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	trusted := func(sid *windows.SID) bool {
		return sid != nil && (sid.Equals(user.User.Sid) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid))
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !trusted(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil {
			return false
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || !trusted((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			return false
		}
	}
	return true
}

func tryLock(f *os.File) bool {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}) == nil
}

func checkControl(ctx context.Context, _ string, raw []byte) error {
	if raw == nil {
		return nil
	}
	var ep v2.ControlEndpointFile
	if json.Unmarshal(raw, &ep) != nil || ep.Transport != v2.TransportPipe || !strings.HasPrefix(ep.Endpoint, `\\.\pipe\xmesh-`) || !strings.HasSuffix(ep.Endpoint, "-"+ep.Node) {
		return errBusy
	}
	probe, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	conn, err := winio.DialPipeContext(probe, ep.Endpoint)
	if err == nil {
		conn.Close()
		return errBusy
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return errBusy
}

// MoveFile publishes a directory on the same volume and refuses an existing
// target. atomicfile.Create opens a regular file rather than a directory.
func publish(stage, destination string) error {
	from, err := windows.UTF16PtrFromString(stage)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}

func syncDir(string) error { return nil }
