package gateway

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

var backendMetaInfo = map[string]any{"backend_meta": true}

func exposedBackendTool(backend, tool string) *mcp.Tool {
	name := mcpmux.FormatExposedName(backend, "_", tool, mcpmux.MaxExposedToolNameLen)
	return mcpmux.WithBackend(&mcp.Tool{Name: name}, backend)
}

func TestViewAllowedResolvesRealBackendNotTruncatedPrefix(t *testing.T) {
	const long = "very-long-backend-name-for-the-windows-device"
	longTool := exposedBackendTool(long, "decompile_function")
	truncated, _, _ := strings.Cut(longTool.Name, "_")
	if truncated == long {
		t.Fatal("test needs a truncated exposed name")
	}
	shortTool := exposedBackendTool(truncated, "echo")
	plain := exposedBackendTool("ida", "echo")
	build := func(scopes ...string) *view {
		v := &view{p: Principal{Scopes: scopes}}
		v.setBackends("win", []*mcp.Tool{longTool, shortTool, plain}, backendMetaInfo)
		return v
	}

	if !build("backend:win:"+long).allowed("win", longTool.Name, "") {
		t.Fatal("scope for the full backend name must allow its tool")
	}
	if build("backend:win:"+truncated).allowed("win", longTool.Name, "") {
		t.Fatal("scope for a backend named like the truncated prefix allowed the long backend")
	}
	if build("backend:win:"+long).allowed("win", shortTool.Name, "") {
		t.Fatal("scope for the long backend allowed the backend named like its truncated prefix")
	}
	if !build("backend:win:"+truncated).allowed("win", shortTool.Name, "") {
		t.Fatal("scope for the short backend must allow its own tool")
	}
	if !build("backend:win:ida").allowed("win", plain.Name, "") || build("backend:win:other").allowed("win", plain.Name, "") {
		t.Fatal("regular backend names must behave as before")
	}
	// Unknown to the catalogue (stale, never listed, other device): fail closed.
	if build("backend:*:*").allowed("win", "ghost_tool", "") || build("backend:*:*").allowed("mac", plain.Name, "") {
		t.Fatal("a backend tool with no recorded backend must be denied")
	}
	// Legacy dotted spelling and built-ins need no catalogue entry.
	if !build("backend:win:"+long).allowed("win", long+".decompile_function", "") || build("backend:win:ida").allowed("win", long+".decompile_function", "") {
		t.Fatal("legacy dotted names changed")
	}
	if !build("exec:win").allowed("win", "exec_run", "") || build("backend:*:*").allowed("win", "exec_run", "") {
		t.Fatal("built-in tools changed")
	}
	// Clearing the device's catalogue revokes resolution.
	v := build("backend:win:" + long)
	v.setBackends("win", nil, nil)
	if v.allowed("win", longTool.Name, "") {
		t.Fatal("backend resolved after the catalogue was cleared")
	}
	// A local principal is not scope-limited.
	if !(&view{p: Principal{Local: true}}).allowed("win", "ghost_tool", "") {
		t.Fatal("local principal must stay unrestricted")
	}
}

// An Agent that does not declare backend_meta passes a backend's own _meta through, so
// the value is attacker-controlled and must be ignored.
func TestViewIgnoresBackendMetaFromUndeclaredAgents(t *testing.T) {
	forged := &mcp.Tool{Name: "ida_echo", Meta: mcp.Meta{mcpmux.MetaBackendKey: "victim"}}
	for name, info := range map[string]map[string]any{"nil": nil, "empty": {}, "false": {"backend_meta": false}, "wrong type": {"backend_meta": "true"}} {
		v := &view{p: Principal{Scopes: []string{"backend:win:victim"}}}
		v.setBackends("win", []*mcp.Tool{forged}, info)
		if v.backendOf("win", "ida_echo") != "" || v.allowed("win", "ida_echo", "") {
			t.Errorf("%s: backend meta from an Agent that did not declare backend_meta was trusted", name)
		}
	}
	v := &view{p: Principal{Scopes: []string{"backend:win:victim"}}}
	v.setBackends("win", []*mcp.Tool{forged}, backendMetaInfo)
	if !v.allowed("win", "ida_echo", "") {
		t.Fatal("a declaring Agent's value must be used")
	}
}

func TestUnauthorizedBackendToolSaysToUpgradeAgent(t *testing.T) {
	v := &view{p: Principal{Scopes: []string{"backend:*:*"}}}
	if msg := v.unauthorized("win", "ida_echo", "win__ida_echo").Error(); !strings.Contains(msg, "升级") {
		t.Fatalf("unresolved backend tool error does not say to upgrade the Agent: %s", msg)
	}
	v.setBackends("win", []*mcp.Tool{exposedBackendTool("ida", "echo")}, backendMetaInfo)
	if msg := v.unauthorized("win", "ida_echo", "win__ida_echo").Error(); strings.Contains(msg, "升级") {
		t.Fatalf("a resolved backend tool is a plain scope refusal: %s", msg)
	}
	if msg := v.unauthorized("win", "exec_run", "win__exec_run").Error(); strings.Contains(msg, "升级") {
		t.Fatalf("a built-in tool is a plain scope refusal: %s", msg)
	}
}
