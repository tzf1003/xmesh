//go:build saas_bridge_test && linux

package saasagent_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saaslink"
)

// TestBridgeConnector is the caller in a disposable, internal Docker network.
// The test driver pipes a new test account grant directly to the container.
// Two independent containers run the released server and target CLI.
func TestBridgeConnector(t *testing.T) {
	var in struct{ Invite, Token, Target, Marker, STUN string }
	if json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&in) != nil {
		t.Fatal("missing test input")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	defer cancel()
	link, e := hostwire.ParseLink(in.Invite)
	if e != nil {
		t.Fatal("invalid test binding")
	}
	state := t.TempDir()
	b, e := hostclient.Bind(ctx, state, link, "bridge-caller")
	if e != nil {
		t.Fatal(e)
	}
	l := testLogin{in.Token, rand.Text() + rand.Text()}
	done := make(chan error, 1)
	opts := saasagent.Options{State: state, Binding: b, Name: "bridge-caller", Version: "v0.1.0-saas.1", Workspace: t.TempDir(), ReadOnly: true, Output: io.Discard, Login: l, Route: hostwire.Route{Kind: "private-direct"}, STUN: in.STUN}
	go func() { done <- saasagent.Run(ctx, opts) }()
	defer func() { cancel(); <-done }()
	var ep struct {
		URL string `json:"url"`
	}
	wait(t, func() bool {
		raw, _ := os.ReadFile(filepath.Join(state, "connector.json"))
		_, e := os.Stat(filepath.Join(state, "runtime.json"))
		return e == nil && json.Unmarshal(raw, &ep) == nil
	})
	local := &http.Client{Transport: authorized{&http.Transport{}, l.local}, Timeout: 20 * time.Second}
	session, e := mcp.NewClient(&mcp.Implementation{Name: "bridge-acceptance", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: ep.URL, HTTPClient: local, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	for i := range 3 {
		result, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "tools_call", Arguments: map[string]any{"device": in.Target, "tool": "fs_read", "arguments": map[string]any{"path": "proof.txt"}}})
		if e != nil || result.IsError {
			t.Fatal("remote call", i, e)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		if !strings.Contains(string(raw), in.Marker) {
			t.Fatal("marker not found")
		}
		resp, e := local.Get(strings.TrimSuffix(ep.URL, "/mcp") + "/status")
		if e != nil {
			t.Fatal(e)
		}
		var m saaslink.Metrics
		e = json.NewDecoder(resp.Body).Decode(&m)
		resp.Body.Close()
		if e != nil || i == 0 && m.Path != "relay" || i > 0 && m.Path != "lan" && m.Path != "ipv6" {
			t.Fatalf("wrong path %s %s %v", m.Path, m.Reason, e)
		}
		summary, _ := json.Marshal(m)
		t.Log("BRIDGE", string(summary))
		time.Sleep(450 * time.Millisecond)
	}
}
