package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/mesh"
	"github.com/tzf1003/xmesh/internal/role/agent"
)

var mcpGatewayToolNameRegexp = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func Test_GatewayExposedToolNamesValidAcrossAllSurfacesAndLongPrefixes(t *testing.T) {
	longDevice := "very-long-production-windows-workstation-01"
	remote := newScripted()
	for _, name := range []string{
		"computer_action_status",
		"computer_list_windows",
		"very_long_backend_tool_name_one_exceeding_budget",
		"very_long_backend_tool_name_two_exceeding_budget",
	} {
		toolName := name
		remote.tool(toolName, map[string]any{"type": "object"}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return agent.Result(map[string]any{"tool": toolName}, nil), nil
		})
	}

	g, _ := fixtureWith(t, false, func(c *config.Config) {
		c.Agent.Computer.Enabled = true
		c.Agent.Delegate.Enabled = true
	})
	localDial := g.opts.Dial
	g.opts.Dial = func(ctx context.Context, peer mesh.Peer, p Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		if peer.Name == longDevice {
			one, two := mcp.NewInMemoryTransports()
			if _, err := remote.server.Connect(ctx, one, nil); err != nil {
				return nil, err
			}
			return mcpmux.Connect(ctx, two, opts)
		}
		return localDial(ctx, peer, p, opts)
	}
	g.Update([]mesh.Peer{{ID: "long-peer", Name: longDevice, Address: "http://long.invalid/mcp", Online: true}})

	server := httptest.NewServer(g.HTTP(func(*http.Request) (Principal, error) { return Principal{Local: true}, nil }))
	t.Cleanup(server.Close)

	for _, surface := range []string{SurfaceFull, SurfaceUnified, SurfaceCompact} {
		t.Run(surface, func(t *testing.T) {
			c := connect(t, server.URL+"/mcp?surface="+surface)
			if surface == SurfaceFull {
				waitFor(t, "long-device tools", 5*time.Second, func() bool {
					list, err := c.ListTools(context.Background(), nil)
					if err != nil {
						return false
					}
					for _, tool := range list.Tools {
						if strings.HasPrefix(tool.Name, "very-long-") {
							return true
						}
					}
					return false
				})
			}
			list, err := c.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, tool := range list.Tools {
				if seen[tool.Name] {
					all := make([]string, len(list.Tools))
					for i, x := range list.Tools {
						all[i] = x.Name
					}
					t.Fatalf("duplicate tool name %q in %v", tool.Name, all)
				}
				seen[tool.Name] = true
				if !mcpGatewayToolNameRegexp.MatchString(tool.Name) || !mcpmux.ValidMCPToolName(tool.Name) {
					t.Fatalf("%s: tool %q violates ^[a-zA-Z0-9_-]{1,64}$", surface, tool.Name)
				}
				if strings.Contains(tool.Name, ".") || strings.Contains(tool.Name, "/") {
					t.Fatalf("%s: tool %q contains forbidden separator", surface, tool.Name)
				}
				if len(tool.Name) > mcpmux.MaxExposedToolNameLen {
					t.Fatalf("%s: tool %q exceeds %d chars (len=%d)", surface, tool.Name, mcpmux.MaxExposedToolNameLen, len(tool.Name))
				}
				if len("mcp_xmesh_"+tool.Name) > 64 {
					t.Fatalf("%s: mcp_xmesh_%s exceeds 64 chars", surface, tool.Name)
				}
			}
			// Control tools use normalized names without dots.
			for _, ctrl := range []string{"devices_list", "tools_search", "tools_call", "session_set_defaults"} {
				if !seen[ctrl] {
					t.Fatalf("%s: missing gateway tool %q", surface, ctrl)
				}
			}
			for _, legacy := range []string{"devices.list", "tools.search", "tools.call", "session.set_defaults"} {
				if seen[legacy] {
					t.Fatalf("%s: legacy dot control tool %q leaked into tools/list", surface, legacy)
				}
			}
		})
	}

	// Verify hashed long-device tools can be searched and invoked cleanly, and
	// both exposed hashed names and legacy slash+dot forms succeed.
	c := connect(t, server.URL+"/mcp")
	searched := object(t, call(t, c, "tools_search", map[string]any{"device": longDevice, "pattern": "computer_action_status"}))
	rows := searched["tools"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected 1 match for long-device computer_action_status, got %v", searched)
	}
	exposedName := rows[0].(map[string]any)["name"].(string)
	if !mcpmux.ValidMCPToolName(exposedName) || len(exposedName) > mcpmux.MaxExposedToolNameLen {
		t.Fatalf("invalid search result name %q", exposedName)
	}
	if res := call(t, c, exposedName, map[string]any{}); res.IsError || object(t, res)["tool"] != "computer_action_status" {
		t.Fatalf("calling exposed truncated name %q failed: %v", exposedName, res)
	}
	if res := call(t, c, longDevice+"/computer.action_status", map[string]any{}); res.IsError || object(t, res)["tool"] != "computer_action_status" {
		t.Fatalf("calling legacy %s/computer.action_status failed: %v", longDevice, res)
	}
}

func Test_GatewayLegacyDotAndSlashCompatibility(t *testing.T) {
	s := newScripted()
	s.tool("ida_echo", map[string]any{"type": "object"}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return agent.Result(map[string]any{"ok": true, "via": "ida_echo"}, nil), nil
	})
	g := New(Options{
		NodeName:  "gw-compat",
		LocalPeer: mesh.Peer{Name: "gw-compat", ID: "gw-compat", Online: true},
		Dial: func(ctx context.Context, _ mesh.Peer, _ Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
			one, two := mcp.NewInMemoryTransports()
			if _, err := s.server.Connect(ctx, one, nil); err != nil {
				return nil, err
			}
			return mcpmux.Connect(ctx, two, opts)
		},
	})
	t.Cleanup(g.Close)
	srv := httptest.NewServer(g.HTTP(func(*http.Request) (Principal, error) { return Principal{Local: true}, nil }))
	t.Cleanup(srv.Close)

	// Cold MCP session (without prior tools/list) accepting legacy dot/slash calls.
	c := connect(t, srv.URL+"/mcp")
	if out := call(t, c, "devices.list", map[string]any{}); out.IsError {
		t.Fatalf("legacy devices.list failed: %v", object(t, out))
	}
	if out := call(t, c, "local/sys.info", map[string]any{}); out.IsError {
		t.Fatalf("legacy local/sys.info failed: %v", object(t, out))
	}
	if out := call(t, c, "local/ida.echo", map[string]any{}); out.IsError || object(t, out)["via"] != "ida_echo" {
		t.Fatalf("legacy local/ida.echo failed: %v", out)
	}
	if out := call(t, c, "tools.call", map[string]any{"device": "local", "tool": "ida.echo", "arguments": map[string]any{}}); out.IsError || object(t, out)["via"] != "ida_echo" {
		t.Fatalf("legacy tools.call failed: %v", out)
	}
	if out := call(t, c, "tools_call", map[string]any{"tool": "local/sys.info", "arguments": map[string]any{}}); out.IsError {
		t.Fatalf("tools_call with legacy local/sys.info failed: %v", object(t, out))
	}
	if out := call(t, c, "tools.search", map[string]any{"device": "local", "pattern": "ida.echo"}); out.IsError || len(object(t, out)["tools"].([]any)) != 1 {
		t.Fatalf("legacy tools.search failed: %v", out)
	}
}
