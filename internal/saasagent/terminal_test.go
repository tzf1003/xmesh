package saasagent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestTerminalLocalApproval(t *testing.T) {
	o := settingsFixture(t)
	o.State = filepath.Join(o.State, "platform")
	if err := privdir.Ensure(o.State); err != nil {
		t.Fatal(err)
	}
	o.Binding.Server, o.Binding.FP, o.Binding.TenantID = "https://example.test", "pinned", "t-123456789abc"
	path := filepath.Join(o.State, "consent.json")
	grant := LocalConsent{Server: o.Binding.Server, Pin: o.Binding.FP, Tenant: o.Binding.TenantID, Device: o.Binding.DeviceID, Workspace: o.Workspace}
	if err := WritePrivate(path, grant); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		var actual LocalConsent
		if err := readConfig(path, &actual); err != nil || actual != grant {
			t.Fatal("local receipt does not match the approved change", err)
		}
	}
	prior := grant
	approve := func(mode string, ok bool) error {
		t.Helper()
		return ApproveLocalSettings(o, prior, "", mode, func(prompt string) bool {
			if mode == "on" && !strings.Contains(prompt, TerminalNotice) {
				t.Fatal("missing shell privilege notice")
			}
			return ok
		})
	}
	if approve("on", false) == nil || approve("invalid", true) == nil {
		t.Fatal("terminal enabled without explicit approval")
	}
	check()
	if err := approve("on", true); err != nil {
		t.Fatal(err)
	}
	grant.Terminal = true
	check()
	if approve("on", true) == nil {
		t.Fatal("approval accepted a stale receipt")
	}
	prior = grant
	if err := approve("off", true); err != nil {
		t.Fatal(err)
	}
	grant.Terminal = false
	check()
	grant.ReadOnly = true
	if err := WritePrivate(path, grant); err != nil {
		t.Fatal(err)
	}
	if err := ApproveLocalSettings(o, grant, "", "on", func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	grant.Terminal, grant.ReadOnly = true, false
	check()
	if !IsReadOnly(o.State, grant.Tenant) {
		t.Fatal("terminal consent changed workspace access")
	}
}

func TestTerminalRequiresConsoleTransportAndDeveloperAccess(t *testing.T) {
	o := settingsFixture(t)
	o.Terminal = true
	o.Binding.Peer.DeviceID = "platform"
	s := bootSettings(t, o)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	check := func(client string, private, want bool) {
		t.Helper()
		local, remote := mcp.NewInMemoryTransports()
		var err error
		if private {
			err = s.acceptPrivate(ctx, saaswire.Claims{Caller: "platform", Client: client}, local)
		} else {
			err = s.accept(ctx, identity.Principal{Node: "platform", Tags: []string{"tag:ingress"}, OAuthClient: client}, local)
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := mcpmux.Connect(ctx, remote, mcpmux.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		tools, err := b.Tools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, tool := range tools {
			have[tool.Name] = true
		}
		if !have["fs_read"] || have["exec_run"] || have["pty_transfer"] || have["pty_list"] {
			t.Fatal(have)
		}
		for _, name := range []string{"pty_open", "pty_write", "pty_read", "pty_resize", "pty_close"} {
			if have[name] != want {
				t.Fatalf("unexpected %s for private=%v, want %v", name, private, want)
			}
		}
	}
	check(saaswire.WorkspaceClient, false, false)
	if status := s.statusSettings(false); status["terminal_approved"] != true || status["terminal_allowed"] != false {
		t.Fatal("terminal must wait for developer mode")
	}
	dev := s.settings
	dev.Access = "developer"
	if _, code := s.applyConfig(dev); code != "" {
		t.Fatal(code)
	}
	check("ordinary-client", false, false)
	check(saaswire.WorkspaceClient, true, false)
	check(saaswire.WorkspaceClient, false, true)
	if s.statusSettings(false)["terminal_allowed"] != true {
		t.Fatal("local status should reflect the grant")
	}
	c := s.settings
	c.Access = "readonly"
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	check(saaswire.WorkspaceClient, false, false)
	if s.statusSettings(false)["terminal_allowed"] != false {
		t.Fatal("read-only policy should suppress terminal access")
	}
}
