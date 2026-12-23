//go:build linux

package saasci

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var linuxVersionBin = regexp.MustCompile(`^bin[.][0-9]+[.][0-9]+[.][0-9]+$`)

type linuxSlot struct {
	dir, bin, listener, worker os.FileInfo
}

func linuxOwner(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// Only the slot being admitted supplies the launch path. GitHub archives
// commonly leave group-writable files in the user's primary group.
func linuxSlotEntry(info os.FileInfo) bool {
	return linuxOwner(info) && info.Mode().Perm()&0002 == 0 &&
		(info.Mode().Perm()&0020 == 0 || int(info.Sys().(*syscall.Stat_t).Gid) == os.Getegid())
}

func linuxSlotAt(dir string) (linuxSlot, error) {
	var slot linuxSlot
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || !filepath.IsAbs(dir) || canonical != dir || os.Getuid() != os.Geteuid() {
		return slot, ErrUnavailable
	}
	slot.dir, err = os.Lstat(dir)
	if err != nil || !slot.dir.IsDir() || !linuxSlotEntry(slot.dir) {
		return slot, ErrUnavailable
	}
	bin := filepath.Join(dir, "bin")
	slot.bin, err = os.Lstat(bin)
	if err != nil {
		return slot, ErrUnavailable
	}
	// Follow exactly one link to a direct version directory in this slot.
	if slot.bin.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(bin)
		target = strings.TrimSuffix(target, "/")
		base := filepath.Base(target)
		local := filepath.Join(dir, base)
		if err != nil || !linuxOwner(slot.bin) || !linuxVersionBin.MatchString(base) ||
			target != base && target != "./"+base && target != local {
			return slot, ErrUnavailable
		}
		slot.bin, err = os.Lstat(local)
		resolved, statErr := os.Stat(bin)
		if err != nil || statErr != nil || !os.SameFile(slot.bin, resolved) {
			return slot, ErrUnavailable
		}
		bin = local
	}
	if !slot.bin.IsDir() || !linuxSlotEntry(slot.bin) {
		return slot, ErrUnavailable
	}
	slot.listener, err = os.Lstat(filepath.Join(bin, "Runner.Listener"))
	if err != nil || !slot.listener.Mode().IsRegular() || !linuxSlotEntry(slot.listener) {
		return slot, ErrUnavailable
	}
	slot.worker, err = os.Lstat(filepath.Join(bin, "Runner.Worker"))
	if err != nil || !slot.worker.Mode().IsRegular() || !linuxSlotEntry(slot.worker) {
		return slot, ErrUnavailable
	}
	return slot, nil
}

func (s linuxSlot) unchanged(dir string) bool {
	now, err := linuxSlotAt(dir)
	return err == nil && os.SameFile(s.dir, now.dir) && os.SameFile(s.bin, now.bin) &&
		os.SameFile(s.listener, now.listener) && os.SameFile(s.worker, now.worker)
}

func runnerProcess(ctx context.Context, dir string, workerOnly bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	slot, err := linuxSlotAt(dir)
	if err != nil {
		return false, err
	}
	self, err := os.Readlink("/proc/self")
	if err != nil || self != strconv.Itoa(os.Getpid()) {
		return false, ErrUnavailable
	}
	// A worker can appear while inspecting a listener. Refresh the PID list
	// before reporting idle, and reject a slot or bin swap across the scan.
	for range 2 {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return false, ErrUnavailable
		}
		sawSelf := false
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if _, err := strconv.Atoi(entry.Name()); err != nil {
				continue
			}
			if entry.Name() == self {
				sawSelf = true
			}
			active, err := slot.checkPID("/proc/"+entry.Name(), workerOnly)
			if err != nil || active {
				return active, err
			}
		}
		if !sawSelf {
			return false, ErrUnavailable
		}
	}
	if !slot.unchanged(dir) {
		return false, ErrUnavailable
	}
	return false, ctx.Err()
}

func (slot linuxSlot) checkPID(path string, workerOnly bool) (bool, error) {
	// The open proc directory ties the name and image reads to one task,
	// even if the numeric PID is reused between them.
	proc, err := os.OpenRoot(path)
	if err == nil {
		defer proc.Close()
		active, err := slot.checkImage(proc, workerOnly)
		if err == nil {
			return active, nil
		}
		// A zombie keeps its name but has already released its image.
		// A missing exe on its own is insufficient evidence of exit.
		if data, e := proc.ReadFile("stat"); e == nil {
			if end := strings.LastIndexByte(string(data), ')'); end >= 0 && strings.HasPrefix(string(data[end+1:]), " Z ") {
				return false, nil
			}
		}
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, ErrUnavailable
}

func (slot linuxSlot) checkImage(proc *os.Root, workerOnly bool) (bool, error) {
	comm, err := proc.ReadFile("comm")
	if err != nil {
		return false, ErrUnavailable
	}
	name := strings.TrimSuffix(string(comm), "\n")
	// comm is mutable. Prefer the executable, retaining the name as a
	// signal when the image is inaccessible, deleted or being replaced.
	image, err := proc.Readlink("exe")
	kind := filepath.Base(strings.TrimSuffix(image, " (deleted)"))
	relevant := func(s string) bool {
		return s == "Runner.Worker" || !workerOnly && s == "Runner.Listener"
	}
	if !relevant(name) && !relevant(kind) {
		return false, nil
	}
	if err != nil || !filepath.IsAbs(image) || filepath.Clean(image) != image ||
		!relevant(kind) || filepath.Base(image) != kind || relevant(name) && kind != name {
		return false, ErrUnavailable
	}
	task, err := proc.Stat(".")
	if err != nil || !linuxOwner(task) {
		return false, ErrUnavailable
	}
	exe, err := os.Stat(filepath.Join(proc.Name(), "exe"))
	file, fileErr := os.Lstat(image)
	if err != nil || fileErr != nil || !file.Mode().IsRegular() || !os.SameFile(exe, file) {
		return false, ErrUnavailable
	}
	// A worker from the previous release may outlive the listener. Match
	// the enclosing directory even after bin has advanced to a new version.
	bin := filepath.Dir(image)
	parent, err := os.Lstat(filepath.Dir(bin))
	actual, binErr := os.Lstat(bin)
	if err != nil || binErr != nil || !parent.IsDir() || !actual.IsDir() ||
		(filepath.Base(bin) != "bin" && !linuxVersionBin.MatchString(filepath.Base(bin))) {
		return false, ErrUnavailable
	}
	sameSlot := os.SameFile(slot.dir, parent)
	if !sameSlot && os.SameFile(slot.bin, actual) {
		return false, ErrUnavailable
	}
	again, err := proc.Readlink("exe")
	current, statErr := os.Stat(proc.Name())
	if err != nil || statErr != nil || again != image || !os.SameFile(task, current) || !linuxOwner(current) {
		return false, ErrUnavailable
	}
	return sameSlot, nil
}
