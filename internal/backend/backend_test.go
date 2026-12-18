package backend

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/lease"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/toolerr"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBackendProcess(t *testing.T) {
	helper := false
	for _, arg := range os.Args {
		if arg == "--xmesh-backend-helper" {
			helper = true
		}
	}
	if !helper {
		return
	}
	// --xmesh-refuse-start=<path> makes every start exit while <path> exists, so a test can keep a backend crashed.
	for _, arg := range os.Args {
		if marker, ok := strings.CutPrefix(arg, "--xmesh-refuse-start="); ok {
			if _, e := os.Stat(marker); e == nil {
				os.Exit(3)
			}
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "mock-ida", Version: "1"}, nil)
	acceptedSession := "<uninitialized>"
	for _, name := range []string{"echo", "crash", "slow", "env", "run", "result"} {
		name := name
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if name == "crash" {
				os.Exit(23)
			}
			if name == "slow" {
				time.Sleep(20 * time.Millisecond)
			}
			if name == "run" {
				acceptedSession = r.Session.ID()
				return &mcp.CallToolResult{StructuredContent: map[string]any{"run_id": "r_backend", "status": "accepted"}, Content: []mcp.Content{&mcp.TextContent{Text: "accepted"}}}, nil
			}
			if name == "result" {
				if acceptedSession != r.Session.ID() {
					return nil, toolerr.New("unauthorized", "task belongs to another connection")
				}
				return &mcp.CallToolResult{StructuredContent: map[string]any{"protocol_version": 1, "run_id": "r_backend", "status": "passed"}, Content: []mcp.Content{&mcp.TextContent{Text: "passed"}}}, nil
			}
			var args map[string]any
			_ = json.Unmarshal(r.Params.Arguments, &args)
			if _, ok := args["_lease_token"]; ok {
				return nil, toolerr.New("internal", "token reached backend", "op", "test")
			}
			if name == "env" {
				variable, _ := args["name"].(string)
				args = map[string]any{"value": os.Getenv(variable)}
			}
			b, _ := json.Marshal(args)
			return &mcp.CallToolResult{StructuredContent: args, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
		})
	}
	if e := server.Run(context.Background(), &mcp.StdioTransport{}); e != nil {
		os.Exit(24)
	}
	os.Exit(0)
}

func TestBackendAsyncExecutionPollKeepsCallerTransport(t *testing.T) {
	m, _ := fixture(t, "per-caller")
	l, err := audit.New(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	lifecycle, cancel := context.WithCancel(context.Background())
	defer cancel()
	x := l.BeginExecution(lifecycle, "n/a", "", "device", "ida.run", "agent")
	args := raw(map[string]any{"protocol_version": 1})
	out, err := m.Call(x.Context(lifecycle), "n/a", "ida.run", args, mcpmux.Progress{})
	if err != nil {
		t.Fatal(err)
	}
	x.FinishCall(args, out.StructuredContent, out.IsError)
	active, _ := l.Executions()
	if len(active) != 1 || active[0].State != "async" {
		t.Fatal(active)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		active, _ = l.Executions()
		if len(active) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("async task result not read from accepting backend", active)
}
func fixture(t *testing.T, policy string, extra ...string) (*Manager, *lease.Manager) {
	t.Helper()
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	bin, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	leases := lease.New()
	t.Cleanup(leases.Close)
	c := &config.Config{}
	c.Agent.DefaultCWD = root
	c.Agent.CWDPolicy = cwd.Policy{Allow: []string{root}}
	c.Agent.Backends = map[string]config.Backend{"ida": {Transport: "stdio", Command: append([]string{bin, "-test.run=TestBackendProcess", "--", "--xmesh-backend-helper"}, extra...), Policy: policy, IdleTimeout: "30m"}}
	m := New(c, leases, nil, nil)
	t.Cleanup(m.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.WaitReady(ctx)
	if m.States()["ida"] != "running" {
		t.Fatal("mock not running", m.States())
	}
	return m, leases
}
func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// conformance: INV-04 CON-TOOL-10 CON-TOOL-11 CON-CONC-07
func Test_Gate2_TokenStrippingAndCrashRestart(t *testing.T) {
	m, l := fixture(t, "exclusive")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, e := m.Control(ctx, "n/a", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"}))
	if e != nil {
		t.Fatal(e)
	}
	token := a.(lease.Lease).Token
	if _, e = m.Call(ctx, "n/b", "ida.echo", raw(map[string]any{}), mcpmux.Progress{}); e == nil || e.(*toolerr.Error).Code != "lease_required" {
		t.Fatal(e)
	}
	if _, e = m.Call(ctx, "n/b", "ida.echo", raw(map[string]any{"_lease_token": token}), mcpmux.Progress{}); e == nil || e.(*toolerr.Error).Code != "resource_busy" {
		t.Fatal(e)
	}
	out, e := m.Call(ctx, "n/a", "ida.echo", raw(map[string]any{"_lease_token": token, "token": "ordinary-business-field", "value": "hello"}), mcpmux.Progress{})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(out.StructuredContent)
	if strings.Contains(string(b), "_lease_token") || !strings.Contains(string(b), "ordinary-business-field") {
		t.Fatal(string(b))
	}
	expires := a.(lease.Lease).Expires
	owner := l.Owner("backend:ida")
	if owner != "n/a" {
		t.Fatal(owner)
	}
	m.mu.Lock()
	actor := m.instances["ida"]
	m.mu.Unlock()
	actor.mu.Lock()
	_ = actor.bridge
	actor.mu.Unlock()
	if _, e = m.Call(ctx, "n/a", "ida.crash", raw(map[string]any{"_lease_token": token}), mcpmux.Progress{}); e == nil || e.(*toolerr.Error).Code != "backend_unavailable" {
		t.Fatal("crash result", e)
	}
	if e = l.Validate("backend:ida", "n/a", token); e == nil {
		t.Fatal("crashed token valid")
	}
	deadline := time.Now().Add(5 * time.Second)
	var fresh lease.Lease
	for time.Now().Before(deadline) {
		v, e := m.Control(ctx, "n/b", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"}))
		if e == nil {
			fresh = v.(lease.Lease)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fresh.Token <= token {
		t.Fatal("fresh token", fresh, expires)
	}
	if _, e = m.Call(ctx, "n/a", "ida.echo", raw(map[string]any{"_lease_token": token}), mcpmux.Progress{}); e == nil || e.(*toolerr.Error).Fields["reason"] != "token_stale" {
		t.Fatal("stale", e)
	}
}

// conformance: CTR-BE-01 CON-TOOL-11
func Test_CTRBE01_SharedAndPerCaller(t *testing.T) {
	for _, policy := range []string{"shared", "per-caller"} {
		t.Run(policy, func(t *testing.T) {
			m, _ := fixture(t, policy)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var wg sync.WaitGroup
			for _, caller := range []string{"n/a", "n/b"} {
				caller := caller
				wg.Add(1)
				go func() {
					defer wg.Done()
					out, e := m.Call(ctx, caller, "ida.slow", raw(map[string]any{"_lease_token": "ignored", "caller": caller}), mcpmux.Progress{})
					if e != nil || out.IsError {
						t.Errorf("%v %v", out, e)
					}
				}()
			}
			wg.Wait()
			if policy == "per-caller" {
				m.Disconnect("n/a")
				m.mu.Lock()
				_, exists := m.instances["ida/n/a"]
				m.mu.Unlock()
				if exists {
					t.Fatal("caller process retained")
				}
			}
		})
	}
}

// conformance: CTR-BE-01
func Test_PerCallerIdleRecycle(t *testing.T) {
	m, _ := fixture(t, "per-caller")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, e := m.Call(ctx, "n/a", "ida.echo", raw(map[string]any{}), mcpmux.Progress{}); e != nil {
		t.Fatal(e)
	}
	m.mu.Lock()
	a := m.instances["ida/n/a"]
	m.mu.Unlock()
	a.mu.Lock()
	a.lastUse = time.Now().Add(-time.Hour)
	a.mu.Unlock()
	a.gate <- struct{}{}
	m.reap(time.Now())
	m.mu.Lock()
	retained := m.instances["ida/n/a"] == a
	m.mu.Unlock()
	if !retained {
		t.Fatal("in-flight actor recycled")
	}
	<-a.gate
	m.reap(time.Now())
	m.mu.Lock()
	_, retained = m.instances["ida/n/a"]
	_, discovery := m.instances["ida/discovery"]
	m.mu.Unlock()
	if retained || !discovery {
		t.Fatal("idle/discovery lifecycle")
	}
	if _, e := m.Call(ctx, "n/a", "ida.echo", raw(map[string]any{}), mcpmux.Progress{}); e != nil {
		t.Fatal(e)
	}
	m.mu.Lock()
	fresh := m.instances["ida/n/a"] != a
	m.mu.Unlock()
	if !fresh {
		t.Fatal("actor not recreated")
	}
}

// conformance: CON-SEC-06
func Test_CONSEC06_PolicyReloadRetainsProcessAndLease(t *testing.T) {
	m, leases := fixture(t, "exclusive")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, e := m.Control(ctx, "n/a", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"}))
	if e != nil {
		t.Fatal(e)
	}
	token := v.(lease.Lease).Token
	m.mu.Lock()
	original := m.instances["ida"]
	next := *m.cfg
	m.mu.Unlock()
	next.Agent.Policy.Exec.AllowCmd = []string{"a-command-that-is-not-the-backend"}
	m.Configure(&next)
	m.mu.Lock()
	retained := m.instances["ida"] == original
	m.mu.Unlock()
	if !retained || leases.Validate("backend:ida", "n/a", token) != nil {
		t.Fatal("policy reload discarded active context or lease")
	}
	if _, e = m.Call(ctx, "n/a", "ida.echo", raw(map[string]any{"_lease_token": token}), mcpmux.Progress{}); e != nil {
		t.Fatal("existing process", e)
	}
	// A later process start uses the updated policy, including restart paths.
	if bridge, e := original.connect(ctx, nil); e == nil {
		_ = bridge.Close()
		t.Fatal("new process bypassed updated policy")
	} else if e.(*toolerr.Error).Code != "policy_denied" {
		t.Fatal(e)
	}
}

func TestBuildExposedToolsRecordsBackend(t *testing.T) {
	const name = "very-long-backend-name-for-the-windows-device"
	tools := []*mcp.Tool{{Name: "decompile_function", Meta: mcp.Meta{mcpmux.MetaBackendKey: "spoofed"}}, {Name: "echo"}}
	exposed, toOrig, _ := buildExposedTools(name, tools)
	if len(exposed) != 2 {
		t.Fatalf("exposed = %d", len(exposed))
	}
	for _, e := range exposed {
		if got := mcpmux.ToolBackend(e); got != name {
			t.Errorf("%s: backend = %q, want %q", e.Name, got, name)
		}
		if toOrig[e.Name] == "" {
			t.Errorf("%s missing from exposedToOrig", e.Name)
		}
	}
	if mcpmux.ToolBackend(tools[0]) != "spoofed" {
		t.Fatal("buildExposedTools mutated the backend's own tool")
	}
}
