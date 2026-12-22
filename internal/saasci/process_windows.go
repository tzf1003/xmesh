package saasci

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unsafe"

	xexec "github.com/tzf1003/xmesh/internal/exec"
	"github.com/tzf1003/xmesh/internal/privdir"
	"golang.org/x/sys/windows"
)

func (f *fleet) platformTakeover(protects func(context.Context, string) bool) {
	f.classic = &classicTakeover{protects: protects, private: privdir.PrivateChild, pinBin: pinWindowsBin, processes: windowsSlotProcesses}
}

var versionedRunnerBin = regexp.MustCompile("(?i)^bin[.][0-9]+[.][0-9]+[.][0-9]+$")

// Discovery expands 8.3 names. A junction can still contain the original
// short spelling of one or more components. Derive aliases from the known
// slot only, then confirm the final directory identity in pinWindowsBin.
func sameWindowsSlot(dir, parent string) bool {
	if strings.EqualFold(dir, parent) {
		return true
	}
	short := shortSlotPath(dir)
	if short == "" {
		return false
	}
	sep := string(filepath.Separator)
	want, alias, got := strings.Split(dir, sep), strings.Split(short, sep), strings.Split(parent, sep)
	if len(want) != len(alias) || len(want) != len(got) {
		return false
	}
	for i := range want {
		if !strings.EqualFold(want[i], got[i]) && !strings.EqualFold(alias[i], got[i]) {
			return false
		}
	}
	return true
}

func shortSlotPath(path string) string {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var buf [32768]uint16
	n, err := windows.GetShortPathName(name, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// GitHub Runner updates can replace bin with a junction to a versioned
// directory. Accept only a direct, private sibling in this exact slot.
// Rebuild its path from the slot before opening it, then compare identities.
func pinWindowsBin(dir string) (func(), bool) {
	bin := filepath.Join(dir, "bin")
	target, unpin, ok := privdir.PinPrivateDirectory(bin)
	if !ok || target == "" {
		return unpin, ok
	}
	base := filepath.Base(target)
	if !filepath.IsAbs(target) || len(filepath.VolumeName(target)) != 2 ||
		filepath.Clean(target) != target || !versionedRunnerBin.MatchString(base) ||
		!sameWindowsSlot(dir, filepath.Dir(target)) {
		unpin()
		return nil, false
	}
	local := filepath.Join(dir, base)
	nested, release, ok := privdir.PinPrivateDirectory(local)
	if !ok {
		unpin()
		return nil, false
	}
	closeBoth := func() { release(); unpin() }
	if nested != "" {
		closeBoth()
		return nil, false
	}
	actual, err := os.Stat(bin)
	direct, statErr := os.Lstat(local)
	if err != nil || statErr != nil || !direct.IsDir() || !os.SameFile(actual, direct) {
		closeBoth()
		return nil, false
	}
	return closeBoth, true
}

// Give each native listener its own Job before the first instruction runs.
// Even an abrupt Agent exit releases the listener and its descendants.
func startRunnerCommand(ctx context.Context, cmd *exec.Cmd, in request, p *listener) (func() error, error) {
	if in.Source.Provider != "github" || in.Mode != "host" {
		return cmd.Wait, cmd.Start()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = writer, writer
	tree, err := xexec.StartProcessTree(cmd)
	writer.Close()
	if err != nil {
		reader.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = tree.Close() })
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		defer reader.Close()
		_, _ = io.Copy(p, reader)
	}()
	return func() error {
		err := tree.Wait()
		p.exited.Store(true)
		stop()
		_ = tree.Close()
		<-copied
		return err
	}, nil
}

func runnerProcess(ctx context.Context, dir string, workerOnly bool) (bool, error) {
	p, err := windowsSlotProcesses(ctx, dir)
	return p.worker || !workerOnly && (len(p.listeners) > 0 || p.service), err
}

// Match the actual bin directory, including case and short-name aliases.
// Process arguments, environment and runner registration secrets stay private.
func windowsSlotProcesses(ctx context.Context, dir string) (classicProcesses, error) {
	var result classicProcesses
	bin, err := os.Stat(filepath.Join(dir, "bin"))
	if err != nil || !bin.IsDir() {
		return result, ErrUnavailable
	}
	// An update can leave a previous listener or worker in a versioned
	// directory. Compare file identities with this slot's own directories;
	// another slot's layout is independent of the current registration.
	versions, err := slotVersions(ctx, dir)
	if err != nil {
		return result, err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return result, ErrUnavailable
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		name := strings.ToLower(windows.UTF16ToString(entry.ExeFile[:]))
		switch name {
		case "runner.listener.exe", "runner.worker.exe", "runnerservice.exe":
		default:
			continue
		}
		image, queryErr := runnerImage(entry.ProcessID)
		if queryErr != nil {
			return result, ErrUnavailable
		}
		if image == "" {
			continue // exited between the snapshot and inspection
		}
		if !filepath.IsAbs(image) || !strings.EqualFold(filepath.Base(image), name) {
			return result, ErrUnavailable
		}
		parent, statErr := os.Stat(filepath.Dir(image))
		if statErr != nil {
			return result, ErrUnavailable
		}
		if !os.SameFile(bin, parent) {
			if !slices.ContainsFunc(versions, func(v os.FileInfo) bool { return os.SameFile(v, parent) }) {
				continue
			}
			result.prior = true
		}
		switch name {
		case "runner.listener.exe":
			result.listeners = append(result.listeners, int(entry.ProcessID))
		case "runner.worker.exe":
			result.worker = true
		case "runnerservice.exe":
			result.service = true
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return result, ErrUnavailable
	}
	return result, ctx.Err()
}

func slotVersions(ctx context.Context, dir string) ([]os.FileInfo, error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer d.Close()
	var versions []os.FileInfo
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := d.ReadDir(64)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrUnavailable
		}
		for _, entry := range entries {
			if !entry.IsDir() || !versionedRunnerBin.MatchString(entry.Name()) {
				continue
			}
			info, err := os.Lstat(filepath.Join(dir, entry.Name()))
			if err != nil || !info.IsDir() {
				return nil, ErrUnavailable
			}
			versions = append(versions, info)
		}
	}
	return versions, nil
}

func runnerImage(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	var path [32768]uint16
	n := uint32(len(path))
	err = windows.QueryFullProcessImageName(h, 0, &path[0], &n)
	state, waitErr := windows.WaitForSingleObject(h, 0)
	if waitErr == nil && state == windows.WAIT_OBJECT_0 {
		return "", nil
	}
	if err != nil || waitErr != nil || state != uint32(windows.WAIT_TIMEOUT) || n == 0 || n > uint32(len(path)) {
		return "", ErrUnavailable
	}
	return windows.UTF16ToString(path[:n]), nil
}
