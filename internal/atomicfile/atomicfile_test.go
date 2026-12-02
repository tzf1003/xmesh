package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func Test_CreateRefusesExistingTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "xmesh.yaml")
	source := filepath.Join(root, ".xmesh.yaml.tmp")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Create(source, target); err == nil {
		t.Fatal("create replaced an existing target")
	}
	if current, err := ReadFile(target); err != nil || string(current) != "old" {
		t.Fatal("existing target changed", string(current), err)
	}
}

// The configuration file is read by polling goroutines while writers publish
// new generations. Neither side may fail because the other holds the file.
func Test_ReplaceDuringConcurrentReadsNeverFails(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "xmesh.yaml")
	if err := os.WriteFile(target, []byte("gen-0000"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				body, err := ReadFile(target)
				if err != nil || len(body) != len("gen-0000") || !strings.HasPrefix(string(body), "gen-") {
					t.Errorf("read during replacement: %q %v", body, err)
					return
				}
			}
		})
	}
	defer func() { close(stop); readers.Wait() }()
	source := filepath.Join(root, ".xmesh.yaml.tmp")
	for i := 1; i <= 300; i++ {
		if err := os.WriteFile(source, fmt.Appendf(nil, "gen-%04d", i), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Replace(source, target); err != nil {
			t.Fatal("replace while readers hold the file:", i, err)
		}
	}
}
