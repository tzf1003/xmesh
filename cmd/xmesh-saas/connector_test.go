package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasagent"
)

func TestStatusRequiresRunningInstance(t *testing.T) {
	state := filepath.Join(t.TempDir(), "agent")
	if err := privdir.Ensure(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "runtime.json"), []byte(`{"online":true,"route":"relay"}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := consent{Server: "https://example.test", Tenant: "t-0123456789abcdef", Device: "desktop", Workspace: t.TempDir(), ReadOnly: true}
	if err := saasagent.WritePrivate(filepath.Join(state, "consent.json"), c); err != nil {
		t.Fatal(err)
	}
	if _, err := readConsent(state, c.Server); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if connectorCommand(t.Context(), state, "https://example.test", "status", &out) == nil || out.Len() != 0 {
		t.Fatal("stale status was advertised")
	}
	f, err := filelock.Acquire(t.Context(), state+".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := connectorCommand(t.Context(), state, "https://example.test", "status", &out); err == nil || out.Len() != 0 {
		t.Fatal("lock alone advertised readiness", err)
	}
}

func TestApproveRequiresExplicitLocalChange(t *testing.T) {
	for _, args := range [][]string{
		{"approve"}, {"approve", "--workspace", "relative"}, {"approve", "--readonly"}, {"connector", "approve"},
		{"approve", "--terminal", "yes"}, {"connect", "--terminal", "on", "--readonly"},
		{"connect", "--terminal", "auto"}, {"connector", "enable", "--terminal", "on"},
		{"switch", "--terminal", "on"}, {"rollback", "--terminal", "on"},
	} {
		var output bytes.Buffer
		if err := run(t.Context(), args, bytes.NewBufferString("yes\n"), &output); err == nil || output.Len() != 0 {
			t.Fatalf("invalid options accepted: %q", args)
		}
	}
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, home)
	}
	var output bytes.Buffer
	if err := run(t.Context(), []string{"approve", "--server", "https://example.test", "--unlock-readonly"}, bytes.NewBufferString("yes\n"), &output); err == nil || err.Error() != "未找到当前平台的本机授权" {
		t.Fatal(err)
	}
}
