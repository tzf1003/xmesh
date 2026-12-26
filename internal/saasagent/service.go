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
	"runtime"
	"slices"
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
	"github.com/tzf1003/xmesh/internal/saasmigrate"
	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Options struct {
	ClassicSource   *saasmigrate.SourceLock
	STUN            string
	Login           Login
	LegacyConnector bool

	State, Workspace, Name, Version string
	Terminal, DeviceFiles           bool // grants from the verified binding
	Binding                         hostwire.Binding
	Route                           hostwire.Route
	Output                          io.Writer
}

var ErrRelaunch = errors.New("重新启动 Agent")

type Service struct {
	connectorControl connectorControl
	restart          func()
	network          *saaslink.Network
	path             saaslink.Monitor
	management       sync.Mutex
	recentMu         sync.Mutex
	recent           map[string]outcome

	opt               Options
	root              string
	log               *audit.Logger
	pi                *saaspi.Manager
	ci                *saasci.Manager
	mu                sync.RWMutex // accepts can race an apply; configuration commands are serialized on one channel
	current           *agent.Agent
	settings          saaswire.Config
	started           time.Time
	rolledBackAttempt string // prior failed trial, carried through the recovery boot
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
	settings, err := s.loadSettings()
	if err != nil {
		return err
	}
	opt = s.opt
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	s.restart = func() { stop(ErrRelaunch) }
	trial := s.trialSettings()
	if trial {
		watch := time.AfterFunc(60*time.Second, func() {
			s.management.Lock()
			defer s.management.Unlock()
			if s.trialSettings() {
				s.restart()
			}
		})
		defer watch.Stop()
	}
	s.path.Init(opt.Binding.Server, "")
	s.network = &saaslink.Network{Binding: opt.Binding, ID: id, Budget: devicelink.NewBudget(0)}
	if opt.Route.Kind != "relay" && !settings.DisableUDP {
		endpoint, err := saasquic.New(ctx, id, opt.STUN)
		if err == nil {
			s.network.Endpoint = endpoint
			defer endpoint.Close()
		} else if settings.LogEnabled("warn") {
			fmt.Fprintln(opt.Output, "当前网络无法启动 UDP，已选择云端中继。")
		}
	}
	s.log, err = audit.New(filepath.Join(dir, "audit"), s.startupRetention(settings))
	if err != nil {
		return err
	}
	s.log.MetadataOnly()
	defer s.log.Close()
	if code := s.activate(settings, false); code != "" {
		if trial {
			s.logMessage("error", "试运行配置激活失败，将重启并恢复已确认的配置。")
			return ErrRelaunch
		}
		return fmt.Errorf("无法启动 Agent，请检查工作区与配置 (%s)", code)
	}
	defer func() { s.current.Close() }()
	s.pi = saaspi.New(dir)
	s.ci, err = saasci.NewWithClassicSource(ctx, dir, opt.ClassicSource)
	if err != nil {
		s.ci = nil
		s.logMessage("error", "CI 运行器初始化失败，请检查本机配置。")
	} else {
		defer s.ci.Close()
	}
	err = hostclient.RunManaged(ctx, opt.State, opt.Binding, id, s.accept, s.log, func(active context.Context) error {
		stopConnector := s.startConnectorControl(active)
		defer stopConnector()
		if trial {
			if err := s.connectorControl.waitTrialListener(active, settings.ConnectorPort); err != nil {
				return err
			}
		}
		return s.manage(active, id)
	})
	if trial && ctx.Err() == nil && s.trialSettings() {
		// loadSettings discards the attempted candidate on the next boot.
		s.logMessage("error", "试运行配置未通过确认，将重启并恢复已确认的配置。")
		return ErrRelaunch
	}
	if errors.Is(context.Cause(ctx), ErrRelaunch) {
		return ErrRelaunch
	}
	return err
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
	if p.OAuthClient == saaswire.WorkspaceClient {
		// Only this authenticated platform transport can add the console grant.
		// Private connectors and third-party MCP clients keep the ingress grant.
		p.Tags = []string{"tag:ingress", "tag:console"}
	} else {
		// The platform checks the OAuth scope of these clients on every call.
		// Private connectors arrive through acceptPrivate without this tag.
		p.Tags = []string{"tag:ingress", "tag:mcp"}
	}
	_, err := s.current.ConnectDevice(ctx, p, tr)
	return err
}

func (s *Service) build(c saaswire.Config) (*config.Config, error) {
	if !c.Valid() || !filepath.IsLocal(c.Directory) || c.DefaultCWD != "" && !filepath.IsLocal(c.DefaultCWD) {
		return nil, errors.New("invalid config")
	}
	// This bounds third-party clients and selects the initial directory for
	// the account workspace. Never follow a replacement symlink.
	sub := filepath.Join(s.opt.Workspace, filepath.FromSlash(c.Directory))
	real, err := filepath.EvalSymlinks(sub)
	if err != nil || real != sub || !cwd.Within(real, s.opt.Workspace) || strings.Contains(real, "$HOME") || strings.Contains(real, "%USERPROFILE%") {
		return nil, errors.New("invalid directory")
	}
	state, err := filepath.EvalSymlinks(s.opt.State)
	if err != nil || !filepath.IsAbs(real) || !filepath.IsAbs(state) || cwd.Within(real, state) || cwd.Within(state, real) {
		return nil, errors.New("invalid workspace")
	}
	defaultDir := filepath.Join(real, filepath.FromSlash(c.DefaultCWD))
	resolved, err := filepath.EvalSymlinks(defaultDir)
	if err != nil || resolved != defaultDir || !cwd.Within(resolved, real) {
		return nil, errors.New("invalid default directory")
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.IsDir() {
		return nil, errors.New("invalid directory")
	}
	hourly, concurrent, duration := (config.Quota{CallsPerHour: c.CallsPerHour, MaxConcurrent: c.MaxConcurrent, MaxCallDuration: c.MaxCallDuration}).Limits()
	grants := map[string]config.Grant{"tag:ingress": {Tools: c.Tools(), Backends: []string{}}}
	if s.opt.Terminal && c.Access == "developer" {
		// Only the in-process Pi session can receive this tag. A shell command
		// is a one-shot invocation subject to per-call owner confirmation.
		grants["tag:pi"] = config.Grant{Tools: []string{"exec.run"}, Backends: []string{}}
		grants["tag:console"] = config.Grant{Tools: []string{
			"pty.open", "pty.read", "pty.write", "pty.resize", "pty.signal", "pty.close",
		}, Backends: []string{}}
	}
	if c.MCPExecAllowed(s.opt.Terminal) {
		grants["tag:mcp"] = config.Grant{Tools: []string{"exec.run", "exec.output"}, Backends: []string{}}
	}
	settings := map[string]any{
		"default_cwd": resolved, "cwd_policy": cwd.Policy{Allow: []string{real}, Deny: []string{state}},
		"authz": grants,
		"quota": config.Quota{CallsPerHour: hourly, MaxConcurrent: concurrent, MaxCallDuration: duration.String()},
		"exec":  map[string]string{"default_timeout": min(duration, 2*time.Minute).String()},
	}
	if _, ok := grants["tag:console"]; ok {
		// A console PTY cannot be transferred or reattached. After its MCP
		// session ends, reap it on the next sweep even if close lost its reply.
		settings["pty"] = map[string]string{"orphan_grace": "1s"}
	}
	if len(c.DisabledTools) != 0 {
		settings["disabled_tools"] = c.DisabledTools
	}
	if c.MaxFileSize != "" {
		settings["fs"] = config.FileTransfer{MaxFileSize: c.MaxFileSize}
	}
	raw, err := json.Marshal(map[string]any{
		"schema_version": 2, "node": config.Node{Name: s.opt.Name, Roles: []string{"agent"}},
		"mesh":  map[string]any{"lan": map[string]bool{"enabled": false, "mdns": false}},
		"agent": settings,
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
		if c.Revision != s.settings.Revision || c.Revision+1 >= 1<<53 {
			return "revision_conflict"
		}
		if requiresRestart(s.settings, c) {
			return "restart_required"
		}
		c.Revision++
	}
	cfg, err := s.build(c)
	if err != nil {
		return "invalid_config"
	}
	opts := []agent.Option{agent.WithoutDesktop()}
	if s.opt.DeviceFiles {
		stateRoot := s.opt.State
		if parent := filepath.Dir(stateRoot); filepath.Base(parent) == "xmesh-saas" {
			stateRoot = parent
		}
		opts = append(opts, agent.WithDevicePaths(func(caller identity.Caller, r *cwd.Resolver) {
			console := caller.OAuthClient == saaswire.WorkspaceClient && slices.Contains(caller.Tags, "tag:console")
			pi := caller.OAuthClient == piClient && slices.Contains(caller.Tags, "tag:pi")
			if !caller.Delegated && (console || pi) {
				r.UseDevicePaths(stateRoot, s.opt.Workspace)
			}
		}))
	}
	next, err := agent.New(config.Static(cfg), opts...)
	if err != nil {
		return "apply_failed"
	}
	next.SetAudit(s.log)
	// Login services can start without a locale. Keep Unicode keyboard input
	// intact in those shells without changing the Agent's own environment.
	if s.opt.Terminal && runtime.GOOS != "windows" && os.Getenv("LC_ALL") == "" && os.Getenv("LC_CTYPE") == "" && os.Getenv("LANG") == "" {
		next.PTY.SetFallbackCType("C.UTF-8")
	}
	next.SetNetwork("server_relay", identity.Principal{Node: s.opt.Binding.Peer.DeviceID, Tags: []string{"tag:ingress"}})
	if persist {
		if err := s.publishSettings(s.settings, c); err != nil {
			next.Close()
			return "apply_failed"
		}
	}
	s.mu.Lock()
	old := s.current
	s.current = next
	s.settings = copyConfig(c)
	if s.network != nil {
		s.network.Configure(c)
	}
	s.started = time.Now().UTC()
	s.mu.Unlock()
	if old != nil {
		// A live console can have a long-polling pty_read. Wake it before
		// closing MCP, which waits for outstanding tool calls to drain.
		old.PTY.Shutdown()
		old.Close()
	}
	if persist {
		s.log.SetRetention(retention(c))
	}
	s.logMessage("debug", "Agent 运行时配置已加载。")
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
