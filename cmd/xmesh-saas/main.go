// Command xmesh-saas starts the single-role managed Agent.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saaslogin"
	"github.com/tzf1003/xmesh/internal/saasmigrate"
	"github.com/tzf1003/xmesh/internal/saasupdate"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

var installDaemon = saasdaemon.Enable

var version = "v0.1.0-saas.25"

const usage = `XMesh SaaS · Agent
  xmesh-saas install --offline 已验签的发行目录 [--server https://xs2api.com] [--source 原状态目录] [--background] [--readonly] [--route private-direct|relay]
  xmesh-saas switch [--server https://xs2api.com] [--source 原状态目录] [--readonly] [--route private-direct|relay] [--dry-run]
  xmesh-saas rollback [--server https://xs2api.com] [--dry-run]
  xmesh-saas connect --server https://平台域名 [--workspace 目录] [--readonly] [--terminal on|off] [--device-files on|off] [--background]
  xmesh-saas connect --server https://平台域名 --migrate [--source 原状态目录]
  xmesh-saas connector enable [--server https://xs2api.com] [--workspace 目录] [--migrate]
  xmesh-saas connector status|disable|reauthorize|diagnose|stdio [--server https://xs2api.com]
  xmesh-saas status
  xmesh-saas approve [--server https://xs2api.com] [--workspace 绝对目录] [--terminal on|off] [--device-files on|off]
  xmesh-saas disconnect --server https://平台域名
  xmesh-saas update
  xmesh-saas version

首次连接请在控制台输入配对码，在本机确认所属账号、工作区与管理权限。
新工作区默认只读。所属账号可在控制台的「设备配置」中切换只读和开发。
--route private-direct|relay          自动连接或仅云端中继
--stun 主机:端口                       指定 UDP 地址发现服务
--readonly                            本次启动时将工作区设为只读，之后可在控制台切换
--terminal on|off                     首次绑定默认开启，开发模式下可使用当前用户权限运行 Shell
--device-files on|off                 首次绑定默认开启，允许控制台浏览工作区外的目录
--background                          在当前用户登录时启动 Agent，保留现有 MCP 授权选择
--bind-stdin                          从标准输入读取平台绑定链接，随后确认
install                               安装时检测经典版，经确认接管，在线后卸载旧服务和独占程序
switch                                切换含 Agent 角色的经典版用户服务，失败时尝试恢复旧服务
rollback                              停止本次切换的 SaaS 服务，恢复旧服务和登录启动设置
--dry-run                             预览切换或回退，保留当前服务状态
--migrate                             从已停止的旧版导入，保留原安装与备份
前台模式按 Ctrl+C 停止。disconnect 清除本机平台授权，平台设备登记由账号在控制台撤销。`

var errSupervisedRelaunch = errors.New("交由服务进程重启")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil && (ctx.Err() == nil || len(os.Args) > 1 && (os.Args[1] == "install" || os.Args[1] == "switch" || os.Args[1] == "rollback")) {
		if errors.Is(err, errSupervisedRelaunch) {
			os.Exit(saasupdate.RelaunchExit)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	classicSource                   *saasmigrate.SourceLock
	approved                        *switchApproval
	command                         string
	offline, installed              string
	server, workspace, source, stun string
	migrate, readOnly, stdin        bool
	background, dryRun              bool
	terminal, deviceFiles           string
	route                           hostwire.Route
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	return runCLI(ctx, args, in, out, systemSwitch())
}

func runCLI(ctx context.Context, args []string, in io.Reader, out io.Writer, ops switchOps) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, usage)
		return nil
	}
	if args[0] == "connector" {
		if len(args) < 2 {
			return errors.New("请指定 connector enable、status、disable、reauthorize、diagnose 或 stdio")
		}
		switch args[1] {
		case "enable", "run", "disable", "reauthorize", "diagnose", "status", "stdio":
		default:
			return errors.New("连接器操作无效")
		}
		args = args[1:]
	} else if args[0] == "run" || args[0] == "enable" || args[0] == "disable" || args[0] == "stdio" || args[0] == "diagnose" || args[0] == "reauthorize" {
		return errors.New("请使用 connector 子命令")
	}
	switch args[0] {
	case "version", "--version":
		fmt.Fprintln(out, "xmesh-saas", version)
		return nil
	case "update":
		return updateCommand(ctx, args[1:])
	case "install", "switch", "rollback", "connect", "approve", "disconnect", "enable", "status", "disable", "stdio", "run", "diagnose", "reauthorize":
	default:
		return errors.New("请运行 xmesh-saas --help 查看用法")
	}
	o := options{command: args[0]}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.server, "server", "https://xs2api.com", "")
	if o.command == "switch" || o.command == "rollback" {
		flags.BoolVar(&o.dryRun, "dry-run", false, "")
	}
	if o.command == "install" || o.command == "switch" {
		o.background = o.command == "switch"
		if o.command == "install" {
			flags.StringVar(&o.offline, "offline", "", "")
			flags.BoolVar(&o.background, "background", false, "")
		}
		flags.StringVar(&o.source, "source", "", "")
		flags.BoolVar(&o.readOnly, "readonly", false, "")
		flags.StringVar(&o.route.Kind, "route", "private-direct", "")
	}
	if args[0] == "connect" {
		flags.BoolVar(&o.background, "background", false, "")
	}
	if args[0] == "connect" || args[0] == "enable" {
		flags.StringVar(&o.workspace, "workspace", "", "")
		flags.StringVar(&o.source, "source", "", "")
		flags.BoolVar(&o.migrate, "migrate", false, "")
		flags.BoolVar(&o.readOnly, "readonly", false, "")
		flags.BoolVar(&o.stdin, "bind-stdin", false, "")
		flags.StringVar(&o.route.Kind, "route", "private-direct", "")
		flags.StringVar(&o.stun, "stun", "", "")
	}
	var legacyUnlock bool
	if o.command == "approve" || o.command == "connect" {
		flags.StringVar(&o.terminal, "terminal", "", "")
		flags.StringVar(&o.deviceFiles, "device-files", "", "")
	}
	if o.command == "approve" {
		flags.StringVar(&o.workspace, "workspace", "", "")
		flags.BoolVar(&legacyUnlock, "unlock-readonly", false, "")
	}
	err := flags.Parse(args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, usage)
		return nil
	}
	o.server = strings.TrimSuffix(strings.ToLower(o.server), "/")
	if err != nil || flags.NArg() != 0 || !hostwire.ValidOrigin(o.server) || o.source != "" && !o.migrate && o.command != "switch" && o.command != "install" {
		return errors.New("请检查 HTTPS 平台地址和选项，详见 xmesh-saas --help")
	}
	if args[0] == "connect" || args[0] == "enable" || o.command == "switch" || o.command == "install" {
		switch o.route.Kind {
		case "auto", "private-direct", "relay":
		default:
			return errors.New("请指定有效的连接方式")
		}
	}
	if err := new(consent).SetConsole(o.terminal, o.deviceFiles); err != nil {
		return err
	}
	if legacyUnlock && o.workspace == "" && o.terminal == "" && o.deviceFiles == "" {
		fmt.Fprintln(out, "请在控制台打开「设备配置」切换访问权限，选择「开发」后应用配置。")
		return nil
	}
	if o.command == "approve" && ((o.workspace == "" && o.terminal == "" && o.deviceFiles == "") || (o.workspace != "" && !filepath.IsAbs(o.workspace))) {
		return errors.New("请指定工作区绝对路径、--terminal on|off 或 --device-files on|off")
	}
	if o.command == "install" {
		if o.offline == "" {
			return errors.New("请通过签名安装脚本安装 SaaS 客户端")
		}
		if err := ops.check(ctx, o.offline); err != nil {
			return err
		}
	}
	root, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(root) || !o.dryRun && os.MkdirAll(root, 0700) != nil {
		return errors.New("无法打开用户配置目录")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		if o.dryRun && os.IsNotExist(err) {
			return errors.New("未找到当前用户的配置目录，请用运行经典版服务的原用户执行")
		}
		return err
	}
	base := filepath.Join(root, "xmesh-saas")
	if !o.dryRun {
		if err := ensurePrivate(base); err != nil {
			return err
		}
	} else if st, err := os.Lstat(base); !os.IsNotExist(err) && (err != nil || !st.IsDir() || privdir.Verify(base) != nil) {
		return errors.New("需要私有状态目录")
	}
	hash := sha256.Sum256([]byte(o.server))
	state := filepath.Join(base, fmt.Sprintf("%x", hash[:16]))
	reader := bufio.NewReaderSize(in, 4096)
	// Serialize changes to the login service across the handoff. Its own
	// connector run must be able to start while switch waits for readiness.
	var change *os.File
	switch o.command {
	case "install", "switch", "rollback", "connect", "enable", "disconnect", "approve":
		if o.dryRun {
			break
		}
		change, err = acquireSwitchLock(ctx, state+".switch.lock", 300*time.Millisecond)
		if err != nil {
			return err
		}
		defer func() {
			if change != nil {
				change.Close()
			}
		}()
	}
	if o.command == "install" || o.command == "switch" || o.command == "rollback" {
		err := o.cutover(ctx, root, state, reader, out, ops)
		if errors.Is(err, errLaunchInstalled) {
			if err := change.Close(); err != nil {
				return err
			}
			change = nil
			return ops.launch(ctx, o, in, out)
		}
		return err
	}
	var removing consent
	lockWait := 250 * time.Millisecond
	switch o.command {
	case "status", "disable", "reauthorize", "diagnose":
		return connectorCommand(ctx, state, o.server, o.command, out)
	case "stdio":
		return stdio(ctx, state, o.server)
	case "disconnect":
		removing, err = readConsent(state, o.server)
		if err != nil {
			return errors.New("未找到当前平台的本机授权")
		}
		if !confirm(ctx, reader, out, "停止托管服务并清除 "+o.server+" 在此设备的本机授权？") {
			return errors.New("已取消")
		}
		if err := saasdaemon.Disable(ctx, o.server, state); err != nil {
			return err
		}
		lockWait = 5 * time.Second
	}
	lock, err := filelock.AcquireWithWait(ctx, state+".lock", lockWait)
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if o.command == "enable" {
			if o.stdin || o.migrate {
				return errors.New("已有 Agent 正在运行，请省略绑定和迁移参数")
			}
			prev, err := readConsent(state, o.server)
			if err != nil {
				return err
			}
			if err := o.checkGrant(state, prev); err != nil {
				return err
			}
			return connectorCommand(ctx, state, o.server, "enable", out)
		}
		return errors.New("此平台的 SaaS Agent 正在运行")
	}
	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	if o.command == "disconnect" {
		entry, err := readConsent(state, o.server)
		if err != nil || entry != removing {
			return errors.New("本机授权已变化，请重新确认")
		}
		if err := saaslogin.Forget(o.server, entry.Tenant); err != nil {
			return err
		}
		for _, name := range []string{"connector-settings.json", "connector.json", filepath.Join(entry.Tenant, "connector-enabled.json")} {
			if err := os.Remove(filepath.Join(state, name)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if _, err := hostclient.Unbind(ctx, state); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(state, "consent.json")); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Fprintln(out, "本机授权已清除，请在控制台撤销对应的设备登记。")
		return nil
	}
	if o.migrate {
		if _, err := os.Lstat(filepath.Join(state, "consent.json")); !os.IsNotExist(err) {
			return errors.New("已有本机授权，请省略迁移参数")
		}
		result, err := saasmigrate.Import(ctx, o.source, state, o.server)
		if err != nil {
			return err
		}
		if o.workspace == "" {
			o.workspace = result.Workspace
		}
		fmt.Fprintln(out, "已导入旧版节点，原安装与迁移备份已保留。后续启动可省略 --migrate。")
	}
	if err := ensurePrivate(state); err != nil {
		return err
	}
	for _, p := range []string{"identity-v2", "hosted"} {
		if st, err := os.Lstat(filepath.Join(state, p)); err == nil && !st.IsDir() || err != nil && !os.IsNotExist(err) {
			return errors.New("设备状态路径无效")
		}
	}
	o.classicSource, err = saasmigrate.LockAgentSource(ctx, state)
	if err != nil {
		return err
	}
	release := o.classicSource.Release
	defer func() {
		if release != nil {
			release()
		}
	}()
	if o.command == "approve" {
		prev, err := readConsent(state, o.server)
		if err != nil {
			return errors.New("未找到当前平台的本机授权")
		}
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		b, err := hostclient.Resume(wait, state)
		cancel()
		if err != nil || b.Server != o.server || b.FP != prev.Pin || b.TenantID != prev.Tenant || b.DeviceID != prev.Device {
			return errors.New("请先核对本机绑定与授权")
		}
		err = saasagent.ApproveLocalSettings(saasagent.Options{Binding: b, State: state}, prev, o.workspace, o.terminal, o.deviceFiles, func(prompt string) bool { return confirm(ctx, reader, out, prompt) })
		if err == nil {
			fmt.Fprintln(out, "本机授权已保存，下次启动 Agent 时生效。")
		}
		return err
	}
	if o.command == "connect" && !o.background {
		// A foreground Agent keeps the instance lock. Leave hot connector
		// operations available for the rest of its lifetime.
		if err := change.Close(); err != nil {
			return err
		}
		change = nil
	}
	// Keep the original executable path across a live replacement.
	exe, exeErr := os.Executable()
	recovered := false
	if exeErr == nil && (o.command == "run" || o.command == "connect" && !o.background) {
		recovered, err = saasupdate.RecoverInterrupted(exe, o.server)
		if err != nil {
			return err
		}
	}
	if !recovered {
		err = o.connect(ctx, root, state, reader, out)
	}
	relaunch := recovered || errors.Is(err, saasagent.ErrRelaunch)
	if !relaunch && (err != nil || !o.background && o.command != "enable") {
		return err
	}
	// Drop both the legacy installation guard and the platform lock before
	// the replacement process validates and acquires them again.
	release()
	release = nil
	if err := lock.Close(); err != nil {
		return err
	}
	lock = nil
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if relaunch {
		if exeErr != nil {
			return exeErr
		}
		if saasupdate.Supervised() {
			return errSupervisedRelaunch
		}
		if handled, e := saasupdate.Supervise(ctx, exe, state, o.server); handled || e != nil {
			return e
		}
		return replaceProcess(exe, []string{"connector", "run", "--server", o.server})
	}
	if err := installDaemon(ctx, o.server, state); err != nil {
		return err
	}
	if err := waitDaemon(ctx, state); err != nil {
		return err
	}
	if o.background {
		fmt.Fprintln(out, "Agent 后台服务已启动，登录时自动运行。可在设备管理中查看连接状态和授权。")
		return nil
	}
	return connectorCommand(ctx, state, o.server, "enable", out)
}

func ensurePrivate(dir string) error {
	if st, err := os.Lstat(dir); err == nil {
		if !st.IsDir() || privdir.Verify(dir) != nil {
			return errors.New("需要私有状态目录")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return privdir.Ensure(dir)
}

// Local binding grants are independent of the cloud access mode.
// No credential is stored in this separate consent receipt.
type consent = saasagent.LocalConsent

// Show defaults in the normal pairing confirmation. A service restart or
// binary update must never turn an existing local restriction into a grant.
func bindingConsent(prev, next consent) (consent, bool) {
	same := next.Device != "" && next.Server == prev.Server && next.Device == prev.Device &&
		next.Tenant == prev.Tenant && next.Pin == prev.Pin
	if same {
		next.Terminal, next.DeviceFiles = prev.Terminal && !prev.ReadOnly, prev.DeviceFiles
	} else {
		next.Terminal, next.DeviceFiles = true, true
	}
	return next, same
}

func workspace(raw, root string) (string, error) {
	bad := errors.New("请选择真实、独立的工作目录，避开用户主目录、磁盘根目录及应用状态目录")
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", bad
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", bad
	}
	if raw == "" {
		raw = filepath.Join(home, "XMesh Share")
		if err := os.Mkdir(raw, 0700); err != nil && !os.IsExist(err) {
			return "", bad
		}
	}
	st, err := os.Lstat(raw)
	if err != nil || !st.IsDir() {
		return "", bad
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", bad
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil || !hostclient.Printable(real) || strings.Contains(real, "$HOME") || strings.Contains(real, "%USERPROFILE%") || filepath.Dir(real) == real || cwd.Within(home, real) || cwd.Within(real, root) || cwd.Within(root, real) {
		return "", bad
	}
	return real, nil
}

func (o options) connect(ctx context.Context, root, state string, in *bufio.Reader, out io.Writer) error {
	var b hostwire.Binding
	var prev consent
	var err error
	receipt := filepath.Join(state, "consent.json")
	if raw, e := os.ReadFile(receipt); e == nil {
		if !saaswire.Decode(raw, &prev) || prev.Server != o.server {
			return errors.New("本机授权记录无效")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	settingsPath := filepath.Join(state, "connector-settings.json")
	var settings connectorSettings
	data, readErr := os.ReadFile(settingsPath)
	if readErr == nil {
		if !saaswire.Decode(data, &settings) || (settings.Route != "private-direct" && settings.Route != "relay") || (settings.Version != 0 && settings.Version != 2) {
			return errors.New("本机启动设置无效")
		}
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	resume := o.command == "run" || o.command == "enable" && prev.Device != ""
	if resume {
		if prev.Device == "" || !hostwire.ValidTenant(prev.Tenant) || !filepath.IsAbs(prev.Workspace) || o.stdin || o.command == "run" && readErr != nil {
			return errStopped
		}
		if err := o.checkGrant(state, prev); err != nil {
			return err
		}
		o.workspace = prev.Workspace
		if readErr == nil {
			o.route.Kind, o.stun = settings.Route, settings.STUN
		}
	}
	// Private deployments opt in with their own discovery endpoint.
	if o.server == "https://xs2api.com" && o.route.Kind != "relay" && o.stun == "" {
		o.stun = "stun.xs2api.com:3478"
	}
	if o.workspace == "" {
		o.workspace = prev.Workspace
		if o.workspace == "" {
			migrated, err := saasmigrate.Inspect(state)
			if err != nil {
				return err
			}
			o.workspace = migrated.Workspace
		}
	}
	work, err := workspace(o.workspace, root)
	if err != nil {
		return err
	}
	for _, name := range []string{"receipt.json", "binding.json"} {
		if _, err := os.Lstat(filepath.Join(state, "hosted", name)); os.IsNotExist(err) {
			continue
		}
		wait, stop := context.WithTimeout(ctx, 5*time.Second)
		b, err = hostclient.Resume(wait, state)
		stop()
		if err != nil || b.Server != o.server {
			return errors.New("无法验证本机绑定，请核对平台地址和设备身份")
		}
		break
	}
	label, _ := os.Hostname()
	label = strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(label), "-"), "-")
	if label == "" {
		label = "xmesh"
	}
	label = label[:min(len(label), 55)] + "-saas"
	fmt.Fprintf(out, "XMesh SaaS · Agent %s\n平台 %s\n工作区 %s\n", version, o.server, work)
	pin := b.FP
	var link hostwire.Link
	if resume && (work != prev.Workspace || b.DeviceID == "" || prev.Device != b.DeviceID || prev.Tenant != b.TenantID || prev.Pin != b.FP) {
		return errors.New("连接器授权已失效")
	}
	if b.DeviceID == "" {
		if o.approved != nil {
			link = o.approved.link
		} else if o.stdin {
			line, e := in.ReadSlice('\n')
			if e != nil {
				return errors.New("请从标准输入提供一行完整的绑定链接")
			}
			link, err = hostwire.ParseLink(strings.TrimSpace(string(line)))
		} else {
			var email string
			link, email, err = hostclient.PairCode(ctx, o.server, out, nil)
			if err == nil {
				fmt.Fprintln(out, "授权邮箱", email)
			}
		}
		if err != nil {
			return err
		}
		if link.Server != o.server {
			return hostwire.ErrLink
		}
		pin = link.FP
	} else if o.stdin {
		return errors.New("设备已有绑定，请先核对当前平台登记")
	} else {
		fmt.Fprintln(out, "已登记的租户", b.TenantID)
	}
	next, sameBinding := bindingConsent(prev, consent{Server: o.server, Workspace: work, Pin: pin, Tenant: b.TenantID, Device: b.DeviceID})
	if err := next.SetConsole(o.terminal, o.deviceFiles); err != nil {
		return err
	}
	// A pre-upgrade read-only receipt describes the effective initial mode.
	// Migrate only after verifying the device, tenant, workspace and pin.
	prior := prev
	prior.ReadOnly = false
	if prev.ReadOnly {
		prior.Terminal = false
	}
	if o.approved != nil && next != o.approved.grant {
		return errors.New("本机绑定或工作区授权已变化，请重新确认")
	}
	if next != prior || b.DeviceID == "" {
		if o.approved == nil {
			describeGrant(out, next)
			if prev.Terminal && !next.Terminal {
				fmt.Fprintln(out, "本次授权将关闭控制台交互式终端。")
			}
			if !confirm(ctx, in, out, "确认此平台及工作区授权？") {
				return errors.New("已取消连接")
			}
		}
		if b.DeviceID == "" {
			wait, stop := context.WithTimeout(ctx, 48*time.Second)
			b, err = hostclient.Bind(wait, state, link, label)
			stop()
			if err != nil {
				_, safe := hostclient.BindingFailure(err)
				return safe
			}
			next.Tenant = b.TenantID
			next.Device = b.DeviceID
		}
	}
	if !sameBinding || work != prev.Workspace || prev.ReadOnly || o.readOnly {
		if err := saasagent.InitializeReadOnly(state, next.Tenant); err != nil {
			return err
		}
	}
	if next != prev {
		if err := saasagent.WritePrivate(receipt, next); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "设备 %s\n", b.DeviceID)
	if o.route.Kind == "auto" {
		o.route.Kind = "private-direct"
	}
	// A v1 service was only installed after a successful local login. Carry
	// that intent forward only for the same verified receipt.
	legacy := readErr == nil && settings.Version == 0 && next == prior
	if o.command != "run" {
		settings = connectorSettings{Version: 2, Route: o.route.Kind, STUN: o.stun, Legacy: legacy || settings.Legacy && next == prior}
		if err := saasagent.WritePrivate(settingsPath, settings); err != nil {
			return err
		}
	}
	if o.command == "enable" || o.background {
		return nil
	}
	return saasagent.Run(ctx, saasagent.Options{ClassicSource: o.classicSource, LegacyConnector: legacy || settings.Legacy, STUN: o.stun, State: state, Workspace: work, Version: version, Name: label, Binding: b, Terminal: next.Terminal, DeviceFiles: next.DeviceFiles, Route: o.route, Output: out})
}

func describeGrant(out io.Writer, grant consent) {
	fmt.Fprintf(out, "证书指纹 SPKI SHA-256 %s\n新工作区默认只读。所属账号可在控制台切换到开发模式。第三方客户端和连接器按授权访问工作区内的文件。\n", grant.Pin)
	fmt.Fprintln(out, "授权所属账号查看系统信息、管理 Agent 配置和重启、配置 Pi 模型及对话、配置 CI 来源并允许已授权工作流以选定执行账户运行。本机模式可使用当前用户权限。")
	if grant.DeviceFiles {
		fmt.Fprintln(out, saasagent.FilesNotice)
	} else {
		fmt.Fprintln(out, "控制台文件管理限于工作区。")
	}
	if grant.Terminal {
		fmt.Fprintln(out, saasagent.TerminalNotice)
	} else {
		fmt.Fprintln(out, "控制台终端已关闭。")
	}
}

func confirm(ctx context.Context, in *bufio.Reader, out io.Writer, text string) bool {
	fmt.Fprint(out, text, " [y/N] ")
	answer := make(chan bool, 1)
	go func() {
		raw, err := in.ReadSlice('\n')
		value := strings.ToLower(strings.TrimSpace(string(raw)))
		answer <- err == nil && (value == "y" || value == "yes")
	}()
	select {
	case <-ctx.Done():
		return false
	case yes := <-answer:
		return yes && ctx.Err() == nil
	}
}
