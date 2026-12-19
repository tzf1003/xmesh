package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

const connectUsage = `xmesh connect --server https://平台地址 [--workspace 目录] [--forget]

首次连接时，在平台控制台输入配对码，再在本机核对授权邮箱、证书指纹和工作区。
默认创建并共享用户主目录下的 XMesh Share，可用 --workspace 选择其他已有目录。
平台仅可读取工作区内的文件和查看系统信息。按 Ctrl+C 退出，下次连接同一平台可复用独立绑定。
--forget 经本机确认后清除此平台的独立绑定并重新配对，保留设备身份、工作区和平台登记。`

type connectOptions struct {
	server, workspace string
	forget            bool
}

func parseConnect(args []string) (connectOptions, error) {
	var opts connectOptions
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&opts.forget, "forget", false, "清除本机独立绑定并重新配对")
	invalid := errors.New("连接参数无效，请运行 xmesh connect --help 查看用法")
	for name, dest := range map[string]*string{"server": &opts.server, "workspace": &opts.workspace} {
		flags.Func(name, "", func(value string) error {
			if *dest != "" || strings.TrimSpace(value) == "" {
				return invalid
			}
			*dest = value
			return nil
		})
	}
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return connectOptions{}, err
	}
	if err != nil || flags.NArg() != 0 {
		return connectOptions{}, invalid
	}
	opts.server = strings.TrimSuffix(opts.server, "/")
	if !hostwire.ValidOrigin(opts.server) {
		return connectOptions{}, errors.New("请用 --server 指定 HTTPS 平台地址，例如 https://mesh.example.com")
	}
	opts.server = strings.ToLower(opts.server)
	return opts, nil
}

func connectCommand(ctx context.Context, args []string, in io.Reader, out io.Writer, transport http.RoundTripper) error {
	opts, err := parseConnect(args)
	if errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, connectUsage)
		return err
	}
	if err != nil {
		return err
	}
	err = opts.run(ctx, in, out, transport)
	if ctx.Err() != nil {
		fmt.Fprintln(out, "已退出前台连接。")
		return nil
	}
	return err
}

func (opts connectOptions) run(ctx context.Context, in io.Reader, out io.Writer, transport http.RoundTripper) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	node, err := opts.prepareNode(out)
	if err != nil {
		return err
	}
	// Serialize the whole pairing and foreground session for this origin.
	acquire, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	lock, err := filelock.Acquire(acquire, filepath.Join(node.state, "connect.lock"))
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("该平台的独立节点已在运行")
	}
	if err != nil {
		return errors.New("无法锁定独立状态目录")
	}
	defer lock.Close()
	if _, err := fmt.Fprintf(out, "服务器: %s\n只读工作区: %s\n独立状态目录: %s\n", opts.server, node.cfg.Agent.DefaultCWD, node.state); err != nil {
		return err
	}
	input := bufio.NewReaderSize(in, 64)
	if opts.forget {
		if err := askConnect(ctx, input, out, "仅清除此平台的本机独立绑定，保留设备身份、工作区和平台登记。\n确认清除并重新配对？[y/N] "); err != nil {
			return err
		}
		if _, err := hostclient.Unbind(ctx, node.state); err != nil {
			return err
		}
		fmt.Fprintln(out, "已清除本机独立绑定。")
	}
	binding, err := resumeConnect(ctx, node.state, opts.server)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, connectRecovery)
	}
	fp := binding.FP
	var link hostwire.Link
	if binding.DeviceID == "" {
		var email string
		link, email, err = pairConnect(ctx, opts.server, out, transport)
		if err != nil {
			return err
		}
		fp = link.FP
		if _, err := fmt.Fprintf(out, "授权邮箱: %s\n", email); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "复用独立绑定，租户: %s\n", binding.TenantID); err != nil {
			return err
		}
	}
	if err := confirmConnect(ctx, input, out, fp); err != nil {
		return err
	}
	if binding.DeviceID == "" {
		bindCtx, cancel := context.WithTimeout(ctx, 48*time.Second)
		binding, err = hostclient.Bind(bindCtx, node.state, link, node.cfg.Node.Name)
		cancel()
		if err != nil {
			return err
		}
	}
	return node.serve(ctx, binding, out)
}

const connectRecovery = `若需重新配对，请在启动命令的 connect 后加 --forget，并在本机确认清除独立绑定。
免安装用户请从控制台重新复制启动命令，将其中的 connect --server 改为 connect --forget --server。`

func resumeConnect(ctx context.Context, state, server string) (hostwire.Binding, error) {
	for _, name := range []string{"receipt.json", "binding.json"} {
		if _, err := os.Lstat(filepath.Join(state, "hosted", name)); errors.Is(err, os.ErrNotExist) {
			continue
		}
		resume, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		binding, err := hostclient.Resume(resume, state)
		if err != nil || !strings.EqualFold(binding.Server, server) {
			return hostwire.Binding{}, errors.New("无法验证此平台的独立绑定，请核对平台地址和独立状态目录")
		}
		return binding, nil
	}
	return hostwire.Binding{}, nil
}

func confirmConnect(ctx context.Context, in *bufio.Reader, out io.Writer, fp string) error {
	return askConnect(ctx, in, out, fmt.Sprintf("证书指纹 SPKI SHA-256: %s\n权限: tag:ingress 仅可读取工作区文件（fs.read）和查看系统信息（sys.info）。禁止写入、Shell 和 PTY。\n确认连接？[y/N] ", fp))
}

func askConnect(ctx context.Context, in *bufio.Reader, out io.Writer, prompt string) error {
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return err
	}
	// A terminal read may outlive a signal. The CLI must be able to exit while
	// waiting for input, and a late answer must never trigger a bind.
	answer := make(chan bool, 1)
	go func() {
		line, err := in.ReadSlice('\n')
		s := strings.ToLower(strings.TrimSpace(string(line)))
		answer <- err == nil && (s == "y" || s == "yes")
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case yes := <-answer:
		if !yes {
			return errors.New("已取消连接")
		}
		return ctx.Err()
	}
}
