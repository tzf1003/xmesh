package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saasmigrate"
)

type switchTest struct {
	ops                 switchOps
	old                 saasdaemon.Classic
	server, state, work string
	actions             []string
	oldLock             *os.File
}

func newSwitchTest(t *testing.T, server string) *switchTest {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(k, home)
	}
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", "")
	root, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(root, home+string(filepath.Separator)) {
		t.Fatal("expected private test home")
	}
	sum := sha256.Sum256([]byte(server))
	f := &switchTest{server: server, work: filepath.Join(home, "Shared Projects"), state: filepath.Join(root, "xmesh-saas", fmt.Sprintf("%x", sum[:16]))}
	f.old = saasdaemon.Classic{Name: "xmesh-demo", Source: filepath.Join(root, "xmesh", "demo"), Digest: strings.Repeat("a", 64), Running: true, Enabled: true}
	for _, dir := range []string{f.work, f.old.Source} {
		if err := privdir.Ensure(dir); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf("schema_version: 2\nnode: {name: demo, roles: [agent]}\nmesh: {lan: {enabled: true}}\nagent:\n  default_cwd: %q\n  cwd_policy: {allow: [%q]}\n", f.work, f.work)
	if err := os.WriteFile(filepath.Join(f.old.Source, "xmesh.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	oldLock := filepath.Join(f.old.Source, "device-runtime.lock")
	f.oldLock, err = filelock.Acquire(t.Context(), oldLock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if f.oldLock != nil {
			f.oldLock.Close()
		}
	})
	f.ops = switchOps{
		find: func(_ context.Context, source string) (saasdaemon.Classic, error) {
			if source != "" && source != f.old.Source {
				t.Fatal("wrong service selected")
			}
			return f.old, nil
		},
		validate: func(o saasdaemon.Classic, _ context.Context) error {
			if o != f.old {
				t.Fatal("lost original service flags")
			}
			return nil
		},
		suspend: func(o saasdaemon.Classic, ctx context.Context, record func() error) error {
			if f.oldLock == nil || o != f.old {
				return errors.New("unexpected old service state")
			}
			if err := record(); err != nil {
				return err
			}
			f.actions = append(f.actions, "suspend")
			err := f.oldLock.Close()
			f.oldLock = nil
			return err
		},
		restore: func(o saasdaemon.Classic, ctx context.Context) error {
			f.actions = append(f.actions, "restore")
			if o != f.old || f.oldLock != nil {
				return errors.New("original service changed")
			}
			wait, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			var err error
			f.oldLock, err = filelock.Acquire(wait, oldLock)
			return err
		},
		vacant: func(context.Context, string, string) error { return nil },
		start:  func(context.Context, string, string) error { f.actions = append(f.actions, "start"); return nil },
		stop:   func(context.Context, string, string) error { f.actions = append(f.actions, "stop"); return nil },
		ready:  func(context.Context, string, string) error { f.actions = append(f.actions, "ready"); return nil },
	}
	return f
}

func (f *switchTest) run(ctx context.Context, input string, args ...string) (string, error) {
	var out bytes.Buffer
	err := runCLI(ctx, append(args, "--server", f.server), strings.NewReader(input), &out, f.ops)
	return out.String(), err
}

func (f *switchTest) bindLocal(t *testing.T) {
	t.Helper()
	id, err := device.LoadIdentity(t.Context(), f.old.Source)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b := hostwire.Binding{Server: f.server, DeviceID: id.ID, TenantID: "t-0123456789abcdef", Peer: peer.Document("xmesh-server"), FP: hostwire.Fingerprint(peer.TLSCertificate().Leaf)}
	data, err := json.Marshal(struct {
		hostwire.Binding
		Generation string `json:"generation"`
		Enabled    bool   `json:"enabled"`
	}{b, "switch-test", true})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.old.Source, "hosted")
	if err := privdir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "binding.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchPreviewConsentAndRecovery(t *testing.T) {
	f := newSwitchTest(t, "https://example.invalid")
	ctx := t.Context()
	out, err := f.run(ctx, "", "switch", "--dry-run")
	if err != nil || !strings.Contains(out, "配对码") || !strings.Contains(out, f.work) {
		t.Fatal("preview", out, err)
	}
	if _, err := os.Stat(filepath.Dir(f.state)); !os.IsNotExist(err) {
		t.Fatal("preview wrote state")
	}
	pairErr := errors.New("pairing expired")
	f.ops.pair = func(context.Context, string, io.Writer) (hostwire.Link, string, error) {
		if f.oldLock == nil {
			t.Fatal("pairing after service interruption")
		}
		return hostwire.Link{}, "", pairErr
	}
	if _, err := f.run(ctx, "", "switch"); !errors.Is(err, pairErr) || len(f.actions) != 0 {
		t.Fatal("pairing", err, f.actions)
	}
	f.bindLocal(t)
	if _, err := f.run(ctx, "n\n", "switch"); err == nil || len(f.actions) != 0 {
		t.Fatal("declined switch")
	}
	failed := errors.New("management unavailable")
	ready := f.ops.ready
	f.ops.ready = func(context.Context, string, string) error { return failed }
	if _, err := f.run(ctx, "y\n", "switch"); !errors.Is(err, failed) || !slices.Equal(f.actions, []string{"suspend", "start", "stop", "restore"}) {
		t.Fatal("online check", f.actions, err)
	}
	f.actions = nil
	f.ops.ready = ready
	if _, err := f.run(ctx, "y\n", "switch"); err != nil || !slices.Equal(f.actions, []string{"suspend", "start", "ready"}) {
		t.Fatal("retry", err, f.actions)
	}
	f.actions = nil
	if _, err := f.run(ctx, "", "switch"); err != nil || !slices.Equal(f.actions, []string{"ready"}) {
		t.Fatal("idempotent switch", err, f.actions)
	}
	if _, err := f.run(ctx, "", "rollback", "--dry-run"); err != nil || len(f.actions) != 1 {
		t.Fatal(err)
	}
	if _, err := f.run(ctx, "y\n", "rollback"); err != nil || !slices.Equal(f.actions, []string{"ready", "stop", "restore"}) {
		t.Fatal("rollback", err, f.actions)
	}
	if _, err := f.run(ctx, "", "rollback"); err != nil || len(f.actions) != 3 {
		t.Fatal("repeat rollback", err, f.actions)
	}
}

func TestSwitchRechecksBeforeStopping(t *testing.T) {
	f := newSwitchTest(t, "https://example.invalid")
	f.bindLocal(t)
	// Simulate a configuration change while the operator was reading the prompt.
	f.ops.vacant = func(context.Context, string, string) error {
		path := filepath.Join(f.old.Source, "xmesh.yaml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return os.WriteFile(path, append(data, '\n'), 0600)
	}
	if _, err := f.run(t.Context(), "y\n", "switch"); err == nil || len(f.actions) != 0 {
		t.Fatal("changed inputs interrupted service", err, f.actions)
	}
	if _, err := os.Stat(f.state + ".switch.json"); !os.IsNotExist(err) {
		t.Fatal("stale recovery record")
	}
}

func TestSwitchRespectsOperatorChangeAndRecoversPartialStop(t *testing.T) {
	f := newSwitchTest(t, "https://example.invalid")
	f.bindLocal(t)
	stale := errors.New("service changed during confirmation")
	f.ops.suspend = func(saasdaemon.Classic, context.Context, func() error) error { return stale }
	if _, err := f.run(t.Context(), "y\n", "switch"); !errors.Is(err, stale) || len(f.actions) != 0 {
		t.Fatal("overwrote operator change", err, f.actions)
	}
	if _, err := os.Stat(f.state + ".switch.json"); !os.IsNotExist(err) {
		t.Fatal("unexpected recovery record")
	}
	failed := errors.New("interrupted after stop")
	f.ops.suspend = func(_ saasdaemon.Classic, _ context.Context, record func() error) error {
		if err := record(); err != nil {
			return err
		}
		r, err := readSwitch(f.state, f.server)
		if err != nil || r.Phase != suspending || r.Old != f.old {
			t.Fatal("missing recovery record before stop", err)
		}
		f.oldLock.Close()
		f.oldLock = nil
		return failed
	}
	if _, err := f.run(t.Context(), "y\n", "switch"); !errors.Is(err, failed) || f.oldLock == nil || !slices.Equal(f.actions, []string{"restore"}) {
		t.Fatal("partial stop recovery", err, f.actions)
	}
}

func TestSwitchCancellationAndInterruptedRollback(t *testing.T) {
	f := newSwitchTest(t, "https://example.invalid")
	f.bindLocal(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.ops.start = func(context.Context, string, string) error { cancel(); return ctx.Err() }
	stop := f.ops.stop
	f.ops.stop = func(context.Context, string, string) error { return errors.New("still running") }
	if _, err := f.run(ctx, "y\n", "switch"); !errors.Is(err, context.Canceled) || f.oldLock != nil || !strings.Contains(err.Error(), "rollback") {
		t.Fatal("unsafe recovery", err, f.actions)
	}
	if _, err := f.run(t.Context(), "y\n", "switch"); err == nil || len(f.actions) != 1 {
		t.Fatal("overwrote pending recovery")
	}
	f.ops.stop = stop
	if _, err := f.run(t.Context(), "y\n", "rollback"); err != nil || f.oldLock == nil {
		t.Fatal("retry rollback", err)
	}
	r, err := readSwitch(f.state, f.server)
	if err != nil || r.Phase != restored {
		t.Fatal("restore receipt", err)
	}
}

func TestSwitchImmediateLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "switch.lock")
	first, err := acquireSwitchLock(t.Context(), path, 0)
	if err != nil {
		t.Fatal("fresh lock must get a first attempt", err)
	}
	defer first.Close()
	if second, err := acquireSwitchLock(t.Context(), path, 0); err == nil {
		second.Close()
		t.Fatal("contended lock acquired")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := acquireSwitchLock(canceled, path, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation", err)
	}
}

func TestSwitchRejectsForeignStateAndConcurrentCutover(t *testing.T) {
	f := newSwitchTest(t, "https://example.invalid")
	if err := privdir.Ensure(filepath.Dir(f.state)); err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(t.Context(), f.state+".switch.lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t.Context(), "y\n", "switch"); err == nil {
		t.Fatal("concurrent switch accepted")
	}
	lock.Close()
	f.bindLocal(t)
	other := filepath.Join(filepath.Dir(f.state), "other-platform")
	guard, err := lockClassic(t.Context(), other, f.old.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t.Context(), "y\n", "switch"); err == nil || len(f.actions) != 0 {
		t.Fatal("two platforms tried to suspend the same node", err, f.actions)
	}
	guard.Close()
	if err := privdir.Ensure(f.state); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"switch", "rollback"} {
		if _, err := f.run(t.Context(), "y\n", action); err == nil || len(f.actions) != 0 {
			t.Fatal("existing installation touched")
		}
	}
}

// conformance: CON-SAAS-04
func TestSwitchToManagedAgentAndBack(t *testing.T) {
	for _, bound := range []bool{true, false} {
		t.Run(fmt.Sprintf("bound-%v", bound), func(t *testing.T) { testManagedSwitch(t, bound) })
	}
}

func testManagedSwitch(t *testing.T, bound bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	origin := "https://" + server.Listener.Addr().String()
	f := newSwitchTest(t, origin)
	for _, k := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_UNLIMITED_TENANTS_FILE", "XMESH_SAAS_CI_ALLOWED_REPOS", "XMESH_SAAS_CI_GITHUB_TOKEN"} {
		t.Setenv(k, "")
	}
	ca := httptest.NewTLSServer(http.NotFoundHandler())
	cert, fp := ca.TLS.Certificates[0], hostwire.Fingerprint(ca.Certificate())
	ca.Close()
	platform, err := hosted.Open(ctx, hosted.Options{Dir: t.TempDir(), Issuer: origin, Fingerprint: fp, Scopes: []string{"devices:read", "fs:read:*"}})
	if err != nil {
		t.Fatal(err)
	}
	defer platform.Close()
	platform.EnableDeviceWebSocket(cert)
	server.Config.Handler = platform
	server.TLS = hosted.TLS(cert)
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	post := func(path string, body any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var obj map[string]any
		if res.StatusCode/100 != 2 || json.NewDecoder(res.Body).Decode(&obj) != nil {
			t.Fatalf("%s %d", path, res.StatusCode)
		}
		return obj
	}
	post("/v1/signup", map[string]string{"email": "switch@example.test", "pass" + "word": rand.Text()})
	invitation, _ := post("/v1/bootstrap", struct{}{})["url"].(string)
	link, err := hostwire.ParseLink(invitation)
	if err != nil {
		t.Fatal(err)
	}
	id, err := device.LoadIdentity(ctx, f.old.Source)
	if err != nil {
		t.Fatal(err)
	}
	if bound {
		if _, err := hostclient.Bind(ctx, f.old.Source, link, "demo"); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	f.ops.pair = func(context.Context, string, io.Writer) (hostwire.Link, string, error) {
		calls++
		if f.oldLock == nil || calls > 1 || bound {
			t.Fatal("unexpected pairing")
		}
		return link, "switch@example.test", nil
	}
	var stop context.CancelFunc
	var exit chan error
	f.ops.start = func(_ context.Context, origin, state string) error {
		var background context.Context
		background, stop = context.WithCancel(ctx)
		exit = make(chan error, 1)
		go func() {
			exit <- run(background, []string{"connector", "run", "--server", origin}, strings.NewReader(""), io.Discard)
		}()
		return nil
	}
	defer func() {
		if stop != nil {
			stop()
			<-exit
		}
	}()
	f.ops.ready = func(ctx context.Context, _, state string) error { return waitManagementIPC(ctx, state) }
	f.ops.stop = func(context.Context, string, string) error {
		stop()
		stop = nil
		err := <-exit
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	}
	for i := 0; i < 2; i++ {
		out, err := f.run(ctx, "y\n", "switch", "--readonly", "--route", "relay")
		if err != nil || !strings.Contains(out, "管理连接在线") {
			t.Fatal("switch", i, err)
		}
		if strings.Contains(out, invitation) {
			t.Fatal("invitation printed")
		}
		grant, err := readConsent(f.state, origin)
		if err != nil || grant.Device != id.ID || grant.Pin != fp || grant.Workspace != f.work || grant.ReadOnly || !saasagent.IsReadOnly(f.state, grant.Tenant) || !grant.Terminal || !grant.DeviceFiles {
			t.Fatal("grant mismatch", err)
		}
		if release, err := saasmigrate.LockSource(ctx, f.state); err == nil {
			release()
			t.Fatal("legacy identity available to another process")
		}
		reply := post("/v1/agent", map[string]any{"device_id": id.ID, "action": "status", "input": struct{}{}})
		if status, ok := reply["result"].(map[string]any); !ok || status["terminal_allowed"] != false {
			t.Fatal("expected a read-only Agent with terminal disabled")
		}
		if _, err = f.run(ctx, "y\n", "rollback"); err != nil || f.oldLock == nil {
			t.Fatal("restore", i, err)
		}
		if _, err := os.Stat(filepath.Join(f.state, "consent.json")); err != nil {
			t.Fatal("lost authorization")
		}
	}
}
