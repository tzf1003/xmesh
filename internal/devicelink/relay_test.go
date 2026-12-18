package devicelink

import (
	"context"
	"errors"
	"github.com/coder/websocket"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/device"
)

func TestServerRelayResumeInFlight(t *testing.T) {
	outage := time.Duration(0)
	if os.Getenv("XMESH_TEST_RELAY_OUTAGE") == "1" {
		outage = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), outage+25*time.Second)
	defer cancel()
	var offline atomic.Bool
	tune := func(o *Options) {
		o.RecoveryWindow = 0 // exercise the shipped recovery window
		dial := o.Dial
		o.Dial = func(ctx context.Context, id string, p device.Path) (*websocket.Conn, error) {
			if offline.Load() {
				return nil, ErrUnavailable
			}
			return dial(ctx, id, p)
		}
	}
	edge, node := newTestNode(t, "edge", tune), newTestNode(t, "node", tune)
	node.started, node.release = make(chan struct{}), make(chan struct{})
	for _, pair := range [][2]*testNode{{node, edge}, {edge, node}} {
		a, b := pair[0], pair[1]
		a.setOrder(device.ServerRelay)
		if err := a.trust.Grant(ctx, b.id.Document("peer"), []string{"tag:peer"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := a.directory.SetProvider(device.ServerRelay, 1, true); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewUnstartedServer(edge.manager.Handler(device.ServerRelay))
	srv.TLS = edge.trust.TLS(edge.id, "", true)
	srv.StartTLS()
	defer srv.Close()
	if err := node.manager.MaintainRelay(edge.id.ID, srv.URL); err != nil {
		t.Fatal(err)
	}
	waitPath(t, edge.manager, node.id.ID, device.ServerRelay)
	s := openClient(t, ctx, edge, node)
	defer s.Close()
	id := s.ID()
	before := edge.manager.Activity(node.id.ID)
	done := make(chan error, 1)
	go func() {
		res, e := s.CallTool(ctx, &mcp.CallToolParams{Name: "count.once", Arguments: map[string]any{}})
		if e == nil && res.IsError {
			e = errors.New("tool error")
		}
		done <- e
	}()
	select {
	case <-node.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	start := time.Now()
	offline.Store(true)
	edge.manager.DisablePath(device.ServerRelay)
	time.Sleep(outage)
	offline.Store(false)
	for {
		a := edge.manager.Activity(node.id.ID)
		if a.State == "online" && a.Epoch > before.Epoch && !a.Outgoing {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("outbound carrier did not return")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("recovered in %s with %s outage and %s recovery window", time.Since(start).Round(time.Millisecond), outage, node.manager.opts.RecoveryWindow)
	close(node.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("in-flight call did not resume")
	}
	if node.calls.Load() != 1 || node.accepts.Load() != 1 || s.ID() != id {
		t.Fatal("a reconnect duplicated a call or replaced its logical session")
	}
	t.Logf("carrier epoch %d -> %d, same session, accepted sessions=%d, executions=%d", before.Epoch, edge.manager.Activity(node.id.ID).Epoch, node.accepts.Load(), node.calls.Load())
}
