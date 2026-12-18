package hosted

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
)

// Keep the source tool, grant generation and authenticated route together.
// Selectors supplied by the MCP client can only index this filtered snapshot.
type target struct {
	device  deviceView
	peer    downstream
	tool    *mcp.Tool
	backend string
}

func allowed(scopes []string, device, tool, backend string) bool {
	// A backend may export a tool with a built-in prefix. It always needs the
	// scope of the actual backend recorded by the local Agent.
	if backend != "" {
		return oauth.Allows(scopes, device, "external", backend)
	}
	return oauth.Allows(scopes, device, tool, "")
}

func (v *view) addSelectors() {
	if v.tenant.surface == "full" {
		return
	}
	text := map[string]string{"type": "string"}
	if oauth.Allows(v.token.Scopes, "", "tools_search", "") {
		v.server.AddTool(&mcp.Tool{Name: "tools_search", Description: "Search authorized tools by optional device alias and name substring. Returns their input schemas.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"device": text, "pattern": text}, "additionalProperties": false}}, v.search)
	}
	v.server.AddTool(&mcp.Tool{Name: "tools_call", Description: "Call a tool returned by tools_search on an explicit device alias.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"device": text, "tool": text, "arguments": map[string]string{"type": "object"}}, "required": []string{"device", "tool"}, "additionalProperties": false}}, v.selectTool(""))
}

func badTarget() (*mcp.CallToolResult, error) {
	return result(map[string]string{"error": "invalid_or_unavailable_target"}, true), nil
}

func (v *view) search(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var q struct{ Device, Pattern string }
	if len(req.Params.Arguments) > 0 && json.Unmarshal(req.Params.Arguments, &q) != nil {
		return badTarget()
	}
	pattern := strings.ToLower(q.Pattern)
	v.mu.Lock()
	list := []map[string]any{}
	for _, r := range v.catalog {
		if q.Device != "" && r.device.Name != q.Device || pattern != "*" && !strings.Contains(strings.ToLower(r.tool.Name), pattern) {
			continue
		}
		if !v.tenant.reg.active(v.tenant.id, r.device.ID) || r.peer.session.Closed() {
			continue
		}
		list = append(list, map[string]any{"device": r.device.Name, "tool": r.tool.Name, "description": r.tool.Description, "inputSchema": r.tool.InputSchema})
	}
	v.mu.Unlock()
	return result(map[string]any{"tools": list}, false), nil
}

// A unified selector consumes only the routing field. tools_call keeps its
// arguments nested so tools that declare their own device field also work.
func (v *view) selectTool(unified string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Device, Tool string
			Arguments    json.RawMessage
		}
		if unified == "" {
			if json.Unmarshal(req.Params.Arguments, &in) != nil || in.Tool == "" {
				return badTarget()
			}
		} else {
			var args map[string]json.RawMessage
			if json.Unmarshal(req.Params.Arguments, &args) != nil || json.Unmarshal(args["device"], &in.Device) != nil {
				return badTarget()
			}
			delete(args, "device")
			in.Arguments, _ = json.Marshal(args)
			in.Tool = unified
		}
		v.mu.Lock()
		var chosen *target
		for i := range v.catalog {
			r := &v.catalog[i]
			if r.device.Name == in.Device && r.tool.Name == in.Tool {
				chosen = r
				break
			}
		}
		v.mu.Unlock()
		if chosen == nil {
			return badTarget()
		}
		copyReq, params := *req, *req.Params
		params.Name, params.Arguments = in.Tool, in.Arguments
		copyReq.Params = &params
		return v.forward(chosen.device, chosen.peer, chosen.tool.Name, chosen.backend)(ctx, &copyReq)
	}
}

// Only merge identical schemas. Other variants remain discoverable via
// tools_search so one device's schema never describes a different tool.
func (v *view) publish(catalog []target) {
	next := map[string][32]byte{}
	v.catalog = catalog
	unified := v.tenant.surface == "unified"
	conflicts := map[string]bool{}
	if unified {
		schemas := map[string]string{}
		for _, r := range catalog {
			raw, _ := json.Marshal(r.tool.InputSchema)
			if prev, exists := schemas[r.tool.Name]; exists && prev != string(raw) {
				conflicts[r.tool.Name] = true
			}
			schemas[r.tool.Name] = string(raw)
		}
	}
	for _, r := range catalog {
		if v.tenant.surface == "compact" {
			break
		}
		name := mcpmux.FormatExposedName(r.device.Name, mcpmux.DeviceSeparator, r.tool.Name, mcpmux.MaxExposedToolNameLen)
		tool := mcpmux.Rename(r.tool, name)
		handler := v.forward(r.device, r.peer, r.tool.Name, r.backend)
		route := fmt.Sprintf("%s:%d:%p", r.device.ID, r.device.Generation, r.peer.bridge)
		if unified {
			name = r.tool.Name
			if conflicts[name] || !mcpmux.ValidMCPToolName(name) || slices.Contains([]string{"devices_list", "tools_call", "tools_search"}, name) {
				continue
			}
			raw, _ := json.Marshal(r.tool.InputSchema)
			var schema map[string]any
			if json.Unmarshal(raw, &schema) != nil || schema["type"] != "object" {
				continue
			}
			props, _ := schema["properties"].(map[string]any)
			if _, used := props["device"]; used {
				continue
			}
			if props == nil {
				props = map[string]any{}
			}
			props["device"] = map[string]string{"type": "string", "description": "Device alias from devices_list"}
			required, _ := schema["required"].([]any)
			schema["properties"], schema["required"] = props, append(required, "device")
			tool.Name, tool.InputSchema = name, schema
			handler = v.selectTool(name)
			route = "unified"
		}
		if _, dup := next[name]; dup {
			continue
		}
		raw, _ := json.Marshal(tool)
		stamp := sha256.Sum256(append(raw, route...))
		if v.exposed[name] == stamp || registerTool(v.server, tool, handler) {
			next[name] = stamp
		}
	}
	var remove []string
	for name := range v.exposed {
		if _, ok := next[name]; !ok {
			remove = append(remove, name)
		}
	}
	if len(remove) > 0 {
		v.server.RemoveTools(remove...)
	}
	v.exposed = next
}

// The SDK panics when it encounters an invalid schema in AddTool. Device
// catalogs are external input. Reject a malformed entry at this boundary.
func registerTool(s *mcp.Server, t *mcp.Tool, h mcp.ToolHandler) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	s.AddTool(t, h)
	return true
}
