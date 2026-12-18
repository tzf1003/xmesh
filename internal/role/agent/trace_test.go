package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

func TestIngressTraceID(t *testing.T) {
	_, source := configuration(t)
	cfg := *source.Get()
	cfg.Agent.Authz = map[string]config.Grant{"tag:*": {Tools: []string{"sys_info"}}}
	dir := t.TempDir()
	log, err := audit.New(dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	a, err := New(config.Static(&cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.SetAudit(log)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	bridge := func(p Principal) *mcpmux.Bridge {
		t.Helper()
		transport, err := a.Transport(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		b, err := mcpmux.Connect(ctx, transport, mcpmux.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ingress := bridge(Principal{Node: "edge", OAuthClient: "client", Tags: []string{"tag:device", "tag:ingress"}})
	defer ingress.Close()
	peer := bridge(Principal{Node: "local", Tags: []string{"tag:peer", "tag:ingress-other"}})
	defer peer.Close()
	const id = "0123456789abcdef0123456789abcdef"
	const deniedID = "11112222333344445555666677778888"
	if out, err := ingress.Call(mcpmux.WithTraceID(ctx, id), "sys_info", map[string]any{}, mcpmux.Progress{}); err != nil || out.IsError {
		t.Fatalf("ingress call failed: %v", err)
	}
	if out, err := ingress.Call(mcpmux.WithTraceID(ctx, deniedID), "fs_read", map[string]any{"path": "PRIVATE_PATH"}, mcpmux.Progress{}); err != nil || !out.IsError || object(t, out)["error"] != "unauthorized" {
		t.Fatalf("expected local policy denial: %v", err)
	}
	// Send untrusted wire values directly, bypassing the outbound filter.
	cases := []struct {
		b    *mcpmux.Bridge
		meta mcp.Meta
	}{
		{ingress, nil},
		{ingress, mcp.Meta{"xmesh/trace_id": strings.ToUpper(id)}},
		{ingress, mcp.Meta{"xmesh/trace_id": id + "PRIVATE_EXTRA"}},
		{ingress, mcp.Meta{"xmesh/trace_id": []any{id}}},
		{ingress, mcp.Meta{"xmesh/trace_id": 123}},
		{ingress, mcp.Meta{"trace_id": id}},
		{peer, mcp.Meta{"xmesh/trace_id": id, "tags": []string{"tag:ingress"}, "authorization": "PRIVATE_TOKEN"}},
	}
	for i, tc := range cases {
		out, err := tc.b.Session.CallTool(ctx, &mcp.CallToolParams{Name: "sys_info", Arguments: map[string]any{}, Meta: tc.meta})
		if err != nil || out.IsError {
			t.Fatalf("call %d changed behavior: %v", i, err)
		}
	}
	// A session's authenticated tags can change between requests.
	for callerID, budget := range a.Callers.Budgets() {
		if budget == "oauth:client" {
			current, _ := a.Callers.Get(callerID)
			current.Tags = []string{"tag:peer"}
			if err := a.Callers.Add(current); err != nil {
				t.Fatal(err)
			}
		}
	}
	if out, err := ingress.Call(mcpmux.WithTraceID(ctx, id), "sys_info", map[string]any{}, mcpmux.Progress{}); err != nil || out.IsError {
		t.Fatalf("call after tag change failed: %v", err)
	}
	rows := auditRecords(t, dir)
	calls := 0
	for _, row := range rows {
		trace, traced := row["trace_id"]
		if row["layer"] != "agent" {
			if traced || row["event"] == "audit_dropped" {
				t.Error("unexpected trace or dropped audit on a background event")
			}
			continue
		}
		switch calls {
		case 0:
			if trace != id || row["event"] != "tool_call" {
				t.Error("missing trace on successful call")
			}
		case 1:
			if trace != deniedID || row["event"] != "authz_deny" {
				t.Error("missing trace on authorization denial")
			}
		default:
			if traced || row["event"] != "tool_call" {
				t.Errorf("unexpected trace or audit event on call %d", calls)
			}
		}
		calls++
	}
	if calls != 3+len(cases) {
		t.Fatalf("got %d calls, want %d", calls, 3+len(cases))
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "PRIVATE_") || strings.Contains(string(raw), "xmesh/trace_id") {
		t.Fatal("raw metadata or argument value reached the audit log")
	}
}
