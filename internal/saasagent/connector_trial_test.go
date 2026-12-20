package saasagent_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"github.com/zalando/go-keyring"
)

type trialAgent struct {
	fixture
	opt                          saasagent.Options
	dir                          string
	probeOffline, controlOffline atomic.Bool
	cancel                       context.CancelFunc
	done                         chan error
	requestID                    int
}

func holdPort(t *testing.T) (net.Listener, int) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, l.Addr().(*net.TCPAddr).Port
}

func newTrialAgent(t *testing.T) *trialAgent {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_UNLIMITED_TENANTS_FILE", "XMESH_SAAS_CI_ALLOWED_REPOS", "XMESH_SAAS_CI_GITHUB_TOKEN", "XMESH_CONTROL_KEY_FILE"} {
		t.Setenv(name, "")
	}
	example := httptest.NewTLSServer(http.NotFoundHandler())
	cert := example.TLS.Certificates[0]
	fp := hostwire.Fingerprint(example.Certificate())
	example.Close()
	srv := httptest.NewUnstartedServer(nil)
	origin := "https://" + srv.Listener.Addr().String()
	p, err := hosted.Open(t.Context(), hosted.Options{Dir: t.TempDir(), Issuer: origin, Fingerprint: fp, Scopes: []string{"devices:read", "sys:*", "fs:*"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	p.EnableDeviceWebSocket(cert)
	a := &trialAgent{}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.probeOffline.Load() && strings.HasSuffix(r.URL.Path, "/negotiate") || a.controlOffline.Load() && strings.HasSuffix(r.URL.Path, "/agent") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		p.ServeHTTP(w, r)
	})
	srv.TLS = hosted.TLS(cert)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.Timeout = 8 * time.Second
	client.Jar, _ = cookiejar.New(nil)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a.fixture = fixture{t, client, origin, map[string]string{"email": "trial@example.test", "password": rand.Text()}}
	a.request("/v1/signup", a.login, 200)
	var invite struct{ URL string }
	if json.Unmarshal(a.request("/v1/bootstrap", struct{}{}, 201), &invite) != nil {
		t.Fatal("bootstrap")
	}
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := filepath.EvalSymlinks(t.TempDir())
	work, _ := filepath.EvalSymlinks(t.TempDir())
	b, err := hostclient.Bind(t.Context(), state, link, "desktop")
	if err != nil {
		t.Fatal(err)
	}
	a.opt = saasagent.Options{State: state, Workspace: work, Binding: b, Name: "desktop", Version: "test", ReadOnly: true, Route: hostwire.Route{Kind: "relay"}, Output: io.Discard}
	a.dir = filepath.Join(state, b.TenantID)
	if err := os.MkdirAll(a.dir, 0700); err != nil {
		t.Fatal(err)
	}
	l, port := holdPort(t)
	l.Close()
	cfg := saaswire.Config{Revision: 2, Directory: ".", Access: "readonly", RetentionDays: 30, ConnectorPort: port}
	if err := saasagent.WritePrivate(filepath.Join(a.dir, "agent.json"), cfg); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = client.Transport
	t.Cleanup(func() { http.DefaultTransport = old })
	t.Cleanup(func() {
		if a.done != nil {
			a.stop()
		}
	})
	return a
}

func (a *trialAgent) start() {
	ctx, cancel := context.WithCancel(saasquic.WithLoopback(a.t.Context()))
	done := make(chan error, 1)
	a.cancel, a.done = cancel, done
	go func() { done <- saasagent.Run(ctx, a.opt) }()
}

func (a *trialAgent) exit() error {
	a.t.Helper()
	defer a.cancel()
	select {
	case err := <-a.done:
		a.done = nil
		return err
	case <-time.After(6 * time.Second):
		a.t.Fatal("Agent did not exit")
		return nil
	}
}

func (a *trialAgent) stop() {
	a.t.Helper()
	a.cancel()
	if err := a.exit(); err != nil && !errors.Is(err, context.Canceled) {
		a.t.Fatalf("unexpected Agent exit: %v", err)
	}
}

func (a *trialAgent) online() {
	a.t.Helper()
	wait(a.t, func() bool {
		select {
		case err := <-a.done:
			a.done <- err
			a.t.Fatalf("early Agent exit: %v", err)
		default:
		}
		_, err := os.Stat(filepath.Join(a.opt.State, "runtime.json"))
		return err == nil
	})
}

func (a *trialAgent) ipc(action string) saasagent.ConnectorStatus {
	a.t.Helper()
	var st saasagent.ConnectorStatus
	if err := saasdaemon.CallIPC(a.t.Context(), a.opt.State, "connector."+action, &st); err != nil {
		a.t.Fatal(err)
	}
	return st
}

func (a *trialAgent) ready(port int) {
	a.t.Helper()
	want := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
	wait(a.t, func() bool {
		st := a.ipc("status")
		return st.Running && st.State == "ready" && st.URL == want
	})
	res, err := a.client.Get(strings.TrimSuffix(want, "/mcp") + "/healthz")
	if err != nil {
		a.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		a.t.Fatalf("listener health: %d", res.StatusCode)
	}
}

func (a *trialAgent) committed() saaswire.Config {
	a.t.Helper()
	var cfg saaswire.Config
	raw, err := os.ReadFile(filepath.Join(a.dir, "agent.json"))
	if err != nil || json.Unmarshal(raw, &cfg) != nil || !cfg.Valid() {
		a.t.Fatal("invalid committed config")
	}
	return cfg
}

func (a *trialAgent) stage(port, days int) saaswire.Config {
	a.t.Helper()
	cfg := a.committed()
	cfg.ConnectorPort, cfg.RetentionDays = port, days
	a.requestID++
	raw := a.request("/v1/agent", map[string]any{"device_id": a.opt.Binding.DeviceID, "action": "config.apply", "request_id": fmt.Sprintf("%032x", a.requestID), "input": cfg}, 200)
	var plan struct{ Result saasagent.ConfigPlan }
	if json.Unmarshal(raw, &plan) != nil || !plan.Result.RestartRequired || plan.Result.Revision != cfg.Revision+1 {
		a.t.Fatal("expected a staged restart")
	}
	a.stop()
	cfg.Revision++
	return cfg
}

func TestConnectorConsentSurvivesFirstProbeFailure(t *testing.T) {
	a := newTrialAgent(t)
	a.probeOffline.Store(true)
	a.start()
	a.online()
	b := a.opt.Binding
	var response struct{ Result saasagent.ConnectorStatus }
	raw := a.request("/v1/devices/"+b.DeviceID+"/connector", map[string]any{"device_id": b.DeviceID, "action": "connector.enable", "input": struct{}{}}, 200)
	if json.Unmarshal(raw, &response) != nil || response.Result.State != "authorizing" {
		t.Fatal("expected pending consent")
	}
	u, err := url.Parse(response.Result.AuthorizationURL)
	if err != nil || u.Scheme+"://"+u.Host != a.origin {
		t.Fatal("invalid test issuer")
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(a.request(u.RequestURI(), nil, 200))
	if len(csrf) != 2 {
		t.Fatal("missing consent form")
	}
	form := url.Values{"csrf": {string(csrf[1])}, "consent": {"yes"}}
	for key, value := range a.login {
		form.Set(key, value)
	}
	a.client.CheckRedirect = nil
	a.request(u.RequestURI(), form, 200)
	wait(t, func() bool { return a.ipc("status").Error == "platform_unavailable" })
	var pref struct {
		Server, Device, Pin string
		Enabled             bool
	}
	data, err := os.ReadFile(filepath.Join(a.dir, "connector-enabled.json"))
	if err != nil || json.Unmarshal(data, &pref) != nil || !pref.Enabled || pref.Server != b.Server || pref.Device != b.DeviceID || pref.Pin != b.FP {
		t.Fatal("approved binding missing after first probe failure")
	}
	a.stop()
	a.probeOffline.Store(false)
	a.start()
	a.online()
	a.ready(a.committed().ConnectorPort)
	if a.ipc("disable").Enabled {
		t.Fatal("disable failed")
	}
	a.stop()
	a.start()
	a.online()
	if a.ipc("status").State != "disabled" {
		t.Fatal("disable did not persist")
	}
}

func TestConnectorTrialPortConflict(t *testing.T) {
	a := newTrialAgent(t)
	a.opt.Login = testLogin{a.oauth(a.opt.Binding.TenantID), rand.Text() + rand.Text()}
	old := a.committed()
	a.start()
	a.online()
	a.ready(old.ConnectorPort)
	hold, port := holdPort(t)
	desired := old
	desired.ConnectorPort = port
	type record = map[string]any
	control := func(in record) record {
		t.Helper()
		var out record
		if json.Unmarshal(a.request("/v1/control", in, 200), &out) != nil {
			t.Fatal("invalid control reply")
		}
		return out
	}
	saved := control(record{"op": "save", "kind": "template", "data": record{"name": "fixed port", "config": desired}})
	job := control(record{"op": "deploy", "kind": "template", "id": saved["item"].(record)["id"], "revision": 1, "devices": []string{a.opt.Binding.DeviceID}, "input": record{}})
	id := job["items"].([]any)[0].(record)["id"]
	if err := a.exit(); !errors.Is(err, saasagent.ErrRelaunch) {
		t.Fatalf("expected staged restart, got %v", err)
	}
	a.start()
	if err := a.exit(); !errors.Is(err, saasagent.ErrRelaunch) {
		t.Fatalf("expected rollback relaunch, got %v", err)
	}
	a.start()
	a.online()
	a.ready(old.ConnectorPort)
	if !reflect.DeepEqual(a.committed(), old) {
		t.Fatal("conflicting trial replaced the committed config")
	}
	if _, err := os.Stat(filepath.Join(a.dir, "agent.pending.json")); !os.IsNotExist(err) {
		t.Fatal("stale trial after recovery")
	}
	wait(t, func() bool {
		for _, entry := range control(record{"op": "tasks"})["items"].([]any) {
			task := entry.(record)
			if task["id"] == id && task["state"] != "running" && task["state"] != "queued" {
				if task["state"] != "failed" || task["error"] != "config_rolled_back" {
					t.Fatalf("conflicting template task: %v", task["state"])
				}
				t.Logf("conflicting template task: %v (%v)", task["state"], task["error"])
				return true
			}
		}
		return false
	})
	next := a.stage(port, 1)
	hold.Close()
	a.probeOffline.Store(true)
	a.start()
	wait(t, func() bool {
		var st saasagent.ConnectorStatus
		return saasdaemon.CallIPC(t.Context(), a.opt.State, "connector.status", &st) == nil && st.Error == "platform_unavailable"
	})
	if !reflect.DeepEqual(a.committed(), old) {
		t.Fatal("confirmed while listener unavailable")
	}
	a.probeOffline.Store(false)
	a.ipc("diagnose")
	a.online()
	a.ready(port)
	if !reflect.DeepEqual(a.committed(), next) {
		t.Fatal("healthy trial not confirmed")
	}
}

func TestConnectorCommittedPortRecovery(t *testing.T) {
	a := newTrialAgent(t)
	a.opt.Login = testLogin{a.oauth(a.opt.Binding.TenantID), rand.Text() + rand.Text()}
	hold, port := holdPort(t)
	cfg := a.committed()
	cfg.ConnectorPort = port
	if err := saasagent.WritePrivate(filepath.Join(a.dir, "agent.json"), cfg); err != nil {
		t.Fatal(err)
	}
	a.start()
	a.online()
	wait(t, func() bool {
		st := a.ipc("status")
		if st.Running || st.URL != "" {
			t.Fatal("unexpected substitute listener")
		}
		return st.Error == "listen_failed"
	})
	hold.Close()
	a.ipc("diagnose")
	a.ready(port)
}

func TestConnectorFailedConfirmationRestoresListener(t *testing.T) {
	a := newTrialAgent(t)
	a.opt.Login = testLogin{a.oauth(a.opt.Binding.TenantID), rand.Text() + rand.Text()}
	old := a.committed()
	a.start()
	a.online()
	a.ready(old.ConnectorPort)
	spare, port := holdPort(t)
	next := a.stage(port, 1)
	spare.Close()
	// Force publication to fail after the trial listener has started.
	if err := os.Mkdir(filepath.Join(a.dir, fmt.Sprintf("agent.previous.%d.json", next.Revision%2)), 0700); err != nil {
		t.Fatal(err)
	}
	a.controlOffline.Store(true)
	a.start()
	wait(t, func() bool {
		var st saasagent.ConnectorStatus
		return saasdaemon.CallIPC(t.Context(), a.opt.State, "connector.status", &st) == nil && st.Running
	})
	a.ready(port)
	a.controlOffline.Store(false)
	if err := a.exit(); !errors.Is(err, saasagent.ErrRelaunch) {
		t.Fatalf("expected rollback after publication failed, got %v", err)
	}
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal("trial listener still open")
	}
	defer ln.Close()
	a.start()
	a.online()
	a.ready(old.ConnectorPort)
	if !reflect.DeepEqual(a.committed(), old) {
		t.Fatal("publication failure changed the committed config")
	}
}

func TestRunTrialAuditAndDisabledConnector(t *testing.T) {
	a := newTrialAgent(t)
	old := a.committed()
	a.start()
	a.online()
	sample := filepath.Join(a.dir, "audit", "sample.jsonl")
	past := time.Now().Add(-7 * 24 * time.Hour)
	if os.WriteFile(sample, []byte("{}\n"), 0600) != nil || os.Chtimes(sample, past, past) != nil {
		t.Fatal("audit sample")
	}
	_, port := holdPort(t)
	a.stage(port, 1)
	a.controlOffline.Store(true)
	a.start()
	wait(t, func() bool {
		var st saasagent.ConnectorStatus
		return saasdaemon.CallIPC(t.Context(), a.opt.State, "connector.status", &st) == nil && st.State == "disabled"
	})
	var pending struct{ Attempted bool }
	raw, err := os.ReadFile(filepath.Join(a.dir, "agent.pending.json"))
	if err != nil || json.Unmarshal(raw, &pending) != nil || !pending.Attempted {
		t.Fatal("missing trial")
	}
	if _, err := os.Stat(sample); err != nil {
		t.Fatal("unconfirmed retention pruned the sample")
	}
	a.stop()
	a.controlOffline.Store(false)
	a.start()
	a.online()
	if _, err := os.Stat(sample); err != nil || !reflect.DeepEqual(a.committed(), old) {
		t.Fatal("rollback lost audit history or config")
	}
	next := a.stage(port, 1)
	a.start()
	a.online()
	if a.ipc("status").Enabled || !reflect.DeepEqual(a.committed(), next) {
		t.Fatal("disabled connector prevented confirmation")
	}
}
