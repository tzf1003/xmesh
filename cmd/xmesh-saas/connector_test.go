package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

func TestStatusRequiresRunningInstance(t *testing.T) {
	state := filepath.Join(t.TempDir(), "agent")
	if err := privdir.Ensure(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "runtime.json"), []byte(`{"online":true,"route":"relay"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if showStatus(t.Context(), state, "https://example.test", &out) == nil || out.Len() != 0 {
		t.Fatal("stale status was advertised")
	}
	f, err := filelock.Acquire(t.Context(), state+".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := showStatus(t.Context(), state, "https://example.test", &out); err != nil || !bytes.Contains(out.Bytes(), []byte(`"online":true`)) {
		t.Fatal("live instance status missing", err)
	}
}
