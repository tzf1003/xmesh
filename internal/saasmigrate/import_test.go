package saasmigrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

const (
	origin = "https://mesh.example.test:8443"
	tenant = "t-0123456789abcdef"
)

type fixture struct{ home, root, classic, connect, dst, work string }

func setup(t *testing.T) fixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", "")
	root, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(root, home+string(filepath.Separator)) {
		t.Fatal("test configuration escaped its temporary home")
	}
	sum := sha256.Sum256([]byte(origin))
	id := fmt.Sprintf("%x", sum[:16])
	f := fixture{home, root, filepath.Join(root, "xmesh", "demo"), filepath.Join(root, "xmesh-connect", id), filepath.Join(root, "xmesh-saas", id), filepath.Join(home, "work")}
	for _, dir := range []string{f.work, filepath.Dir(f.dst)} {
		mkdir(t, dir)
	}
	return f
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := privdir.Ensure(path); err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, name)
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func bound(t *testing.T, dir string) hostwire.Binding {
	t.Helper()
	mkdir(t, dir)
	id, err := device.LoadIdentity(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b := hostwire.Binding{Server: origin, DeviceID: id.ID, TenantID: tenant, Peer: peer.Document("xmesh-server"), FP: hostwire.Fingerprint(peer.TLSCertificate().Leaf)}
	put(t, dir, bindingFile, encode(t, struct {
		hostwire.Binding
		Generation string `json:"generation"`
		Enabled    bool   `json:"enabled"`
	}{b, "generation-one", true}))
	return b
}

func classicConfig(t *testing.T, f fixture) {
	t.Helper()
	mkdir(t, f.classic)
	put(t, f.classic, denyFile, []byte("- '~/.ssh'\n"))
	put(t, f.classic, configFile, []byte(fmt.Sprintf(`schema_version: 2
node: {name: demo, roles: [agent, gateway]}
gateway: {listen: '127.0.0.1:8080'}
mesh: {lan: {enabled: true}}
agent:
  default_cwd: %q
  cwd_policy: {allow: [%q], deny_file: %q}
  authz:
    'tag:*': {tools: ['*'], backends: ['*']}
  backends:
    sample: {transport: stdio, command: [tool, synthetic-private-arg], policy: shared}
ci:
  accounts: [{id: demo, login: synthetic-login}]
`, f.work, f.work, filepath.Join(f.classic, denyFile))))
}

// Record file bytes, modes, modification times and the complete path set.
func contents(t *testing.T, root string) map[string]string {
	t.Helper()
	result := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		var data []byte
		if info.Mode().IsRegular() {
			data = read(t, path)
		}
		// Directory timestamps and the timestamps of empty synchronization
		// files can be refreshed when Windows releases a file handle. Check
		// all names, modes and contents, plus the mtime of every data file.
		stamp := info.ModTime().UnixNano()
		if runtime.GOOS == "windows" && (info.IsDir() || info.Size() == 0 && strings.HasSuffix(entry.Name(), ".lock")) {
			stamp = 0
		}
		result[path] = fmt.Sprintf("%v %v %x", info.Mode(), stamp, sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestClassicImportAndRestart(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	b := bound(t, f.classic)
	for _, name := range []string{"device-runtime.lock", "hosted/relay.lock", "hosted/bind-operation.lock", "hosted/binding.lock", "xmesh.yaml.xmesh.lock"} {
		put(t, f.classic, name, nil)
	}
	for _, name := range []string{"identity-v2/trust.json", "ci-accounts/demo", "pats/onboarding.token", "oauth/clients.json", "lan/peers.json", "audit/events.log"} {
		put(t, f.classic, name, []byte("synthetic-unrelated"))
	}
	before := contents(t, f.classic)
	want := Result{true, f.work, f.classic}
	if got, err := Import(t.Context(), "", f.dst, origin); err != nil || got != want {
		t.Fatal("classic import", got, err)
	}
	got, err := Inspect(f.dst)
	if err != nil || got != want {
		t.Fatal("inspect after restart", got, err)
	}
	var cfg saaswire.Config
	if !saaswire.Decode(read(t, filepath.Join(f.dst, tenant, "agent.json")), &cfg) || !cfg.Valid() || cfg.Access != "readonly" || cfg.Directory != "." {
		t.Fatal("unexpected initial tenant access")
	}
	for path := range contents(t, f.dst) {
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.IsDir() {
			if !privateDir(path) {
				t.Fatal("directory permissions", path)
			}
			continue
		}
		raw := read(t, path)
		if !st.Mode().IsRegular() || bytes.Contains(raw, []byte("synthetic-")) || bytes.Contains(raw, []byte("tag:*")) {
			t.Fatal("unexpected migrated content", path)
		}
	}
	for _, name := range []string{identityFile, bindingFile} {
		original := read(t, filepath.Join(f.classic, name))
		if !bytes.Equal(original, read(t, filepath.Join(f.dst, backupDir, name))) || !bytes.Equal(original, read(t, filepath.Join(f.dst, name))) {
			t.Fatal("backup or published state differs", name)
		}
	}
	for _, name := range []string{configFile, "ci-accounts", "identity-v2/trust.json", "consent.json", "pats", receiptFile} {
		if _, err := os.Lstat(filepath.Join(f.dst, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected file", name)
		}
	}
	// Reopen after leaving the import flow. Legacy and SaaS clients contend
	// on the original locks until the SaaS process releases them.
	release, err := LockSource(t.Context(), f.dst)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if resumed, err := hostclient.Resume(t.Context(), f.dst); err != nil || !reflect.DeepEqual(resumed, b) {
		t.Fatal("destination failed local binding validation", err)
	}
	for _, name := range []string{"device-runtime.lock", "hosted/relay.lock", "identity-v2/identity.lock"} {
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		lock, err := filelock.Acquire(ctx, filepath.Join(f.classic, name))
		cancel()
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("missing lifetime exclusion", name, err)
		}
	}
	if _, err := LockSource(t.Context(), f.dst); !errors.Is(err, errBusy) {
		t.Fatal("second instance", err)
	}
	release()
	if after := contents(t, f.classic); !reflect.DeepEqual(before, after) {
		diffSnapshot(t, before, after)
		t.Fatal("legacy state changed")
	}
	reopen, err := LockSource(t.Context(), f.dst)
	if err != nil {
		t.Fatal(err)
	}
	reopen()
}

func TestFreshInstallAndFirstPairing(t *testing.T) {
	f := setup(t)
	for _, dir := range []string{f.dst, f.work} {
		if got, err := Inspect(dir); err != nil || got != (Result{}) {
			t.Fatal("fresh inspect", got, err)
		}
		release, err := LockSource(t.Context(), dir)
		if err != nil || release == nil {
			t.Fatal("fresh installation", err)
		}
		release()
	}
	if _, err := Import(t.Context(), "", f.dst, origin); !errors.Is(err, errMissing) {
		t.Fatal("empty discovery", err)
	}
	classicConfig(t, f)
	before := contents(t, f.classic)
	got, err := Import(t.Context(), "", f.dst, origin)
	if err != nil || got != (Result{false, f.work, f.classic}) {
		t.Fatal("configuration import", got, err)
	}
	release, err := LockSource(t.Context(), f.dst)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, name := range []string{"identity-v2", "hosted", "consent.json"} {
		if _, err := os.Lstat(filepath.Join(f.dst, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("premature first-pairing state", name)
		}
	}
	bound(t, f.dst)
	if again, err := Inspect(f.dst); err != nil || again != got || !reflect.DeepEqual(before, contents(t, f.classic)) {
		t.Fatal("first pairing changed the snapshot or source", err)
	}
}

func TestConnectDiscoveryAndExclusivePublication(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	bound(t, f.connect)
	put(t, f.connect, "connect.lock", nil)
	before := contents(t, f.connect)
	var wg sync.WaitGroup
	var results [2]Result
	var errs [2]error
	for i := range results {
		wg.Go(func() { results[i], errs[i] = Import(t.Context(), "", f.dst, origin) })
	}
	wg.Wait()
	success := 0
	for i, err := range errs {
		if err == nil {
			success++
			if results[i] != (Result{true, "", f.connect}) {
				t.Fatal("wrong origin or workspace")
			}
		} else if !errors.Is(err, errBusy) && !errors.Is(err, errDestination) {
			t.Fatal(err)
		}
	}
	if after := contents(t, f.connect); success != 1 || !reflect.DeepEqual(before, after) {
		diffSnapshot(t, before, after)
		t.Fatal("expected a single publication with the original intact", errs)
	}
	installed := contents(t, f.dst)
	if _, err := Import(t.Context(), f.connect, f.dst, origin); !errors.Is(err, errDestination) || !reflect.DeepEqual(installed, contents(t, f.dst)) {
		t.Fatal("repeat import", err)
	}
	lock, err := filelock.Acquire(t.Context(), filepath.Join(f.connect, "connect.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := LockSource(t.Context(), f.dst); !errors.Is(err, errBusy) {
		t.Fatal("legacy restart after publication", err)
	}
}

func diffSnapshot(t *testing.T, before, after map[string]string) {
	t.Helper()
	for path, original := range before {
		if v := after[path]; v != original {
			t.Logf("fixture %q metadata or digest changed: %s to %s", filepath.Base(path), original, v)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Logf("unexpected fixture %q", filepath.Base(path))
		}
	}
}
