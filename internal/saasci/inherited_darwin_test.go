package saasci

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Re-execute a separate test process the same way the macOS Agent does. The
// test owns every process and file in this temporary registration.
func TestStandaloneAfterExec(t *testing.T) {
	ext, first := newStandalone(t, true)
	before, err := inspectStandalone(t.Context(), ext.dir)
	if err != nil || before.listener.pid != first {
		t.Fatal("original fixture", err)
	}
	if err = before.interrupt(t.Context(), ext.dir); err != nil {
		t.Fatal(err)
	}
	if err = before.waitExit(ext.dir); err != nil {
		t.Fatal(err)
	}
	// A real handoff has already acquired the on-disk management lease.
	if err := os.WriteFile(filepath.Join(ext.dir, ".xmesh-manager.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestStandaloneExecHelper$", "-test.v")
	cmd.Dir = ext.dir
	cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0", "XMESH_TEST_EXEC_RUNNER_DIR="+ext.dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("re-exec: %v\n%s", err, out)
	}
	if active, err := macRunnerActive(t.Context(), ext.dir, false); err != nil || active {
		t.Fatal("fixture remained active", err)
	}
	t.Log("inherited_detached=true identity_preserved=true child_reaped=true")
}

func TestStandaloneExecHelper(t *testing.T) {
	dir := os.Getenv("XMESH_TEST_EXEC_RUNNER_DIR")
	if dir == "" {
		return
	}
	wd, err := os.Getwd()
	if err != nil || wd != dir || dir != filepath.Join(os.Getenv("HOME"), "Library", "Application Support", "xmesh", "local", "ci", "team-project", "4") ||
		!regular(filepath.Join(dir, "fixture-owner"), 64) {
		t.Fatal("fixture guard")
	}
	ext, ok := inspect(dir)
	if !ok {
		t.Fatal("registration")
	}
	if os.Getenv("XMESH_TEST_EXEC_CHILD") == "" {
		exe, ino, err := runnerFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		o := localOwner{exe: exe, inode: ino}
		if err := o.restore(dir); err != nil {
			t.Fatal("restore", err)
		}
		cur, err := inspectStandalone(t.Context(), dir)
		if err != nil || cur.listener.parent != os.Getpid() {
			t.Fatal("before exec", err)
		}
		// A process born in this image must still require the exact entry
		// inserted by restore. A detached session by itself is insufficient.
		restoredListeners.Delete(cur.listener)
		if _, err := inspectStandalone(t.Context(), dir); !errors.Is(err, errRunnerUnverified) {
			t.Fatal("unknown child accepted", err)
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		env := append(os.Environ(), "XMESH_TEST_EXEC_CHILD="+strconv.Itoa(cur.listener.pid))
		t.Fatal(syscall.Exec(self, os.Args, env))
	}
	pid, err := strconv.Atoi(os.Getenv("XMESH_TEST_EXEC_CHILD"))
	if err != nil || pid <= 1 {
		t.Fatal("invalid child")
	}
	cur, err := inspectStandalone(t.Context(), dir)
	if err != nil || cur.listener.pid != pid || cur.listener.parent != os.Getpid() {
		t.Fatal("lost restored listener across exec", err)
	}
	lock := filepath.Join(dir, ".xmesh-manager.lock")
	if err := os.Rename(lock, lock+".off"); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectStandalone(t.Context(), dir); !errors.Is(err, errRunnerUnverified) {
		t.Fatal("accepted a detached child without a prior lease marker", err)
	}
	if err := os.Rename(lock+".off", lock); err != nil {
		t.Fatal(err)
	}
	plan, err := oldService(t.Context(), ext, "")
	if err != nil || plan.state != "standalone" || plan.sameOwner == nil || !plan.sameOwner(t.Context()) {
		t.Fatal("lost handoff eligibility", err)
	}
	if err := plan.stop(t.Context()); err != nil {
		t.Fatal("handoff", err)
	}
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			return
		}
	}
	t.Fatal("unreaped listener")
}

func TestDetachedListenerIdentity(t *testing.T) {
	p := localProcess{pid: os.Getpid() + 1, parent: os.Getpid(), start: unix.Timeval{Sec: 42}}
	var k unix.KinfoProc
	k.Proc.P_pid = int32(p.pid)
	k.Proc.P_starttime = p.start
	copy(k.Proc.P_comm[:], "Runner.Listener")
	k.Eproc.Ppid = int32(p.parent)
	k.Eproc.Pgid = int32(p.pid)
	k.Eproc.Tdev = -1
	k.Eproc.Flag = 2
	k.Eproc.Ucred.Uid = uint32(os.Getuid())
	k.Eproc.Pcred.P_ruid = uint32(os.Getuid())
	if !detachedListener(&k, p) {
		t.Fatal("detached fixture rejected")
	}
	for name, change := range map[string]func(*unix.KinfoProc){
		"ordinary child":       func(v *unix.KinfoProc) { v.Eproc.Flag = 0 },
		"same group":           func(v *unix.KinfoProc) { v.Eproc.Pgid = v.Eproc.Ppid },
		"terminal":             func(v *unix.KinfoProc) { v.Eproc.Tdev = 1 },
		"other parent":         func(v *unix.KinfoProc) { v.Eproc.Ppid++ },
		"other pid":            func(v *unix.KinfoProc) { v.Proc.P_pid++ },
		"recycled pid":         func(v *unix.KinfoProc) { v.Proc.P_starttime.Usec++ },
		"other user":           func(v *unix.KinfoProc) { v.Eproc.Pcred.P_ruid++ },
		"other effective user": func(v *unix.KinfoProc) { v.Eproc.Ucred.Uid++ },
		"other binary":         func(v *unix.KinfoProc) { v.Proc.P_comm[0] = 'x' },
	} {
		t.Run(name, func(t *testing.T) {
			other := k
			change(&other)
			if detachedListener(&other, p) {
				t.Fatal("identity mismatch accepted")
			}
		})
	}
}
