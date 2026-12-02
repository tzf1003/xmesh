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

// A backend restarts and its Agent lists the tool again, but the view has not heard about it
// yet: the list_changed is still in flight. A call in that window must not be refused as an
// unresolved backend. The view has to read the device's catalogue before it decides.
// conformance: CTR-BE-02
func Test_BackendToolCallRefreshesCatalogueBeforeRefusing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agent := mcp.NewServer(&mcp.Implementation{Name: "agent", Version: "1"}, nil)
	agent.AddTool(&mcp.Tool{Name: "sys.info", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{StructuredContent: map[string]any{"backend_meta": true}}, nil
	})
	var echoes atomic.Int32
	g := New(Options{NodeName: "device", LocalPeer: mesh.Peer{ID: "local", Name: "device", Online: true}, Dial: func(dialCtx context.Context, _ mesh.Peer, _ Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		upstream, downstream := mcp.NewInMemoryTransports()
		if _, err := agent.Connect(ctx, upstream, nil); err != nil {
			return nil, err
		}
		// Lose the Agent's list_changed: the view learns about the backend only by reading the catalogue.
		opts.Changed = func() {}
		return mcpmux.Connect(dialCtx, downstream, opts)
	}})
	t.Cleanup(g.Close)
	v := g.newView(Principal{Scopes: []string{"backend:*:*"}})
	t.Cleanup(v.close)
	v.refresh()
	v.waitReady(ctx, "device")

	backendTool := mcpmux.WithBackend(&mcp.Tool{Name: "ida_echo", InputSchema: map[string]any{"type": "object"}}, "ida")
	agent.AddTool(backendTool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		echoes.Add(1)
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})

	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := v.server.Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "caller", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "local__ida_echo", Arguments: map[string]any{"value": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("a backend the Agent lists was refused: %+v", res.Content)
	}
	if n := echoes.Load(); n != 1 {
		t.Fatalf("backend tool reached the Agent %d times, want 1", n)
	}

	// A name the Agent does not list at all stays refused.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "local__ida_missing", Arguments: map[string]any{}})
	if err == nil && !res.IsError {
		t.Fatal("a backend tool the Agent does not list was forwarded")
	}
}
