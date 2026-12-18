// Package backend supervises MCP backends and serializes each backend actor.
package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/lease"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/policy"
	"github.com/tzf1003/xmesh/internal/toolerr"
	"os/exec"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

type Manager struct {
	mu        sync.Mutex
	instances map[string]*actor
	cfg       *config.Config
	env       map[string]map[string]string // per-backend variables of stdio backends, never logged
	leases    *lease.Manager
	upstream  func(string) *mcp.ServerSession
	changed   func()
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}
type actor struct {
	mu            sync.Mutex
	name, caller  string
	cfg           config.Backend
	env           map[string]string // fixed for the life of the actor: a change replaces the actor
	root          *config.Config
	gate          chan struct{}
	bridge        *mcpmux.Bridge
	tools         []*mcp.Tool
	exposed       []*mcp.Tool
	exposedToOrig map[string]string
	dotToExposed  map[string]string
	state         string
	attempts      int
	cancel        context.CancelFunc
	ready         chan struct{}
	manager       *Manager
	lastUse       time.Time
}

// Option adjusts a Manager before its first Configure.
type Option func(*Manager)

// WithEnv gives stdio backends their environment variables, by backend name.
func WithEnv(env map[string]map[string]string) Option {
	return func(m *Manager) { m.env = env }
}

func New(c *config.Config, leases *lease.Manager, upstream func(string) *mcp.ServerSession, changed func(), options ...Option) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{instances: map[string]*actor{}, leases: leases, upstream: upstream, changed: changed, ctx: ctx, cancel: cancel}
	for _, option := range options {
		option(m)
	}
	m.Configure(c)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.reap(now)
			}
		}
	}()
	return m
}

func (m *Manager) reap(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, a := range m.instances {
		if a.cfg.Policy != "per-caller" || a.caller == "" {
			continue
		}
		idle := config.Duration(a.cfg.IdleTimeout)
		if idle <= 0 {
			idle = 30 * time.Minute
		}
		select {
		case a.gate <- struct{}{}:
			a.mu.Lock()
			expired := now.Sub(a.lastUse) >= idle
			a.mu.Unlock()
			if expired {
				a.cancel()
				delete(m.instances, key)
			}
			<-a.gate
		default: // An in-flight call retains its process until completion.
		}
	}
}
func (m *Manager) Configure(c *config.Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configureLocked(c)
}

// SetEnv replaces the variables of every stdio backend. Only a backend whose own variables changed
// restarts; the others keep their process.
func (m *Manager) SetEnv(env map[string]map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.env = env
	m.configureLocked(m.cfg)
}

// envOf is the variables a new actor of the named backend starts with; nil for none. Only a stdio
// process has an environment, so a remote backend never restarts for a variable change.
func (m *Manager) envOf(name string, cfg config.Backend) map[string]string {
	vars := m.env[name]
	if len(vars) == 0 || cfg.Transport != "stdio" {
		return nil
	}
	out := make(map[string]string, len(vars))
	for k, v := range vars {
		out[k] = v
	}
	return out
}

func (m *Manager) configureLocked(c *config.Config) {
	m.cfg = c
	for key, a := range m.instances {
		cfg, ok := c.Agent.Backends[a.name]
		if !ok || !reflect.DeepEqual(cfg, a.cfg) || !reflect.DeepEqual(m.envOf(a.name, cfg), a.env) {
			a.cancel()
			delete(m.instances, key)
			_ = m.leases.Invalidate("backend:" + a.name)
		} else {
			// Existing processes retain their context and fencing token. The next
			// process start resolves paths and policy from the current generation.
			a.mu.Lock()
			a.root = c
			a.mu.Unlock()
		}
	}
	for name, cfg := range c.Agent.Backends {
		key := name
		if cfg.Policy == "per-caller" {
			key = name + "/discovery"
		}
		if m.instances[key] == nil {
			m.spawnLocked(key, name, "", cfg, c)
		}
	}
}
func (m *Manager) spawnLocked(key, name, caller string, cfg config.Backend, c *config.Config) *actor {
	ctx, cancel := context.WithCancel(m.ctx)
	a := &actor{name: name, caller: caller, cfg: cfg, env: m.envOf(name, cfg), root: c, gate: make(chan struct{}, 1), state: "stopped", cancel: cancel, ready: make(chan struct{}), manager: m, lastUse: time.Now()}
	m.instances[key] = a
	m.wg.Add(1)
	go func() { defer m.wg.Done(); a.supervise(ctx, a.connect) }()
	return a
}
func (m *Manager) WaitReady(ctx context.Context) {
	m.mu.Lock()
	ready := []chan struct{}{}
	for _, a := range m.instances {
		ready = append(ready, a.ready)
	}
	m.mu.Unlock()
	for _, ch := range ready {
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}
func (a *actor) notify() {
	if a.manager.changed != nil {
		a.manager.changed()
	}
}
func (a *actor) unavailable() error {
	a.mu.Lock()
	attempts := a.attempts
	a.mu.Unlock()
	return toolerr.New("backend_unavailable", "后端暂时不可用", "resource", "backend:"+a.name, "attempts", max(1, attempts))
}
func (a *actor) connect(ctx context.Context, changed func()) (*mcpmux.Bridge, error) {
	a.mu.Lock()
	root := a.root
	a.mu.Unlock()
	resolver, e := cwd.New(root.Agent.DefaultCWD, root.Agent.Workspaces, root.Agent.CWDPolicy)
	if e != nil {
		return nil, e
	}
	engine, e := policy.New(root.Agent.Policy)
	if e != nil {
		return nil, e
	}
	var transport mcp.Transport
	if a.cfg.Transport == "stdio" {
		command := a.cfg.Command
		if len(command) == 0 {
			return nil, toolerr.Args("command")
		}
		resolved, e := resolver.Directory(a.cfg.CWD)
		if e != nil {
			return nil, e
		}
		env, e := engine.BackendEnvironment(a.env)
		if e != nil {
			return nil, e
		}
		if e = engine.Command(command[0], command[1:]); e != nil {
			return nil, e
		}
		launch, argv, env, e := engine.Sandbox(command[0], command[1:], resolved.Path, env)
		if e != nil {
			return nil, e
		}
		cmd := exec.Command(launch, argv...)
		cmd.Dir = resolved.Path
		cmd.Env = env
		shutdown := 250 * time.Millisecond
		if a.cfg.ShutdownTimeout != "" {
			shutdown = config.Duration(a.cfg.ShutdownTimeout)
		}
		if a.cfg.ProcessCleanup == "tree" {
			transport = &treeTransport{command: cmd, shutdown: shutdown}
		} else {
			transport = &mcp.CommandTransport{Command: cmd, TerminateDuration: shutdown}
		}
	} else {
		transport = &mcp.StreamableClientTransport{Endpoint: a.cfg.URL, MaxRetries: -1}
	}
	return mcpmux.Connect(ctx, transport, mcpmux.Options{Changed: changed, Reverse: func() *mcp.ServerSession {
		owner := a.caller
		if a.cfg.Policy == "exclusive" {
			owner = a.manager.leases.Owner("backend:" + a.name)
		}
		if owner == "" || a.cfg.Policy == "shared" || a.manager.upstream == nil {
			return nil
		}
		return a.manager.upstream(owner)
	}})
}
func (a *actor) supervise(ctx context.Context, connect func(context.Context, func()) (*mcpmux.Bridge, error)) {
	first := true
	defer func() {
		if first {
			close(a.ready)
		}
	}()
	for attempt := 1; attempt <= 5; attempt++ {
		a.mu.Lock()
		a.attempts = attempt
		a.mu.Unlock()
		connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		// Buffer changes even before the initial listing is installed. Each attempt owns its
		// channel, so a late callback cannot refresh a replacement connection.
		changes := make(chan struct{}, 1)
		bridge, e := connect(connectCtx, func() {
			select {
			case changes <- struct{}{}:
			default: // A pending refresh already covers this change.
			}
		})
		var tools []*mcp.Tool
		if e == nil {
			tools, e = bridge.Tools(connectCtx)
		}
		cancel()
		if e != nil {
			if bridge != nil {
				_ = bridge.Close()
			}
			a.mu.Lock()
			a.state = "crashed"
			a.mu.Unlock()
			if first {
				close(a.ready)
				first = false
			}
			a.notify()
			if !delay(ctx, time.Duration(1<<uint(attempt-1))*100*time.Millisecond) {
				return
			}
			continue
		}
		a.mu.Lock()
		a.bridge = bridge
		a.setToolsLocked(tools)
		a.state = "running"
		a.mu.Unlock()
		if first {
			close(a.ready)
			first = false
		}
		a.notify()
		started := time.Now()
		a.watchTools(ctx, bridge, changes)
		if ctx.Err() != nil {
			return
		}
		// Fence the lease before waking queued calls or announcing the crash. A failed call that already recorded
		// this crash has announced it, so only a crash recorded here is announced here.
		if a.crash(bridge) {
			a.notify()
		}
		// A stable run starts a new sequence of consecutive restart attempts.
		if time.Since(started) >= 30*time.Second {
			attempt = 0
		}
		if !delay(ctx, time.Duration(1<<uint(max(0, attempt-1)))*100*time.Millisecond) {
			return
		}
	}
}
func delay(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (a *actor) watchTools(ctx context.Context, b *mcpmux.Bridge, changes <-chan struct{}) {
	// Interrupt both gate waits and tools/list when this session disconnects.
	connected, cancel := context.WithCancel(ctx)
	defer cancel()
	disconnected := make(chan struct{})
	go func() {
		_ = b.Session.Wait()
		cancel()
		close(disconnected)
	}()
	for {
		select {
		case <-ctx.Done():
			_ = b.Close()
			<-disconnected
			return
		case <-disconnected:
			return
		case <-changes:
			a.refresh(connected, b)
		}
	}
}

func (a *actor) refresh(connected context.Context, b *mcpmux.Bridge) {
	select {
	case a.gate <- struct{}{}:
		defer func() { <-a.gate }()
	case <-connected.Done():
		return
	}
	// A long-running call may own the gate. Bound the listing itself, not its time in the queue.
	ctx, cancel := context.WithTimeout(connected, 5*time.Second)
	defer cancel()
	tools, e := b.Tools(ctx)
	if e != nil {
		return
	}
	a.mu.Lock()
	if a.bridge != b {
		// The backend restarted while this listing was in flight. The supervisor has already
		// installed the new connection's catalogue, so this listing is stale and must not replace it.
		a.mu.Unlock()
		return
	}
	changed := !reflect.DeepEqual(tools, a.tools)
	a.setToolsLocked(tools)
	a.mu.Unlock()
	if changed {
		a.notify()
	}
}

// crash ends the running state of bridge b when b is still the current bridge, and fences the exclusive
// lease in the same critical section. Control grants leases under this lock, so a grant either precedes
// the crash, which revokes it, or observes the crash and is refused. It reports whether b was current.
func (a *actor) crash(b *mcpmux.Bridge) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bridge != b {
		return false
	}
	if a.cfg.Policy == "exclusive" {
		_ = a.manager.leases.Invalidate("backend:" + a.name)
	}
	a.bridge = nil
	a.state = "crashed"
	return true
}

func (a *actor) setToolsLocked(tools []*mcp.Tool) {
	a.tools = tools
	a.exposed, a.exposedToOrig, a.dotToExposed = buildExposedTools(a.name, tools)
}

func buildExposedTools(backendName string, tools []*mcp.Tool) ([]*mcp.Tool, map[string]string, map[string]string) {
	exposed := make([]*mcp.Tool, 0, len(tools))
	toOrig := make(map[string]string, len(tools))
	dotToExposed := make(map[string]string, len(tools))
	for _, tool := range tools {
		name := mcpmux.FormatExposedName(backendName, "_", tool.Name, mcpmux.MaxExposedToolNameLen)
		if prev, exists := toOrig[name]; exists && prev != tool.Name {
			sum := sha256.Sum256([]byte(backendName + "\x00" + tool.Name))
			name = mcpmux.FormatExposedName(backendName, "_", tool.Name+"_"+hex.EncodeToString(sum[:4]), mcpmux.MaxExposedToolNameLen)
		}
		toOrig[name] = tool.Name
		dotToExposed[backendName+"."+tool.Name] = name
		exposed = append(exposed, mcpmux.WithBackend(mcpmux.Rename(tool, name), backendName))
	}
	return exposed, toOrig, dotToExposed
}

// LookupExposed resolves a legacy dot-separated backend tool name (e.g.
// "ida.echo") to its exposed MCP name ("ida_echo") if that tool is known.
func (m *Manager) LookupExposed(dotName string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, a := range m.instances {
		if a.cfg.Policy == "per-caller" && !strings.HasSuffix(key, "/discovery") {
			continue
		}
		a.mu.Lock()
		exposed, ok := a.dotToExposed[dotName]
		a.mu.Unlock()
		if ok {
			return exposed, true
		}
	}
	return "", false
}

func (m *Manager) resolveCallName(caller, name string) (backendName, origTool string, err error) {
	if strings.Contains(name, ".") {
		return mcpmux.Split(name, ".")
	}
	m.mu.Lock()
	for _, a := range m.instances {
		if a.caller != "" && a.caller != caller {
			continue
		}
		a.mu.Lock()
		orig, ok := a.exposedToOrig[name]
		a.mu.Unlock()
		if ok {
			bName := a.name
			m.mu.Unlock()
			return bName, orig, nil
		}
	}
	m.mu.Unlock()
	return mcpmux.Split(name, "_")
}
func (m *Manager) instance(name, caller string) (*actor, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, ok := m.cfg.Agent.Backends[name]
	if !ok {
		return nil, toolerr.New("not_found", "后端不存在", "name", name)
	}
	key := name
	if cfg.Policy == "per-caller" {
		key = name + "/" + caller
	}
	a := m.instances[key]
	if a == nil {
		a = m.spawnLocked(key, name, caller, cfg, m.cfg)
	}
	a.mu.Lock()
	a.lastUse = time.Now()
	a.mu.Unlock()
	return a, nil
}
func (m *Manager) Call(ctx context.Context, caller, name string, raw json.RawMessage, progress mcpmux.Progress) (*mcp.CallToolResult, error) {
	backend, tool, e := m.resolveCallName(caller, name)
	if e != nil {
		return nil, e
	}
	var args map[string]json.RawMessage
	if e = json.Unmarshal(raw, &args); e != nil || args == nil {
		return nil, toolerr.Args("arguments")
	}
	tokenRaw, hasToken := args["_lease_token"]
	delete(args, "_lease_token")
	a, e := m.instance(backend, caller)
	if e != nil {
		return nil, e
	}
	var token uint64
	if a.cfg.Policy == "exclusive" {
		if !hasToken {
			return nil, toolerr.New("lease_required", "此后端需要租约", "resource", "backend:"+backend)
		}
		token, e = lease.ParseToken(tokenRaw)
		if e != nil {
			return nil, e
		}
		if e = m.leases.Validate("backend:"+backend, caller, token); e != nil {
			return nil, e
		}
	}
	audit.SetExecutionState(ctx, "queued")
	select {
	case <-a.ready:
	case <-ctx.Done():
		return nil, a.unavailable()
	}
	select {
	case a.gate <- struct{}{}:
		defer func() { <-a.gate }()
	case <-ctx.Done():
		return nil, toolerr.New("timeout", "等待后端超时", "timeout_ms", 0)
	}
	if a.cfg.Policy == "exclusive" {
		if e = m.leases.Validate("backend:"+backend, caller, token); e != nil {
			return nil, e
		}
	}
	a.mu.Lock()
	b, state := a.bridge, a.state
	a.lastUse = time.Now()
	a.mu.Unlock()
	if b == nil || state != "running" {
		return nil, a.unavailable()
	}
	audit.SetExecutionState(ctx, "running")
	audit.SetResultPoll(ctx, func(pollCtx context.Context, runID string) (any, error) {
		select {
		case a.gate <- struct{}{}:
			defer func() { <-a.gate }()
		case <-pollCtx.Done():
			return nil, pollCtx.Err()
		}
		a.mu.Lock()
		current := a.bridge == b && a.state == "running"
		a.lastUse = time.Now()
		a.mu.Unlock()
		if !current {
			return nil, a.unavailable()
		}
		if a.cfg.Policy == "exclusive" {
			if err := m.leases.Validate("backend:"+backend, caller, token); err != nil {
				return nil, err
			}
		}
		out, err := b.Call(pollCtx, "result", map[string]any{"run_id": runID}, mcpmux.Progress{})
		if out == nil {
			return nil, err
		}
		return audit.PollResult(out.StructuredContent, out.IsError, err)
	})
	result, e := b.Call(ctx, tool, args, progress)
	a.mu.Lock()
	a.lastUse = time.Now()
	a.mu.Unlock()
	if e != nil {
		if ctx.Err() != nil {
			return nil, toolerr.New("timeout", "后端调用超时", "timeout_ms", 0)
		}
		if reason, answered := mcpmux.ProtocolError(e); answered {
			// The backend answered with a JSON-RPC error, so its connection is alive. Keep the
			// lease and the backend rather than treating the call as a transport failure.
			return nil, toolerr.New("not_found", "后端没有此工具，或拒绝了此调用", "resource", "backend:"+backend, "tool", tool, "reason", reason)
		}
		// A failed call is the first sign of a crash. Record it before the caller learns of it, so that an
		// acquire issued after this error cannot be granted on the dead bridge.
		if a.crash(b) {
			a.notify()
		}
		_ = b.Close()
		return nil, a.unavailable()
	}
	return result, nil
}
func (m *Manager) Control(ctx context.Context, caller, name string, raw json.RawMessage) (any, error) {
	var args struct {
		Name  string          `json:"name"`
		TTL   string          `json:"ttl"`
		Token json.RawMessage `json:"_lease_token"`
	}
	if e := json.Unmarshal(raw, &args); e != nil {
		return nil, toolerr.Args("arguments")
	}
	m.mu.Lock()
	cfg, ok := m.cfg.Agent.Backends[args.Name]
	m.mu.Unlock()
	if !ok {
		return nil, toolerr.New("invalid_args", "后端不存在", "field", "name", "reason", "unknown_backend")
	}
	if cfg.Policy != "exclusive" {
		return nil, toolerr.New("invalid_args", "后端不是 exclusive，无需租约", "field", "name", "reason", "not_exclusive")
	}
	resource := "backend:" + args.Name
	maxTTL := 30 * time.Minute
	if cfg.IdleTimeout != "" {
		maxTTL = config.Duration(cfg.IdleTimeout)
	}
	op := strings.ReplaceAll(name, ".", "_")
	var token uint64
	var e error
	if op != "backend_acquire" {
		if len(args.Token) == 0 {
			return nil, toolerr.Args("_lease_token")
		}
		token, e = lease.ParseToken(args.Token)
		if e != nil {
			return nil, e
		}
	}
	if op == "backend_release" {
		e = m.leases.Release(resource, caller, token)
		return map[string]any{"released": true}, e
	}
	ttl, e := time.ParseDuration(args.TTL)
	if e != nil || ttl <= 0 || ttl > maxTTL {
		return nil, toolerr.Args("ttl")
	}
	if op == "backend_renew" {
		return m.leases.Renew(resource, caller, token, ttl, maxTTL)
	}
	a, e := m.instance(args.Name, caller)
	if e != nil {
		return nil, e
	}
	select {
	case <-a.ready:
	case <-ctx.Done():
		return nil, a.unavailable()
	}
	// The state check and the grant share a.mu with crash: a lease is never granted on a bridge that a crash
	// has already ended, and a crash after the grant revokes it.
	a.mu.Lock()
	if a.state != "running" {
		a.mu.Unlock()
		return nil, a.unavailable()
	}
	held, err := m.leases.Acquire(resource, caller, ttl, maxTTL)
	a.mu.Unlock()
	return held, err
}

// Connection returns the bridge of the running backend, or nil while it is not running. It reads the
// existing actor and never spawns one.
func (m *Manager) Connection(name string) *mcpmux.Bridge {
	m.mu.Lock()
	a := m.instances[name]
	m.mu.Unlock()
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != "running" {
		return nil
	}
	return a.bridge
}

// Confirm runs after backend_acquire granted a lease and the caller's tool catalogue was synced.
// connection is the bridge Connection returned after the grant. The grant stands only while that same
// connection is still running and the lease has not been invalidated since it was granted. A crash
// invalidates the lease and a restart replaces the connection, so either one revokes the grant. A nil
// connection (the backend was not running) is refused. Otherwise the grant is revoked, so no success
// response carries a lease the backend no longer honours. It reads the existing actor and never spawns one.
func (m *Manager) Confirm(name string, granted lease.Lease, connection *mcpmux.Bridge) error {
	m.mu.Lock()
	a := m.instances[name]
	m.mu.Unlock()
	var e error
	if a == nil {
		e = toolerr.New("backend_unavailable", "后端暂时不可用", "resource", "backend:"+name, "attempts", 1)
	} else {
		a.mu.Lock()
		current := connection != nil && a.state == "running" && a.bridge == connection
		a.mu.Unlock()
		if current {
			return m.leases.Validate(granted.Resource, granted.Owner, granted.Token)
		}
		e = a.unavailable()
	}
	_ = m.leases.Release(granted.Resource, granted.Owner, granted.Token)
	return e
}

func (m *Manager) Tools() []*mcp.Tool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*mcp.Tool{}
	for key, a := range m.instances {
		if a.cfg.Policy == "per-caller" && !strings.HasSuffix(key, "/discovery") {
			continue
		}
		a.mu.Lock()
		if a.state == "running" {
			out = append(out, a.exposed...)
		}
		a.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
func (m *Manager) States() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for _, a := range m.instances {
		a.mu.Lock()
		out[a.name] = a.state
		a.mu.Unlock()
	}
	return out
}
func (m *Manager) Disconnect(caller string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, a := range m.instances {
		if a.caller == caller && a.cfg.Policy == "per-caller" {
			a.cancel()
			delete(m.instances, key)
		}
	}
}
func (m *Manager) Close() { m.cancel(); m.wg.Wait() }
