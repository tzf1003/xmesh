package saasci

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
		!strings.EqualFold(filepath.Dir(target), dir) {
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
	slot, err := os.Stat(dir)
	if err != nil || !slot.IsDir() {
		return result, ErrUnavailable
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
			// An update may have moved bin since an older process started.
			// A sibling version still belongs to this slot, not a new owner.
			resolved, err := filepath.EvalSymlinks(filepath.Dir(image))
			if err != nil {
				return result, ErrUnavailable
			}
			if !versionedRunnerBin.MatchString(filepath.Base(resolved)) {
				continue
			}
			root, err := os.Stat(filepath.Dir(resolved))
			if err != nil {
				return result, ErrUnavailable
			}
			if !os.SameFile(root, slot) {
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
