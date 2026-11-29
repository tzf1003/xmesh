package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/mesh"
)

// conformance: CTR-GW-04
func Test_SlowPeerDoesNotBlockReadyDevices(t *testing.T) {
	g, _ := fixture(t, false)
	defer func(d time.Duration) { listWait = d }(listWait)
	listWait = time.Second
	original := g.opts.Dial
	started, stopped := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	g.opts.Dial = func(ctx context.Context, peer mesh.Peer, p Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		if peer.Name == "slow" {
			if attempts.Add(1) == 1 {
				close(started)
			}
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		}
		return original(ctx, peer, p, opts)
	}
	g.Update([]mesh.Peer{{ID: "slow", Name: "slow", Address: "http://slow.invalid/mcp"}, {ID: "healthy", Name: "healthy", Address: g.opts.LocalPeer.Address}})
	server := httptest.NewServer(g.HTTP(func(*http.Request) (Principal, error) { return Principal{Local: true}, nil }))
	t.Cleanup(server.Close)
	client := connect(t, server.URL+"/mcp")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow peer was not scheduled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := range 3 {
		began := time.Now()
		if _, err := client.ListTools(ctx, nil); err != nil {
			t.Fatal("slow peer blocked catalogue", err)
		}
		// Only the first list of the session waits, and only for listWait;
		// waiting again would take the whole listWait.
		if took := time.Since(began); i > 0 && took >= listWait {
			t.Fatal("later tools/list waited for the slow peer again", took)
		}
		for _, name := range []string{"local/sys.info", "healthy/sys.info", "devices.list"} {
			out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
			if err != nil || out.IsError {
				t.Fatal(name, out, err)
			}
		}
	}
	if attempts.Load() != 1 {
		t.Fatal("overlapping peer refreshes", attempts.Load())
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("session close did not cancel pending discovery")
	}
}

func Test_ToolChangeDuringRefreshIsRetried(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprintf("cached=%t", cached), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reading, release, changed := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			var reads atomic.Int32
			blockAt := int32(1)
			if cached {
				blockAt = 2
			}
			server := mcp.NewServer(&mcp.Implementation{Name: "changing-agent", Version: "1"}, nil)
			server.AddTool(&mcp.Tool{Name: "sys.info", InputSchema: map[string]any{"type": "object"}}, func(callCtx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if reads.Add(1) == blockAt {
					close(reading)
					select {
					case <-release:
					case <-callCtx.Done():
						return nil, callCtx.Err()
					}
				}
				return &mcp.CallToolResult{StructuredContent: map[string]any{"hostname": "device"}}, nil
			})
			g := New(Options{NodeName: "device", LocalPeer: mesh.Peer{ID: "local", Name: "device", Online: true}, Dial: func(dialCtx context.Context, _ mesh.Peer, _ Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
				upstream, downstream := mcp.NewInMemoryTransports()
				if _, err := server.Connect(ctx, upstream, nil); err != nil {
					return nil, err
				}
				notify := opts.Changed
				opts.Changed = func() {
					notify()
					select {
					case changed <- struct{}{}:
					default:
					}
				}
				return mcpmux.Connect(dialCtx, downstream, opts)
			}})
			t.Cleanup(g.Close)
			v := g.newView(Principal{Local: true})
			t.Cleanup(v.close)
			v.refresh()
			if cached {
				v.waitReady(ctx, "device")
				v.mu.Lock()
				v.down["device"].updated = time.Time{}
				v.mu.Unlock()
				v.refresh()
			}
			select {
			case <-reading:
			case <-ctx.Done():
				t.Fatal("refresh did not read sys.info")
			}
			server.AddTool(&mcp.Tool{Name: "ida.echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
			})
			select {
			case <-changed:
			case <-ctx.Done():
				t.Fatal("tool change was not delivered")
			}
			// Finish processing the change while the old tools snapshot is still in flight.
			v.refresh()
			unblock()
			for {
				v.mu.Lock()
				found := false
				for _, name := range v.names {
					found = found || name == "local__ida_echo"
				}
				v.mu.Unlock()
				if found {
					return
				}
				select {
				case <-ctx.Done():
					t.Fatal("tool change during refresh was lost")
				case <-time.After(10 * time.Millisecond):
				}
			}
		})
	}
}

// conformance: CTR-GW-04
func Test_PeerRetryBackoffAndReplacement(t *testing.T) {
	g, _ := fixture(t, false)
	original := g.opts.Dial
	attempts := make(chan mesh.Peer, 10)
	g.opts.Dial = func(ctx context.Context, peer mesh.Peer, p Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		if peer.Name == "unreachable" {
			attempts <- peer
			return nil, fmt.Errorf("peer unavailable")
		}
		return original(ctx, peer, p, opts)
	}
	peer := mesh.Peer{ID: "first", Name: "unreachable", Address: "http://first.invalid/mcp"}
	g.Update([]mesh.Peer{peer})
	server := httptest.NewServer(g.HTTP(func(*http.Request) (Principal, error) { return Principal{Local: true}, nil }))
	t.Cleanup(server.Close)
	client := connect(t, server.URL+"/mcp")
	select {
	case <-attempts:
	case <-time.After(2 * time.Second):
		t.Fatal("peer not attempted")
	}
	// Wait for the failed attempt to publish its cooldown.
	g.mu.Lock()
	var v *view
	for candidate := range g.views {
		v = candidate
	}
	g.mu.Unlock()
	v.waitReady(context.Background(), "unreachable")
	for range 5 {
		if _, err := client.ListTools(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case p := <-attempts:
		t.Fatal("request bypassed retry backoff", p.ID)
	default:
	}
	peer.ID, peer.Address = "replacement", "http://replacement.invalid/mcp"
	g.Update([]mesh.Peer{peer})
	select {
	case p := <-attempts:
		if p.ID != "replacement" {
			t.Fatal("stale peer retried", p.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement inherited old peer backoff")
	}
}

// conformance: CTR-GW-04
// A client that reads tools/list once must see the tools of remote devices
// whose catalogue arrives shortly after the session opens.
func Test_FirstToolsListIncludesRemoteDevices(t *testing.T) {
	g, _ := fixture(t, false)
	original := g.opts.Dial
	// The remote catalogue is held until the first list has started waiting
	// for it, so the list cannot pass on a catalogue that was already there.
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	g.opts.Dial = func(ctx context.Context, peer mesh.Peer, p Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		if peer.Name == "remote" {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return original(ctx, peer, p, opts)
	}
	g.Update([]mesh.Peer{{ID: "remote", Name: "remote", Address: g.opts.LocalPeer.Address}})
	server := httptest.NewServer(g.HTTP(func(*http.Request) (Principal, error) { return Principal{Local: true}, nil }))
	t.Cleanup(server.Close)
	client := connect(t, server.URL+"/mcp")
	type result struct {
		list *mcp.ListToolsResult
		err  error
	}
	first := make(chan result, 1)
	go func() {
		list, err := client.ListTools(context.Background(), nil)
		first <- result{list, err}
	}()
	for deadline := time.Now().Add(2 * time.Second); !listing(g, "remote"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("first tools/list did not wait for the remote device")
		}
	}
	unblock()
	out := <-first
	list, err := out.list, out.err
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tool := range list.Tools {
		seen[tool.Name] = true
	}
	for _, want := range []string{"local__exec_run", "remote__exec_run"} {
		if !seen[want] {
			t.Fatalf("%s missing from the first tools/list", want)
		}
	}
}

// conformance: CTR-GW-04
// A tools/list cancelled while waiting does not use up the wait: a retry in the
// same session still waits for the remote catalogue.
func Test_CancelledToolsListKeepsRemoteWait(t *testing.T) {
	g, _ := fixture(t, false)
	original := g.opts.Dial
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	g.opts.Dial = func(ctx context.Context, peer mesh.Peer, p Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		if peer.Name == "remote" {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return original(ctx, peer, p, opts)
	}
	g.Update([]mesh.Peer{{ID: "remote", Name: "remote", Address: g.opts.LocalPeer.Address}})
	server := httptest.NewServer(g.HTTP(func(*http.Request) (Principal, error) { return Principal{Local: true}, nil }))
	t.Cleanup(server.Close)
	client := connect(t, server.URL+"/mcp")
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan struct{})
	go func() { _, _ = client.ListTools(ctx, nil); close(cancelled) }()
	for deadline := time.Now().Add(2 * time.Second); !listing(g, "remote"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("first tools/list did not wait for the remote device")
		}
	}
	cancel()
	<-cancelled
	retried := make(chan *mcp.ListToolsResult, 1)
	go func() {
		list, err := client.ListTools(context.Background(), nil)
		if err != nil {
			t.Error(err)
		}
		retried <- list
	}()
	time.Sleep(100 * time.Millisecond)
	unblock()
	list := <-retried
	if list == nil {
		return
	}
	for _, tool := range list.Tools {
		if tool.Name == "remote__exec_run" {
			return
		}
	}
	t.Fatal("retried tools/list returned before the remote catalogue")
}

// listing reports whether a tools/list of some session has started waiting for
// the device.
func listing(g *Gateway, device string) bool {
	g.mu.Lock()
	views := make([]*view, 0, len(g.views))
	for v := range g.views {
		views = append(views, v)
	}
	g.mu.Unlock()
	for _, v := range views {
		v.mu.Lock()
		_, seen := v.listed[device]
		v.mu.Unlock()
		if seen {
			return true
		}
	}
	return false
}
