package saasdaemon

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

func ownedProgram(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0200 == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := windows.Handle(f.Fd())
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.NumberOfLinks != 1 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && owner.Equals(user.User.Sid)
}

func (s service) sharedClassic(ctx context.Context, paths []string) bool {
	shared, err := runWithScheduler(ctx, s, func(f *windowsFolder) (bool, error) {
		list, err := f.invoke(f.folder, ole.DISPATCH_METHOD, "GetTasks", 1)
		if err != nil {
			return true, err
		}
		items := list.ToIDispatch()
		count, err := f.invoke(items, ole.DISPATCH_PROPERTYGET, "Count")
		if err != nil || count.VT != ole.VT_I4 || count.Val < 0 {
			return true, errClassicState
		}
		for i := 1; i <= int(count.Val); i++ {
			task, err := f.invoke(items, ole.DISPATCH_PROPERTYGET, "Item", i)
			if err != nil {
				return true, err
			}
			name, err := f.invoke(task.ToIDispatch(), ole.DISPATCH_PROPERTYGET, "Name")
			if err != nil {
				return true, err
			}
			if strings.EqualFold(name.ToString(), s.name) {
				continue
			}
			doc, err := f.invoke(task.ToIDispatch(), ole.DISPATCH_PROPERTYGET, "Xml")
			if err != nil {
				return true, err
			}
			xml := doc.ToString()
			if !strings.Contains(strings.ToLower(xml), "xmesh") {
				continue
			}
			d, err := s.loginTask(xml)
			if err != nil || sameProgram(d.Actions.Entries[0].Command, paths) {
				return true, nil
			}
			// Launchers can invoke the kernel from their arguments.
			args := strings.ToLower(d.Actions.Entries[0].Args)
			if strings.Contains(args, "xmesh.exe") || strings.Contains(args, "xmesh-background.exe") {
				return true, nil
			}
		}
		return false, nil
	})
	return err != nil || shared
}

func (s service) checkDefinition(c Classic, b []byte) error {
	action, sum, err := s.classicTask(string(b))
	if err != nil || sum != c.Digest || !strings.EqualFold(action.Command, c.Executable) {
		return errClassicChanged
	}
	d, err := s.loginTask(string(b))
	if err != nil || d.Settings.Enabled {
		return errClassicChanged
	}
	return nil
}

func (f *windowsFolder) disabledXML(c Classic) ([]byte, error) {
	live, err := f.classic()
	if err != nil || live != c.suspended() {
		return nil, errClassicChanged
	}
	v, err := f.invoke(f.registered, ole.DISPATCH_PROPERTYGET, "Xml")
	if err != nil {
		return nil, err
	}
	data := []byte(v.ToString())
	if len(data) > maxDefinition || f.service.checkDefinition(c, data) != nil {
		return nil, errClassicChanged
	}
	return data, nil
}

func (s service) classicDefinition(ctx context.Context, c Classic) ([]byte, os.FileMode, error) {
	data, err := runWithScheduler(ctx, s, func(f *windowsFolder) ([]byte, error) { return f.disabledXML(c) })
	return data, 0, err
}

func (s service) registeredClassic(ctx context.Context, c Classic) (bool, error) {
	now, err := s.classicInfo(ctx)
	if errors.Is(err, errNotNode) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !c.sameRegistration(now) {
		return false, errClassicChanged
	}
	return true, nil
}

func (s service) unregisterClassic(ctx context.Context, c Classic, sum string) error {
	_, err := runWithScheduler(ctx, s, func(f *windowsFolder) (bool, error) {
		b, err := f.disabledXML(c)
		if err != nil || digestOf(b) != sum {
			return false, errClassicChanged
		}
		return true, f.remove()
	})
	return err
}

func (s service) restoreDefinition(ctx context.Context, c Classic, b []byte, _ os.FileMode) error {
	if err := s.checkDefinition(c, b); err != nil {
		return err
	}
	_, err := runWithScheduler(ctx, s, func(f *windowsFolder) (bool, error) {
		live, err := f.classic()
		if errors.Is(err, errNotNode) {
			return true, f.register(string(b), false)
		}
		if err != nil || !c.sameRegistration(live) {
			return false, errClassicChanged
		}
		return false, nil
	})
	return err
}
