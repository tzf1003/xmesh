package saasdaemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

// Restrict enumeration to the root folder and user tasks whose name has
// the SID suffix from xmesh install. System services are outside this flow.
func (s service) classicNames(ctx context.Context) ([]string, error) {
	return runWithScheduler(ctx, s, func(f *windowsFolder) ([]string, error) {
		list, err := f.invoke(f.folder, ole.DISPATCH_METHOD, "GetTasks", 0)
		if err != nil {
			return nil, err
		}
		items := list.ToIDispatch()
		count, err := f.invoke(items, ole.DISPATCH_PROPERTYGET, "Count")
		if err != nil || count.VT != ole.VT_I4 || count.Val < 0 {
			return nil, errClassicState
		}
		hash := sha256.Sum256([]byte(s.user))
		suffix := fmt.Sprintf("-%x", hash[:6])
		var names []string
		for i := 1; i <= int(count.Val); i++ {
			task, err := f.invoke(items, ole.DISPATCH_PROPERTYGET, "Item", i)
			if err != nil {
				return nil, err
			}
			name, err := f.invoke(task.ToIDispatch(), ole.DISPATCH_PROPERTYGET, "Name")
			if err != nil {
				return nil, err
			}
			value := name.ToString()
			if classicName.MatchString(value) && strings.HasSuffix(value, suffix) {
				names = append(names, value)
			}
		}
		return names, nil
	})
}

func (f *windowsFolder) classic() (Classic, error) {
	var c Classic
	hash := sha256.Sum256([]byte(f.user))
	if !strings.HasSuffix(f.name, fmt.Sprintf("-%x", hash[:6])) {
		return c, errClassicChanged
	}
	info, err := f.readWith(func(document string) (string, error) {
		a, digest, err := f.service.classicTask(document)
		if err != nil {
			return "", err
		}
		args, err := windows.DecomposeCommandLine("xmesh.exe " + a.Args)
		if err != nil || len(args) == 0 {
			return "", errClassicChanged
		}
		args[0] = a.Command
		err = c.matchArgs(args, "windows")
		if err != nil {
			return "", err
		}
		if a.WorkDir != "" && !strings.EqualFold(filepath.Clean(a.WorkDir), c.Source) {
			return "", errClassicChanged
		}
		c.Digest = digest
		return a.Command, nil
	})
	if err != nil {
		return c, err
	}
	if !info.present {
		return c, errNotNode
	}
	c.Name, c.Enabled, c.Running = f.name, info.enabled, info.active()
	return c, nil
}

func (s service) classicInfo(ctx context.Context) (Classic, error) {
	return runWithScheduler(ctx, s, (*windowsFolder).classic)
}

func (s service) changeClassic(ctx context.Context, live, want Classic) error {
	_, err := runWithScheduler(ctx, s, func(f *windowsFolder) (bool, error) {
		current, err := f.classic()
		if err != nil {
			return false, err
		}
		if current != live {
			return false, errClassicChanged
		}
		if want.Running {
			if !live.Enabled {
				if err := f.setEnabled(true); err != nil {
					return false, err
				}
			}
			if !live.Running {
				if err := f.start(); err != nil {
					return false, err
				}
			}
			if !want.Enabled {
				return false, f.setEnabled(false)
			}
			return true, nil
		}
		if live.Enabled != want.Enabled {
			if err := f.setEnabled(want.Enabled); err != nil {
				return false, err
			}
		}
		current, err = f.classic()
		if err != nil {
			return false, err
		}
		if !current.sameRegistration(live) || current.Enabled != want.Enabled {
			return false, errClassicChanged
		}
		if current.Running {
			return false, f.stop()
		}
		return true, nil
	})
	return err
}
