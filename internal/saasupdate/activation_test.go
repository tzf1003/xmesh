package saasupdate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHealthCommitOrRollback(t *testing.T) {
	for _, ok := range []bool{true, false} {
		dir := t.TempDir()
		src := source{offline: dir}
		exe := filepath.Join(t.TempDir(), executableName())
		cur := fixture(t, dir, exe, "v0.1.0-saas.0", "known healthy")
		next := fixture(t, dir, exe, release, strings.Repeat("data", 200000))
		if err := cur.apply(t.Context(), src); err != nil {
			t.Fatal(err)
		}
		next.attempt = strings.Repeat("a", 32)
		next.running = cur.version
		var progress []int
		next.progress = func(phase string, n int) {
			if phase == "downloading" {
				progress = append(progress, n)
			}
		}
		if err := next.apply(t.Context(), src); err != nil {
			t.Fatal(err)
		}
		if len(progress) < 3 || !slices.IsSorted(progress) || progress[len(progress)-1] != 100 {
			t.Fatalf("byte progress: %v", progress)
		}
		trial, err := readTrial(exe, "trusted")
		if err != nil || trial == nil || trial.Attempt != next.attempt || !matches(exe, next.asset) {
			t.Fatalf("trial %v %v", trial, err)
		}
		if err := next.apply(t.Context(), src); err == nil {
			t.Fatal("overlapping install")
		}
		if _, err := readTrial(exe, "another key"); err == nil {
			t.Fatal("publisher mismatch")
		}
		if err = trial.finish(context.Background(), ok); err != nil {
			t.Fatal(err)
		}
		got, err := readTrial(exe, "trusted")
		if got != nil || err != nil {
			t.Fatal(got, err)
		}
		want := cur.asset
		if ok {
			want = next.asset
		}
		if !matches(exe, want) {
			t.Fatal("wrong activation bytes")
		}
		if err = trial.finish(context.Background(), false); err == nil {
			t.Fatal("stale rollback")
		}
		if !ok {
			if err = next.apply(t.Context(), src); err != nil {
				t.Fatal("retry after rollback", err)
			}
			trial, _ = readTrial(exe, "trusted")
			if err = os.Remove(trial.backup()); err != nil {
				t.Fatal(err)
			}
			put(t, trial.backup(), []byte("other program"))
			if err = trial.finish(t.Context(), false); err == nil || !matches(exe, next.asset) {
				t.Fatal("accepted altered backup")
			}
		}
	}
}

func TestHealthRequiresStableFreshRuntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.json")
	put(t, path, []byte(`{"pid":28,"version":"v0.1.0-saas.10","online":true}`))
	if !ready(path, 28, "v0.1.0-saas.10") || ready(path, 29, "v0.1.0-saas.10") || ready(path, 28, "v0.1.0-saas.11") {
		t.Fatal("accepted stale runtime")
	}
	exit := make(chan error)
	if waitHealthy(t.Context(), exit, func() bool { return false }, time.Millisecond, 20*time.Millisecond) {
		t.Fatal("accepted offline trial")
	}
	close(exit)
	if waitHealthy(t.Context(), exit, func() bool { return true }, time.Millisecond, time.Second) {
		t.Fatal("accepted crashed trial")
	}
	if !waitHealthy(t.Context(), make(chan error), func() bool { return true }, time.Millisecond, time.Second) {
		t.Fatal("rejected healthy runtime")
	}
}
