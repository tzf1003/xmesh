package gateway

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/mesh"
)

// lagDevice is one device whose Agent lists ida_echo only after the view has read the catalogue.
// list_changed is dropped, so the view can learn about the backend tool only by reading the device.
type lagDevice struct {
	view   *view
	agent  *mcp.Server
	echoes atomic.Int32 // calls that reached the backend
	reads  atomic.Int32 // sys.info reads the view made of this device
}

func newLagDevice(t *testing.T, ctx context.Context, scopes []string) *lagDevice {
	t.Helper()
	l := &lagDevice{agent: mcp.NewServer(&mcp.Implementation{Name: "agent", Version: "1"}, nil)}
	l.agent.AddTool(&mcp.Tool{Name: "sys.info", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		l.reads.Add(1)
		return &mcp.CallToolResult{StructuredContent: map[string]any{"backend_meta": true}}, nil
	})
	g := New(Options{NodeName: "device", LocalPeer: mesh.Peer{ID: "local", Name: "device", Online: true}, Dial: func(dialCtx context.Context, _ mesh.Peer, _ Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		upstream, downstream := mcp.NewInMemoryTransports()
		if _, err := l.agent.Connect(ctx, upstream, nil); err != nil {
			return nil, err
		}
		// Lose the Agent's list_changed: the view learns about the backend only by reading the catalogue.
		opts.Changed = func() {}
		return mcpmux.Connect(dialCtx, downstream, opts)
	}})
	t.Cleanup(g.Close)
	l.view = g.newView(Principal{Scopes: scopes})
	t.Cleanup(l.view.close)
	l.view.refresh()
	l.view.waitReady(ctx, "device")
	return l
}

// listEcho makes ida_echo visible on the Agent. The view is not told.
func (l *lagDevice) listEcho() {
	backendTool := mcpmux.WithBackend(&mcp.Tool{Name: "ida_echo", InputSchema: map[string]any{"type": "object"}}, "ida")
	l.agent.AddTool(backendTool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		l.echoes.Add(1)
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})
}

// openCaller opens one caller session on the view's server.
func (l *lagDevice) openCaller(t *testing.T, ctx context.Context) *mcp.ClientSession {
	t.Helper()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := l.view.server.Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "caller", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// A backend restarts and its Agent lists the tool again, but the view has not heard about it
// yet: the list_changed is still in flight. A call in that window must not be refused as an
// unresolved backend. The view has to read the device's catalogue before it decides.
// conformance: CTR-BE-02
func Test_BackendToolCallRefreshesCatalogueBeforeRefusing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := newLagDevice(t, ctx, []string{"backend:*:*"})
	l.listEcho()
	session := l.openCaller(t, ctx)
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "local__ida_echo", Arguments: map[string]any{"value": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("a backend the Agent lists was refused: %+v", res.Content)
	}
	if n := l.echoes.Load(); n != 1 {
		t.Fatalf("backend tool reached the Agent %d times, want 1", n)
	}
	// A name the Agent does not list at all stays refused.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "local__ida_missing", Arguments: map[string]any{}})
	if err == nil && !res.IsError {
		t.Fatal("a backend tool the Agent does not list was forwarded")
	}
}

// Only a caller holding a backend scope that covers this device makes the view read the device for a
// missing tool. The backend is unknown until the read, so only the device part of a scope is checked
// first. A caller without one is refused with no device read. A caller holding another backend on this
// device is read, then refused by its real backend.
// conformance: CTR-BE-02
func Test_MissingBackendToolReadsDeviceOnlyForDeviceScope(t *testing.T) {
	for _, tc := range []struct {
		name      string
		scopes    []string
		forwarded bool // the call reaches the Agent
		read      bool // the view reads the device for the missing tool
	}{
		{"device scope", []string{"backend:device:*"}, true, true},
		{"device specific backend", []string{"backend:device:ida"}, true, true},
		{"wildcard scope", []string{"backend:*:*"}, true, true},
		{"device, other backend", []string{"backend:device:other"}, false, true},
		{"other device", []string{"backend:other:*"}, false, false},
		{"no backend scope", []string{"devices:read", "sys:*"}, false, false},
		{"invalid scope", []string{"backend:*:*", "not-a-scope"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			l := newLagDevice(t, ctx, tc.scopes)
			l.listEcho()
			before := l.reads.Load()
			session := l.openCaller(t, ctx)
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "local__ida_echo", Arguments: map[string]any{"value": 1}})
			refused := err != nil || res.IsError
			if reads := l.reads.Load() - before; (reads > 0) != tc.read {
				t.Fatalf("device reads = %d, want read=%t", reads, tc.read)
			}
			if tc.forwarded {
				if refused {
					t.Fatalf("a caller holding a scope for this backend was refused: err=%v result=%+v", err, res)
				}
				if n := l.echoes.Load(); n != 1 {
					t.Fatalf("backend tool reached the Agent %d times, want 1", n)
				}
				return
			}
			if !refused {
				t.Fatal("a caller without a scope for this backend was forwarded")
			}
			if n := l.echoes.Load(); n != 0 {
				t.Fatalf("refused call reached the Agent %d times", n)
			}
		})
	}
}
