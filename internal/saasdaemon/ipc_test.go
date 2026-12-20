package saasdaemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestPrivateIPC(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("long-", 30), "state")
	if err := privdir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	var count atomic.Int32
	stop, err := StartIPC(t.Context(), dir, func(_ context.Context, cmd saaswire.Command) (any, string) {
		count.Add(1)
		return cmd.Action, ""
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	if err := privdir.Verify(filepath.Join(dir, "ipc")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ipc", ipcFile)
	st, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatal("IPC permission")
	}
	var result string
	if err := CallIPC(t.Context(), dir, "connector.enable", &result); err != nil || result != "connector.enable" {
		t.Fatal("IPC failed", err)
	}
	if CallIPC(t.Context(), dir, "service.relaunch", &result) == nil {
		t.Fatal("unknown action allowed")
	}
	data, err := os.ReadFile(path)
	var ep ipcEndpoint
	if err != nil || json.Unmarshal(data, &ep) != nil {
		t.Fatal("IPC discovery")
	}
	cfg, err := ep.config()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Certificates = nil
	if c, err := tls.Dial("tcp4", ep.Address, cfg); err == nil {
		c.SetDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(c).Encode("connector.disable")
		err = json.NewDecoder(c).Decode(&result)
		c.Close()
		if err == nil {
			t.Fatal("unauthenticated control")
		}
	}
	stop()
	stop = nil
	if count.Load() != 1 {
		t.Fatal("unexpected dispatch")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale credential")
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if CallIPC(t.Context(), dir, "connector.status", &result) == nil {
		t.Fatal("stale status")
	}
}
