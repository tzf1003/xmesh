package saasagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestPiDeviceSession(t *testing.T) {
	for _, mode := range []string{"ask", "full"} {
		t.Run(mode, func(t *testing.T) { checkPiDeviceSession(t, mode) })
	}
}

func checkPiDeviceSession(t *testing.T, mode string) {
	o := settingsFixture(t)
	o.Terminal = true
	o.Binding.Peer.DeviceID = "platform"
	s := bootSettings(t, o)
	open := func(grants ...string) *saaspi.DeviceTools {
		t.Helper()
		d, closeSession, err := s.piSession(t.Context(), strings.Repeat("a", 32), saaswire.PiSend{DeviceMode: mode, Tools: grants})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeSession() })
		return d
	}
	have := func(d *saaspi.DeviceTools, name string) bool {
		return slices.ContainsFunc(d.Specs, func(spec saaspi.ToolSpec) bool { return spec.Name == name })
	}
	all := saaswire.Config{Access: "developer"}.PiTools(true)
	ro := open(all...)
	if !have(ro, "sys_info") || !have(ro, "fs_read") || have(ro, "fs_write") || have(ro, "exec_run") {
		t.Fatal("wrong read grants")
	}
	if result, failed := ro.Call(t.Context(), "sys_info", json.RawMessage(`{}`)); failed || result.(map[string]any)["os"] != runtime.GOOS {
		t.Fatalf("system query failed, error=%t, result type %T", failed, result)
	}
	if _, failed := ro.Call(t.Context(), "fs_read", asJSON(t, map[string]string{"path": filepath.Join(o.State, "runtime.json")})); !failed {
		t.Fatal("state readable")
	}
	config := s.settings
	config.Access = "developer"
	config.DisabledTools = []string{"fs.grep"}
	if _, code := s.applyConfig(config); code != "" {
		t.Fatal(code)
	}
	if _, failed := ro.Call(t.Context(), "sys_info", json.RawMessage(`{}`)); !failed {
		t.Fatal("old session remained active")
	}
	if d := open("fs_read"); have(d, "fs_write") || have(d, "exec_run") || !have(d, "fs_read") {
		t.Fatal("platform grant not applied")
	}
	d := open(all...)
	if !have(d, "exec_run") || !have(d, "fs_write") || have(d, "fs_grep") {
		t.Fatal("wrong developer grants")
	}
	if result, failed := d.Call(t.Context(), "fs_write", json.RawMessage(`{"path":"receipt","content":"verified"}`)); failed {
		t.Fatalf("write failed: %v", result)
	}
	if data, err := os.ReadFile(filepath.Join(o.Workspace, "receipt")); err != nil || string(data) != "verified" {
		t.Fatal("workspace write", err)
	}
	argv := `{"cmd":"pwd"}`
	if runtime.GOOS == "windows" {
		argv = `{"cmd":"cmd.exe","args":["/d","/c","cd"]}`
	}
	if result, failed := d.Call(t.Context(), "exec_run", json.RawMessage(argv)); failed || !strings.Contains(result.(map[string]any)["stdout"].(string), o.Workspace) {
		t.Fatalf("workspace command failed: %v", result)
	}
	config = s.settings
	config.Access = "readonly"
	if _, code := s.applyConfig(config); code != "" {
		t.Fatal(code)
	}
	if _, failed := d.Call(t.Context(), "exec_run", json.RawMessage(argv)); !failed {
		t.Fatal("stale command grant")
	}
}

func asJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPiDevicePaths(t *testing.T) {
	o := settingsFixture(t)
	o.DeviceFiles = true
	o.Binding.Peer.DeviceID = "platform"
	s := bootSettings(t, o)
	external := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(external, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"read", "ask", "full"} {
		d, closeSession, err := s.piSession(t.Context(), strings.Repeat("b", 32), saaswire.PiSend{DeviceMode: mode, Tools: []string{"fs_read"}})
		if err != nil {
			t.Fatal(err)
		}
		result, failed := d.Call(t.Context(), "fs_read", asJSON(t, map[string]string{"path": external}))
		if failed != (mode == "read") || d.DeviceFiles != (mode != "read") {
			t.Fatalf("mode=%s failed=%v result=%v", mode, failed, result)
		}
		if _, failed := d.Call(t.Context(), "fs_read", asJSON(t, map[string]string{"path": filepath.Join(o.State, "runtime.json")})); !failed {
			t.Fatal("state readable")
		}
		closeSession()
	}
}
