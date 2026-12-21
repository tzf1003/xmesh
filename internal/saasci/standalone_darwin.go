package saasci

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// All process selection is derived from the registered local directory. The
// caller cannot supply a PID, program, launchd label or signal.
const darwinZombie = 5 // SZOMB in Darwin sys/proc.h

type localProcess struct {
	pid, parent int
	start       unix.Timeval
}
type localOwner struct {
	listener, helper, wrapper localProcess
	exe                       string
	inode                     uint64
}

// A rollback starts a detached listener. An Agent re-exec keeps its PID
// and children, but discards Go's cmd.Wait goroutine and this image's map.
var restoredListeners sync.Map  // localProcess -> struct{}
var inheritedListeners sync.Map // localProcess -> struct{}

// Snapshot once before this image can start any runners. A child created
// later cannot qualify through this path, even if it calls setsid. Wait for
// each inherited listener specifically, including a child which exits before
// discovery. Reaping a child does not authorize sending it a signal.
func init() {
	if os.Getuid() == 0 {
		return
	}
	children, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return
	}
	for i := range children {
		k := &children[i]
		if int(k.Eproc.Ppid) != os.Getpid() || unix.ByteSliceToString(k.Proc.P_comm[:]) != "Runner.Listener" {
			continue
		}
		stamp := localProcess{int(k.Proc.P_pid), int(k.Eproc.Ppid), k.Proc.P_starttime}
		if stamp.pid <= 1 || stamp.start.Sec <= 0 {
			continue
		}
		child, err := os.FindProcess(stamp.pid)
		if err != nil {
			continue
		}
		if detachedListener(k, stamp) {
			inheritedListeners.Store(stamp, struct{}{})
		}
		go func() {
			_, _ = child.Wait()
			inheritedListeners.Delete(stamp)
		}()
	}
}

func detachedListener(k *unix.KinfoProc, p localProcess) bool {
	const sessionLeader = 0x02 // EPROC_SLEADER in Darwin sys/sysctl.h
	return p.parent == os.Getpid() && int(k.Eproc.Ppid) == p.parent && int(k.Proc.P_pid) == p.pid &&
		k.Proc.P_starttime == p.start && int(k.Eproc.Ucred.Uid) == os.Getuid() && int(k.Eproc.Pcred.P_ruid) == os.Getuid() &&
		int(k.Eproc.Pgid) == p.pid && k.Eproc.Tdev == -1 && k.Eproc.Flag&sessionLeader != 0 &&
		unix.ByteSliceToString(k.Proc.P_comm[:]) == "Runner.Listener"
}

func unmonitored(ctx context.Context, owner localOwner) error {
	root := owner.wrapper
	if root.pid == 0 {
		root = owner.listener
	}
	if root.parent == os.Getpid() {
		_, restored := restoredListeners.Load(root)
		_, inherited := inheritedListeners.Load(root)
		if owner.wrapper.pid != 0 || (!restored && !inherited) {
			return errRunnerUnverified
		}
		k, err := unix.SysctlKinfoProc("kern.proc.pid", root.pid)
		if err != nil || !detachedListener(k, root) {
			return errRunnerUnverified
		}
	} else if root.parent != 1 {
		// Require an interactive shell's separate job-control group. A
		// script with a damaged helper must never qualify as a direct run.
		k, err := unix.SysctlKinfoProc("kern.proc.pid", root.parent)
		if err != nil || int(k.Eproc.Ucred.Uid) != os.Getuid() || k.Eproc.Tdev == -1 || k.Eproc.Tpgid <= 0 {
			return errRunnerUnverified
		}
		job, err := unix.SysctlKinfoProc("kern.proc.pid", root.pid)
		if err != nil || job.Proc.P_starttime != root.start || job.Eproc.Tdev != k.Eproc.Tdev ||
			int(job.Eproc.Pgid) != root.pid || job.Eproc.Pgid == k.Eproc.Pgid ||
			(k.Eproc.Tpgid != job.Eproc.Pgid && k.Eproc.Tpgid != k.Eproc.Pgid) {
			return errRunnerUnverified
		}
		switch unix.ByteSliceToString(k.Proc.P_comm[:]) {
		case "bash", "sh":
			data, e := openFiles(ctx, root.parent)
			if e != nil || bytes.Contains(data, []byte("\nf255\x00")) {
				return errRunnerUnverified
			}
		case "zsh", "fish":
		default:
			return errRunnerUnverified
		}
	}
	// launchd and an orphaned shell both have PPID 1. Only a positive
	// inventory of this login's jobs can rule out a managed root process.
	out, err := exec.CommandContext(ctx, "/bin/launchctl", "list").Output()
	if err != nil {
		return errServiceUnavailable
	}
	return checkLaunchList(out, owner)
}

func checkLaunchList(data []byte, owner localOwner) error {
	if !bytes.HasPrefix(data, []byte("PID\tStatus\tLabel\n")) {
		return errServiceUnavailable
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "" || line == "PID\tStatus\tLabel" {
			continue
		}
		first, _, ok := strings.Cut(line, "\t")
		if !ok {
			return errServiceUnavailable
		}
		if first == "-" {
			continue
		}
		pid, err := strconv.Atoi(first)
		if err != nil || pid < 1 {
			return errServiceUnavailable
		}
		if pid == owner.listener.pid || pid == owner.helper.pid || pid == owner.wrapper.pid {
			return errRunnerUnverified
		}
	}
	return nil
}

func processStamp(pid int) (localProcess, error) {
	if pid <= 1 || pid == os.Getpid() || os.Getuid() == 0 {
		return localProcess{}, errRunnerUnverified
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid || k.Proc.P_starttime.Sec <= 0 || k.Proc.P_stat == darwinZombie ||
		int(k.Eproc.Ucred.Uid) != os.Getuid() || int(k.Eproc.Pcred.P_ruid) != os.Getuid() {
		return localProcess{}, errRunnerUnverified
	}
	return localProcess{pid, int(k.Eproc.Ppid), k.Proc.P_starttime}, nil
}

type slotProcesses struct {
	listeners []int
	worker    bool
}

// GitHub rotates bin -> bin.X.Y.Z on upgrade. Match either spelling, also
// counting a surviving process from a previous version as a conflicting owner.
func slotSnapshot(ctx context.Context, dir string) (slotProcesses, error) {
	var result slotProcesses
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "/bin/ps", "-axww", "-o", "pid=,comm=").Output()
	if err != nil {
		return result, errServiceUnavailable
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		token, path, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		path = strings.TrimSpace(path)
		kind := filepath.Base(path)
		if kind != "Runner.Listener" && kind != "Runner.Worker" {
			continue
		}
		if !filepath.IsAbs(path) {
			return result, errRunnerUnverified
		}
		if filepath.Dir(filepath.Dir(path)) != dir {
			continue
		}
		pid, e := strconv.Atoi(token)
		if e != nil || pid <= 1 {
			return result, errRunnerUnverified
		}
		if kind == "Runner.Worker" {
			result.worker = true
		} else {
			result.listeners = append(result.listeners, pid)
		}
	}
	return result, nil
}

func macRunnerActive(ctx context.Context, dir string, workerOnly bool) (bool, error) {
	s, err := slotSnapshot(ctx, dir)
	return s.worker || !workerOnly && len(s.listeners) > 0, err
}

func ownedFile(path string, dir bool) (uint64, error) {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || int(st.Uid) != os.Getuid() || st.Mode&0022 != 0 ||
		dir && st.Mode&unix.S_IFMT != unix.S_IFDIR || !dir && st.Mode&unix.S_IFMT != unix.S_IFREG {
		return 0, errRunnerUnverified
	}
	return st.Ino, nil
}

func runnerFile(dir string) (string, uint64, error) {
	if strings.ContainsAny(dir, "\r\n") {
		return "", 0, errRunnerUnverified
	}
	if canonical, err := filepath.EvalSymlinks(dir); err != nil || canonical != dir {
		return "", 0, errRunnerUnverified
	}
	if _, err := ownedFile(dir, true); err != nil {
		return "", 0, err
	}
	if _, err := ownedFile(filepath.Join(dir, ".runner"), false); err != nil {
		return "", 0, err
	}
	bin, err := filepath.EvalSymlinks(filepath.Join(dir, "bin"))
	if err != nil || filepath.Dir(bin) != dir || (filepath.Base(bin) != "bin" && !strings.HasPrefix(filepath.Base(bin), "bin.")) {
		return "", 0, errRunnerUnverified
	}
	if _, err = ownedFile(bin, true); err != nil {
		return "", 0, err
	}
	path := filepath.Join(bin, "Runner.Listener")
	ino, err := ownedFile(path, false)
	return path, ino, err
}

// lsof's NUL field format preserves spaces in path names. Match both the
// kernel vnode and the path. Never read command lines, environments or logs.
func openFiles(ctx context.Context, pid int) ([]byte, error) {
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, "/usr/sbin/lsof", "-nP", "-a", "-p", strconv.Itoa(pid), "-d", "cwd,txt,255", "-F0pfin")
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	data, err := cmd.Output()
	if err != nil || !bytes.HasPrefix(data, []byte("p"+strconv.Itoa(pid)+"\x00\n")) {
		return nil, errRunnerUnverified
	}
	return data, nil
}

func hasOpen(data []byte, fd, path string, ino uint64) bool {
	for _, row := range bytes.Split(data, []byte{0, '\n'}) {
		var kind, name, inode string
		for _, f := range bytes.Split(row, []byte{0}) {
			if len(f) == 0 {
				continue
			}
			switch f[0] {
			case 'f':
				kind = string(f[1:])
			case 'n':
				name = string(f[1:])
			case 'i':
				inode = string(f[1:])
			}
		}
		if kind == fd && name == path && inode == strconv.FormatUint(ino, 10) {
			return true
		}
	}
	return false
}

func runnerShell(ctx context.Context, pid int, dir, script string) (localProcess, error) {
	stamp, err := processStamp(pid)
	if err != nil {
		return localProcess{}, err
	}
	path := filepath.Join(dir, script)
	inode, err := ownedFile(path, false)
	if err != nil {
		return localProcess{}, err
	}
	data, err := openFiles(ctx, pid)
	var bash unix.Stat_t
	if err != nil || unix.Stat("/bin/bash", &bash) != nil || !hasOpen(data, "txt", "/bin/bash", bash.Ino) || !hasOpen(data, "255", path, inode) {
		return localProcess{}, errRunnerUnverified
	}
	return stamp, nil
}

func inspectStandalone(ctx context.Context, dir string) (localOwner, error) {
	var out localOwner
	s, err := slotSnapshot(ctx, dir)
	if err != nil {
		return out, err
	}
	if s.worker {
		return out, ErrBusy
	}
	if len(s.listeners) > 1 {
		return out, errRunnerUnverified
	}
	if len(s.listeners) == 0 {
		return out, nil
	}
	proc, err := processStamp(s.listeners[0])
	if err != nil {
		return out, err
	}
	exe, ino, err := runnerFile(dir)
	if err != nil {
		return out, err
	}
	data, err := openFiles(ctx, proc.pid)
	cwd, e := ownedFile(dir, true)
	if err != nil || e != nil || !hasOpen(data, "cwd", dir, cwd) || !hasOpen(data, "txt", exe, ino) {
		return out, errRunnerUnverified
	}
	out = localOwner{listener: proc, exe: exe, inode: ino}
	if proc.parent == os.Getpid() {
		// A rollback always follows a successful claim. Inventory checks
		// only the existing marker. Actual takeover must acquire the lease.
		if _, err := ownedFile(filepath.Join(dir, ".xmesh-manager.lock"), false); err != nil {
			return localOwner{}, errRunnerUnverified
		}
	}
	// The official run.sh chain keeps both scripts open. A detached binary
	// has no supervisor. Reject any unknown supervisor or another SaaS Agent.
	if proc.parent != 1 && proc.parent != os.Getpid() {
		if helper, e := runnerShell(ctx, proc.parent, dir, "run-helper.sh"); e == nil {
			out.helper = helper
			out.wrapper, err = runnerShell(ctx, out.helper.parent, dir, "run.sh")
			if err != nil {
				return localOwner{}, err
			}
		}
	}
	if err := unmonitored(ctx, out); err != nil {
		return localOwner{}, err
	}
	return out, nil
}

// Never signal a shell, a process group, or a recycled PID. Revalidate the
// runner and both scripts, then check the kernel birth time immediately before
// a single graceful interrupt. There is no escalation to SIGKILL.
func (o localOwner) interrupt(ctx context.Context, dir string) error {
	now, err := inspectStandalone(ctx, dir)
	if err != nil {
		return err
	}
	if o.listener.pid <= 1 || now != o {
		return errRunnerUnverified
	}
	if busy, err := macRunnerActive(ctx, dir, true); err != nil {
		return err
	} else if busy {
		return ErrBusy
	}
	for _, p := range []localProcess{o.wrapper, o.helper, o.listener} {
		if p.pid == 0 {
			continue
		}
		stamp, err := processStamp(p.pid)
		if err != nil || stamp != p {
			return errRunnerUnverified
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Kill(o.listener.pid, unix.SIGINT); err != nil {
		return errRunnerUnverified
	}
	return nil
}

func (o localOwner) gone() bool {
	for _, p := range []localProcess{o.listener, o.helper, o.wrapper} {
		if p.pid == 0 {
			continue
		}
		if err := unix.Kill(p.pid, 0); errors.Is(err, unix.ESRCH) {
			continue
		}
		k, err := unix.SysctlKinfoProc("kern.proc.pid", p.pid)
		if err != nil || (k.Proc.P_starttime == p.start && k.Proc.P_stat != darwinZombie) {
			return false
		}
	}
	return true
}

func (o localOwner) vacant(ctx context.Context, dir string) error {
	if !o.gone() {
		return errHandoffTimeout
	}
	if busy, err := macRunnerActive(ctx, dir, false); err != nil {
		return err
	} else if busy {
		return ErrBusy
	}
	if o.exe != "" {
		exe, ino, err := runnerFile(dir)
		if err != nil || exe != o.exe || ino != o.inode {
			return errRunnerUnverified
		}
	}
	return nil
}

func (o localOwner) waitExit(dir string) error {
	// Once an interrupt is sent, complete reconciliation even if the control
	// channel disconnects during the listener's session deletion.
	c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for !o.gone() {
		select {
		case <-c.Done():
			return errHandoffTimeout
		case <-time.After(100 * time.Millisecond):
		}
	}
	return o.vacant(c, dir)
}

// On a failed transfer restore only the previously verified executable, with
// the same registration. Do not run a user-provided script or reuse the
// management process environment.
func (o localOwner) restore(dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := o.vacant(ctx, dir); err != nil {
		return err
	}
	cmd := exec.Command(o.exe, "run")
	cmd.Dir = dir
	cmd.Env = runnerEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	stamp, stampErr := processStamp(cmd.Process.Pid)
	if stampErr == nil {
		restoredListeners.Store(stamp, struct{}{})
	}
	go func() { _ = cmd.Wait(); restoredListeners.Delete(stamp); close(done) }()
	if stampErr != nil {
		return errServiceUnavailable
	}
	select {
	case <-done:
		return errServiceUnavailable
	case <-time.After(time.Second):
		s, err := slotSnapshot(ctx, dir)
		if err != nil || len(s.listeners) != 1 || s.listeners[0] != cmd.Process.Pid {
			return errServiceUnavailable
		}
		return nil
	}
}

func standalonePlan(ctx context.Context, ext external) (handoff, error) {
	owner, err := inspectStandalone(ctx, ext.dir)
	if err != nil {
		return handoff{}, err
	}
	h := handoff{state: "stopped", beforeStart: func(c context.Context) error { return owner.vacant(c, ext.dir) }}
	if owner.listener.pid == 0 {
		return h, nil
	}
	h.state = "standalone"
	interrupted := false
	h.interrupted = func() bool { return interrupted }
	h.pending = func() bool { return interrupted && !owner.gone() }
	h.sameOwner = func(c context.Context) bool {
		current, err := inspectStandalone(c, ext.dir)
		return err == nil && current == owner
	}
	h.stop = func(c context.Context) error {
		if err := owner.interrupt(c, ext.dir); err != nil {
			return err
		}
		interrupted = true
		return owner.waitExit(ext.dir)
	}
	h.restore = func() error {
		if !interrupted {
			return nil
		}
		return owner.restore(ext.dir)
	}
	return h, nil
}
