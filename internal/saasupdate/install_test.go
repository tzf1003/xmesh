package saasupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func fixture(t *testing.T, dir, target, version, data string) publication {
	t.Helper()
	a := asset(clientName(version, platform), data)
	put(t, filepath.Join(dir, a.Name), []byte(data))
	return publication{target: target, version: version, publisher: "trusted", asset: a,
		probe: func(_ context.Context, path, v string) error {
			if v != version || !matches(path, a) {
				return errConflict
			}
			return nil
		}}
}

func TestReplaceAndRecover(t *testing.T) {
	dir := t.TempDir()
	s := source{offline: dir}
	target := filepath.Join(t.TempDir(), executableName())
	old := fixture(t, dir, target, "v0.1.0-saas.0", "first")
	next := fixture(t, dir, target, release, "second")
	if err := old.apply(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	for _, broken := range []string{"secon", "secOnd", "second!"} {
		put(t, filepath.Join(dir, next.asset.Name), []byte(broken))
		if err := next.apply(t.Context(), s); err == nil || !matches(target, old.asset) {
			t.Fatal("damaged asset changed installation", err)
		}
	}
	put(t, filepath.Join(dir, next.asset.Name), []byte("second"))
	failed := errors.New("client failed verification")
	for _, post := range []bool{false, true} {
		bad := next
		bad.probe = func(_ context.Context, path, version string) error {
			if (path == target) == post {
				return failed
			}
			return nil
		}
		if err := bad.apply(t.Context(), s); !errors.Is(err, failed) || !matches(target, old.asset) {
			t.Fatal("rollback", err)
		}
	}
	// Simulate a crash between moving the old Windows executable and
	// committing a staged replacement. A failed download must leave it usable.
	state := filepath.Join(filepath.Dir(target), ".xmesh-saas-update")
	backup := filepath.Join(state, "previous-"+executableName())
	if err := os.Rename(target, backup); err != nil {
		t.Fatal(err)
	}
	if err := next.apply(t.Context(), source{offline: t.TempDir()}); err == nil || !matches(target, old.asset) {
		t.Fatal("recovery", err)
	}
	if err := next.apply(t.Context(), s); err != nil || !matches(target, next.asset) {
		t.Fatal(err)
	}
	if err := next.apply(t.Context(), s); err != nil {
		t.Fatal("idempotent install", err)
	}
	if err := old.apply(t.Context(), s); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	for _, change := range []func(*publication){
		func(p *publication) { p.publisher = "untrusted" },
		func(p *publication) { p.asset = asset(p.asset.Name, "other") },
		func(p *publication) { p.target = filepath.Join(filepath.Dir(target), "xmesh") },
		func(p *publication) { p.asset.Name = clientName(release, "other") },
	} {
		bad := next
		change(&bad)
		if err := bad.apply(t.Context(), s); !errors.Is(err, errConflict) || !matches(target, next.asset) {
			t.Fatal(err)
		}
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := old.apply(t.Context(), s); !errors.Is(err, errRollback) {
		t.Fatal("lost version history", err)
	}
	if err := next.apply(t.Context(), s); err != nil || !matches(target, next.asset) {
		t.Fatal("same-version repair", err)
	}
}

func TestPendingReceipt(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), executableName())
	old := fixture(t, dir, target, "v0.1.0-saas.0", "first")
	next := fixture(t, dir, target, release, "second")
	s := source{offline: dir}
	if err := old.apply(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(filepath.Dir(target), ".xmesh-saas-update")
	backup := filepath.Join(state, "previous-"+executableName())
	j := journal{Publisher: next.publisher, Current: &record{old.version, old.asset}, Pending: &record{next.version, next.asset}}
	if err := j.save(filepath.Join(state, "installed.json")); err != nil {
		t.Fatal(err)
	}
	put(t, backup, []byte("first"))
	put(t, target, []byte("second"))
	bad := next
	bad.probe = func(context.Context, string, string) error { return errConflict }
	if err := bad.apply(t.Context(), s); err == nil || !matches(target, old.asset) {
		t.Fatal("pending probe", err)
	}
	put(t, target, []byte("second"))
	if err := next.apply(t.Context(), source{offline: t.TempDir()}); err != nil {
		t.Fatal("resume after rename", err)
	}
	if err := old.apply(t.Context(), s); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
}

func TestForeignFilesAndLinks(t *testing.T) {
	dir := t.TempDir()
	s := source{offline: dir}
	bin := t.TempDir()
	target := filepath.Join(bin, executableName())
	classic := filepath.Join(bin, "xmesh")
	put(t, classic, []byte("classic"))
	p := fixture(t, dir, target, release, "agent")
	if err := os.Link(classic, target); err != nil {
		t.Fatal(err)
	}
	if err := p.apply(t.Context(), s); !errors.Is(err, errConflict) {
		t.Fatal("foreign file", err)
	}
	if probe(t.Context(), target, release) == nil {
		t.Fatal("foreign executable passed probe")
	}
	if runtime.GOOS != "windows" {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(classic, target); err != nil {
			t.Fatal(err)
		}
		if err := p.apply(t.Context(), s); !errors.Is(err, errConflict) {
			t.Fatal("symlink", err)
		}
		home := t.TempDir()
		t.Setenv("HOME", home)
		if err := os.Symlink(bin, filepath.Join(home, ".local")); err != nil {
			t.Fatal(err)
		}
		if _, err := installPath(); !errors.Is(err, errConflict) {
			t.Fatal("symlink parent", err)
		}
	}
	if !matches(classic, asset("xmesh", "classic")) {
		t.Fatal("classic file changed")
	}
}

func TestConcurrentInstall(t *testing.T) {
	s := source{offline: t.TempDir()}
	target := filepath.Join(t.TempDir(), executableName())
	p := fixture(t, s.offline, target, release, "agent")
	results := make(chan error, 4)
	for range cap(results) {
		go func() { results <- p.apply(t.Context(), s) }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if !matches(target, p.asset) {
		t.Fatal("incomplete client")
	}
}
