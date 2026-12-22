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
	Server      string `json:"server"`
	Tenant      string `json:"tenant"`
	Device      string `json:"device"`
	Pin         string `json:"pin"`
	Workspace   string `json:"workspace"`
	ReadOnly    bool   `json:"readonly,omitempty"` // legacy receipts only, consumed once before startup
	Terminal    bool   `json:"terminal,omitempty"`
	DeviceFiles bool   `json:"device_files,omitempty"`
}

const TerminalNotice = "开发模式下，所属账号可在控制台以当前系统用户身份运行 Shell，访问工作区外的文件和程序。"
const FilesNotice = "控制台文件管理从工作目录打开，可查看当前系统用户有权读取的其他目录，在开发模式下可编辑。"

// SetConsole applies the local choices independently. Empty options keep the grant.
func (g *LocalConsent) SetConsole(terminal, files string) error {
	if terminal != "" && terminal != "on" && terminal != "off" {
		return errors.New("请指定 --terminal on 或 off")
	}
	if files != "" && files != "on" && files != "off" {
		return errors.New("请指定 --device-files on 或 off")
	}
	if terminal != "" {
		g.Terminal = terminal == "on"
	}
	if files != "" {
		g.DeviceFiles = files == "on"
	}
	return nil
}

// ApproveLocalSettings is a CLI-only operation. The caller holds the same
// state lock as connect, resumes the binding and supplies the previous grant.
// The confirmation applies to this exact change and is never saved for reuse.
func ApproveLocalSettings(opt Options, old LocalConsent, workspace, terminal, files string, confirm func(string) bool) error {
	b := opt.Binding
	if confirm == nil || !hostwire.ValidTenant(b.TenantID) || !hostwire.ValidOrigin(b.Server) || b.DeviceID == "" || b.FP == "" || !filepath.IsAbs(opt.State) || !filepath.IsAbs(old.Workspace) ||
		old.Server != b.Server || old.Tenant != b.TenantID || old.Device != b.DeviceID || old.Pin != b.FP {
		return errors.New("请先核对本机绑定与授权")
	}
	next := old
	if old.ReadOnly {
		next.Terminal = false
	}
	if workspace != "" {
		next.Workspace = workspace
	}
	next.ReadOnly = false
	if err := next.SetConsole(terminal, files); err != nil {
		return err
	}
	if next == old {
		return errors.New("本机授权没有变化")
	}
	opt.Workspace, opt.Terminal, opt.DeviceFiles = next.Workspace, next.Terminal, next.DeviceFiles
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
	mode := "所属账号可在控制台切换工作区的只读和开发权限"
	if old.Workspace != next.Workspace || old.ReadOnly {
		mode += "，本次从只读开始"
	}
	if next.DeviceFiles {
		mode += "。" + strings.TrimSuffix(FilesNotice, "。")
	} else if old.DeviceFiles {
		mode += "，控制台文件管理限于工作区"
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
	if old.ReadOnly || old.Workspace != next.Workspace {
		if err := InitializeReadOnly(opt.State, next.Tenant); err != nil {
			return err
		}
	}
	return WritePrivate(receipt, next)
}

// InitializeReadOnly is called with the platform instance lock held. Commit
// the effective mode before replacing a legacy receipt: an interrupted upgrade
// must never restore a masked developer configuration or a staged write grant.
func InitializeReadOnly(state, tenant string) error {
	if !hostwire.ValidTenant(tenant) || privdir.Verify(state) != nil {
		return errSettings
	}
	root := filepath.Join(state, tenant)
	if st, err := os.Lstat(root); err == nil && !st.IsDir() || err != nil && !os.IsNotExist(err) {
		return errSettings
	}
	if err := privdir.Ensure(root); err != nil {
		return err
	}
	s := &Service{root: root}
	c, err := s.committedSettings()
	if err != nil {
		return err
	}
	pending, err := s.readPending()
	if err != nil && !os.IsNotExist(err) && !errors.Is(err, errSettings) {
		return err
	}
	// Advancing the revision invalidates old previews, pending changes and
	// undo slots. The startup path discards any stale pending file.
	if c.Access != "readonly" || err == nil && pending.BaseRevision == c.Revision && pending.Config.Access == "developer" {
		if c.Revision+1 >= 1<<53 {
			return errSettings
		}
		c.Revision++
		c.Access = "readonly"
	}
	return WritePrivate(s.configPath(), c)
}

// A running connector cannot apply startup options. Check an explicit
// --readonly request against the saved mode instead of the consent receipt.
func IsReadOnly(state, tenant string) bool {
	if !hostwire.ValidTenant(tenant) || privdir.Verify(state) != nil {
		return false
	}
	s := &Service{root: filepath.Join(state, tenant)}
	var c saaswire.Config
	return privdir.Verify(s.root) == nil && readConfig(s.configPath(), &c) == nil && c.Valid() && c.Access == "readonly"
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
