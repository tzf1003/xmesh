package saasci

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMigratedRunnerInventory(t *testing.T) {
	if os.Getuid() <= 0 {
		t.Skip("launch agents require a login account")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", "")
	if err := os.MkdirAll(agentRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for n := 1; n <= 5; n++ {
		slot := fmt.Sprint(n)
		dir := filepath.Join(home, "Library", "Application Support", "xmesh", "device", "ci", "team-project", slot)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, ".runner"), fmt.Sprintf(`{"agentId":%d,"agentName":"runner-%d","gitHubUrl":"https://github.com/team/project","workFolder":"_work"}`, n, n))
		label := "app.xmesh.legacy-ci." + slot
		path := filepath.Join(agentRoot(), label+".plist")
		plist := func(wd, program, extra string) string {
			return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>WorkingDirectory</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string>%s</array></dict></plist>`, label, wd, program, extra)
		}
		for _, bad := range []string{plist(dir, "/bin/sh", ""), plist(home, filepath.Join(home, "run.sh"), ""), plist(dir, filepath.Join(dir, "run.sh"), "<string>extra</string>"), plist(dir+"0", filepath.Join(dir+"0", "run.sh"), "")} {
			write(path, bad)
			if _, ok := readAgent(t.Context(), path); ok {
				t.Fatal("unexpected migration service")
			}
		}
		write(path, plist(dir, filepath.Join(dir, "run.sh"), ""))
	}
	f := fleet{ctx: t.Context(), roots: discoveryRoots(), dir: t.TempDir()}
	found := f.discover()
	if len(found) != 5 {
		t.Fatalf("found %d migration slots", len(found))
	}
	for _, e := range found {
		if !e.service || !e.Autostart || e.Managed || e.Adopted {
			t.Fatal("invalid ownership of external runner")
		}
	}
}
