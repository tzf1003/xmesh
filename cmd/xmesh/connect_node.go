package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/computer"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/role/agent"
)

type connectNode struct {
	state string
	cfg   *config.Config
}

// The default desktop client sends a disconnect RPC on Close even when
// computer tools are disabled. A connect node never owns a desktop session.
type connectNoDesktop struct{}

func (connectNoDesktop) Info(context.Context) (computer.Info, error) {
	return computer.Info{}, errors.ErrUnsupported
}
func (connectNoDesktop) Capture(context.Context, computer.CaptureRequest) (computer.Frame, error) {
	return computer.Frame{}, errors.ErrUnsupported
}
func (connectNoDesktop) Execute(context.Context, computer.Execution) (computer.ActionResult, error) {
	return computer.ActionResult{}, errors.ErrUnsupported
}
func (connectNoDesktop) Release(context.Context, computer.Execution) error {
	return errors.ErrUnsupported
}
func (connectNoDesktop) Close() error { return nil }

func (opts connectOptions) prepareNode(out io.Writer) (*connectNode, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, errors.New("无法确定用户主目录")
	}
	root, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(root) || os.MkdirAll(root, 0700) != nil {
		return nil, errors.New("无法打开用户配置目录")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil || !connectPrintable(root) {
		return nil, errors.New("用户配置目录路径无效")
	}
	private := filepath.Join(root, "xmesh-connect")
	service := filepath.Join(root, "xmesh")
	workspace := opts.workspace
	if workspace == "" {
		workspace = filepath.Join(home, "XMesh Share")
		if !connectPrintable(workspace) {
			return nil, errors.New("工作区路径无效")
		}
		if err := os.Mkdir(workspace, 0700); err == nil {
			if _, err := fmt.Fprintf(out, "已创建只读工作区: %s\n", workspace); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, errors.New("无法创建默认工作区，请用 --workspace 指定已有目录")
		}
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return nil, errors.New("工作区路径无效")
	}
	info, err := os.Lstat(workspace)
	if err != nil || !info.IsDir() {
		return nil, errors.New("请用 --workspace 指定已有的真实目录")
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil || !connectPrintable(workspace) || strings.Contains(workspace, "$HOME") || strings.Contains(workspace, "%USERPROFILE%") {
		return nil, errors.New("工作区路径无效")
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil || filepath.Dir(workspace) == workspace || cwd.Within(home, workspace) {
		return nil, errors.New("请选择主目录或磁盘根目录下的独立子目录")
	}
	for _, dir := range []string{private, service} {
		if cwd.Within(workspace, dir) || cwd.Within(dir, workspace) {
			return nil, errors.New("工作区与节点状态目录重叠，请选择其他目录")
		}
	}
	key := sha256.Sum256([]byte(opts.server))
	state := filepath.Join(private, fmt.Sprintf("%x", key[:16]))
	// privdir.Ensure tightens existing permissions. Reject links before it can
	// act on another node's directories, including the runtime subdirectories.
	for _, dir := range []string{private, state, filepath.Join(state, "hosted"), filepath.Join(state, "identity-v2"), filepath.Join(state, "audit")} {
		info, err := os.Lstat(dir)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !info.IsDir()) {
			return nil, errors.New("独立状态路径必须为真实目录")
		}
		if dir == private || dir == state {
			if err := privdir.Ensure(dir); err != nil {
				return nil, errors.New("无法创建独立私有状态目录")
			}
		}
	}
	name, _ := os.Hostname()
	name = strings.Trim(invalidNodeChars.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if name == "" {
		name = "xmesh"
	}
	name = name[:min(len(name), 55)] + "-connect"
	policy := cwd.Policy{Allow: []string{workspace}, Deny: []string{private, service}}
	raw, err := json.Marshal(map[string]any{
		"schema_version": 2,
		"node":           config.Node{Name: name, Roles: []string{"agent"}},
		"mesh":           map[string]any{"lan": map[string]bool{"enabled": false, "mdns": false}},
		"agent": map[string]any{
			"default_cwd": workspace, "cwd_policy": policy,
			"authz": map[string]config.Grant{"tag:ingress": {Tools: []string{"fs.read", "sys.info"}, Backends: []string{}}},
		},
	})
	if err != nil {
		return nil, err
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		return nil, err
	}
	return &connectNode{state: state, cfg: cfg}, nil
}

// Attach the Agent exclusively to the outbound hosted transport. A static
// store keeps the confirmed scope fixed for the lifetime of this process.
func (n *connectNode) serve(ctx context.Context, binding hostwire.Binding, out io.Writer) error {
	log, err := audit.New(filepath.Join(n.state, "audit"), config.Duration(n.cfg.Audit.Retention))
	if err != nil {
		return err
	}
	defer log.Close()
	a, err := agent.New(config.Static(n.cfg), agent.WithComputerProvider(connectNoDesktop{}))
	if err != nil {
		return err
	}
	defer a.Close()
	a.SetAudit(log)
	a.SetNetwork("local", identity.Principal{Node: "local", Tags: []string{"tag:ingress"}})
	accept := func(ctx context.Context, p identity.Principal, transport mcp.Transport) error {
		if p.Node != binding.Peer.DeviceID || len(p.Tags) != 1 || p.Tags[0] != "tag:ingress" || p.OAuthClient == "" {
			return device.ErrUntrusted
		}
		_, err := a.ConnectDevice(ctx, p, transport)
		return err
	}
	// Audit callbacks are serialized under the logger lock. Keep just the
	// latest link transition and leave all terminal I/O to the foreground.
	changes := make(chan string, 1)
	log.Observe(func(record map[string]any) {
		event, _ := record["event"].(string)
		if !strings.HasPrefix(event, "device_link_") {
			return
		}
		select {
		case <-changes:
		default:
		}
		changes <- event
	})
	defer hostclient.Start(ctx, n.state, nil, accept, log)()
	if _, err := fmt.Fprintf(out, "前台节点 %s 已启动，正在连接平台。按 Ctrl+C 退出。\n", n.cfg.Node.Name); err != nil {
		return err
	}
	return n.watchRelay(ctx, changes, out)
}

func (n *connectNode) watchRelay(ctx context.Context, changes <-chan string, out io.Writer) error {
	const retryWindow = 30 * time.Second
	deadline := time.NewTimer(retryWindow)
	defer deadline.Stop()
	check := time.NewTicker(2 * time.Second)
	defer check.Stop()
	online := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case event := <-changes:
			switch event {
			case "device_link_online":
				deadline.Stop()
				if !online {
					fmt.Fprintln(out, "已连接平台。按 Ctrl+C 退出。")
					online = true
				}
			case "device_link_revoked":
				return fmt.Errorf("平台已撤销设备授权。\n%s", connectRecovery)
			default:
				if online {
					fmt.Fprintln(out, "平台连接中断，正在重连。")
					online = false
					deadline.Reset(retryWindow)
				}
			}
		case <-check.C:
			if relayStopped(ctx, n.state) {
				return fmt.Errorf("中继已停止，请核对平台上的设备授权。\n%s", connectRecovery)
			}
		case <-deadline.C:
			return fmt.Errorf("平台持续离线 30 秒，请检查网络和证书后重试。\n%s", connectRecovery)
		}
	}
}

// hostclient holds relay.lock across network retries, but releases it on a
// 401/403 before a carrier exists (so there may be no link event at all).
func relayStopped(ctx context.Context, state string) bool {
	path := filepath.Join(state, "hosted", "relay.lock")
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	lock, err := filelock.Acquire(probe, path)
	if err != nil {
		return false
	}
	lock.Close()
	return true
}
