package saasci

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
)

// A migrated classic node already has an exclusive owner. Only its numbered
// slots may reuse that authority. External service managers retain their own
// startup policy, even when the corresponding process happens to be idle.
type classicTakeover struct {
	protects  func(context.Context, string) bool
	private   func(string, bool) bool
	pinBin    func(string) (func(), bool)
	processes func(context.Context, string) (classicProcesses, error)
}

type classicProcesses struct {
	listeners       []int
	worker, service bool
	prior           bool
}

func classicNode(dir string) (string, bool) {
	if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) {
		return "", false
	}
	slot := filepath.Base(dir)
	n, err := strconv.Atoi(slot)
	binding := filepath.Dir(dir)
	root := filepath.Dir(binding)
	if err != nil || n <= 0 || strconv.Itoa(n) != slot || strings.HasPrefix(filepath.Base(binding), ".") ||
		!strings.EqualFold(filepath.Base(root), "ci") {
		return "", false
	}
	return filepath.Dir(root), true
}

// probe is read-only. Before launch expect an empty slot. After startup a
// Worker may already belong to the new listener, and must be allowed to drain.
func (c *classicTakeover) probe(ctx context.Context, e external, expectedPID int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "unavailable", err
	}
	dir := e.dir
	node, ok := classicNode(dir)
	if !ok {
		return "external_path", ErrNotAllowed
	}
	if !c.protects(ctx, node) {
		return "classic_source", errRunnerUnverified
	}
	if e.service || !absent(filepath.Join(dir, ".service")) {
		return "windows_service", errRunnerUnverified
	}
	for _, path := range []string{filepath.Dir(filepath.Dir(dir)), filepath.Dir(dir), dir} {
		if !c.private(path, true) {
			return "unverified", errRunnerUnverified
		}
	}
	if c.pinBin != nil {
		release, ok := c.pinBin(dir)
		if !ok {
			return "unverified", errRunnerUnverified
		}
		defer release()
	} else if !c.private(filepath.Join(dir, "bin"), true) {
		return "unverified", errRunnerUnverified
	}
	for _, name := range []string{".runner", "bin/Runner.Listener.exe", "bin/Runner.Worker.exe", ".xmesh-manager.lock"} {
		path := filepath.Join(dir, name)
		if name == ".xmesh-manager.lock" && absent(path) {
			continue
		}
		if !c.private(path, false) {
			return "unverified", errRunnerUnverified
		}
	}
	procs, err := c.processes(ctx, dir)
	switch {
	case ctx.Err() != nil:
		return "unavailable", ctx.Err()
	case err != nil:
		return "unavailable", errServiceUnavailable
	case procs.service:
		return "windows_service", errRunnerUnverified
	case expectedPID != 0:
		if procs.prior || len(procs.listeners) != 1 || procs.listeners[0] != expectedPID {
			return "unverified", errRunnerUnverified
		}
	case procs.worker:
		return "busy", ErrBusy
	case len(procs.listeners) != 0:
		return "windows_active", errRunnerUnverified
	}
	return "classic_ready", nil
}
