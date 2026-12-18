package backend

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/lease"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

// memoryBridge connects an in-process backend that exposes the named tools. When listing is set, the
// backend's tools/list handler reports on listing and then waits for release, so a test can hold a
// listing in flight across a bridge swap without sleeping.
func memoryBridge(t *testing.T, ctx context.Context, tools []string, listing chan<- struct{}, release <-chan struct{}) *mcpmux.Bridge {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "conformance-memory", Version: "1"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	for _, name := range tools {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	}
	if listing != nil {
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					select {
					case listing <- struct{}{}:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return next(ctx, method, req)
			}
		})
	}
	return connectMemory(t, ctx, server, nil)
}

func connectMemory(t *testing.T, ctx context.Context, server *mcp.Server, changed func()) *mcpmux.Bridge {
	t.Helper()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	session, e := server.Connect(ctx, serverSide, nil)
	if e != nil {
		t.Fatal(e)
	}
	bridge, e := mcpmux.Connect(ctx, clientSide, mcpmux.Options{Changed: changed})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_ = bridge.Close()
		_ = session.Close()
	})
	return bridge
}

func catalogueNames(tools []*mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

// conformance: CTR-MUX-04
func Test_CTRMUX04_ChangeBeforeBridgeInstall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := &actor{name: "ida", gate: make(chan struct{}, 1), ready: make(chan struct{}), manager: &Manager{}}
		a.manager.instances = map[string]*actor{"ida": a}
		server := mcp.NewServer(&mcp.Implementation{Name: "catalogue", Version: "1"}, nil)
		var lists int
		release := make(chan struct{})
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				result, err := next(ctx, method, req)
				if method == "tools/list" {
					lists++
					if lists == 1 {
						<-release // The first snapshot is already fixed, but the actor cannot install it yet.
					}
				}
				return result, err
			}
		})
		var firstChanged, secondChanged func()
		delivered := make(chan struct{})
		first := connectMemory(t, ctx, server, func() {
			firstChanged()
			close(delivered)
		})
		second := connectMemory(t, ctx, server, nil)
		reconnected := make(chan struct{})
		go a.supervise(ctx, func(_ context.Context, onChange func()) (*mcpmux.Bridge, error) {
			if firstChanged == nil {
				firstChanged = onChange
				return first, nil
			}
			secondChanged = onChange
			close(reconnected)
			return second, nil
		})
		synctest.Wait()
		if lists != 1 || a.bridge != nil {
			t.Fatal("expected the initial listing to be held before install")
		}
		server.AddTool(&mcp.Tool{Name: "added", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
		// Wait for the actual MCP notification and its callback before releasing the stale snapshot.
		select {
		case <-delivered:
		case <-time.After(time.Second):
			t.Fatal("tools/list_changed was not delivered during the initial listing")
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if got := catalogueNames(a.manager.Tools()); !reflect.DeepEqual(got, []string{"ida_added"}) {
			t.Fatalf("catalogue after install = %v, want [ida_added] (tools/list calls = %d)", got, lists)
		}

		// A refresh queued behind a call must not stall disconnect handling.
		a.gate <- struct{}{}
		firstChanged()
		synctest.Wait()
		_ = first.Close()
		select {
		case <-reconnected:
		case <-time.After(time.Second):
			t.Fatal("the queued refresh blocked reconnection")
		}
		<-a.gate
		synctest.Wait()
		if a.bridge != second || lists != 3 {
			t.Fatalf("expected one initial listing on reconnect, got %d total", lists)
		}
		firstChanged()
		synctest.Wait()
		if lists != 3 {
			t.Fatal("a delayed callback from the first connection refreshed the replacement")
		}
		secondChanged()
		synctest.Wait()
		if lists != 4 {
			t.Fatal("the replacement no longer processes changes")
		}
	})
}

// conformance: CTR-BE-02
func Test_CTRBE02_StaleListingCannotReplaceRestartedCatalogue(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	listing := make(chan struct{})
	release := make(chan struct{})
	oldBridge := memoryBridge(t, ctx, []string{"old_tool"}, listing, release)
	newBridge := memoryBridge(t, ctx, []string{"new_tool"}, nil, nil)
	a := &actor{name: "ida", gate: make(chan struct{}, 1), ready: make(chan struct{}), state: "running", bridge: oldBridge, manager: &Manager{}}
	a.mu.Lock()
	a.setToolsLocked([]*mcp.Tool{{Name: "old_tool"}})
	a.mu.Unlock()
	done := make(chan struct{})
	go func() {
		a.refresh(ctx, oldBridge)
		close(done)
	}()
	select {
	case <-listing:
	case <-ctx.Done():
		t.Fatal("refresh never listed the old connection:", ctx.Err())
	}
	// The supervisor installs the restarted connection while the old listing is still in flight.
	a.mu.Lock()
	a.bridge = newBridge
	a.setToolsLocked([]*mcp.Tool{{Name: "new_tool"}})
	a.mu.Unlock()
	close(release)
	<-done
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bridge != newBridge {
		t.Fatal("refresh changed the restarted connection")
	}
	if got := catalogueNames(a.tools); !reflect.DeepEqual(got, []string{"new_tool"}) {
		t.Fatalf("catalogue = %v, want the restarted backend's [new_tool]", got)
	}
}

// conformance: CTR-BE-02
func Test_CTRBE02_ConfirmKeepsGrantWhileBackendRuns(t *testing.T) {
	m, leases := conformanceFixture(t, "exclusive", nil, nil)
	out, e := m.Control(t.Context(), "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	if e := m.Confirm("ida", out.(lease.Lease), m.Connection("ida")); e != nil {
		t.Fatalf("Confirm on a running backend = %v, want the grant kept", e)
	}
	if owner := leases.Owner("backend:ida"); owner != "n/a" {
		t.Fatalf("owner = %q, want n/a holding the lease", owner)
	}
}

// conformance: CTR-BE-02
func Test_CTRBE02_GrantIsRevokedWhenBackendCrashesBeforeSync(t *testing.T) {
	changes := make(chan struct{}, 1)
	m, leases := conformanceFixture(t, "exclusive", nil, func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	out, e := m.Control(ctx, "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	granted := out.(lease.Lease)
	// The backend's connection dies after the grant and before the caller's catalogue sync. The
	// supervisor invalidates the exclusive lease before it announces the crash, and nothing grants
	// again here, so the wait is driven by that announcement. The 30s bound only turns a missing
	// invalidation into a failure instead of a hang.
	a := m.actorOf("ida")
	a.mu.Lock()
	bridge := a.bridge
	a.mu.Unlock()
	_ = bridge.Close()
	for leases.Owner("backend:ida") != "" {
		select {
		case <-changes:
		case <-ctx.Done():
			t.Fatal("the crashed backend never invalidated the grant:", ctx.Err())
		}
	}
	e = m.Confirm("ida", granted, bridge)
	if code := errCode(e); code != "backend_unavailable" && code != "resource_busy" {
		t.Fatalf("Confirm after crash = %v, want the grant refused", e)
	}
	if owner := leases.Owner("backend:ida"); owner != "" {
		t.Fatalf("owner = %q after refused Confirm, want no lease", owner)
	}
}

// conformance: CTR-BE-01
func Test_CTRBE01_ProtocolErrorKeepsLeaseAndBackend(t *testing.T) {
	m, leases := conformanceFixture(t, "exclusive", nil, nil)
	ctx := t.Context()
	out, e := m.Control(ctx, "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	args := raw(map[string]any{"_lease_token": out.(lease.Lease).Token})
	// The backend answers the unknown tool with a JSON-RPC error. That is an answer from a live
	// connection, not a transport failure, so the backend and the lease must survive it.
	if _, e := m.Call(ctx, "n/a", "ida.no_such_tool", args, mcpmux.Progress{}); errCode(e) != "not_found" {
		t.Fatalf("unknown tool = %v, want not_found", e)
	}
	if state := m.States()["ida"]; state != "running" {
		t.Fatalf("state = %q after a protocol error, want running", state)
	}
	if owner := leases.Owner("backend:ida"); owner != "n/a" {
		t.Fatalf("owner = %q after a protocol error, want the lease kept", owner)
	}
	if _, e := m.Call(ctx, "n/a", "ida.echo", args, mcpmux.Progress{}); e != nil {
		t.Fatalf("echo after a protocol error = %v", e)
	}
}

// conformance: CTR-BE-02
func Test_CTRBE02_ConfirmRefusesMissingConnection(t *testing.T) {
	m, leases := conformanceFixture(t, "exclusive", nil, nil)
	out, e := m.Control(t.Context(), "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	granted := out.(lease.Lease)
	// The lease is still valid, so only the missing connection can refuse the grant.
	if owner := leases.Owner("backend:ida"); owner != "n/a" {
		t.Fatalf("owner = %q before Confirm, want the lease held", owner)
	}
	if e := m.Confirm("ida", granted, nil); errCode(e) != "backend_unavailable" {
		t.Fatalf("Confirm without a running connection = %v, want backend_unavailable", e)
	}
	if owner := leases.Owner("backend:ida"); owner != "" {
		t.Fatalf("owner = %q after the refused Confirm, want no lease", owner)
	}
}

// conformance: CTR-BE-02
func Test_CTRBE02_ConfirmRefusesReplacedConnection(t *testing.T) {
	m, leases := conformanceFixture(t, "exclusive", nil, nil)
	ctx := t.Context()
	out, e := m.Control(ctx, "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	granted := out.(lease.Lease)
	connection := m.Connection("ida")
	if connection == nil {
		t.Fatal("no running connection after the grant")
	}
	// A crash invalidates the lease, so this installs the replacement while the lease is still valid.
	// That isolates the connection check: Confirm must refuse the connection it was not granted on.
	replacement := memoryBridge(t, ctx, []string{"echo"}, nil, nil)
	a := m.actorOf("ida")
	a.mu.Lock()
	a.bridge = replacement
	a.mu.Unlock()
	if owner := leases.Owner("backend:ida"); owner != "n/a" {
		t.Fatalf("owner = %q before Confirm, want the lease still held", owner)
	}
	if e := m.Confirm("ida", granted, connection); errCode(e) != "backend_unavailable" {
		t.Fatalf("Confirm after the connection was replaced = %v, want backend_unavailable", e)
	}
	if owner := leases.Owner("backend:ida"); owner != "" {
		t.Fatalf("owner = %q after the refused Confirm, want no lease", owner)
	}
}

// conformance: CTR-BE-01
func Test_CTRBE01_HTTPRejectionRevokesExclusiveLease(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var refusing atomic.Bool
	server := mcp.NewServer(&mcp.Implementation{Name: "http-ida", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	httpBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A 503 with no body is an HTTP refusal. It is not a JSON-RPC answer from the backend.
		if refusing.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpBackend.Close)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	leases := lease.New()
	t.Cleanup(leases.Close)
	c := &config.Config{}
	c.Agent.DefaultCWD = root
	c.Agent.CWDPolicy = cwd.Policy{Allow: []string{root}}
	c.Agent.Backends = map[string]config.Backend{"ida": {Transport: "http", URL: httpBackend.URL, Policy: "exclusive", IdleTimeout: "30m"}}
	m := New(c, leases, nil, nil)
	t.Cleanup(m.Close)
	m.WaitReady(ctx)
	if m.States()["ida"] != "running" {
		t.Fatal("http backend not running:", m.States())
	}
	out, e := m.Control(ctx, "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	args := raw(map[string]any{"_lease_token": out.(lease.Lease).Token})
	refusing.Store(true)
	_, e = m.Call(ctx, "n/a", "ida.echo", args, mcpmux.Progress{})
	// not_found would keep a lease that the refusing backend no longer serves, so the refusal must
	// be a transport failure: backend_unavailable, with the exclusive lease revoked.
	if code := errCode(e); code != "backend_unavailable" {
		t.Fatalf("echo through a refusing HTTP backend = %v, want backend_unavailable", e)
	}
	if owner := leases.Owner("backend:ida"); owner != "" {
		t.Fatalf("owner = %q after the transport failure, want the exclusive lease revoked", owner)
	}
}
