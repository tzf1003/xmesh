package gateway

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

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
		v.setBackends("win", []*mcp.Tool{longTool, shortTool, plain})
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
	v.setBackends("win", nil)
	if v.allowed("win", longTool.Name, "") {
		t.Fatal("backend resolved after the catalogue was cleared")
	}
	// A local principal is not scope-limited.
	if !(&view{p: Principal{Local: true}}).allowed("win", "ghost_tool", "") {
		t.Fatal("local principal must stay unrestricted")
	}
}
