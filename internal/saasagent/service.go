// Package saasagent runs one workspace Agent for one authorized SaaS account.
package saasagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/role/agent"
	"github.com/tzf1003/xmesh/internal/saasci"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Options struct {
	STUN  string
	Login Login

	State, Workspace, Name, Version string
	ReadOnly                        bool
	Binding                         hostwire.Binding
	Route                           hostwire.Route
	Output                          io.Writer
}

type Service struct {
	network    *saaslink.Network
	path       saaslink.Monitor
	management sync.Mutex
	recent     map[string]outcome

	opt      Options
	root     string
	log      *audit.Logger
	pi       *saaspi.Manager
	ci       *saasci.Manager
	mu       sync.RWMutex // accepts can race an apply; configuration commands are serialized on one channel
	current  *agent.Agent
	settings saaswire.Config
	started  time.Time
}

func Run(ctx context.Context, opt Options) error {
	if !hostwire.ValidTenant(opt.Binding.TenantID) || opt.Binding.DeviceID == "" || opt.Output == nil {
		return errors.New("设备授权无效")
	}
	id, err := device.LoadIdentity(ctx, opt.State)
	if err != nil || id.ID != opt.Binding.DeviceID {
		return device.ErrUntrusted
	}
	ctx, closeRoute, err := hostwire.StartRoute(ctx, opt.Route, opt.Binding, id)
	if err != nil {
		return err
	}
	defer closeRoute()
	dir := filepath.Join(opt.State, opt.Binding.TenantID)
	for _, path := range []string{dir, filepath.Join(dir, "audit")} {
		if st, e := os.Lstat(path); e == nil && !st.IsDir() {
			return errors.New("状态目录无效")
		}
		if err := privdir.Ensure(path); err != nil {
			return err
		}
	}
	s := &Service{opt: opt, root: dir, recent: make(map[string]outcome)}
	s.path.Init(opt.Binding.Server, "")
	s.network = &saaslink.Network{Binding: opt.Binding, ID: id, Budget: devicelink.NewBudget(0)}
	if opt.Route.Kind != "relay" {
		endpoint, err := saasquic.New(ctx, id, opt.STUN)
		if err == nil {
			s.network.Endpoint = endpoint
			defer endpoint.Close()
		} else {
			fmt.Fprintln(opt.Output, "当前网络无法启动 UDP，已选择云端中继。")
		}
	}
	settings := saaswire.Config{Revision: 1, Directory: ".", Access: "developer", RetentionDays: 30}
	data, err := atomicfile.ReadFile(s.configPath())
	if err == nil {
		if !saaswire.Decode(data, &settings) || !settings.Valid() {
			return errors.New("已保存的配置无效")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if opt.ReadOnly {
		settings.Access = "readonly"
	}
	s.log, err = audit.New(filepath.Join(dir, "audit"), retention(settings))
	if err != nil {
		return err
	}
	s.log.MetadataOnly()
	defer s.log.Close()
	if code := s.activate(settings, false); code != "" {
		return fmt.Errorf("无法启动 Agent，请检查工作区与配置 (%s)", code)
	}
	defer func() { s.current.Close() }()
	s.pi = saaspi.New(dir)
	s.ci, err = saasci.New(ctx, dir)
	if err != nil {
		s.ci = nil
		fmt.Fprintln(opt.Output, "CI 运行器初始化失败，请检查本机配置。")
	} else {
		defer s.ci.Close()
	}
	return hostclient.RunManaged(ctx, opt.State, opt.Binding, id, s.accept, s.log, func(active context.Context) error {
		if opt.Login != nil {
			stop, err := s.listen(active)
			if err != nil {
				return err
			}
			defer stop()
		}
		return s.manage(active, id)
	})
}

func retention(c saaswire.Config) time.Duration {
	return time.Duration(c.RetentionDays) * 24 * time.Hour
}
func (s *Service) configPath() string { return filepath.Join(s.root, "agent.json") }

func (s *Service) accept(ctx context.Context, p identity.Principal, tr mcp.Transport) error {
	if p.Node != s.opt.Binding.Peer.DeviceID || len(p.Tags) != 1 || p.Tags[0] != "tag:ingress" || p.OAuthClient == "" {
		return device.ErrUntrusted
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.current.ConnectDevice(ctx, p, tr)
	return err
}

func (s *Service) build(c saaswire.Config) (*config.Config, error) {
	if !c.Valid() || !filepath.IsLocal(c.Directory) || s.opt.ReadOnly && c.Access != "readonly" {
		return nil, errors.New("invalid config")
	}
	// A local selection is the grant ceiling. The cloud may only narrow it to
	// an existing real subdirectory; never follow a replacement symlink.
	sub := filepath.Join(s.opt.Workspace, filepath.FromSlash(c.Directory))
	real, err := filepath.EvalSymlinks(sub)
	if err != nil || real != sub || !cwd.Within(real, s.opt.Workspace) || strings.Contains(real, "$HOME") || strings.Contains(real, "%USERPROFILE%") {
		return nil, errors.New("invalid directory")
	}
	st, err := os.Stat(real)
	if err != nil || !st.IsDir() {
		return nil, errors.New("invalid directory")
	}
	tools := []string{"sys.info", "fs.read", "fs.download", "fs.list", "fs.glob", "fs.grep", "fs.stat", "fs.sha256"}
	if c.Access == "developer" {
		tools = append(tools, "fs.write", "fs.upload", "fs.edit", "fs.mkdir", "fs.move", "fs.delete")
	}
	raw, err := json.Marshal(map[string]any{
		"schema_version": 2, "node": config.Node{Name: s.opt.Name, Roles: []string{"agent"}},
		"mesh":  map[string]any{"lan": map[string]bool{"enabled": false, "mdns": false}},
		"agent": map[string]any{"default_cwd": real, "cwd_policy": cwd.Policy{Allow: []string{real}, Deny: []string{s.opt.State}}, "authz": map[string]config.Grant{"tag:ingress": {Tools: tools, Backends: []string{}}}},
		"audit": map[string]string{"retention": retention(c).String()},
	})
	if err != nil {
		return nil, err
	}
	return config.Parse(raw)
}

// Construct and validate the replacement before the atomic commit point. The
// old runtime, including sessions with its old permissions, is shut down before
// acknowledging the operation. The supervisor and control socket stay up.
func (s *Service) activate(c saaswire.Config, persist bool) string {
	if persist {
		if c.Revision != s.settings.Revision {
			return "revision_conflict"
		}
		c.Revision++
	}
	if s.opt.ReadOnly && c.Access != "readonly" {
		return "readonly_device"
	}
	cfg, err := s.build(c)
	if err != nil {
		return "invalid_config"
	}
	next, err := agent.New(config.Static(cfg), agent.WithoutDesktop())
	if err != nil {
		return "apply_failed"
	}
	next.SetAudit(s.log)
	next.SetNetwork("server_relay", identity.Principal{Node: s.opt.Binding.Peer.DeviceID, Tags: []string{"tag:ingress"}})
	if persist {
		if err := WritePrivate(s.configPath(), c); err != nil {
			next.Close()
			return "apply_failed"
		}
	}
	s.mu.Lock()
	old := s.current
	s.current = next
	s.settings = c
	s.started = time.Now().UTC()
	s.mu.Unlock()
	if old != nil {
		old.Close()
	}
	s.log.SetRetention(retention(c))
	return ""
}

// WritePrivate atomically commits private device settings on the same volume.
func WritePrivate(path string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".agent-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return atomicfile.Replace(f.Name(), path)
}

func (s *Service) acceptPrivate(ctx context.Context, c saaswire.Claims, tr mcp.Transport) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, err := s.current.ConnectDevice(ctx, identity.Principal{Node: c.Caller, Tags: []string{"tag:ingress"}, OAuthClient: c.Client}, tr)
	return err
}
