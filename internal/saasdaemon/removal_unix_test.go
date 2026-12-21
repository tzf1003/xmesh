//go:build !windows

package saasdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassicRemovalProgramOwnership(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	bin := filepath.Join(home, ".local", "bin")
	prefix := filepath.Join(home, ".local", "share", "xmesh", "bin")
	for _, dir := range []string{bin, prefix} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(prefix, "xmesh")
	link := filepath.Join(bin, "xmesh")
	if err := os.WriteFile(exe, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	c := Classic{Name: "xmesh-demo", Source: filepath.Join(home, "demo"), Executable: exe}
	s := service{name: c.Name, platform: "linux", directory: t.TempDir()}
	belongs := func(path string) bool { return path == exe }
	if r := c.planPrograms(t.Context(), s, classicBuild); len(r.Programs) != 0 {
		t.Fatal("foreign program selected")
	}
	for _, path := range []string{link, exe} {
		c.Executable = path
		r := c.planPrograms(t.Context(), s, belongs)
		if len(r.Programs) != 1 || r.Programs[0].Path != exe || r.Link != exe {
			t.Fatal("standalone installation", r)
		}
	}
	if err := os.Link(exe, exe+".second"); err != nil {
		t.Fatal(err)
	}
	if len(c.planPrograms(t.Context(), s, belongs).Programs) != 0 {
		t.Fatal("hardlinked program selected")
	}
	if err := os.Remove(exe + ".second"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/usr/bin/xmesh", filepath.Join(home, "Applications", "xmesh.app", "Contents", "Resources", "bin", "xmesh"), filepath.Join(home, "unverified", "xmesh"), filepath.Join(bin, "xmesh-saas")} {
		if c.standalone(path) {
			t.Fatal("shared location", path)
		}
	}
	for _, service := range []string{
		"ExecStart=" + link + " computer host",
		"ExecStart=" + exe + " \"serve\"",
		"ExecStart=/bin/sh -c '" + exe + " serve'",
		"ExecStart=xmesh serve",
		"ExecStart=/usr/bin/env xmesh computer host",
		"ExecStart=%h/.local/bin/xmesh computer host",
		"ExecStart=/usr/bin/node /opt/web.js\nEnvironment=XMESH_BIN=" + link,
	} {
		if err := os.WriteFile(filepath.Join(s.directory, "another.service"), []byte(service), 0600); err != nil {
			t.Fatal(err)
		}
		if r := c.planPrograms(t.Context(), s, belongs); len(r.Programs) > 0 || r.Link != "" {
			t.Fatal("shared service", service, r)
		}
	}
	if err := os.WriteFile(filepath.Join(s.directory, "another.service"), []byte("ExecStart=:\""+link+"-saas\" connector run"), 0600); err != nil {
		t.Fatal(err)
	}
	if s.sharedClassic(t.Context(), []string{link}) {
		t.Fatal("SaaS client matched classic prefix")
	}
	dropIn := filepath.Join(s.directory, "another.service.d")
	if err := os.Mkdir(dropIn, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropIn, "kernel.conf"), []byte("Environment=XMESH_BIN="+exe), 0600); err != nil {
		t.Fatal(err)
	}
	if !s.sharedClassic(t.Context(), []string{exe}) {
		t.Fatal("shared through a systemd drop-in")
	}
	s.platform = "darwin"
	s.run = func(ctx context.Context, _ string, input string, _ ...string) (string, error) { return input, nil }
	raw, _ := json.Marshal(map[string]any{"ProgramArguments": []string{link, "computer", "host"}})
	if err := os.WriteFile(filepath.Join(s.directory, "helper.plist"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if r := c.planPrograms(t.Context(), s, belongs); len(r.Programs) != 0 {
		t.Fatal("desktop helper shared the same executable")
	}
	for _, def := range []any{
		map[string]any{"ProgramArguments": []string{"/bin/sh", "-c", "exec " + link + " computer host"}},
		map[string]any{"Program": "/usr/bin/node", "EnvironmentVariables": map[string]string{"XMESH_BIN": exe}},
	} {
		raw, _ := json.Marshal(def)
		if err := os.WriteFile(filepath.Join(s.directory, "helper.plist"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if !s.sharedClassic(t.Context(), []string{exe}) {
			t.Fatal("LaunchAgent references a shared client")
		}
	}
}

func TestClassicDiscoveryWithLinuxWebPanel(t *testing.T) {
	s := service{platform: "linux", name: "xmesh-webui", directory: t.TempDir()}
	const panel = "# Written by `xmesh-webui install`; run it again to change these settings.\n" +
		"[Unit]\nDescription=xmesh web management panel\n[Service]\n" +
		"ExecStart=/usr/bin/node /home/demo/.local/share/xmesh/webui/xmesh-webui.js --listen 127.0.0.1:8765 --data-dir /home/demo/.config/xmesh-webui --key-file /home/demo/.config/xmesh-webui/key\n" +
		"Environment=XMESH_BIN=/home/demo/.local/share/xmesh/bin/xmesh\n"
	if err := os.WriteFile(s.path(), []byte(panel), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.classicInfo(t.Context()); !errors.Is(err, errNotNode) {
		t.Fatal("panel blocked discovery", err)
	}
	s.name = "xmesh-example"
	if !s.sharedClassic(t.Context(), []string{"/home/demo/.local/share/xmesh/bin/xmesh"}) {
		t.Fatal("panel uses the classic kernel")
	}
}

func TestClassicUninstallDefinitionAndConflict(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			s := service{name: "xmesh-demo", platform: platform, directory: t.TempDir(), user: "501"}
			raw, _ := json.Marshal(map[string]any{"Label": s.name, "ProgramArguments": []string{"/home/demo/bin/xmesh", "serve", "--service", "--config", "/home/demo/xmesh.yaml", "--state-dir", "/home/demo"}})
			if platform == "linux" {
				raw = []byte("ExecStart=/home/demo/bin/xmesh \"serve\" \"--service\" \"--config\" \"/home/demo/xmesh.yaml\" \"--state-dir\" \"/home/demo\"\n")
			}
			reloads := 0
			s.run = func(_ context.Context, program, input string, args ...string) (string, error) {
				if program == "/usr/bin/plutil" {
					return input, nil
				}
				switch strings.Join(args, " ") {
				case "print gui/501/xmesh-demo":
					return "", absentJob{}
				case "print-disabled gui/501":
					return "disabled services = {\n \"xmesh-demo\" => disabled\n}", nil
				case "--user daemon-reload":
					reloads++
					return "", nil
				}
				if len(args) > 2 && args[1] == "show" {
					if _, err := os.Stat(s.path()); os.IsNotExist(err) {
						return "LoadState=not-found\nActiveState=inactive", errors.New("not found")
					}
					return fmt.Sprintf("FragmentPath=%s\nNeedDaemonReload=no\nActiveState=inactive\nUnitFileState=disabled\nDropInPaths=", s.path()), nil
				}
				t.Fatalf("unexpected action %v", args)
				return "", nil
			}
			if err := os.WriteFile(s.path(), raw, 0600); err != nil {
				t.Fatal(err)
			}
			c, err := s.classicInfo(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			saved, mode, err := s.classicDefinition(t.Context(), c)
			if err != nil || string(saved) != string(raw) {
				t.Fatal("backup", err)
			}
			if err := s.unregisterClassic(t.Context(), c, c.Digest); err != nil {
				t.Fatal("remove", err)
			}
			if ok, err := s.registeredClassic(t.Context(), c); err != nil || ok {
				t.Fatal("still installed", err)
			}
			if err := os.WriteFile(s.path(), []byte("replacement"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := s.restoreDefinition(t.Context(), c, saved, mode); err == nil {
				t.Fatal("replaced a new registration")
			}
			if b, _ := os.ReadFile(s.path()); string(b) != "replacement" {
				t.Fatal("conflict not preserved")
			}
			if err := os.Remove(s.path()); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := s.restoreDefinition(t.Context(), c, saved, mode); err != nil {
					t.Fatal("restore", err)
				}
			}
			if now, err := s.classicInfo(t.Context()); err != nil || now != c {
				t.Fatal("restored registration", err)
			}
			if platform == "linux" && reloads < 2 {
				t.Fatal("missing daemon reload")
			}
		})
	}
}

func TestClassicBackupAndWithdrawProtectReplacement(t *testing.T) {
	dir, err := backupDir(filepath.Join(t.TempDir(), "node"), true)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("original")
	sum := digestOf(raw)
	if err := storeBackup(dir, sum, raw); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sum), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fromBackup(dir, sum); err == nil {
		t.Fatal("tampered backup accepted")
	}
	if err := storeBackup(dir, sum, raw); err == nil {
		t.Fatal("tampered backup replaced")
	}
	if _, err := fromBackup(dir, "../another"); err == nil {
		t.Fatal("invalid backup path")
	}
	p := filepath.Join(t.TempDir(), "xmesh")
	if err := os.WriteFile(p, raw, 0700); err != nil {
		t.Fatal(err)
	}
	if err := withdraw(p, func(path string) bool {
		if path == p {
			return os.WriteFile(p, []byte("changed"), 0700) == nil
		}
		return false
	}); !errors.Is(err, errClassicChanged) {
		t.Fatal("expected concurrent change", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "changed" {
		t.Fatal("concurrent replacement lost")
	}
}
