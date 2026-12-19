package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/app"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/control"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

const bindUsage = `xmesh bind [--state-dir 目录] [--name 节点名] [--json] 绑定链接
xmesh bind [--state-dir 目录] [--name 节点名] --stdin --yes [--json]
xmesh bind [--state-dir 目录] --resume [--json]
xmesh unbind [--state-dir 目录] [--json]

请先核对平台地址和证书指纹。自动化调用请通过标准输入传入链接，--yes 表示已经确认。
平台会话使用本机 agent.authz 对 tag:ingress 的授权。解绑仅移除本机的连接授权。`

var (
	errBindArgs     = errors.New("绑定参数无效，请运行 xmesh bind --help 查看用法")
	errBindCanceled = errors.New("已取消绑定")
	errBindTarget   = errors.New("请使用 --state-dir 指定要操作的节点")
	errBindDir      = errors.New("请使用 --state-dir 指定节点状态目录")
)

// main prints the returned error to stderr, even for --json.
func bindFailure(err error) (code string, safe error) {
	if err == nil {
		return "", nil
	}
	switch {
	case errors.Is(err, errBindArgs):
		return "bind_failed", errBindArgs
	case errors.Is(err, errBindCanceled):
		return "bind_failed", errBindCanceled
	case errors.Is(err, errBindTarget):
		return "bind_state", errBindTarget
	case errors.Is(err, errBindDir):
		return "bind_state", errBindDir
	default:
		return hostclient.BindingFailure(err)
	}
}

func bindCommand(op string, args []string, in io.Reader, out, prompt io.Writer) error {
	args, machine := stripFlag(args, "json")
	b, err := bindAction(op, args, in, prompt)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, bindUsage)
		return nil
	}
	code, safeErr := bindFailure(err)
	if machine {
		result := map[string]any{"ok": safeErr == nil}
		if safeErr == nil {
			result["tenant_id"], result["device_id"] = b.TenantID, b.DeviceID
		} else {
			result["error"], result["code"] = safeErr.Error(), code
		}
		if e := json.NewEncoder(out).Encode(result); e != nil {
			return errors.New("无法输出绑定结果")
		}
	} else if safeErr == nil {
		if op == "unbind" {
			fmt.Fprintln(out, "已移除本机平台绑定")
		} else {
			fmt.Fprintf(out, "设备 %s 已绑定到租户 %s\n", b.DeviceID, b.TenantID)
		}
	}
	return safeErr
}

func bindAction(op string, args []string, in io.Reader, prompt io.Writer) (hostwire.Binding, error) {
	var empty hostwire.Binding
	var name string
	var stdin, yes, resume bool
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	// Flag diagnostics can include the raw bootstrap link.
	flags.SetOutput(io.Discard)
	dir := flags.String("state-dir", "", "节点状态目录")
	if op == "bind" {
		flags.StringVar(&name, "name", "", "设备名")
		flags.BoolVar(&stdin, "stdin", false, "从标准输入读取绑定链接")
		flags.BoolVar(&yes, "yes", false, "已确认平台和证书指纹")
		flags.BoolVar(&resume, "resume", false, "从本机收据恢复绑定")
		if len(args) > 1 && !strings.HasPrefix(args[0], "-") {
			args = append(args[1:], args[0]) // also accept bind URL --state-dir ...
		}
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return empty, flag.ErrHelp
		}
		return empty, errBindArgs
	}
	var link hostwire.Link
	if op == "unbind" || resume {
		if flags.NArg() != 0 || stdin {
			return empty, errBindArgs
		}
	} else {
		var raw string
		switch {
		case stdin && flags.NArg() == 0 && yes:
			b, err := io.ReadAll(io.LimitReader(in, 4097))
			if err != nil || len(b) > 4096 {
				return empty, hostwire.ErrLink
			}
			raw = strings.TrimSpace(string(b))
		case !stdin && flags.NArg() == 1:
			raw = flags.Arg(0)
		default:
			return empty, errBindArgs
		}
		var err error
		link, err = hostwire.ParseLink(raw)
		if err != nil {
			return empty, hostwire.ErrLink
		}
	}
	stateDir, node := *dir, ""
	if stateDir == "" || (op == "bind" && !resume) {
		var err error
		stateDir, node, err = bindTarget(stateDir, name)
		if err != nil {
			return empty, err
		}
	}
	if op == "bind" && !resume && !yes {
		fmt.Fprintf(prompt, "设备 %s 将连接 %s\n证书 SPKI SHA-256 %s\n平台可使用本机授予 tag:ingress 的工具和后端。确认绑定？[y/N] ", node, link.Server, link.FP)
		line, _ := bufio.NewReader(io.LimitReader(in, 64)).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
		default:
			return empty, errBindCanceled
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 48*time.Second)
	defer cancel()
	if op == "unbind" {
		return hostclient.Unbind(ctx, stateDir)
	}
	if resume {
		return hostclient.Resume(ctx, stateDir)
	}
	return hostclient.Bind(ctx, stateDir, link, node)
}

var invalidNodeChars = regexp.MustCompile(`[^A-Za-z0-9-]+`)

func bindTarget(dir, name string) (string, string, error) {
	if dir == "" && name == "" {
		endpoints, err := control.Discover()
		if err != nil || len(endpoints) > 1 {
			return "", "", errBindTarget
		}
		if len(endpoints) == 1 {
			dir = endpoints[0].Dir
		}
	}
	if name == "" && dir != "" {
		if ep, err := control.ReadEndpoint(dir); err == nil {
			name = ep.Node
		} else if cfg, err := config.Load(filepath.Join(dir, "xmesh.yaml")); err == nil {
			name = cfg.Node.Name
		}
	}
	if name == "" {
		host, _ := os.Hostname()
		name = strings.ToLower(host)
	}
	name = strings.Trim(invalidNodeChars.ReplaceAllString(name, "-"), "-")
	name = name[:min(63, len(name))]
	if name == "" {
		name = "my-device"
	}
	if dir == "" {
		var err error
		dir, err = app.StateDir(name)
		if err != nil {
			return "", "", errBindDir
		}
	}
	return dir, name, nil
}
