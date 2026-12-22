package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saasupdate"
)

const takeoverPrompt = "是否由 XMesh SaaS 接管并卸载旧版？"

var errCanceledInstall = errors.New("已取消安装，经典版保持原状")
var errLaunchInstalled = errors.New("start installed client")

type installOps struct {
	check                              func(context.Context, string) error
	install                            func(context.Context, string) (string, error)
	launch                             func(context.Context, options, io.Reader, io.Writer) error
	startInstalled                     func(context.Context, string, string, string) error
	planRemoval                        func(saasdaemon.Classic, context.Context) (saasdaemon.Removal, error)
	backup                             func(*saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error
	uninstall, reinstall, verifyBackup func(saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error
}

func systemInstall() installOps {
	return installOps{
		check: func(ctx context.Context, dir string) error {
			return saasupdate.Run(ctx, version, []string{"--check", "--offline", dir, "--version", version}, io.Discard)
		},
		install: func(ctx context.Context, dir string) (string, error) {
			var target bytes.Buffer
			err := saasupdate.Run(ctx, version, []string{"--install", "--offline", dir, "--version", version}, &target)
			return strings.TrimSuffix(target.String(), "\n"), err
		},
		launch:         launchInstalled,
		startInstalled: saasdaemon.EnableInstalled,
		planRemoval:    saasdaemon.Classic.PlanRemoval,
		backup:         (*saasdaemon.Removal).Backup,
		uninstall:      saasdaemon.Removal.Uninstall,
		verifyBackup:   saasdaemon.Removal.Validate,
		reinstall:      saasdaemon.Removal.Reinstall,
	}
}

func launchInstalled(ctx context.Context, o options, in io.Reader, out io.Writer) error {
	args := []string{"connect", "--server", o.server, "--route", o.route.Kind}
	if o.readOnly {
		args = append(args, "--readonly")
	}
	if o.background {
		args = append(args, "--background")
	}
	cmd := exec.CommandContext(ctx, o.installed, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, os.Stderr
	return cmd.Run()
}

func (o *options) publish(ctx context.Context, out io.Writer, ops switchOps) error {
	path, err := ops.install(ctx, o.offline)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		return errors.New("请检查 SaaS 客户端的安装路径")
	}
	o.installed = path
	fmt.Fprintf(out, "已安装 XMesh SaaS %s  %s\n", version, path)
	return nil
}

func previewRemoval(ctx context.Context, old saasdaemon.Classic, out io.Writer, ops switchOps) (*saasdaemon.Removal, error) {
	r, err := ops.planRemoval(old, ctx)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "检测到经典版 xmesh 服务 %s。请先完成旧任务，使用独立终端操作。\n", old.Name)
	fmt.Fprintln(out, "确认后安装 SaaS 并启用登录启动，管理连接在线后卸载旧服务。保留原配置和回退备份。")
	for _, p := range r.Programs {
		fmt.Fprintf(out, "将卸载节点独占程序  %s\n", p.Path)
	}
	if r.Link != "" {
		fmt.Fprintln(out, "同时移除指向该程序的 ~/.local/bin/xmesh 链接。")
	}
	if len(r.Programs) == 0 {
		fmt.Fprintf(out, "共享或归属待核实，保留程序  %s\n", old.Executable)
	}
	return &r, nil
}

func (r switchRecord) validate(ctx context.Context, state string, ops switchOps) error {
	if r.Removal != nil {
		return ops.verifyBackup(*r.Removal, ctx, r.Old, state)
	}
	return ops.validate(r.Old, ctx)
}

func (r *switchRecord) retire(ctx context.Context, state string, out io.Writer, ops switchOps, removal *saasdaemon.Removal) error {
	planned := len(removal.Programs)
	if err := ops.backup(removal, ctx, r.Old, state); err != nil {
		return err
	}
	if planned > 0 && len(removal.Programs) == 0 {
		fmt.Fprintln(out, "旧程序的内容或引用已变化，保留现有程序。")
	}
	if err := ops.ready(ctx, r.Server, state); err != nil {
		return err
	}
	next := *r
	next.Removal = removal
	if err := next.save(state, retiring); err != nil {
		return err
	}
	*r = next
	if err := ops.uninstall(*removal, ctx, r.Old, state); err != nil {
		return err
	}
	if err := ops.ready(ctx, r.Server, state); err != nil {
		return err
	}
	fmt.Fprintln(out, "已卸载经典版服务", r.Old.Name)
	for _, p := range removal.Programs {
		fmt.Fprintln(out, "已卸载独占程序", p.Path)
	}
	return nil
}

// A previous switch may already be online with the old registration disabled.
// Reuse that connection and original startup flags. A failed cleanup restores
// only the suspended installation, leaving the existing SaaS service online.
func (o options) finishSuspended(ctx context.Context, state string, in *bufio.Reader, out io.Writer, ops switchOps, r *switchRecord) error {
	old, err := ops.find(ctx, r.Old.Source)
	if err != nil {
		return err
	}
	if old.Name != r.Old.Name || old.Digest != r.Old.Digest || old.DropInDigest != r.Old.DropInDigest || old.Running || old.Enabled || old.Loaded {
		return errExisting
	}
	removal, err := previewRemoval(ctx, old, out, ops)
	if err != nil {
		return err
	}
	if !confirm(ctx, in, out, "SaaS 已在线。确认卸载上述经典版安装？") {
		return errCanceledInstall
	}
	guard, err := lockClassic(ctx, state, r.Old.Name)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err := o.publish(ctx, out, ops); err != nil {
		return err
	}
	r.Old.Executable = old.Executable
	if err = r.retire(ctx, state, out, ops, removal); err == nil {
		err = r.save(state, active)
	}
	if err != nil && r.Phase == retiring {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer stop()
		if e := ops.reinstall(*removal, cleanup, r.Old, state); e != nil {
			return errors.Join(err, e, fmt.Errorf("请核对服务并执行 %s", o.rollbackCommand()))
		}
		r.Removal = nil
		return errors.Join(err, r.save(state, active))
	}
	if err == nil {
		fmt.Fprintf(out, "SaaS 管理连接在线。\n回退命令  %s\n", o.rollbackCommand())
	}
	return err
}
