//go:build !windows

package saasdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestClassicSelectionByServiceSource(t *testing.T) {
	inspect := func(_ context.Context, name string) (Classic, error) {
		if name == "xmesh-computer-host" {
			return Classic{}, errNotNode
		}
		return Classic{Name: name, Source: "/state/" + name}, nil
	}
	names := []string{"xmesh-computer-host", "app.xmesh.legacy-ci.1", "xmesh-one", "xmesh-two", "com.xmesh.saas.connector.test"}
	if _, err := selectClassic(t.Context(), names, "", inspect); err == nil || !strings.Contains(err.Error(), "--source") || !strings.Contains(err.Error(), "/state/xmesh-two") {
		t.Fatal(err)
	}
	chosen, err := selectClassic(t.Context(), names, "/state/xmesh-one", inspect)
	if err != nil || chosen.Name != "xmesh-one" {
		t.Fatal(chosen, err)
	}
	if _, err := selectClassic(t.Context(), names[:2], "", inspect); !errors.Is(err, errNotNode) {
		t.Fatal(err)
	}
	args := []string{"/Applications/xmesh.app/Contents/Resources/bin/xmesh", "serve", "--service", "--config", "/test/node/xmesh.yaml", "--state-dir", "/test/node"}
	for _, bad := range [][]string{
		append(slices.Clone(args), "--config", "/test/foreign/xmesh.yaml"),
		append(slices.Clone(args), "--state-dir", "/test/other"),
		append(slices.Clone(args[:6]), "/test/elsewhere"),
		append(slices.Clone(args[:3]), "--config", "/test/node/../other/xmesh.yaml"),
		{"xmesh", "serve", "--service", "--config", "/test/node/xmesh.yaml"},
		{"/path/xmesh", "computer", "host", "--state-dir", "/test/node"},
	} {
		if _, err := classicSource(bad, "darwin"); err == nil {
			t.Fatal("unexpected service accepted", bad)
		}
	}
}

type absentJob struct{}

func (absentJob) ExitCode() int { return 113 }
func (absentJob) Error() string { return "not registered" }

func TestWaitForLoginJobRemoval(t *testing.T) {
	s := service{platform: "darwin", directory: t.TempDir(), user: "42", name: "com.xmesh.saas.connector.test"}
	calls := 0
	s.run = func(ctx context.Context, program, input string, args ...string) (string, error) {
		calls++
		if calls == 1 {
			return "state = terminating", nil
		}
		return "", absentJob{}
	}
	if err := s.waitVacant(t.Context()); err != nil || calls != 2 {
		t.Fatal("expected manager to finish unloading", err, calls)
	}
	if err := os.WriteFile(s.path(), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.waitVacant(t.Context()); !errors.Is(err, errOther) {
		t.Fatal("replacement service accepted", err)
	}
}

func TestClassicUserServiceOwnershipAndRollback(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			cfg := "/home/test/sample node"
			s := service{platform: platform, directory: t.TempDir(), user: "42", name: "xmesh-lab", tool: "service"}
			var calls []string
			enabled, running, loaded := true, true, true
			foreign := false
			darwinState := ""
			s.run = func(ctx context.Context, program, input string, args ...string) (string, error) {
				if program == "/usr/bin/plutil" {
					return input, nil
				}
				path := s.path()
				if foreign {
					path += ".elsewhere"
				}
				if args[0] == "print" {
					if !loaded {
						return "", absentJob{}
					}
					state := "running"
					if !running {
						state = "not running"
					}
					if darwinState != "" {
						state = darwinState
					}
					return fmt.Sprintf("path = %s\nprogram = /test app/xmesh\nstate = %s", path, state), nil
				}
				if args[0] == "print-disabled" {
					state := "enabled"
					if !enabled {
						state = "disabled"
					}
					return "disabled services = {\n \"xmesh-lab\" => " + state + "\n}", nil
				}
				if args[0] == "--user" && args[1] == "show" {
					active, unit := "active", "enabled"
					if !running {
						active = "inactive"
					}
					if !enabled {
						unit = "disabled"
					}
					return fmt.Sprintf("FragmentPath=%s\nNeedDaemonReload=no\nActiveState=%s\nUnitFileState=%s\nDropInPaths=", path, active, unit), nil
				}
				line := strings.Join(args, " ")
				calls = append(calls, line)
				switch line {
				case "--user disable xmesh-lab.service", "disable gui/42/xmesh-lab":
					enabled = false
				case "--user enable xmesh-lab.service", "enable gui/42/xmesh-lab":
					enabled = true
				case "bootout gui/42/xmesh-lab":
					loaded = false
					running = false
				case "bootstrap gui/42 " + s.path():
					loaded = true
				case "--user start xmesh-lab.service", "kickstart gui/42/xmesh-lab":
					running = true
				case "--user stop xmesh-lab.service":
					running = false
				default:
					t.Fatal("unexpected command", line)
				}
				return "", nil
			}
			def, _ := json.Marshal(map[string]any{"Label": s.name, "ProgramArguments": []string{"/test app/xmesh", "serve", "--service", "--config", cfg + "/xmesh.yaml", "--state-dir", cfg}})
			if platform == "linux" {
				def = []byte(`[Service]
ExecStart=/test\x20app/xmesh "serve" "--service" "--config" "/home/test/sample node/xmesh.yaml" "--state-dir" "/home/test/sample node"
[Install]
WantedBy=default.target
`)
			}
			if err := os.WriteFile(s.path(), def, 0600); err != nil {
				t.Fatal(err)
			}
			original, err := s.classicInfo(t.Context())
			if err != nil || original.Source != cfg || !original.Running || !original.Enabled {
				t.Fatal(err, original)
			}
			if platform == "darwin" {
				// During bootout, launchd can still list the job while it handles SIGTERM.
				darwinState = "SIGTERMed"
				if _, err := s.classicInfo(t.Context()); !errors.Is(err, errTransition) {
					t.Fatal("expected to wait for launchd to finish bootout", err)
				}
				darwinState = "unrecognized"
				if _, err := s.classicInfo(t.Context()); !errors.Is(err, errClassicState) {
					t.Fatal("unknown service state", err)
				}
				darwinState = ""
			}
			foreign = true
			if _, err = s.classicInfo(t.Context()); !errors.Is(err, errClassicChanged) {
				t.Fatal("foreign registration", err)
			}
			foreign = false
			off := original
			off.Running, off.Enabled, off.Loaded = false, false, false
			for _, next := range []Classic{off, original} {
				curr, err := s.classicInfo(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err = s.changeClassic(t.Context(), curr, next); err != nil {
					t.Fatal(err)
				}
				got, err := s.classicInfo(t.Context())
				if err != nil || got != next {
					t.Fatal(got, next, err)
				}
			}
			if len(calls) < 4 || !strings.Contains(calls[0], "disable") || !strings.Contains(calls[1], "stop") && !strings.Contains(calls[1], "bootout") {
				t.Fatal(calls)
			}
			if err := os.WriteFile(s.path(), append(def, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			changed, err := s.classicInfo(t.Context())
			if err != nil || original.sameRegistration(changed) {
				t.Fatal("definition mismatch not detected", err)
			}
		})
	}
}

func TestClassicSystemdParsing(t *testing.T) {
	for _, text := range []string{
		"ExecStart=/bin/xmesh unquoted",
		"ExecStart=/bin/xmesh \"serve\" $ARGS",
		"ExecStart=/bin/xmesh \"serve\"\nExecStart=/bin/other \"serve\"",
		"ExecStart=/bin/xmesh \"serve\" \"%h/xmesh.yaml\"",
	} {
		if _, err := systemdArgs([]byte(text)); err == nil {
			t.Fatal(text)
		}
	}
}
