//go:build !windows

package saasmigrate

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	v2 "github.com/tzf1003/xmesh/api/control/v2"
)

func TestControlSocketAndStaleEndpoint(t *testing.T) {
	f := setup(t)
	// Keep the descriptor inside this fixture even when TMPDIR is long.
	source, err := os.MkdirTemp("/tmp", "xm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(source)
	bound(t, source)
	path := filepath.Join(source, "control.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(false)
	put(t, source, v2.ControlFileName, encode(t, v2.ControlEndpointFile{Node: "test", PID: os.Getpid(), Transport: v2.TransportUnix, Endpoint: path}))
	rejected(t, source, f.dst, origin, errBusy)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), source, f.dst, origin); err != nil {
		t.Fatal("stale endpoint", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatal("original socket should be preserved", err)
	}
}
