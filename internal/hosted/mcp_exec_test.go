package hosted

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saasagent"
)

func viewClient(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	left, right := mcp.NewInMemoryTransports()
	if _, err := server.Connect(t.Context(), left, nil); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(t.Context(), right, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func listNames(t *testing.T, c *mcp.ClientSession) []string {
	t.Helper()
	out, err := c.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range out.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// Clients like claude.ai open a session, list once and never follow
// list_changed. A device slower than the regular wait must be in that list.
func TestFirstListWaitsForSlowDevice(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	v := &view{tenant: &tenant{ctx: ctx, surface: "full"}, token: oauth.Token{Scopes: []string{"sys:*"}}, server: mcp.NewServer(&mcp.Implementation{Name: "edge", Version: "1"}, nil),
		jobs: map[string]*refreshJob{}, peers: map[string]downstream{}, exposed: map[string][32]byte{}}
	defer v.close()
	hold := map[string]time.Duration{"slow": 1500 * time.Millisecond, "fast": 0}
	devices := []deviceView{}
	for id, delay := range hold {
		srv := mcp.NewServer(&mcp.Implementation{Name: id, Version: "1"}, nil)
		srv.AddTool(&mcp.Tool{Name: "sys_info", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return result(map[string]string{}, false), nil
		})
		srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					time.Sleep(delay)
				}
				return next(ctx, method, req)
			}
		})
		left, right := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, left, nil); err != nil {
			t.Fatal(err)
		}
		bridge, err := mcpmux.Connect(ctx, right, mcpmux.Options{})
		if err != nil {
			t.Fatal(err)
		}
		v.peers[id] = downstream{1, bridge, devicelink.NewSession(id, nil)}
		devices = append(devices, deviceView{ID: id, Name: id, Online: true, Generation: 1})
	}
	all := func() []deviceView { return devices }
	// A call to the healthy device leaves the wait before the slow one answers.
	start := time.Now()
	v.await(ctx, all, nil, func() bool { return v.routable("fast__sys_info", nil) })
	if time.Since(start) > time.Second || v.loaded || v.routable("slow__sys_info", nil) {
		t.Fatal("call waited for an unrelated device")
	}
	v.await(ctx, all, nil, nil)
	if !v.loaded || !v.routable("slow__sys_info", nil) || !v.routable("tools_call", []byte(`{"device":"slow"}`)) {
		t.Fatal("first list omitted the slow device")
	}
	start = time.Now()
	v.await(ctx, all, nil, nil)
	if time.Since(start) > 1400*time.Millisecond {
		t.Fatal("later lists must keep the short wait")
	}
}

func applyConfig(t *testing.T, f *resultFixture, opt saasagent.Options, input record) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(opt.State, "runtime.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("management channel not ready")
		}
	}
	cmd := record{"device_id": opt.Binding.DeviceID, "request_id": newTraceID(), "action": "config.apply", "input": input}
	if r := f.post("/v1/agent", string(asRaw(cmd))); r.Code != 200 {
		t.Fatal("config.apply", r.Code, r.Body)
	}
}

// Developer access is enough on the device. The client still needs an exec
// scope, which the platform offers by default.
func TestMCPExecFollowsDeveloperAccess(t *testing.T) {
	const tool = "exec_run"
	for _, c := range []struct {
		name, access string
		noScope      bool
		disabled     bool
		want         bool
	}{
		{"developer", "developer", false, false, true},
		{"readonly", "readonly", false, false, false},
		{"no scope", "developer", true, false, false},
		{"disabled by owner", "developer", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, opt := startControlAgent(t, nil, nil)
			input := record{"revision": 1, "access": c.access, "directory": ".", "retention_days": 31}
			if c.disabled {
				input["disabled_tools"] = []string{"exec.run", "exec.output"}
			}
			applyConfig(t, f, opt, input)
			scopes := f.p.opts.Scopes
			if c.noScope {
				scopes = []string{"devices:read", "sys:*", "fs:read:*"}
			}
			ten, err := f.p.getTenant(opt.Binding.TenantID)
			if err != nil {
				t.Fatal(err)
			}
			client := viewClient(t, ten.newView(oauth.Token{ClientID: "claude", Family: "family", Scopes: scopes}))
			names := listNames(t, client)
			if !slices.Contains(names, "sys_info") || slices.Contains(names, tool) != c.want || slices.Contains(names, "pty_open") {
				t.Fatal(names)
			}
			if !c.want {
				return
			}
			cmd := map[string]any{"device": "laptop", "cmd": "id"}
			want := "uid="
			if runtime.GOOS == "windows" {
				cmd, want = map[string]any{"device": "laptop", "cmd": "whoami"}, `\`
			}
			out, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: cmd})
			if err != nil || out.IsError || !strings.Contains(string(asRaw(out.StructuredContent)), want) {
				t.Fatal(err, string(asRaw(out)))
			}
		})
	}
}

// The default list names each tool once, so it stays the same when a device
// joins. A call to that device must work without listing the tools again.
func TestUnifiedListReachesDeviceThatJoinsLater(t *testing.T) {
	f, opt := startControlAgent(t, nil, nil)
	ten, err := f.p.getTenant(opt.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	waitOnline := func(name string) {
		t.Helper()
		online := func(d deviceView) bool { return d.Name == name && d.Online }
		for deadline := time.Now().Add(8 * time.Second); !slices.ContainsFunc(ten.devices(), online); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("device not online:", name)
			}
		}
	}
	waitOnline("laptop")
	client := viewClient(t, ten.newView(oauth.Token{ClientID: "claude", Family: "family", Scopes: f.p.opts.Scopes}))
	before := listNames(t, client)

	var invite bootstrapInvite
	if w := f.post("/v1/bootstrap", "{}"); w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &invite) != nil {
		t.Fatal("bootstrap failed")
	}
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil {
		t.Fatal(err)
	}
	second := opt
	second.Name = "desktop"
	for _, dir := range []*string{&second.State, &second.Workspace} {
		if *dir, err = filepath.EvalSymlinks(t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	if second.Binding, err = hostclient.Bind(t.Context(), second.State, link, second.Name); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- saasagent.Run(t.Context(), second) }()
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Agent shutdown timed out")
		}
	})
	waitOnline("desktop")

	out, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "sys_info", Arguments: map[string]any{"device": "desktop"}})
	if err != nil || out.IsError {
		t.Fatal("call to the new device:", err, string(asRaw(out)))
	}
	if after := listNames(t, client); !slices.Equal(before, after) {
		t.Fatal("tool list grew with the devices:", before, after)
	}
}
