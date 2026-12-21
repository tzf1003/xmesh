package saasci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The test executable doubles as an isolated listener. The only children
// this test may interrupt live inside the test's own temporary home.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "fixture-orphan" {
		wd, err := os.Getwd()
		if err != nil || wd != os.Getenv("XMESH_TEST_ONLY_RUNNER_DIR") ||
			wd != filepath.Join(os.Getenv("HOME"), "Library", "Application Support", "xmesh", "local", "ci", "team-project", "4") ||
			!regular(filepath.Join(wd, "fixture-owner"), 64) {
			os.Exit(2)
		}
		wrapper := exec.Command(filepath.Join(wd, "run.sh"))
		if wrapper.Start() != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == "run" && filepath.Base(os.Args[0]) == "Runner.Listener" {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt)
		if os.WriteFile("fixture-ready", []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
			os.Exit(2)
		}
		fmt.Println("Listening for Jobs")
		select {
		case <-c:
			if os.WriteFile("fixture-interrupted", []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
				os.Exit(3)
			}
		case <-time.After(45 * time.Second):
			os.Exit(4)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func awaitFixture(t *testing.T, dir string, except int) int {
	t.Helper()
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(dir, "fixture-ready"))
		pid, e := strconv.Atoi(string(b))
		if err == nil && e == nil && pid > 1 && pid != except {
			return pid
		}
	}
	t.Fatal("fixture not ready")
	return 0
}

func newStandalone(t *testing.T, withPlist bool) (external, int) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("per-user migration")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "Library", "Application Support", "xmesh", "local", "ci", "team-project", "4")
	bin := filepath.Join(dir, "bin.2.3.4")
	if os.MkdirAll(bin, 0700) != nil || os.Symlink(filepath.Base(bin), filepath.Join(dir, "bin")) != nil || os.MkdirAll(agentRoot(), 0700) != nil {
		t.Fatal("runner tree")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(bin, "Runner.Listener"), image, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		if err := os.WriteFile(name, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, ".runner"), `{"agentId":51,"agentName":"handoff","gitHubUrl":"https://github.com/team/build","workFolder":"_work"}`)
	for script, program := range map[string]string{"run.sh": "run-helper.sh", "run-helper.sh": "bin/Runner.Listener"} {
		write(filepath.Join(dir, script), fmt.Sprintf("#!/bin/bash\n\"$PWD/%s\" run\nexit $?\n", program))
	}
	if withPlist {
		write(migratedPlist(dir), fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>app.xmesh.legacy-ci.4</string><key>WorkingDirectory</key><string>%s</string><key>ProgramArguments</key><array><string>%s/run.sh</string></array></dict></plist>`, dir, dir))
	}
	old := exec.Command(self, "fixture-orphan")
	old.Dir = dir
	write(filepath.Join(dir, "fixture-owner"), "test")
	old.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0", "XMESH_TEST_ONLY_RUNNER_DIR="+dir)
	if err := old.Run(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Never signal any process outside the unique test fixture.
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		s, _ := slotSnapshot(ctx, dir)
		for _, pid := range s.listeners {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Signal(os.Interrupt)
			}
		}
		for ctx.Err() == nil {
			if active, err := macRunnerActive(ctx, dir, false); err == nil && !active {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Error("fixture still running")
	})
	pid := awaitFixture(t, dir, 0)
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", "")
	if !slices.Contains(discoveryRoots(), filepath.Dir(filepath.Dir(dir))) {
		t.Fatal("missing classic device CI root")
	}
	ext, ok := inspect(dir)
	if !ok || ext.service != withPlist {
		t.Fatal("fixture registration")
	}
	return ext, pid
}

func TestStandaloneHandoffDarwin(t *testing.T) {
	for _, mode := range []string{"staged", "plain", "provider-busy", "late-worker", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			ext, old := newStandalone(t, mode != "plain")
			var reads atomic.Int32
			var launched atomic.Bool
			m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/repos/team/build/actions/runners/51" {
					t.Error("unexpected provider operation")
					w.WriteHeader(400)
					return
				}
				n := reads.Add(1)
				state := "online"
				if n > 2 && !launched.Load() {
					state = "offline"
				}
				fmt.Fprintf(w, `{"id":51,"name":"handoff","status":%q,"busy":%t}`, state, mode == "provider-busy" && n == 2)
			})
			f := m.fleet
			f.roots = []string{ext.dir}
			var disabled bool
			ctl := func(_ context.Context, args ...string) ([]byte, error) {
				switch args[0] {
				case "print":
					return nil, launchStatus(113)
				case "print-disabled":
					return []byte("disabled services = {\n}"), nil
				case "disable":
					disabled = true
				case "enable":
					disabled = false
				default:
					t.Fatal("unexpected launchd mutation")
				}
				return nil, nil
			}
			f.service = func(ctx context.Context, e external, dir string) (handoff, error) {
				return serviceWithControl(ctx, e, dir, ctl, runnerProcess)
			}
			f.running = func(c context.Context, d string, worker bool) (bool, error) {
				if worker && mode == "late-worker" && reads.Load() == 2 {
					return true, nil
				}
				return runnerProcess(c, d, worker)
			}
			f.start = func(ctx context.Context, in request, dir string, emit func(string)) (*listener, error) {
				if mode == "rollback" {
					return nil, ErrUnavailable
				}
				p, err := startListener(ctx, in, dir, emit)
				launched.Store(err == nil)
				return p, err
			}
			input := request{ID: ext.ID, Mode: "host", Source: sample("github").Source}
			switch mode {
			case "provider-busy", "late-worker":
				manage(t, m, "takeover", input, "ci_busy")
				if !absent(filepath.Join(ext.dir, "fixture-interrupted")) || launched.Load() || disabled {
					t.Fatal("interrupted a busy slot")
				}
				return
			case "rollback":
				manage(t, m, "takeover", input, "ci_unavailable")
				if disabled || len(f.items) != 0 {
					t.Fatal("incomplete rollback")
				}
				if owner, err := inspectStandalone(t.Context(), ext.dir); err != nil || owner.listener.pid == old || owner.listener.parent != os.Getpid() {
					t.Fatal("restored owner must be eligible for retry", err)
				}
			default:
				view := manage(t, m, "takeover", input, "")
				if len(view.Runners) != 1 || !view.Runners[0].Adopted || view.Runners[0].Status != "online" || disabled != (mode == "staged") {
					t.Fatal("failed to publish ready owner")
				}
				manage(t, m, "takeover", input, "")
			}
			pid := awaitFixture(t, ext.dir, old)
			b, _ := os.ReadFile(filepath.Join(ext.dir, "fixture-interrupted"))
			s, err := slotSnapshot(t.Context(), ext.dir)
			if string(b) != strconv.Itoa(old) || err != nil || len(s.listeners) != 1 || s.listeners[0] != pid {
				t.Fatal("lost or duplicate listener")
			}
			if cur, ok := inspect(ext.dir); !ok || cur.ID != ext.ID {
				t.Fatal("changed registration")
			}
			t.Logf("case=%s single_listener=true registration_preserved=true launch_disabled=%t", mode, disabled)
		})
	}
}
func TestManagedRunnerGracefulExit(t *testing.T) {
	ext, _ := newStandalone(t, false)
	owner, err := inspectStandalone(t.Context(), ext.dir)
	if err != nil || owner.interrupt(t.Context(), ext.dir) != nil || owner.waitExit(ext.dir) != nil {
		t.Fatal("fixture owner")
	}
	in := sample("github")
	in.Mode = "host"
	p, err := startListener(t.Context(), in, ext.dir, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	pid := awaitFixture(t, ext.dir, owner.listener.pid)
	p.stop()
	b, err := os.ReadFile(filepath.Join(ext.dir, "fixture-interrupted"))
	if err != nil || string(b) != strconv.Itoa(pid) {
		t.Fatal("managed listener did not receive graceful interrupt")
	}
}

func TestStandaloneDifferentMigrationSlot(t *testing.T) {
	ext, _ := newStandalone(t, false)
	path := migratedPlist(ext.dir)
	other := filepath.Join(filepath.Dir(filepath.Dir(ext.dir)), "other-project", "4")
	if os.MkdirAll(other, 0700) != nil {
		t.Fatal("second slot")
	}
	write := func(dir string) {
		content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>app.xmesh.legacy-ci.4</string><key>WorkingDirectory</key><string>%s</string><key>ProgramArguments</key><array><string>%s/run.sh</string></array></dict></plist>`, dir, dir)
		if os.WriteFile(path, []byte(content), 0600) != nil {
			t.Fatal("plist")
		}
	}
	write(other)
	h, err := serviceWithControl(t.Context(), ext, t.TempDir(), func(context.Context, ...string) ([]byte, error) {
		t.Fatal("foreign launchd entry accessed")
		return nil, ErrUnavailable
	}, runnerProcess)
	if err != nil || h.state != "standalone" || h.disable != nil {
		t.Fatal("incorrect foreign slot", err)
	}
	write(ext.dir)
	if !errors.Is(h.stop(t.Context()), errRunnerUnverified) || !absent(filepath.Join(ext.dir, "fixture-interrupted")) {
		t.Fatal("late migration target must veto handoff")
	}
}

func TestStandaloneLaunchOwner(t *testing.T) {
	o := localOwner{listener: localProcess{pid: 51}, helper: localProcess{pid: 52}, wrapper: localProcess{pid: 53}}
	const header = "PID\tStatus\tLabel\n"
	for _, pid := range []string{"51", "52", "53"} {
		if !errors.Is(checkLaunchList([]byte(header+pid+"\t0\tother.job\n"), o), errRunnerUnverified) {
			t.Fatal("owner under launchd")
		}
	}
	for _, data := range []string{"", "unrecognized", header + "broken\n"} {
		if !errors.Is(checkLaunchList([]byte(data), o), errServiceUnavailable) {
			t.Fatal("invalid service inventory")
		}
	}
	if err := checkLaunchList([]byte(header+"151\t0\tother.job\n-\t0\tstopped\n"), o); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneIdentityFence(t *testing.T) {
	ext, old := newStandalone(t, false)
	o, err := inspectStandalone(t.Context(), ext.dir)
	if err != nil || o.listener.pid != old {
		t.Fatal("wrong owner", err)
	}
	stale := o
	stale.listener.start.Sec--
	if !errors.Is(stale.interrupt(t.Context(), ext.dir), errRunnerUnverified) {
		t.Fatal("stale PID accepted")
	}
	path := filepath.Join(ext.dir, "run-helper.sh")
	if os.Rename(path, path+".orig") != nil || os.WriteFile(path, []byte("#!/bin/bash\nexit 0\n"), 0700) != nil {
		t.Fatal("replace script")
	}
	if !errors.Is(o.interrupt(t.Context(), ext.dir), errRunnerUnverified) {
		t.Fatal("changed script accepted")
	}
	if !absent(filepath.Join(ext.dir, "fixture-interrupted")) {
		t.Fatal("unexpected interrupt")
	}
	if hasOpen([]byte("p1\x00\nftxt\x00i5\x00n/tmp/path\x00\n"), "txt", "/tmp/path", 6) || hasOpen([]byte("ftxt\x00i5\x00n/tmp/path-long\x00\n"), "txt", strings.TrimSuffix("/tmp/path-long", "-long"), 5) {
		t.Fatal("partial file match")
	}
}
