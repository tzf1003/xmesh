//go:build !windows

package saasmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	v2 "github.com/tzf1003/xmesh/api/control/v2"
	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/localendpoint"
	"golang.org/x/sys/unix"
)

const nonblock = unix.O_NONBLOCK

func owned(st os.FileInfo) bool {
	stat, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// A writable ancestor would allow another account to swap an inspected
// directory. System temporary directories protect entries with the sticky bit.
func safeAncestor(st os.FileInfo) bool {
	stat, ok := st.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid()) && (st.Mode().Perm()&0022 == 0 || st.Mode()&os.ModeSticky != 0)
}

func protected(_ *os.File, st os.FileInfo) bool {
	return owned(st) && st.Sys().(*syscall.Stat_t).Nlink == 1 && st.Mode().Perm()&0077 == 0
}

func tryLock(f *os.File) bool {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
}

func checkControl(ctx context.Context, dir string, raw []byte) error {
	path := filepath.Join(dir, "control.sock")
	if raw != nil {
		var ep v2.ControlEndpointFile
		if json.Unmarshal(raw, &ep) != nil || ep.Transport != v2.TransportUnix || !safePath(ep.Endpoint) || filepath.Base(ep.Node) != ep.Node {
			return errBusy
		}
		endpoint := clean(ep.Endpoint)
		fallback := localendpoint.UnixSocketPath(dir, ep.Node, "/tmp", os.Geteuid())
		if endpoint != path && endpoint != clean(fallback) {
			return errBusy
		}
		path = endpoint
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || st.Mode()&os.ModeSocket == 0 || !owned(st) || !privateDir(filepath.Dir(path)) {
		return errBusy
	}
	d := net.Dialer{Timeout: 250 * time.Millisecond}
	conn, err := d.DialContext(ctx, "unix", path)
	if err == nil {
		conn.Close()
		return errBusy
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return errBusy
}

func publish(stage, destination string) error { return atomicfile.Create(stage, destination) }

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
