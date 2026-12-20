//go:build !windows

package saasci

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func nativeSlots(t *testing.T) *instance {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	in := sample("github")
	in.Mode, in.Concurrency = "host", 2
	i := &instance{record: record{Request: in}, dir: filepath.Join(t.TempDir(), "Application Support", "managed")}
	for n := range in.Concurrency {
		if err := os.MkdirAll(i.slot(n), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return i
}

func TestGitHubWorkNativeSlotLifecycle(t *testing.T) {
	i := nativeSlots(t)
	var aliases []string
	for n := range i.Request.Concurrency {
		slot := i.slot(n)
		work, err := registrationWork(i.Request, slot)
		if err != nil || !filepath.IsAbs(work) || strings.ContainsAny(work, " \t") || slices.Contains(aliases, work) {
			t.Fatal("expected a distinct space-free work name", err)
		}
		v := registration(i.Request, "test", work)
		if pos := slices.Index(v.args, "--work"); pos < 0 || v.args[pos+1] != work {
			t.Fatal("work argument")
		}
		aliases = append(aliases, work)
		if err := os.WriteFile(filepath.Join(work, "probe"), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(work); err != nil {
			t.Fatal(err)
		}
		if err := i.ensureWork(n); err != nil {
			t.Fatal(err)
		}
		a, err := os.Stat(filepath.Join(work, "probe"))
		b, other := os.Stat(filepath.Join(slot, "_work", "probe"))
		if err != nil || other != nil || !os.SameFile(a, b) {
			t.Fatal("work data was not retained across restart")
		}
	}
	if err := i.removeManaged(); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(aliases, i.dir) {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("stale working directory or alias")
		}
	}
}

func TestGitHubWorkPreservesUnrelatedEntries(t *testing.T) {
	i := nativeSlots(t)
	if err := i.ensureWork(0); err != nil {
		t.Fatal("old registration", err)
	}
	name, err := workAlias(i.slot(0))
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Symlink(other, name); err != nil {
		t.Fatal(err)
	}
	if _, err := registrationWork(i.Request, i.slot(0)); err == nil {
		t.Fatal("existing link overwritten")
	}
	if err := i.ensureWork(0); err == nil {
		t.Fatal("unexpected target accepted")
	}
	if err := i.removeManaged(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(name); err != nil || got != other {
		t.Fatal("foreign link changed")
	}

	i = nativeSlots(t)
	in := i.Request
	in.Mode = "isolated"
	if got, err := registrationWork(in, i.slot(0)); err != nil || got != "_work" {
		t.Fatal("isolated slot")
	}
	if got, err := registrationWork(i.Request, "/tmp/normal"); err != nil || got != "_work" {
		t.Fatal("simple slot")
	}
	i.Adopted = true
	if err := i.removeManaged(); err == nil || !realDir(i.dir) {
		t.Fatal("adopted slot touched")
	}
}
