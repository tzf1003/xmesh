package cwd

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDevicePathsPreserveProtections(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(home, "work")
	other := filepath.Join(home, "notes")
	state := filepath.Join(home, "app", "xmesh-saas")
	blocked := filepath.Join(home, "private")
	for _, dir := range []string{work, other, state, blocked, filepath.Join(home, ".ssh")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(work, nil, Policy{Allow: []string{work}, Deny: []string{blocked}})
	if err != nil {
		t.Fatal(err)
	}
	r.Home = home
	if _, err := r.Directory(other); err == nil {
		t.Fatal("workspace unexpectedly open")
	}
	r.UseDevicePaths(state, work)
	for _, dir := range []string{home, other, work, "."} {
		if _, err := r.Directory(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{state, filepath.Join(home, ".ssh"), blocked} {
		if _, err := r.Directory(dir); err == nil {
			t.Fatal("opened protected directory")
		}
	}
	for _, dir := range []string{home, work, filepath.Dir(state)} {
		if r.CanRelocate(dir) {
			t.Fatal("allowed relocation of protected parent")
		}
	}
	if !r.CanRelocate(other) {
		t.Fatal("blocked an ordinary directory")
	}
	literal := filepath.Join(other, "$HOME")
	if got, err := r.Resolve(literal, home, Create); err != nil || got.Path != literal {
		t.Fatal(got, err)
	}
	if runtime.GOOS == "windows" {
		for _, dir := range []string{"C:relative", "\\\\host\\share", "\\\\?\\C:\\dev", "C:\\dir\\file:stream", "C:\\.ssh.\\test"} {
			if localPath(dir) {
				t.Fatalf("non-local or ambiguous path: %q", dir)
			}
		}
	}
}
