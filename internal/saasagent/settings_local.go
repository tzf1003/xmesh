package saasagent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// LocalConsent records the grant tied to a verified device binding. It stays
// on the device, separate from cloud snapshots and startup arguments.
type LocalConsent struct {
	Server    string `json:"server"`
	Tenant    string `json:"tenant"`
	Device    string `json:"device"`
	Pin       string `json:"pin"`
	Workspace string `json:"workspace"`
	ReadOnly  bool   `json:"readonly"`
	Terminal  bool   `json:"terminal,omitempty"`
}

const TerminalNotice = "控制台交互式终端将以当前系统用户身份运行 Shell，可访问该用户在工作区外的文件和程序。"

// ApproveLocalSettings is a CLI-only operation. The caller holds the same
// state lock as connect, resumes the binding and supplies the previous grant.
// The confirmation applies to this exact change and is never saved for reuse.
func ApproveLocalSettings(opt Options, workspace string, unlock bool, terminal string, confirm func(string) bool) error {
	b := opt.Binding
	if confirm == nil || !hostwire.ValidTenant(b.TenantID) || !hostwire.ValidOrigin(b.Server) || b.DeviceID == "" || b.FP == "" || !filepath.IsAbs(opt.State) || !filepath.IsAbs(opt.Workspace) {
		return errors.New("请先核对本机绑定与授权")
	}
	old := LocalConsent{Server: b.Server, Tenant: b.TenantID, Device: b.DeviceID, Pin: b.FP, Workspace: opt.Workspace, ReadOnly: opt.ReadOnly, Terminal: opt.Terminal}
	next := old
	if workspace != "" {
		next.Workspace = workspace
	}
	if unlock {
		next.ReadOnly = false
	}
	switch terminal {
	case "on":
		if next.ReadOnly {
			return errors.New("本机已锁定只读，请先核对工作区授权")
		}
		next.Terminal = true
	case "off":
		next.Terminal = false
	case "":
	default:
		return errors.New("终端选项应为 on 或 off")
	}
	if next == old {
		return errors.New("本机授权没有变化")
	}
	opt.Workspace, opt.ReadOnly, opt.Terminal = next.Workspace, next.ReadOnly, next.Terminal
	if opt.Name == "" {
		opt.Name = "xmesh-saas"
	}
	s := &Service{opt: opt, root: filepath.Join(opt.State, b.TenantID)}
	receipt := filepath.Join(opt.State, "consent.json")
	check := func() (saaswire.Config, os.FileInfo, error) {
		var actual LocalConsent
		var c saaswire.Config
		if privdir.Verify(opt.State) != nil || readConfig(receipt, &actual) != nil || actual != old {
			return c, nil, errors.New("本机授权已变化，请重新确认")
		}
		if st, err := os.Lstat(s.root); err == nil && !st.IsDir() || err != nil && !os.IsNotExist(err) {
			return c, nil, errSettings
		}
		if _, err := os.Lstat(s.pendingPath()); !os.IsNotExist(err) {
			return c, nil, errors.New("请先确认或回滚待重启配置")
		}
		info, err := approvedDirectory(opt.Workspace, opt.State)
		if err != nil {
			return c, nil, err
		}
		c, err = s.committedSettings()
		if err != nil {
			return c, nil, err
		}
		if _, err = s.build(c); err != nil {
			return c, nil, errors.New("现有设备配置与新工作区不兼容，请先检查子目录和默认目录")
		}
		return c, info, nil
	}
	before, dir, err := check()
	if err != nil {
		return err
	}
	mode := "保留本机只读锁"
	if !next.ReadOnly {
		mode = "允许平台在此工作区内授予读写权限"
	}
	if next.Terminal {
		mode += "。" + strings.TrimSuffix(TerminalNotice, "。")
	} else if old.Terminal {
		mode += "，关闭控制台交互式终端"
	}
	prompt := fmt.Sprintf("平台 %s，租户 %s，设备 %q，证书指纹 %q\n工作区 %q → %q，%s。确认更改本机授权并在下次启动时生效？", b.Server, b.TenantID, b.DeviceID, b.FP, old.Workspace, next.Workspace, mode)
	if !confirm(prompt) {
		return errors.New("已取消本机授权变更")
	}
	after, current, err := check()
	if err != nil {
		return err
	}
	if !os.SameFile(dir, current) || before.Revision != after.Revision || len(changedFields(before, after)) != 0 {
		return errors.New("设备配置或工作区已变化，请重新确认")
	}
	return WritePrivate(receipt, next)
}

func approvedDirectory(path, state string) (os.FileInfo, error) {
	bad := errors.New("请选择独立的真实工作目录，避开用户主目录、磁盘根目录和应用状态目录")
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, bad
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return nil, bad
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path || !filepath.IsAbs(path) || filepath.Dir(path) == path || cwd.Within(home, path) || !hostclient.Printable(path) || strings.Contains(path, "$HOME") || strings.Contains(path, "%USERPROFILE%") {
		return nil, bad
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(state))
	if err != nil || cwd.Within(root, path) || cwd.Within(path, root) {
		return nil, bad
	}
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() {
		return nil, bad
	}
	return st, nil
}
