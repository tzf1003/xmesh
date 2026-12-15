package backend

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	serverSide, clientSide := mcp.NewInMemoryTransports()
	session, e := server.Connect(ctx, serverSide, nil)
	if e != nil {
		t.Fatal(e)
	}
	bridge, e := mcpmux.Connect(ctx, clientSide, mcpmux.Options{})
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
		a.refresh()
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
	if e := m.Confirm("ida", out.(lease.Lease)); e != nil {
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
	ctx := t.Context()
	out, e := m.Control(ctx, "n/a", "backend_acquire", raw(map[string]any{"name": "ida", "ttl": "5m"}))
	if e != nil {
		t.Fatal(e)
	}
	granted := out.(lease.Lease)
	// The backend's connection dies after the grant and before the caller's catalogue sync. The
	// supervisor invalidates the exclusive lease before it announces the crash, and nothing grants
	// again here, so waiting for the invalidation is deterministic and needs no timer.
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
	e = m.Confirm("ida", granted)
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
