package saasmigrate

import (
	"context"
	"errors"
	"os"

	v2 "github.com/tzf1003/xmesh/api/control/v2"
)

var (
	errBusy         = errors.New("原节点正在运行或状态被占用，请停止原服务和自动重启后重试")
	errChanged      = errors.New("迁移期间原节点状态已变更，请核对后重试")
	errIdentityLock = errors.New("原设备缺少身份锁，无法保证独占运行")
)

// These are persistent locks used by connect, connectivity, hostclient,
// device and control. Keep absent paths absent on the original installation.
var lockNames = []string{
	"connect.lock", "device-runtime.lock", "hosted/bind-operation.lock",
	"hosted/binding.lock", "hosted/relay.lock", "identity-v2/identity.lock",
	"xmesh.yaml.xmesh.lock",
}

type guard struct {
	root  *os.Root
	locks map[string]*os.File
}

func (g *guard) close() {
	for _, f := range g.locks {
		f.Close()
	}
	g.root.Close()
}

func lockState(ctx context.Context, dir string) (*guard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if realDirs(dir) != nil || !privateDir(dir) {
		return nil, errPath
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errPath
	}
	g := &guard{root, make(map[string]*os.File)}
	for _, name := range lockNames {
		f, err := openPrivate(root, name)
		if err != nil {
			g.close()
			return nil, err
		}
		if f != nil {
			g.locks[name] = f
			if !tryLock(f) {
				g.close()
				return nil, errBusy
			}
		}
	}
	if err := g.check(ctx); err != nil {
		g.close()
		return nil, err
	}
	return g, nil
}

func (g *guard) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := g.root.Name()
	actual, err := os.Lstat(dir)
	held, statErr := g.root.Stat(".")
	if err != nil || statErr != nil || !os.SameFile(actual, held) || !privateDir(dir) {
		return errChanged
	}
	for _, name := range lockNames {
		f := g.locks[name]
		actual, err := g.root.Lstat(name)
		if f == nil && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if f == nil || err != nil {
			return errChanged
		}
		if held, err := f.Stat(); err != nil || !os.SameFile(actual, held) {
			return errChanged
		}
	}
	// Local-only nodes can have a control endpoint but no device runtime
	// lock. CTR-CTL-01 treats a refused, stale endpoint as stopped.
	raw, err := readPrivate(g.root, v2.ControlFileName)
	if err != nil {
		return err
	}
	return checkControl(ctx, dir, raw)
}

// LockSource protects a migrated identity across subsequent SaaS starts.
// Fresh installations receive a no-op release and a nil error.
// Call after taking the SaaS instance lock, before pairing or opening a relay,
// and defer the returned release until shutdown. Import holds its own guard
// through publication. Reacquiring here also detects restarts in between.
func LockSource(ctx context.Context, destination string) (release func(), err error) {
	source, err := LockAgentSource(ctx, destination)
	if err != nil {
		return nil, err
	}
	return source.Release, nil
}

// SourceLock keeps the classic node excluded for the Agent's lifetime.
// Consumers can verify the live guard, but cannot select a new source.
type SourceLock struct{ held *guard }

func (s *SourceLock) Release() {
	if s != nil && s.held != nil {
		s.held.close()
	}
}

// Protects checks the original directory and its locks again before a
// component starts using a resource left behind by the classic node.
func (s *SourceLock) Protects(ctx context.Context, dir string) bool {
	if s == nil || s.held == nil || ctx.Err() != nil {
		return false
	}
	g := s.held
	if g.locks["device-runtime.lock"] == nil && g.locks["identity-v2/identity.lock"] == nil {
		return false
	}
	got, err := os.Lstat(dir)
	if err != nil || !got.IsDir() {
		return false
	}
	pinned, err := g.root.Stat(".")
	return err == nil && os.SameFile(got, pinned) && g.check(ctx) == nil
}

// LockAgentSource returns an empty guard for a fresh SaaS installation.
func LockAgentSource(ctx context.Context, destination string) (*SourceLock, error) {
	m, err := verifyBackup(destination)
	if err != nil {
		return nil, err
	}
	if m.Source == "" {
		return &SourceLock{}, nil
	}
	g, err := lockState(ctx, m.Source)
	if err != nil {
		return nil, err
	}
	// Both legacy startup paths load the key under identity.lock. A copy
	// missing even that persistent lock cannot guarantee exclusion.
	if m.Inputs[identityFile] != "" && g.locks["identity-v2/identity.lock"] == nil {
		g.close()
		return nil, errIdentityLock
	}
	// Refuse to activate a stale grant after original identity replacement,
	// unbind or a new pending redemption, including during the startup gap.
	if !m.matches(g.root) {
		g.close()
		return nil, errChanged
	}
	return &SourceLock{held: g}, nil
}
