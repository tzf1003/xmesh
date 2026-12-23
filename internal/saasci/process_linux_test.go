package saasci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Run a copy of the test binary as a real listener or worker in a test slot.
func TestMain(m *testing.M) {
	exe, err := os.Executable()
	if err == nil && regular("fixture-slot", 32) {
		switch filepath.Base(exe) {
		case "Runner.Listener":
			if os.WriteFile("fixture-ready", []byte("ready"), 0600) != nil {
				os.Exit(2)
			}
			fmt.Println("Listening for Jobs")
		case "Runner.Worker":
			if regular("fixture-private", 32) {
				if unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil ||
					os.WriteFile("fixture-ready", []byte("ready"), 0600) != nil {
					os.Exit(2)
				}
			}
			if regular("fixture-rename", 32) {
				if os.WriteFile("/proc/self/comm", []byte("worker-thread"), 0) != nil {
					os.Exit(2)
				}
			}
		default:
			os.Exit(2)
		}
		time.Sleep(time.Minute)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func linuxTestSlot(t *testing.T, root string, id int) string {
	t.Helper()
	dir := filepath.Join(root, "ci", "team build", fmt.Sprint(id))
	writeClassicRegistration(t, dir, id)
	if err := os.WriteFile(filepath.Join(dir, "fixture-slot"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Runner.Listener", "Runner.Worker"} {
		if err := os.WriteFile(filepath.Join(bin, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func linuxTestPeer(t *testing.T, dir, bin, name string) (*exec.Cmd, func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), filepath.Join(dir, bin, name))
	cmd.Dir, cmd.Env = dir, []string{}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(stop)
	return cmd, stop
}

func linuxTestVersion(t *testing.T, dir string) {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	version := "bin.2.338.2"
	if err := os.Rename(bin, filepath.Join(dir, version)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(version, bin); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxRunnerTakeover(t *testing.T) {
	root := t.TempDir()
	first, second := linuxTestSlot(t, root, 1), linuxTestSlot(t, root, 2)
	linuxTestVersion(t, first)
	for _, entry := range []string{first, filepath.Join(first, "bin"), filepath.Join(first, "bin", "Runner.Listener"), filepath.Join(first, "bin", "Runner.Worker")} {
		if err := os.Chmod(entry, 0775); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(allowEnv, "")
	t.Setenv(tokenEnv, "")
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", filepath.Join(root, "ci"))
	state := t.TempDir()
	// Bound both transfers and the restart independently of the provider's
	// longer production session-release timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := filepath.Base(r.URL.Path)
		if r.Method != "GET" || (id != "1" && id != "2") || r.URL.Path != "/repos/team/build/actions/runners/"+id {
			t.Error("unexpected provider operation")
			w.WriteHeader(400)
			return
		}
		status := "offline"
		if regular(filepath.Join(root, "ci", "team build", id, "fixture-ready"), 32) {
			status = "online"
		}
		fmt.Fprintf(w, `{"id":%s,"name":"xmesh-node-build-%s","status":%q,"busy":false}`, id, id, status)
	}))
	m := testManager(t, ctx, state, server)
	adopt := func(dir string, want int) string {
		t.Helper()
		ext, ok := inspect(dir)
		if !ok {
			t.Fatal("missing registration")
		}
		if got := takeoverState(ctx, ext); got != "stopped" {
			t.Fatalf("slot %s before takeover = %q, want stopped", filepath.Base(dir), got)
		}
		candidates := manage(t, m, "discover", struct{}{}, "").External
		if !slices.ContainsFunc(candidates, func(b bindingView) bool {
			return b.ID == ext.ID && b.TakeoverState == "stopped"
		}) {
			t.Fatal("idle runner missing from batch discovery")
		}
		in := request{ID: ext.ID, Source: sample("github").Source, Mode: "host"}
		in.Source.Repo = "Team/Build"
		checkCandidate(t, m, ext.ID, in.Source, "")
		result := manage(t, m, "takeover", in, "")
		if len(result.Runners) != want {
			t.Fatal("wrong number of adopted slots")
		}
		for _, runner := range result.Runners {
			if !runner.Adopted || runner.Status != "online" {
				t.Fatal("listener not ready")
			}
			if runner.Target != ext.Repo || runner.Source.Repo != ext.Repo {
				t.Fatal("expected the registered repository spelling for both persisted fields")
			}
		}
		t.Logf("slot %s stopped, preflight passed, adopted online", filepath.Base(dir))
		return ext.ID
	}
	one := adopt(first, 1)
	_, finishJob := linuxTestPeer(t, first, "bin", "Runner.Worker")
	two := adopt(second, 2)
	finishJob()
	if err := m.PrepareRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = testManager(t, ctx, state, server)
	waitFor(t, func() bool {
		runners := manage(t, m, "list", struct{}{}, "").Runners
		for _, r := range runners {
			if r.Target != "team/build" || r.Source.Repo != r.Target || !r.Adopted {
				t.Fatal("restored registration lost source spelling")
			}
			if r.Status != "online" {
				return false
			}
		}
		return len(runners) == 2
	})
	t.Log("both slots restored online with the registered repository spelling")
	_, stop := linuxTestPeer(t, first, "bin", "Runner.Worker")
	manage(t, m, "pause", map[string]string{"id": one}, "ci_busy")
	if m.PrepareRestart(t.Context()) != ErrBusy {
		t.Fatal("restart allowed with a running worker")
	}
	manage(t, m, "pause", map[string]string{"id": two}, "")
	stop()
	manage(t, m, "pause", map[string]string{"id": one}, "")
}

func linuxExpect(t *testing.T, dir string, workerOnly, want bool) {
	t.Helper()
	active, err := runnerProcess(t.Context(), dir, workerOnly)
	if err != nil || active != want {
		t.Fatalf("slot %s workerOnly=%t: got (%t, %v), want %t", filepath.Base(dir), workerOnly, active, err, want)
	}
}

func linuxUncertain(t *testing.T, dir string, workerOnly bool) {
	t.Helper()
	if active, err := runnerProcess(t.Context(), dir, workerOnly); active || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ambiguous slot: got (%t, %v), want ErrUnavailable", active, err)
	}
}

func TestLinuxRunnerSlotIsolation(t *testing.T) {
	root := t.TempDir()
	first, other := linuxTestSlot(t, root, 1), linuxTestSlot(t, root, 10)
	linuxTestVersion(t, first)
	_, stopListener := linuxTestPeer(t, first, "bin", "Runner.Listener")
	linuxExpect(t, first, false, true)
	linuxExpect(t, first, true, false)
	linuxExpect(t, other, false, false)
	_, stopWorker := linuxTestPeer(t, first, "bin", "Runner.Worker")
	stopListener()
	linuxExpect(t, first, true, true)
	linuxExpect(t, first, false, true)
	linuxExpect(t, other, true, false)
	linuxExpect(t, other, false, false)
	// The worker survives an update to the next version.
	next := filepath.Join(first, "bin.2.339.0")
	if err := os.CopyFS(next, os.DirFS(filepath.Join(other, "bin"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(next, filepath.Join(first, "new")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(first, "new"), filepath.Join(first, "bin")); err != nil {
		t.Fatal(err)
	}
	linuxExpect(t, first, true, true)
	linuxExpect(t, other, false, false)
	stopWorker()
	linuxExpect(t, first, false, false)
	_, stopOld := linuxTestPeer(t, first, "bin.2.338.2", "Runner.Listener")
	linuxExpect(t, first, false, true)
	linuxExpect(t, first, true, false)
	linuxExpect(t, other, false, false)
	stopOld()
	linuxExpect(t, first, false, false)
}

func TestLinuxRunnerLateWorker(t *testing.T) {
	dir := linuxTestSlot(t, t.TempDir(), 1)
	ext, ok := inspect(dir)
	if !ok {
		t.Fatal("missing registration")
	}
	m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":1,"name":"xmesh-node-build-1","status":"offline","busy":false}`)
	})
	f := m.fleet
	f.roots = []string{dir}
	f.running = runnerProcess
	checkCandidate(t, m, ext.ID, sample("github").Source, "")
	var stop func()
	f.running = func(ctx context.Context, path string, workers bool) (bool, error) {
		if stop == nil && !workers && !absent(filepath.Join(path, ".xmesh-manager.lock")) {
			_, stop = linuxTestPeer(t, dir, "bin", "Runner.Worker")
		}
		return runnerProcess(ctx, path, workers)
	}
	f.start = func(context.Context, request, string, func(string)) (*listener, error) {
		t.Fatal("attempted launch over a worker")
		return nil, ErrUnavailable
	}
	in := request{ID: ext.ID, Source: sample("github").Source, Mode: "host"}
	manage(t, m, "takeover", in, "ci_busy")
	if stop == nil || len(f.items) != 0 {
		t.Fatal("expected a late worker and an unclaimed slot")
	}
	linuxExpect(t, dir, true, true)
	if got := takeoverState(t.Context(), ext); got != "busy" {
		t.Fatalf("late worker state = %q", got)
	}
	checkCandidate(t, m, ext.ID, in.Source, "ci_busy")
	stop()
	linuxExpect(t, dir, false, false)
	checkCandidate(t, m, ext.ID, in.Source, "")
	if err := os.Rename(filepath.Join(dir, "bin"), filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	manage(t, m, "takeover", in, "ci_runner_unverified")
	checkCandidate(t, m, ext.ID, in.Source, "ci_runner_unverified")
	if len(f.items) != 0 {
		t.Fatal("missing bin was claimed")
	}
}

func TestLinuxRunnerUnreadableImage(t *testing.T) {
	dir := linuxTestSlot(t, t.TempDir(), 1)
	if err := os.WriteFile(filepath.Join(dir, "fixture-private"), []byte("yes"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd, stop := linuxTestPeer(t, dir, "bin", "Runner.Worker")
	waitFor(t, func() bool { return regular(filepath.Join(dir, "fixture-ready"), 32) })
	if _, err := os.Readlink("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/exe"); errors.Is(err, os.ErrPermission) {
		linuxUncertain(t, dir, false)
		linuxUncertain(t, dir, true)
	} else if err == nil {
		// A privileged test process may still see the executable.
		linuxExpect(t, dir, true, true)
	} else {
		t.Fatal(err)
	}
	stop()
	linuxExpect(t, dir, false, false)
}

func TestLinuxRunnerProcExit(t *testing.T) {
	dir := linuxTestSlot(t, t.TempDir(), 1)
	if err := os.WriteFile(filepath.Join(dir, "fixture-rename"), []byte("yes"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd, stop := linuxTestPeer(t, dir, "bin", "Runner.Worker")
	proc := "/proc/" + strconv.Itoa(cmd.Process.Pid)
	waitFor(t, func() bool {
		data, err := os.ReadFile(proc + "/comm")
		return err == nil && strings.TrimSpace(string(data)) == "worker-thread"
	})
	linuxExpect(t, dir, true, true)
	stop()
	cmd, reap := linuxTestPeer(t, dir, "bin", "Runner.Listener")
	proc = "/proc/" + strconv.Itoa(cmd.Process.Pid)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		data, err := os.ReadFile(proc + "/stat")
		return err == nil && strings.Contains(string(data), "(Runner.Listener) Z ")
	})
	linuxExpect(t, dir, false, false)
	reap()
	slot, err := linuxSlotAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if active, err := slot.checkPID(proc, false); err != nil || active {
		t.Fatal("reaped PID blocked admission")
	}
}

func TestLinuxRunnerSlotChanges(t *testing.T) {
	root := t.TempDir()
	dir, other := linuxTestSlot(t, root, 1), linuxTestSlot(t, root, 2)
	slot, err := linuxSlotAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runnerProcess(ctx, dir, false); !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation")
	}
	_, stop := linuxTestPeer(t, dir, "bin", "Runner.Worker")
	worker := filepath.Join(dir, "bin", "Runner.Worker")
	if err := os.Rename(filepath.Join(other, "bin", "Runner.Worker"), worker); err != nil {
		t.Fatal(err)
	}
	if slot.unchanged(dir) {
		t.Fatal("worker replacement went undetected")
	}
	linuxUncertain(t, dir, true)
	stop()
	linuxExpect(t, dir, true, false)
	linuxUncertain(t, other, false)
	if got := takeoverState(t.Context(), external{dir: other}); got != "unverified" {
		t.Fatalf("incomplete slot state = %q", got)
	}
	if err := os.Symlink(worker, filepath.Join(other, "bin", "Runner.Worker")); err != nil {
		t.Fatal(err)
	}
	linuxUncertain(t, other, true)
	bin := filepath.Join(dir, "bin")
	if err := os.Rename(bin, filepath.Join(dir, "bin.2.338.2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bin.2.338.2", filepath.Join(dir, "bin.2.339.0")); err != nil {
		t.Fatal(err)
	}
	peer := linuxTestSlot(t, root, 3)
	linuxTestVersion(t, peer)
	for _, bad := range []string{filepath.Join(peer, "bin.2.338.2"), "bin.2.339.0", "bin.2.338.bad", "bin.2.338.0", "../3/bin.2.338.2"} {
		if err := os.Symlink(bad, bin); err != nil {
			t.Fatal(err)
		}
		linuxUncertain(t, dir, false)
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinuxRunnerPeerPermissions(t *testing.T) {
	root := t.TempDir()
	dir, other := linuxTestSlot(t, root, 1), linuxTestSlot(t, root, 2)
	linuxTestPeer(t, other, "bin", "Runner.Worker")
	if err := os.Chmod(filepath.Join(other, "bin", "Runner.Worker"), 0777); err != nil {
		t.Fatal(err)
	}
	linuxExpect(t, dir, false, false)
	linuxExpect(t, dir, true, false)
	linuxUncertain(t, other, true)
}
