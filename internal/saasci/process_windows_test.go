package saasci

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasmigrate"
)

// A renamed copy of this test program supplies real Windows processes in an
// isolated classic slot. The fixture only emits a readiness line and waits.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "run" && regular("fixture-slot", 32) {
		switch filepath.Base(os.Args[0]) {
		case "Runner.Listener.exe":
			if os.Getenv("GITHUB_TOKEN") != "" || os.Getenv(tokenEnv) != "" {
				os.Exit(3)
			}
			fmt.Println("Listening for Jobs")
		case "Runner.Worker.exe":
		default:
			os.Exit(4)
		}
		time.Sleep(100 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func nativeSlot(t *testing.T, root string, n int) string {
	t.Helper()
	dir := filepath.Join(root, "ci", "build", fmt.Sprint(n))
	writeClassicRegistration(t, dir, n)
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture-slot"), []byte("isolated"), 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Runner.Listener.exe", "Runner.Worker.exe"} {
		src, err := os.Open(exe)
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.Create(filepath.Join(dir, "bin", name))
		if err != nil {
			src.Close()
			t.Fatal(err)
		}
		_, err = io.Copy(dst, src)
		src.Close()
		if closeErr := dst.Close(); err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
	}
	return dir
}

func nativePeer(t *testing.T, dir, name string) func() {
	t.Helper()
	return nativePeerIn(t, dir, "bin", name)
}

func nativePeerIn(t *testing.T, dir, bin, name string) func() {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), filepath.Join(dir, bin, name), "run")
	cmd.Dir = dir
	cmd.Env = runnerEnv()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(stop)
	return stop
}

func makeBinJunction(t *testing.T, link, dst string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/d", "/c", "mklink", "/J", link, dst).CombinedOutput(); err != nil {
		t.Fatalf("create test junction: %v: %s", err, out)
	}
}

func TestWindowsVersionedBin(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	slot := filepath.Join(root, "private slot")
	if err := privdir.Ensure(slot); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(slot, "bin")
	version := filepath.Join(slot, "bin.2.338.2")
	if err := os.Mkdir(version, 0700); err != nil {
		t.Fatal(err)
	}
	if alias := shortSlotPath(slot); alias != "" {
		if !sameWindowsSlot(slot, alias) || sameWindowsSlot(slot, alias+"-other") {
			t.Fatal("short slot identity")
		}
		makeBinJunction(t, bin, filepath.Join(alias, filepath.Base(version)))
		release, ok := pinWindowsBin(slot)
		if !ok {
			t.Fatal("short slot parent rejected")
		}
		release()
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
	}
	makeBinJunction(t, bin, version)
	if privdir.PrivateChild(bin, true) {
		t.Fatal("junction accepted by ordinary entry checks")
	}
	release, ok := pinWindowsBin(slot)
	if !ok {
		t.Fatal("versioned bin rejected")
	}
	for _, path := range []string{bin, version} {
		if err := os.Rename(path, path+"-moved"); err == nil {
			release()
			t.Fatal("changed pinned entry")
		}
	}
	release()
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	// Valid names in a different slot, redirect chains and unrelated local
	// directories must not become executable directories for this instance.
	peer := filepath.Join(root, "peer", "bin.2.338.2")
	if err := privdir.Ensure(peer); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(slot, "bin.2.337.0")
	makeBinJunction(t, nested, version)
	for _, bad := range []string{peer, nested, filepath.Join(slot, "tools"), filepath.Join(slot, "bin.2.x.1"), filepath.Join(slot, "bin.2.338.2.old"), filepath.Join(slot, "bin.2.337.1")} {
		if bad != peer && bad != nested && filepath.Base(bad) != "bin.2.337.1" {
			if err := os.Mkdir(bad, 0700); err != nil {
				t.Fatal(err)
			}
		}
		makeBinJunction(t, bin, bad)
		if release, ok := pinWindowsBin(slot); ok {
			release()
			t.Errorf("unexpected target %s", filepath.Base(bad))
		}
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(version, bin); err == nil {
		if release, ok := pinWindowsBin(slot); ok {
			release()
			t.Fatal("accepted symbolic link")
		}
	}
}

func TestWindowsClassicTakeover(t *testing.T) {
	t.Run("directory", func(t *testing.T) { testWindowsClassicTakeover(t, false) })
	t.Run("versioned-junction", func(t *testing.T) { testWindowsClassicTakeover(t, true) })
}

func testWindowsClassicTakeover(t *testing.T, updated bool) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", "")
	t.Setenv("GITHUB_TOKEN", "test-only")
	t.Setenv(tokenEnv, "")
	t.Setenv(allowEnv, "")
	base, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(base, home+string(os.PathSeparator)) {
		t.Fatal("test profile", err)
	}
	node := filepath.Join(base, "xmesh", "demo")
	dest := filepath.Join(base, "xmesh-saas", "test")
	for _, d := range []string{node, filepath.Dir(dest), filepath.Join(home, "work")} {
		if err := privdir.Ensure(d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := device.LoadIdentity(t.Context(), node); err != nil {
		t.Fatal(err)
	}
	cfg := "node: {name: demo, roles: [agent]}\nmesh: {mode: lan, lan: {mdns: false}}\nagent:\n  cwd_policy: {allow: ['~/work']}\n"
	if err := os.WriteFile(filepath.Join(node, "xmesh.yaml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	dir := nativeSlot(t, node, 1)
	other := nativeSlot(t, node, 2)
	if updated {
		for _, slot := range []string{dir, other} {
			bin, next := filepath.Join(slot, "bin"), filepath.Join(slot, "bin.2.338.2")
			if err := os.Rename(bin, next); err != nil {
				t.Fatal(err)
			}
			makeBinJunction(t, bin, next)
		}
	}
	if _, err := saasmigrate.Import(t.Context(), node, dest, "https://example.test"); err != nil {
		t.Fatal(err)
	}
	source, err := saasmigrate.LockAgentSource(t.Context(), dest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(source.Release)
	if !source.Protects(t.Context(), node) {
		t.Fatal("wrong source")
	}
	var reject atomic.Bool
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/repos/team/build/actions/runners/1" {
			t.Error("unexpected provider mutation")
			w.WriteHeader(403)
			return
		}
		p, err := windowsSlotProcesses(r.Context(), dir)
		if err != nil || len(p.listeners) > 1 {
			t.Error("listener inventory", err)
			w.WriteHeader(500)
			return
		}
		status := "offline"
		if len(p.listeners) == 1 {
			if reject.Load() {
				w.WriteHeader(403)
				return
			}
			status = "online"
		}
		fmt.Fprintf(w, `{"id":1,"name":"xmesh-node-build-1","status":%q,"busy":false}`, status)
	}))
	open := func() *Manager {
		m, err := newManager(t.Context(), filepath.Join(dest, "tenant"), server.Client().Transport, source)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := m.Close(); err != nil {
				t.Error(err)
			}
		})
		return m
	}
	m := open()
	state := func(want string) string {
		t.Helper()
		for _, e := range manage(t, m, "discover", struct{}{}, "").External {
			if e.Name == "xmesh-node-build-1" {
				if e.TakeoverState != want {
					t.Fatalf("got %s, want %s", e.TakeoverState, want)
				}
				return e.ID
			}
		}
		t.Fatal("missing slot")
		return ""
	}
	stopSibling := nativePeer(t, other, "Runner.Listener.exe")
	id := state("classic_ready")
	in := request{ID: id, Mode: "host", Source: sample("github").Source}
	args := map[string]string{"id": id}
	if updated {
		old := filepath.Join(dir, "bin.2.337.0")
		if err := os.Mkdir(old, 0700); err != nil {
			t.Fatal(err)
		}
		for _, entry := range []struct{ name, want, code string }{
			{"Runner.Listener.exe", "windows_active", "ci_runner_unverified"},
			{"Runner.Worker.exe", "busy", "ci_busy"},
		} {
			source := filepath.Join(dir, "bin.2.338.2", entry.name)
			raw, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(old, entry.name), raw, 0700); err != nil {
				t.Fatal(err)
			}
			stop := nativePeerIn(t, dir, filepath.Base(old), entry.name)
			state(entry.want)
			manage(t, m, "takeover", in, entry.code)
			stop()
		}
		state("classic_ready")
	}
	marker := filepath.Join(dir, ".service")
	if err := os.WriteFile(marker, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	state("windows_service")
	manage(t, m, "takeover", in, "ci_runner_unverified")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, state, code string }{
		{"Runner.Listener.exe", "windows_active", "ci_runner_unverified"},
		{"Runner.Worker.exe", "busy", "ci_busy"},
	} {
		stop := nativePeer(t, dir, tc.name)
		state(tc.state)
		manage(t, m, "takeover", in, tc.code)
		stop()
	}
	if !absent(filepath.Join(dir, ".xmesh-manager.lock")) {
		t.Fatal("early admission touched the slot")
	}
	reject.Store(true)
	manage(t, m, "takeover", in, "ci_source_forbidden")
	state("classic_ready")
	if !absent(filepath.Join(m.dir, fleetFile)) {
		t.Fatal("rollback saved ownership")
	}
	reject.Store(false)
	result := manage(t, m, "takeover", in, "")
	if len(result.Runners) != 1 || result.Runners[0].Status != "online" || !result.Runners[0].Adopted {
		t.Fatal("missing online slot")
	}
	manage(t, m, "takeover", in, "")
	stopWorker := nativePeer(t, dir, "Runner.Worker.exe")
	manage(t, m, "pause", args, "ci_busy")
	if m.PrepareRestart(t.Context()) != ErrBusy {
		t.Fatal("restart during active job")
	}
	stopWorker()
	if err := m.PrepareRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	// A live owner at restart blocks automatic launch. Repair reacquires
	// the same lease when that owner has released the slot.
	stopOld := nativePeer(t, dir, "Runner.Listener.exe")
	m = open()
	if list := manage(t, m, "list", struct{}{}, ""); len(list.Runners) != 1 || list.Runners[0].Status != "failed" {
		t.Fatal("restored over a competing listener")
	}
	manage(t, m, "repair", args, "ci_runner_unverified")
	stopOld()
	manage(t, m, "repair", args, "")
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = open()
	wait, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	for {
		list := manage(t, m, "list", struct{}{}, "")
		if len(list.Runners) == 1 && list.Runners[0].Adopted && list.Runners[0].Status == "online" {
			break
		}
		if wait.Err() != nil {
			t.Fatal("failed to resume after restart")
		}
		time.Sleep(40 * time.Millisecond)
	}
	manage(t, m, "unbind", args, "")
	state("classic_ready")
	p, err := windowsSlotProcesses(t.Context(), other)
	if err != nil || len(p.listeners) != 1 || !absent(filepath.Join(other, ".xmesh-manager.lock")) {
		t.Fatal("sibling affected", err)
	}
	stopSibling()
}
