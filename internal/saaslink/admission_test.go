package saaslink

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestSingleUseAdmission(t *testing.T) {
	issuer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	claims := saaswire.Claims{Tenant: "test", Caller: "local", Target: "remote", Alias: "workstation", Client: "approved", Purpose: "call", Scopes: []string{"devices:read", "fs:read:*"}}
	ticket, err := saaswire.Issue(issuer, claims, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	net := Network{Binding: hostwire.Binding{TenantID: claims.Tenant, DeviceID: claims.Target, Peer: issuer.Document("issuer")}}
	target := net.Target(t.Context(), nil)
	defer target.Close()
	if target.valid(ticket, "other") {
		t.Fatal("accepted another device")
	}
	data, _ := json.Marshal(saaswire.Offer{Ticket: ticket})
	cmd := saaswire.Command{Action: "link.prepare", ID: ticket.Claims.Session, Input: data}
	if _, code := target.Command(cmd); code != "" {
		t.Fatal(code)
	}
	if _, code := target.Command(cmd); code == "" {
		t.Fatal("prepared same ticket twice")
	}
	target.mu.Lock()
	lease := target.pending[cmd.ID]
	target.mu.Unlock()
	target.Cancel(cmd.ID)
	if lease.ctx.Err() == nil {
		t.Fatal("active lease survived cancellation")
	}
	cmd.Action = "link.relay"
	cmd.Input, _ = json.Marshal(ticket)
	if _, code := target.Command(cmd); code == "" {
		t.Fatal("canceled admission reused for relay")
	}
}

func TestBoundToolFrame(t *testing.T) {
	c := saaswire.Claims{Alias: "workstation", Purpose: "call", Session: "0123456789abcdef0123456789abcdef", Scopes: []string{"devices:read", "fs:read:*"}}
	call := func(tool, trace string) []byte {
		b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "tools/call", "id": 1, "params": map[string]any{"name": tool, "_meta": map[string]string{"xmesh/trace_id": trace}, "arguments": map[string]string{"path": "file.txt"}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	valid := call("fs_read", c.Session)
	used := false
	if allow(c, call("fs_write", c.Session), &used) || allow(c, call("fs_read", "1123456789abcdef0123456789abcdef"), &used) || used {
		t.Fatal("accepted invalid scope or trace")
	}
	if !allow(c, valid, &used) || !used || allow(c, valid, &used) {
		t.Fatal("expected exactly one call")
	}
	c.Purpose = "catalog"
	used = false
	if allow(c, valid, &used) {
		t.Fatal("catalog may not execute tools")
	}
}
