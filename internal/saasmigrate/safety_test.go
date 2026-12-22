package saasmigrate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
)

func TestAgentSourceProtectsOnlyLiveMigration(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	var empty *SourceLock
	if empty.Protects(ctx, f.classic) {
		t.Fatal("missing migration")
	}
	bound(t, f.classic)
	if _, err := Import(ctx, f.classic, f.dst, origin); err != nil {
		t.Fatal(err)
	}
	source, err := LockAgentSource(ctx, f.dst)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Release()
	if !source.Protects(ctx, f.classic) || source.Protects(ctx, f.dst) || source.Protects(ctx, f.work) {
		t.Fatal("source selection")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if source.Protects(cancelled, f.classic) {
		t.Fatal("cancelled verification")
	}
	put(t, f.classic, "device-runtime.lock", []byte("new lock"))
	if source.Protects(ctx, f.classic) {
		t.Fatal("unexpected runtime lock")
	}
	if err := os.Remove(filepath.Join(f.classic, "device-runtime.lock")); err != nil {
		t.Fatal(err)
	}
	if !source.Protects(ctx, f.classic) {
		t.Fatal("original source no longer recognized")
	}
	source.Release()
	if source.Protects(ctx, f.classic) {
		t.Fatal("expired source accepted")
	}
}

func TestSourceLockProcess(t *testing.T) {
	// The child can only address a test-specific relative path under its
	// private working directory, and never performs automatic discovery.
	if os.Getenv("XMESH_SAASMIGRATE_TEST_CHILD") == "1" {
		lock, err := filelock.Acquire(t.Context(), "connect.lock")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		return
	}
	f := setup(t)
	bound(t, f.connect)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSourceLockProcess$")
	child.Dir = f.connect
	child.Env = append(os.Environ(), "XMESH_SAASMIGRATE_TEST_CHILD=1")
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if child.ProcessState == nil {
			_ = child.Wait()
		}
	}()
	if msg, err := bufio.NewReader(out).ReadString('\n'); err != nil || strings.TrimSpace(msg) != "ready" {
		t.Fatal("child lock", err)
	}
	rejected(t, f.connect, f.dst, origin, errBusy)
	in.Close()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), f.connect, f.dst, origin); err != nil {
		t.Fatal("import after process exit", err)
	}
}

func rejected(t *testing.T, source, destination, server string, want error) {
	t.Helper()
	got, err := Import(t.Context(), source, destination, server)
	if err == nil || got != (Result{}) || want != nil && !errors.Is(err, want) {
		t.Fatalf("expected refusal (%v), got %+v, %v", want, got, err)
	}
	if strings.Contains(err.Error(), "synthetic-") {
		t.Fatal("private data in error")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("destination visible after refusal", err)
	}
	if paths, err := filepath.Glob(filepath.Join(filepath.Dir(destination), ".saas-import-*")); err != nil || len(paths) != 0 {
		t.Fatal("staging directory was not cleaned up", err)
	}
}

func TestSelectOneSource(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	other := filepath.Join(f.root, "xmesh", "another")
	bound(t, other)
	rejected(t, "", f.dst, origin, errMultiple)
	rejected(t, other, f.dst, "https://other.example.test", errServer)
	rejected(t, other, f.dst, origin+"/synthetic-value", nil)
	rejected(t, other, f.dst, "http://mesh.example.test", nil)
	rejected(t, other, filepath.Join(other, "nested", "saas"), origin, errDestination)
	if _, err := os.Lstat(filepath.Join(other, "nested")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("nested destination changed the source")
	}
	if _, err := Import(t.Context(), other, f.dst, origin); err != nil {
		t.Fatal("explicit selection", err)
	}
}

func TestUnboundLegacyKeepsDevice(t *testing.T) {
	f := setup(t)
	mkdir(t, f.classic)
	id, err := device.LoadIdentity(t.Context(), f.classic)
	if err != nil {
		t.Fatal(err)
	}
	put(t, f.classic, configFile, []byte(`node: {name: demo, roles: [agent]}
mesh: {mode: lan, lan: {mdns: false}}
agent:
  cwd_policy: {allow: ['~/work']}
`))
	got, err := Import(t.Context(), f.classic, f.dst, origin)
	if err != nil || got != (Result{false, f.work, f.classic}) {
		t.Fatal("legacy import", got, err)
	}
	if newID, err := device.LoadIdentity(t.Context(), f.dst); err != nil || newID.ID != id.ID {
		t.Fatal("existing identity was not reused", err)
	}
	if _, err := os.Stat(filepath.Join(f.dst, bindingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected enrollment")
	}
}

func TestBindingValidationIsLocalAndFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		want   error
	}{
		{"wrong server", func(m map[string]any) { m["server"] = "https://other.example.test" }, errServer},
		{"wrong device", func(m map[string]any) { m["device_id"] = "dev-" + strings.Repeat("0", 64) }, errBinding},
		{"invalid tenant", func(m map[string]any) { m["tenant_id"] = "../synthetic-tenant" }, errBinding},
		{"invalid peer", func(m map[string]any) { m["server_identity"].(map[string]any)["public_key"] = "AAAA" }, errBinding},
		{"disabled", func(m map[string]any) { m["enabled"] = false }, errBinding},
		{"generation", func(m map[string]any) { delete(m, "generation") }, errBinding},
		{"fingerprint", func(m map[string]any) { m["fp"] = "synthetic-invalid" }, errBinding},
		{"unknown data", func(m map[string]any) { m["extra"] = "synthetic-value" }, errBinding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			classicConfig(t, f)
			bound(t, f.connect)
			var record map[string]any
			if err := json.Unmarshal(read(t, filepath.Join(f.connect, bindingFile)), &record); err != nil {
				t.Fatal(err)
			}
			tc.change(record)
			put(t, f.connect, bindingFile, encode(t, record))
			before := contents(t, f.connect)
			rejected(t, "", f.dst, origin, tc.want)
			if !reflect.DeepEqual(before, contents(t, f.connect)) {
				t.Fatal("original changed during validation")
			}
		})
	}
}

func TestMissingOrCorruptState(t *testing.T) {
	f := setup(t)
	bound(t, f.connect)
	key := filepath.Join(f.connect, identityFile)
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	rejected(t, "", f.dst, origin, errBinding)
	if _, err := os.Lstat(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source key was recreated")
	}
	put(t, f.connect, identityFile, []byte(`{"version":2,"private_key":"AAAA"}`))
	rejected(t, f.connect, f.dst, origin, errIdentity)
	put(t, f.connect, identityFile, bytes.Repeat([]byte{' '}, 16<<10+1))
	rejected(t, f.connect, f.dst, origin, errFile)
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	bound(t, f.connect)
	put(t, f.connect, receiptFile, read(t, filepath.Join(f.connect, bindingFile)))
	rejected(t, "", f.dst, origin, nil)
	if err := os.Remove(filepath.Join(f.connect, bindingFile)); err != nil {
		t.Fatal(err)
	}
	put(t, f.connect, receiptFile, []byte(`{"generation":"pending"}`))
	rejected(t, "", f.dst, origin, nil)
}

func TestRefuseBusyAndCanceledImport(t *testing.T) {
	f := setup(t)
	bound(t, f.connect)
	for _, name := range lockNames {
		lock, err := filelock.Acquire(t.Context(), filepath.Join(f.connect, name))
		if err != nil {
			t.Fatal(err)
		}
		rejected(t, f.connect, f.dst, origin, errBusy)
		lock.Close()
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Import(ctx, f.connect, f.dst, origin); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation", err)
	}
	if _, err := Import(t.Context(), f.connect, f.dst, origin); err != nil {
		t.Fatal("retry after lock release", err)
	}
}

func TestPrivateStateAndPaths(t *testing.T) {
	f := setup(t)
	bound(t, f.connect)
	if runtime.GOOS != "windows" {
		for _, name := range []string{identityFile, bindingFile} {
			path := filepath.Join(f.connect, name)
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
			rejected(t, f.connect, f.dst, origin, errFile)
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Link(filepath.Join(f.connect, identityFile), filepath.Join(f.home, "alias")); err != nil {
		t.Fatal(err)
	}
	rejected(t, f.connect, f.dst, origin, errFile)
	if err := os.Remove(filepath.Join(f.home, "alias")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, name := range []string{"hosted", "identity-v2", identityFile, bindingFile, "identity-v2/identity.lock", "hosted/relay.lock"} {
		path := filepath.Join(f.connect, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			put(t, f.connect, name, nil)
		}
		if err := os.Rename(path, path+".actual"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path+".actual", path); err != nil {
			t.Fatal(err)
		}
		rejected(t, f.connect, f.dst, origin, nil)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".actual", path); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(f.home, "alias")
	if err := os.Symlink(f.connect, link); err != nil {
		t.Fatal(err)
	}
	rejected(t, link, f.dst, origin, errPath)
	rejected(t, f.connect, filepath.Join(link, "new"), origin, errDestination)
}

func TestBackupIntegrity(t *testing.T) {
	f := setup(t)
	bound(t, f.connect)
	if _, err := Import(t.Context(), f.connect, f.dst, origin); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{checksums, filepath.Join(backupDir, manifestFile), filepath.Join(backupDir, bindingFile), filepath.Join(backupDir, identityFile)} {
		path := filepath.Join(f.dst, name)
		original := read(t, path)
		put(t, f.dst, name, append(original, ' '))
		if got, err := Inspect(f.dst); !errors.Is(err, errBackup) || got != (Result{}) {
			t.Fatal("damaged backup", name, got, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := LockSource(t.Context(), f.dst); !errors.Is(err, errBackup) {
			t.Fatal("incomplete backup", name, err)
		}
		put(t, f.dst, name, original)
	}
	if err := os.Remove(filepath.Join(f.connect, bindingFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := LockSource(t.Context(), f.dst); !errors.Is(err, errChanged) {
		t.Fatal("source unbound after publication", err)
	}
}

func TestWorkspaceLimits(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	for _, raw := range [][]byte{[]byte("- '~/work/private'"), []byte("- '~/work'"), []byte("[]\n---\n[]"), []byte("- false")} {
		put(t, f.classic, denyFile, raw)
		rejected(t, f.classic, f.dst, origin, errWorkspace)
	}
	put(t, f.classic, denyFile, []byte("[]"))
	original := read(t, filepath.Join(f.classic, configFile))
	for _, dir := range []string{f.home, f.classic, filepath.Dir(f.dst), filepath.Join(f.home, "missing")} {
		put(t, f.classic, configFile, bytes.ReplaceAll(original, encode(t, f.work), encode(t, dir)))
		rejected(t, f.classic, f.dst, origin, errWorkspace)
	}
	put(t, f.classic, configFile, []byte("node: synthetic-broken"))
	rejected(t, f.classic, f.dst, origin, nil)
}
