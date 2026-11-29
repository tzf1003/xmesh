package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/computer"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

var mcpToolNameRegexp = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func Test_AgentExposedToolNamesValidAndLengthBounded(t *testing.T) {
	backendSrv := mcp.NewServer(&mcp.Implementation{Name: "backend-stub", Version: "1"}, nil)
	for _, name := range []string{
		"echo",
		"ns.tool/v2:action",
		"extremely_long_upstream_tool_name_exceeding_48_chars_one",
		"extremely_long_upstream_tool_name_exceeding_48_chars_two",
	} {
		toolName := name
		backendSrv.AddTool(&mcp.Tool{Name: toolName, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return Result(map[string]any{"called": toolName, "args": r.Params.Arguments != nil}, nil), nil
		})
	}
	httpSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return backendSrv }, nil))
	t.Cleanup(httpSrv.Close)

	file, store := configuration(t)
	raw, _ := os.ReadFile(file)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	agentCfg := doc["agent"].(map[string]any)
	agentCfg["computer"] = map[string]any{"enabled": true}
	agentCfg["delegate"] = map[string]any{"enabled": true}
	agentCfg["backends"] = map[string]any{
		"ida": map[string]any{
			"transport": "http",
			"url":       httpSrv.URL,
			"policy":    "shared",
		},
		"long-backend-name-for-mcp-tool-length-check": map[string]any{
			"transport": "http",
			"url":       httpSrv.URL,
			"policy":    "shared",
		},
	}
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(file, out, 0600); err != nil {
		t.Fatal(err)
	}

	p := &capsDesktop{caps: []string{"screenshot", "pointer", "keyboard", "text", "refs"}}
	a, err := New(store, WithComputerProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	// Ensure computer capabilities including refs are reported before tools/list.
	if _, err := a.Computer.Info(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Populate the delegate runners/tools cleanly as well.
	_ = computer.MappedTools()

	srv := httptest.NewServer(a.HTTP(Local))
	t.Cleanup(srv.Close)
	client := connect(t, srv.URL+"/mcp")

	var listed []string
	waitUntil(t, func() bool {
		listed = listedToolNames(t, client)
		return slices.Contains(listed, "computer_snapshot") &&
			slices.Contains(listed, "delegate_list") &&
			slices.Contains(listed, "ida_echo")
	})

	seen := map[string]bool{}
	for _, name := range listed {
		if seen[name] {
			t.Fatalf("duplicate tool name in tools/list: %s", name)
		}
		seen[name] = true
		if !mcpToolNameRegexp.MatchString(name) || !mcpmux.ValidMCPToolName(name) {
			t.Fatalf("exposed tool name %q does not match ^[a-zA-Z0-9_-]{1,64}$", name)
		}
		if strings.Contains(name, ".") || strings.Contains(name, "/") {
			t.Fatalf("exposed tool name %q contains forbidden separator", name)
		}
		if len(name) > mcpmux.MaxExposedToolNameLen {
			t.Fatalf("exposed tool name %q exceeds %d chars (len=%d)", name, mcpmux.MaxExposedToolNameLen, len(name))
		}
		if len("mcp_xmesh_"+name) > 64 {
			t.Fatalf("mcp_xmesh_%s exceeds 64 chars (len=%d)", name, len("mcp_xmesh_"+name))
		}
	}

	// Verify none of the legacy dot names leak into tools/list.
	for _, legacy := range []string{"sys.info", "fs.read", "exec.run", "pty.list", "backend.acquire", "computer.info", "delegate.list", "ida.echo"} {
		if seen[legacy] {
			t.Fatalf("legacy dot name %q leaked into tools/list", legacy)
		}
	}
}

func Test_AgentLegacyDotToolNameCompatibility(t *testing.T) {
	backendSrv := mcp.NewServer(&mcp.Implementation{Name: "ida-stub", Version: "1"}, nil)
	backendSrv.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(r.Params.Arguments, &args)
		return Result(map[string]any{"echo": args["msg"]}, nil), nil
	})
	httpSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return backendSrv }, nil))
	t.Cleanup(httpSrv.Close)

	file, store := configuration(t)
	raw, _ := os.ReadFile(file)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	agentCfg := doc["agent"].(map[string]any)
	root := agentCfg["default_cwd"].(string)
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("compat-ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	agentCfg["computer"] = map[string]any{"enabled": true}
	agentCfg["delegate"] = map[string]any{"enabled": true}
	agentCfg["backends"] = map[string]any{
		"ida": map[string]any{
			"transport": "http",
			"url":       httpSrv.URL,
			"policy":    "shared",
		},
	}
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(file, out, 0600); err != nil {
		t.Fatal(err)
	}

	a, err := New(store, WithComputerProvider(&desktopFixture{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	srv := httptest.NewServer(a.HTTP(Local))
	t.Cleanup(srv.Close)
	client := connect(t, srv.URL+"/mcp")
	waitUntil(t, func() bool { return slices.Contains(listedToolNames(t, client), "ida_echo") })

	if res := tool(t, client, "sys.info", map[string]any{}); res.IsError {
		t.Fatalf("legacy sys.info failed: %v", object(t, res))
	}
	if res := tool(t, client, "fs.read", map[string]any{"path": "hello.txt"}); res.IsError || !strings.Contains(object(t, res)["content"].(string), "compat-ok") {
		t.Fatalf("legacy fs.read failed: %v", res)
	}
	if res := tool(t, client, "pty.list", map[string]any{}); res.IsError {
		t.Fatalf("legacy pty.list failed: %v", object(t, res))
	}
	if res := tool(t, client, "computer.info", map[string]any{}); res.IsError {
		t.Fatalf("legacy computer.info failed: %v", object(t, res))
	}
	if res := tool(t, client, "delegate.list", map[string]any{}); res.IsError {
		t.Fatalf("legacy delegate.list failed: %v", object(t, res))
	}
	if res := tool(t, client, "ida.echo", map[string]any{"msg": "hi"}); res.IsError || object(t, res)["echo"] != "hi" {
		t.Fatalf("legacy ida.echo failed: %v", res)
	}
}
