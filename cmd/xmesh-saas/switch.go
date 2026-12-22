package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saasmigrate"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Keep the recovery record beside the platform directory. Import requires
// a new directory and a crash can occur before it has even been created.
type switchRecord struct {
	Version int                 `json:"version"`
	Server  string              `json:"server"`
	Old     saasdaemon.Classic  `json:"classic"`
	Phase   string              `json:"phase"`
	Removal *saasdaemon.Removal `json:"removal,omitempty"`
}

const (
	suspending = "suspending"
	starting   = "starting"
	retiring   = "retiring"
	active     = "active"
	restored   = "restored"
)

var errSwitchRecord = errors.New("切换记录无效，请核对本机服务和平台目录")
var errExisting = errors.New("该平台已有 SaaS 数据，请核对原有连接和设备登记")

func readSwitch(state, server string) (switchRecord, error) {
	var record switchRecord
	path := state + ".switch.json"
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return record, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return record, errSwitchRecord
	}
	raw, err := os.ReadFile(path)
	if err != nil || !saaswire.Decode(raw, &record) || record.Version != 1 || record.Server != server || record.Old.Name == "" || !filepath.IsAbs(record.Old.Source) {
		return record, errSwitchRecord
	}
	if (record.Phase == retiring && record.Removal == nil) || (record.Removal != nil && (record.Phase == suspending || record.Phase == starting || record.Old.Executable == "")) {
		return record, errSwitchRecord
	}
	switch record.Phase {
	case suspending, starting, retiring, active, restored:
		return record, nil
	default:
		return record, errSwitchRecord
	}
}

func (r *switchRecord) save(state, phase string) error {
	next := *r
	next.Phase = phase
	if err := saasagent.WritePrivate(state+".switch.json", next); err != nil {
		return err
	}
	*r = next
	return nil
}

type switchApproval struct {
	grant consent
	link  hostwire.Link
}

type switchOps struct {
	installOps
	pair                       func(context.Context, string, io.Writer) (hostwire.Link, string, error)
	find                       func(context.Context, string) (saasdaemon.Classic, error)
	validate, restore          func(saasdaemon.Classic, context.Context) error
	suspend                    func(saasdaemon.Classic, context.Context, func() error) error
	vacant, start, stop, ready func(context.Context, string, string) error
}

func systemSwitch() switchOps {
	return switchOps{
		installOps: systemInstall(),
		pair: func(ctx context.Context, server string, out io.Writer) (hostwire.Link, string, error) {
			return hostclient.PairCode(ctx, server, out, nil)
		},
		find: saasdaemon.FindClassic, validate: saasdaemon.Classic.Validate,
		suspend: saasdaemon.Classic.Suspend, restore: saasdaemon.Classic.Restore,
		vacant: saasdaemon.RequireVacant, start: saasdaemon.Enable, stop: saasdaemon.Disable, ready: waitManaged,
	}
}

func waitManaged(ctx context.Context, server, state string) error {
	if err := waitManagementIPC(ctx, state); err != nil {
		return err
	}
	running, err := saasdaemon.Running(ctx, server, state)
	if err != nil {
		return err
	}
	if !running {
		return errors.New("请核对 SaaS 后台服务的运行状态")
	}
	return nil
}

func waitManagementIPC(ctx context.Context, state string) error {
	wait, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	for {
		var status struct {
			Online bool `json:"management_online"`
		}
		if saasdaemon.CallIPC(wait, state, "connector.status", &status) == nil && status.Online {
			return nil
		}
		select {
		case <-wait.Done():
			return errors.New("未能确认 SaaS 管理连接，请检查网络、平台地址和设备授权")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func acquireSwitchLock(ctx context.Context, path string, timeout time.Duration) (*os.File, error) {
	lock, err := filelock.AcquireWithWait(ctx, path, timeout)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("无法锁定本机状态，请检查用户目录和写入权限")
		}
		return nil, errors.New("本机正在运行 Agent 或其他切换操作，请核对服务状态")
	}
	return lock, nil
}

// Different platform origins have distinct instance locks but can select
// the same classic service. Serialize the entire stop/start/recovery window.
func lockClassic(ctx context.Context, state, name string) (*os.File, error) {
	sum := sha256.Sum256([]byte(strings.ToLower(name)))
	path := filepath.Join(filepath.Dir(state), fmt.Sprintf("classic-%x.lock", sum[:16]))
	return acquireSwitchLock(ctx, path, 300*time.Millisecond)
}

func (o options) rollbackCommand() string {
	executable, err := os.Executable()
	// The installer runs preflight from a temporary, versioned download.
	if o.installed != "" {
		executable, err = o.installed, nil
	} else if o.command == "install" || o.dryRun && strings.HasPrefix(filepath.Base(executable), "xmesh-saas-v") {
		if runtime.GOOS == "windows" {
			return `& "$env:LOCALAPPDATA\Programs\xmesh-saas\xmesh-saas.exe" rollback --server '` + o.server + "'"
		}
		return `"$HOME/.local/bin/xmesh-saas" rollback --server '` + o.server + "'"
	}
	if err != nil || !hostclient.Printable(executable) {
		executable = "xmesh-saas"
	}
	if runtime.GOOS == "windows" {
		executable = "& '" + strings.ReplaceAll(executable, "'", "''") + "'"
	} else {
		executable = "'" + strings.ReplaceAll(executable, "'", "'\\''") + "'"
	}
	return executable + " rollback --server '" + o.server + "'"
}

func (o *options) cutover(ctx context.Context, root, state string, in *bufio.Reader, out io.Writer, ops switchOps) error {
	record, err := readSwitch(state, o.server)
	if err != nil {
		return err
	}
	if o.command == "rollback" {
		if record.Phase == "" {
			return errors.New("此平台没有 switch 切换记录，请核对原服务和设备登记")
		}
		if record.Phase == restored {
			fmt.Fprintln(out, "已恢复切换前的服务设置。")
			return nil
		}
		if err := record.validate(ctx, state, ops); err != nil {
			return err
		}
		fmt.Fprintf(out, "平台 %s\n将恢复旧节点 %s（%s），保留 SaaS 数据和设备登记。\n", o.server, record.Old.Name, record.Old.Source)
		if record.Removal != nil {
			for _, p := range record.Removal.Programs {
				fmt.Fprintln(out, "将恢复经典版程序", p.Path)
			}
		}
		if o.dryRun {
			return nil
		}
		if !confirm(ctx, in, out, "请先完成 SaaS 任务。确认恢复旧服务？") {
			return errors.New("已取消回退")
		}
		guard, err := lockClassic(ctx, state, record.Old.Name)
		if err != nil {
			return err
		}
		defer guard.Close()
		return record.recover(context.WithoutCancel(ctx), state, out, ops)
	}
	if record.Phase != "" && o.source != "" && o.source != record.Old.Source {
		return errExisting
	}
	var detected *saasdaemon.Classic
	if o.command == "install" && record.Phase == "" {
		candidate, err := ops.find(ctx, o.source)
		if saasdaemon.IsAbsent(err) && o.source == "" {
			if err := o.publish(ctx, out, ops); err != nil {
				return err
			}
			return errLaunchInstalled
		}
		if err != nil {
			return err
		}
		detected = &candidate
	}
	switch record.Phase {
	case active:
		if err := record.validate(ctx, state, ops); err != nil {
			return err
		}
		if o.readOnly {
			grant, err := readConsent(state, o.server)
			if err != nil {
				return err
			}
			if err := o.checkGrant(state, grant); err != nil {
				return err
			}
		}
		if err := ops.ready(ctx, o.server, state); err != nil {
			return fmt.Errorf("%w。请检查后台服务或执行 %s", err, o.rollbackCommand())
		}
		if o.command == "install" && record.Removal == nil {
			return o.finishSuspended(ctx, state, in, out, ops, &record)
		}
		if o.command == "install" {
			if err := o.publish(ctx, out, ops); err != nil {
				return err
			}
		}
		fmt.Fprintln(out, "已切换到 SaaS，管理连接在线。")
		return nil
	case suspending, starting, retiring:
		return fmt.Errorf("检测到上次切换中断，请先执行 %s", o.rollbackCommand())
	case restored:
		o.source = record.Old.Source
	default:
		if _, err := os.Lstat(state); !os.IsNotExist(err) {
			imported, err := saasmigrate.Inspect(state)
			if err != nil {
				return err
			}
			if imported.Source != "" {
				return errors.New("此前已手动迁移，保留现有 SaaS 配置。原服务状态请按手动迁移流程核对")
			}
			return errExisting
		}
	}
	var old saasdaemon.Classic
	if detected != nil {
		old = *detected
	} else {
		old, err = ops.find(ctx, o.source)
		if err != nil {
			return err
		}
	}
	plan, err := saasmigrate.PlanSwitch(old.Source, state, o.server)
	if err != nil {
		return err
	}
	if old.DefaultState && filepath.Base(old.Source) != plan.Node {
		return errors.New("旧服务使用的默认状态目录与节点名不一致，请核对配置")
	}
	if err := ops.vacant(ctx, o.server, state); err != nil {
		return err
	}
	work := plan.Workspace
	var prior consent
	if plan.Reuse {
		if _, err := os.Lstat(filepath.Join(state, "consent.json")); !os.IsNotExist(err) {
			previous, err := readConsent(state, o.server)
			if err != nil {
				return err
			}
			prior = previous
			if plan.RootToShare && previous.Workspace != plan.Workspace {
				return errors.New("已授权的工作区与本次接管范围不同，请核对本机授权")
			}
			work = previous.Workspace
		}
	}
	useDefault := work == ""
	if useDefault {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		work = filepath.Join(home, "XMesh Share")
	}
	b := plan.Registration
	binding := "在控制台输入配对码"
	if b.DeviceID != "" {
		binding = "沿用同平台登记"
	}
	fmt.Fprintf(out, "旧节点 %s（%s）\n平台 %s，%s\n工作区 %s\n", old.Name, old.Source, o.server, binding, work)
	if plan.RootToShare {
		fmt.Fprintln(out, "旧节点使用磁盘根目录。确认后将使用上述独立工作区，控制台文件管理限于该目录，交互式终端关闭。")
		o.terminal, o.deviceFiles = "off", "off"
	}
	if plan.Gateway || plan.Ingress {
		fmt.Fprintln(out, "本次接入单角色 Agent。旧节点的网关或入口会随服务一起停止。")
	}
	var removal *saasdaemon.Removal
	if o.command == "install" {
		o.background = true
		removal, err = previewRemoval(ctx, old, out, ops)
		if err != nil {
			return err
		}
		if b.DeviceID == "" && !confirm(ctx, in, out, takeoverPrompt) {
			return errCanceledInstall
		}
	} else {
		fmt.Fprintln(out, "将停用旧节点及其登录启动，保留原安装和迁移备份。SaaS 将在当前用户登录时启动。")
	}
	if o.dryRun {
		return nil
	}
	// Pairing can take minutes. Keep serving until the operator has approved
	// the exact grant. A changed grant aborts the switch before redemption.
	o.approved = &switchApproval{grant: consent{Server: o.server, Workspace: work, Pin: b.FP, Tenant: b.TenantID, Device: b.DeviceID}}
	if b.DeviceID == "" {
		link, email, err := ops.pair(ctx, o.server, out)
		if err != nil {
			return err
		}
		if link.Server != o.server {
			return hostwire.ErrLink
		}
		fmt.Fprintln(out, "授权邮箱", email)
		o.approved.link = link
		o.approved.grant.Pin = link.FP
	} else {
		fmt.Fprintln(out, "已登记的租户", b.TenantID)
	}
	o.approved.grant, _ = bindingConsent(prior, o.approved.grant)
	if err := o.approved.grant.SetConsole(o.terminal, o.deviceFiles); err != nil {
		return err
	}
	describeGrant(out, o.approved.grant)
	prompt := "请先完成旧节点任务。确认上述授权并切换？"
	if removal != nil {
		prompt = "确认上述平台授权并开始接管？"
		if b.DeviceID != "" {
			prompt = "请核对上述授权。" + takeoverPrompt
		}
	}
	if !confirm(ctx, in, out, prompt) {
		if removal != nil {
			return errCanceledInstall
		}
		return errors.New("已取消切换")
	}
	if useDefault || plan.RootToShare {
		o.workspace, err = workspace("", root)
	} else {
		o.workspace, err = workspace(work, root)
	}
	if err != nil {
		return err
	}
	if o.workspace != work {
		return errors.New("工作区路径已变化，请核对目录后重试")
	}
	record = switchRecord{Version: 1, Server: o.server, Old: old}
	return o.performSwitch(ctx, root, state, in, out, ops, plan, &record, removal)
}

func (o options) performSwitch(ctx context.Context, root, state string, in *bufio.Reader, out io.Writer, ops switchOps, plan saasmigrate.SwitchPlan, r *switchRecord, removal *saasdaemon.Removal) (result error) {
	guard, err := lockClassic(ctx, state, r.Old.Name)
	if err != nil {
		return err
	}
	defer guard.Close()
	lock, err := acquireSwitchLock(ctx, state+".lock", 300*time.Millisecond)
	if err != nil {
		return err
	}
	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	// Revalidate after the operator's confirmation, before pausing anything.
	if err := ops.vacant(ctx, o.server, state); err != nil {
		return err
	}
	if _, err := os.Lstat(state); !plan.Reuse && !os.IsNotExist(err) {
		return errExisting
	}
	if err := plan.Recheck(); err != nil {
		return err
	}
	if removal != nil {
		if err := o.publish(ctx, out, ops); err != nil {
			return err
		}
		if err := plan.Recheck(); err != nil {
			return err
		}
		if err := ops.vacant(ctx, o.server, state); err != nil {
			return err
		}
	}
	defer func() {
		if result == nil || r.Phase == "" {
			return
		}
		// The source guard is released before this defer. Recovery acquires
		// the platform lock again, even on cancellation or a failed install.
		if lock != nil {
			lock.Close()
			lock = nil
		}
		if err := r.recover(context.WithoutCancel(ctx), state, out, ops); err != nil {
			result = errors.Join(result, fmt.Errorf("自动恢复未完成，请核对服务后重试 %s。%w", o.rollbackCommand(), err))
		}
	}()
	if err := ops.suspend(r.Old, ctx, func() error { return r.save(state, suspending) }); err != nil {
		return err
	}
	release, err := plan.Activate(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	if err := o.connect(ctx, root, state, in, out); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.save(state, starting); err != nil {
		return err
	}
	release()
	release = nil
	if err := lock.Close(); err != nil {
		return err
	}
	lock = nil
	fmt.Fprintln(out, "正在启动 SaaS 后台服务并核对平台管理连接…")
	start := ops.start
	if o.installed != "" {
		start = func(ctx context.Context, server, state string) error {
			return ops.startInstalled(ctx, server, state, o.installed)
		}
	}
	if err := start(ctx, o.server, state); err != nil {
		return err
	}
	if err := ops.ready(ctx, o.server, state); err != nil {
		return err
	}
	if removal != nil {
		if err := r.retire(ctx, state, out, ops, removal); err != nil {
			return err
		}
	}
	if err := r.save(state, active); err != nil {
		return err
	}
	fmt.Fprintf(out, "SaaS 管理连接在线，已开启登录启动。\n回退命令  %s\n", o.rollbackCommand())
	return nil
}

func (r *switchRecord) recover(ctx context.Context, state string, out io.Writer, ops switchOps) error {
	cleanup, stop := context.WithTimeout(ctx, 90*time.Second)
	defer stop()
	if err := r.validate(cleanup, state, ops); err != nil {
		return err
	}
	if r.Phase == starting || r.Phase == retiring || r.Phase == active {
		if err := ops.stop(cleanup, r.Server, state); err != nil {
			return err
		}
	}
	lock, err := acquireSwitchLock(cleanup, state+".lock", 15*time.Second)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := ops.vacant(cleanup, r.Server, state); err != nil {
		return err
	}
	if r.Removal != nil {
		if err := ops.reinstall(*r.Removal, cleanup, r.Old, state); err != nil {
			return err
		}
	}
	if err := ops.restore(r.Old, cleanup); err != nil {
		return err
	}
	if err := r.save(state, restored); err != nil {
		return err
	}
	fmt.Fprintln(out, "已恢复旧节点的运行状态和登录启动设置。")
	return nil
}
