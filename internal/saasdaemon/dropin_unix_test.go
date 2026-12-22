//go:build !windows

package saasdaemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const continuePolicy = "[Service]\nOOMPolicy=continue\n"

func policyUnit(t *testing.T) (service, string) {
	t.Helper()
	root := t.TempDir()
	s := service{name: "xmesh-demo", platform: "linux", directory: filepath.Join(root, "systemd", "user")}
	dir := s.path() + ".d"
	if err := os.MkdirAll(dir, 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for p := dir; p != root; p = filepath.Dir(p) {
		if err := os.Chmod(p, 0775); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "20-oom.conf")
	if err := os.WriteFile(path, []byte(continuePolicy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0664); err != nil {
		t.Fatal(err)
	}
	raw := []byte("ExecStart=/home/demo/bin/xmesh \"serve\" \"--service\" \"--config\" \"/home/demo/xmesh.yaml\" \"--state-dir\" \"/home/demo\"\n")
	if err := os.WriteFile(s.path(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestClassicOOMPolicyRollback(t *testing.T) {
	s, path := policyUnit(t)
	stale := false
	s.run = func(_ context.Context, _, _ string, args ...string) (string, error) {
		if strings.Join(args, " ") == "--user daemon-reload" {
			return "", nil
		}
		if len(args) < 3 || args[1] != "show" {
			t.Fatalf("unexpected service operation %v", args)
		}
		reload := "no"
		if _, err := os.Stat(s.path()); os.IsNotExist(err) {
			if !stale {
				return "LoadState=not-found\nActiveState=inactive", errors.New("not found")
			}
			reload = "yes"
		}
		if !strings.Contains(args[2], "OOMPolicy") && !strings.Contains(args[2], "LoadState") {
			t.Fatal("missing effective policy")
		}
		return fmt.Sprintf("LoadState=loaded\nFragmentPath=%s\nNeedDaemonReload=%s\nActiveState=inactive\nUnitFileState=disabled\nDropInPaths=%s\nOOMPolicy=continue", s.path(), reload, path), nil
	}
	c, err := s.classicInfo(t.Context())
	if err != nil || len(c.DropInDigest) != 64 {
		t.Fatal("discover", err)
	}
	other := c
	other.DropInDigest = ""
	if c.sameRegistration(other) || other.sameRegistration(c) {
		t.Fatal("unrecorded policy accepted")
	}
	b, mode, err := s.classicDefinition(t.Context(), c)
	if err != nil || c.Digest != digestOf(b) {
		t.Fatal("backup", err)
	}
	if err := s.unregisterClassic(t.Context(), c, c.Digest); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != continuePolicy {
		t.Fatal("policy not preserved", err)
	}
	for _, stale = range []bool{true, false} {
		if present, err := s.registeredClassic(t.Context(), c); err != nil || present {
			t.Fatal("retired unit", err)
		}
	}
	for _, content := range []string{"# changed\n" + continuePolicy, continuePolicy + "ExecStartPre=/bin/true\n", ""} {
		if content == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.registeredClassic(t.Context(), c); !errors.Is(err, errClassicChanged) {
			t.Fatal("accepted changed policy", err)
		}
		if err := s.restoreDefinition(t.Context(), c, b, mode); err == nil {
			t.Fatal("restored with changed policy")
		}
		if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
			t.Fatal("unexpected service file")
		}
	}
	if err := os.WriteFile(path, []byte(continuePolicy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.restoreDefinition(t.Context(), c, b, mode); err != nil {
		t.Fatal(err)
	}
	if restored, err := s.classicInfo(t.Context()); err != nil || restored != c {
		t.Fatal("rollback", err)
	}
}

func TestClassicPolicyBoundaries(t *testing.T) {
	s, path := policyUnit(t)
	for _, test := range []struct{ file, policy string }{
		{"", "continue"}, {path + " /other.conf", "continue"}, {path, ""}, {path, "kill"}, {path + ".other", "continue"},
	} {
		if _, err := s.classicDropIn(map[string]string{"DropInPaths": test.file, "OOMPolicy": test.policy}); err == nil {
			t.Fatal("accepted effective mismatch", test)
		}
	}
	for _, raw := range []string{"", "OOMPolicy=continue", "[Unit]\nOOMPolicy=continue", continuePolicy + "OOMPolicy=continue",
		continuePolicy + "Environment=F=1", continuePolicy + "ExecStart=", continuePolicy + "[Install]",
		continuePolicy + "# comment\rExecStart=/bin/true", continuePolicy + "; comment\r[Unit]",
		"# \\\n" + continuePolicy, continuePolicy + "# a\x00", "[Service]\nOOMPolicy=stop"} {
		if onlyContinuePolicy([]byte(raw)) {
			t.Fatalf("accepted %q", raw)
		}
	}
	if !onlyContinuePolicy([]byte(" # comment\r\n\r\n[Service]\n ; note\nOOMPolicy=continue\n")) {
		t.Fatal("valid commented policy")
	}
	for _, test := range []struct {
		name string
		edit func(string) error
	}{
		{"writable", func(p string) error { return os.Chmod(p, 0666) }},
		{"unprotected", func(p string) error { return os.Chmod(filepath.Join(filepath.Dir(p), "../../.."), 0755) }},
		{"second", func(p string) error { return os.WriteFile(p+".conf", []byte(continuePolicy), 0600) }},
		{"hardlink", func(p string) error { return os.Link(p, p+".bak") }},
		{"link", func(p string) error {
			if err := os.Rename(p, p+".bak"); err != nil {
				return err
			}
			return os.Symlink(p+".bak", p)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, path := policyUnit(t)
			if err := test.edit(path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.classicDropIn(nil); err == nil {
				t.Fatal("unexpected policy")
			}
		})
	}
}
