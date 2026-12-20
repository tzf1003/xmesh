package saasci

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

type launchStatus int

func (s launchStatus) Error() string { return "simulated launch control status" }
func (s launchStatus) ExitCode() int { return int(s) }

// Exercise the same plist validation, backup and compensation callbacks as
// oldService. Both launch control and local process inspection stay in memory.
func TestAdoptionServiceControl(t *testing.T) {
	if os.Getuid() <= 0 {
		t.Skip("requires non-root user")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "Library", "Application Support", "xmesh", "device", "ci", "team-project", "1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agentRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	file := migratedPlist(dir)
	const label = "app.xmesh.legacy-ci.1"
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>WorkingDirectory</key><string>%s</string><key>ProgramArguments</key><array><string>%s/run.sh</string></array></dict></plist>`, label, dir, dir)
	if err := os.WriteFile(file, []byte(plist), 0600); err != nil {
		t.Fatal(err)
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	target := domain + "/" + label
	for _, mode := range []string{"rollback", "worker", "probe-error", "already-loaded", "foreign", "disable-error", "bootstrap-error", "still-absent"} {
		t.Run(mode, func(t *testing.T) {
			loaded := true
			var mutations []string
			recovering := false
			ctl := func(ctx context.Context, args ...string) ([]byte, error) {
				if ctx.Err() != nil {
					t.Fatal("expired control context")
				}
				if args[0] == "bootstrap" {
					if !slices.Equal(args, []string{"bootstrap", domain, file}) {
						t.Fatal("bootstrap target")
					}
				} else if len(args) != 2 || args[1] != target {
					t.Fatal("service target")
				}
				if args[0] == "print" {
					if recovering && mode == "probe-error" {
						return nil, launchStatus(1)
					}
					if recovering && mode == "foreign" {
						return []byte("path = other\n"), nil
					}
					if !loaded {
						return nil, launchStatus(113)
					}
					return []byte("  path = " + file + "\n"), nil
				}
				mutations = append(mutations, args[0])
				switch args[0] {
				case "bootout":
					loaded = false
				case "disable":
					if mode == "disable-error" {
						return nil, launchStatus(5)
					}
				case "enable":
				case "bootstrap":
					if loaded {
						t.Fatal("duplicate bootstrap")
					}
					loaded = mode != "still-absent"
					if mode == "bootstrap-error" {
						return nil, launchStatus(5)
					}
				default:
					t.Fatal("unexpected service action")
				}
				return nil, nil
			}
			probe := func(_ context.Context, path string, worker bool) (bool, error) {
				if path != dir {
					t.Fatal("process scope")
				}
				return mode == "worker" && worker, nil
			}
			backup := t.TempDir()
			h, err := serviceWithControl(t.Context(), external{bindingView: bindingView{ID: "fixture"}, dir: dir}, backup, ctl, probe)
			if err != nil || !regular(filepath.Join(backup, "fixture.launch.json"), 128<<10) {
				t.Fatal("service backup")
			}
			err = h.stop(t.Context())
			if mode == "worker" {
				if !errors.Is(err, ErrBusy) || len(mutations) != 0 {
					t.Fatal("bootout while busy")
				}
				return
			}
			if err != nil {
				t.Fatal("stop")
			}
			if err = h.disable(t.Context()); (err != nil) != (mode == "disable-error") {
				t.Fatal("disable result")
			}
			recovering = true
			if mode == "already-loaded" {
				loaded = true
			}
			err = h.restore()
			want := []string{"bootout", "disable"}
			switch mode {
			case "probe-error", "foreign":
				if err == nil {
					t.Fatal("unsafe service state accepted")
				}
			case "already-loaded":
				want = append(want, "enable")
			case "disable-error":
				want = append(want, "bootstrap")
			default:
				want = append(want, "enable", "bootstrap")
			}
			failed := mode == "probe-error" || mode == "foreign" || mode == "still-absent"
			if !slices.Equal(want, mutations) || (err != nil) != failed || !failed && !loaded {
				t.Fatalf("restore sequence %v", mutations)
			}
		})
	}
}
