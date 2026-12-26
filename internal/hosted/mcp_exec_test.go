package hosted

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/devicelink"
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

// Commands need the owner's switch, developer access, the consent given on the
// device and an exec scope. Dropping any one of them removes the tool.
func TestMCPExecRequiresEveryGrant(t *testing.T) {
	scopes := []string{"devices:read", "sys:*", "fs:read:*", "exec:*"}
	const tool = "laptop__exec_run"
	for _, c := range []struct {
		name     string
		terminal bool
		access   string
		enabled  bool
		scopes   []string
		want     bool
	}{
		{"all", true, "developer", true, scopes, true},
		{"switch off", true, "developer", false, scopes, false},
		{"readonly", true, "readonly", true, scopes, false},
		{"no device consent", false, "developer", true, scopes, false},
		{"no scope", true, "developer", true, scopes[:3], false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, opt := startControlAgent(t, scopes, func(o *saasagent.Options) { o.Terminal = c.terminal })
			input := record{"revision": 1, "access": c.access, "directory": ".", "retention_days": 30}
			if c.enabled {
				input["mcp_exec"] = true
			} else {
				input["retention_days"] = 31
			}
			applyConfig(t, f, opt, input)
			ten, err := f.p.getTenant(opt.Binding.TenantID)
			if err != nil {
				t.Fatal(err)
			}
			client := viewClient(t, ten.newView(oauth.Token{ClientID: "claude", Family: "family", Scopes: c.scopes}))
			names := listNames(t, client)
			if !slices.Contains(names, "laptop__sys_info") || slices.Contains(names, tool) != c.want || slices.Contains(names, "laptop__pty_open") {
				t.Fatal(names)
			}
			if !c.want {
				return
			}
			cmd := map[string]any{"cmd": "id"}
			want := "uid="
			if runtime.GOOS == "windows" {
				cmd, want = map[string]any{"cmd": "whoami"}, `\`
			}
			out, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: cmd})
			if err != nil || out.IsError || !strings.Contains(string(asRaw(out.StructuredContent)), want) {
				t.Fatal(err, string(asRaw(out)))
			}
		})
	}
}
