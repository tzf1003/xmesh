//go:build linux

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kardianos/service"
)

// A user service must be wanted by default.target: the per-user manager has no multi-user.target, so a
// unit linked there is enabled but never started at boot or login.
func TestUserServiceUnitWantedByDefaultTarget(t *testing.T) {
	if service.ChosenSystem().String() != "linux-systemd" {
		t.Skip("service library does not use systemd on this host")
	}
	home := t.TempDir()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	fake := "#!/bin/sh\necho \"$@\" >> \"$SYSTEMCTL_CALLS\"\n"
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "xmesh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SYSTEMCTL_CALLS", calls)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	c := &service.Config{Name: "xmesh-unit-test", DisplayName: "XmeSh", Description: "d", Executable: exe, Arguments: []string{"serve", "--service", "--config", "/etc/x.yaml"}, WorkingDirectory: bin, Option: service.KeyValue{"UserService": true}}
	useUserSystemdScript(c, "linux")
	s, err := service.New(&program{}, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "systemd", "user", "xmesh-unit-test.service"))
	if err != nil {
		t.Fatal(err)
	}
	unit := string(raw)
	// The library renders spaces in paths as \x20.
	escape := func(p string) string { return strings.ReplaceAll(p, " ", `\x20`) }
	if !strings.Contains(unit, "\n[Install]\nWantedBy=default.target\n") || strings.Contains(unit, "multi-user.target") {
		t.Fatalf("unit does not install into default.target:\n%s", unit)
	}
	if !strings.Contains(unit, `ExecStart=`+escape(exe)+` "serve" "--service" "--config" "/etc/x.yaml"`+"\n") || !strings.Contains(unit, "WorkingDirectory="+escape(bin)+"\n") {
		t.Fatalf("unit lost its command or working directory:\n%s", unit)
	}
	log, _ := os.ReadFile(calls)
	if !strings.Contains(string(log), "enable --user xmesh-unit-test.service") {
		t.Fatalf("unit was not enabled in the user manager: %q", log)
	}
}

func TestUseUserSystemdScriptOnlyOnLinux(t *testing.T) {
	c := &service.Config{}
	useUserSystemdScript(c, "darwin")
	if c.Option != nil {
		t.Fatalf("darwin config was changed: %v", c.Option)
	}
	useUserSystemdScript(c, "linux")
	if got, _ := c.Option["SystemdScript"].(string); got != userSystemdScript {
		t.Fatalf("linux config has no user unit template")
	}
}

func TestLingerHint(t *testing.T) {
	show := func(out string, err error) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(out), err }
	}
	var w bytes.Buffer
	printLingerHint(&w, "linux", show("no\n", nil))
	if !strings.Contains(w.String(), "loginctl enable-linger") {
		t.Fatalf("no hint when linger is off: %q", w.String())
	}
	for name, tc := range map[string]struct {
		goos string
		show func(string) ([]byte, error)
	}{
		"linger on":     {"linux", show("yes\n", nil)},
		"loginctl fail": {"linux", show("", errors.New("no loginctl"))},
		"not linux":     {"darwin", show("no\n", nil)},
	} {
		w.Reset()
		printLingerHint(&w, tc.goos, tc.show)
		if w.Len() != 0 {
			t.Fatalf("%s: unexpected hint %q", name, w.String())
		}
	}
}
