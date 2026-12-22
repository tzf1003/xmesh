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
		{"approve", "--terminal", "yes"}, {"connect", "--device-files", "yes"}, {"approve", "--device-files", "invalid"},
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
	if err := run(t.Context(), []string{"approve", "--server", "https://example.test", "--unlock-readonly"}, bytes.NewBufferString("yes\n"), &output); err != nil || !bytes.Contains(output.Bytes(), []byte("设备配置")) {
		t.Fatal(err)
	}
}

func TestConsoleBindingDefaultsAndOptOut(t *testing.T) {
	device := consent{Server: "https://test.invalid", Tenant: "tenant", Pin: "pin", Device: "device", Workspace: t.TempDir()}
	fresh, same := bindingConsent(consent{}, device)
	if same || !fresh.Terminal || !fresh.DeviceFiles {
		t.Fatal("new pairing did not include the console")
	}
	var desc bytes.Buffer
	describeGrant(&desc, fresh)
	if !bytes.Contains(desc.Bytes(), []byte(saasagent.FilesNotice)) || !bytes.Contains(desc.Bytes(), []byte(saasagent.TerminalNotice)) {
		t.Fatal("missing pairing notice")
	}
	legacy, same := bindingConsent(device, device)
	if !same || legacy.Terminal || legacy.DeviceFiles {
		t.Fatal("changed a previous binding on resume")
	}
	for _, tc := range []struct {
		terminal, files         string
		wantTerminal, wantFiles bool
	}{
		{"off", "", false, true}, {"", "off", true, false}, {"off", "off", false, false}, {"", "", true, true},
	} {
		next := fresh
		if err := next.SetConsole(tc.terminal, tc.files); err != nil {
			t.Fatal(err)
		}
		resumed, same := bindingConsent(next, device)
		if !same || resumed.Terminal != tc.wantTerminal || resumed.DeviceFiles != tc.wantFiles {
			t.Fatal("lost local selections")
		}
	}
	next := device
	if next.SetConsole("on", "invalid") == nil || next != device {
		t.Fatal("partial invalid choice")
	}
}
