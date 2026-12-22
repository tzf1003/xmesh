//go:build !windows

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saasmigrate"
	"github.com/zalando/go-keyring"
)

// The test binary also serves as the Agent executable across syscall.Exec.
func TestMain(m *testing.M) {
	origin := os.Getenv("XMESH_TEST_CONNECT_ORIGIN")
	if origin == "" || len(os.Args) < 2 || (os.Args[1] != "connect" && os.Args[1] != "connector") {
		os.Exit(m.Run())
	}
	if !strings.HasPrefix(origin, "https://127.0.0.1:") || !hostwire.ValidOrigin(origin) || !slices.Contains(os.Args, origin) {
		os.Exit(2)
	}
	keyring.MockInit()
	ca := httptest.NewTLSServer(http.NotFoundHandler())
	http.DefaultTransport = ca.Client().Transport
	ca.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if os.Args[1] == "connector" {
		if !slices.Equal(os.Args[1:], []string{"connector", "run", "--server", origin}) {
			os.Exit(3)
		}
		state := os.Getenv("XMESH_TEST_CONNECT_STATE")
		lock, err := filelock.Acquire(ctx, state+".lock")
		if err != nil {
			os.Exit(4)
		}
		release, err := saasmigrate.LockSource(ctx, state)
		if err != nil {
			os.Exit(5)
		}
		release()
		if lock.Close() != nil || os.WriteFile(filepath.Join(state, "exec.pid"), []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
			os.Exit(6)
		}
	}
	if err := run(ctx, os.Args[1:], os.Stdin, io.Discard); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(7)
	}
}

func TestConnectorProcessRelaunch(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for _, k := range []string{"XDG_CONFIG_HOME", "XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_UNLIMITED_TENANTS_FILE", "XMESH_SAAS_CI_ALLOWED_REPOS", "XMESH_SAAS_CI_GITHUB_TOKEN"} {
		t.Setenv(k, "")
	}
	root, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(root, home+string(filepath.Separator)) {
		t.Fatal("configuration outside temporary home")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	example := httptest.NewTLSServer(http.NotFoundHandler())
	cert := example.TLS.Certificates[0]
	fp := hostwire.Fingerprint(example.Certificate())
	example.Close()
	srv := httptest.NewUnstartedServer(nil)
	origin := "https://" + srv.Listener.Addr().String()
	p, err := hosted.Open(ctx, hosted.Options{Dir: t.TempDir(), Issuer: origin, Fingerprint: fp, Scopes: []string{"devices:read", "fs:*"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.EnableDeviceWebSocket(cert)
	srv.Config.Handler = p
	srv.TLS = hosted.TLS(cert)
	srv.StartTLS()
	defer srv.Close()
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	client.Timeout = 8 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path, media string, body io.Reader, code int) ([]byte, *url.URL) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, origin+path, body)
		if err != nil {
			t.Fatal("request")
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", media)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal("loopback request failed")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != code {
			t.Fatalf("%s: got %d want %d body=%s", r.URL.Path, res.StatusCode, code, data)
		}
		u, _ := res.Location()
		return data, u
	}
	post := func(path string, data any, code int) []byte {
		t.Helper()
		b, _ := json.Marshal(data)
		raw, _ := request("POST", path, "application/json", bytes.NewReader(b), code)
		return raw
	}
	login := map[string]string{"email": "process@example.test", "password": rand.Text()}
	post("/v1/signup", login, 200)
	var invite struct{ URL string }
	if json.Unmarshal(post("/v1/bootstrap", struct{}{}, 201), &invite) != nil {
		t.Fatal("bootstrap")
	}
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(origin))
	id := fmt.Sprintf("%x", sum[:16])
	source := filepath.Join(root, "xmesh-connect", id)
	state := filepath.Join(root, "xmesh-saas", id)
	work := filepath.Join(home, "work")
	for _, dir := range []string{source, work} {
		if err := privdir.Ensure(dir); err != nil {
			t.Fatal(err)
		}
	}
	b, err := hostclient.Bind(ctx, source, link, "desktop")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "connect", "--server", origin, "--readonly", "--workspace", work, "--route", "relay", "--migrate", "--source", source)
	cmd.Env = append(os.Environ(), "XMESH_TEST_CONNECT_ORIGIN="+origin, "XMESH_TEST_CONNECT_STATE="+state)
	cmd.Stdin = strings.NewReader("y\n")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	defer func() { cmd.Process.Kill(); <-done }()
	wait := func(replaced bool) {
		t.Helper()
		deadline := time.After(12 * time.Second)
		for {
			select {
			case err := <-done:
				t.Fatalf("Agent exited: %v", err)
			case <-deadline:
				t.Fatalf("Agent not online after exec=%t", replaced)
			case <-time.After(30 * time.Millisecond):
			}
			pid, _ := os.ReadFile(filepath.Join(state, "exec.pid"))
			if replaced && string(pid) != strconv.Itoa(cmd.Process.Pid) {
				continue
			}
			if _, err := os.Stat(filepath.Join(state, "runtime.json")); err != nil {
				continue
			}
			var st saasagent.ConnectorStatus
			if saasdaemon.CallIPC(ctx, state, "connector.status", &st) == nil && st.State == "disabled" {
				break
			}
		}
		c, err := readConsent(state, origin)
		if err != nil || c.Device != b.DeviceID || c.Tenant != b.TenantID || c.Pin != fp || c.Workspace != work || c.ReadOnly || !c.Terminal || !c.DeviceFiles || !saasagent.IsReadOnly(state, c.Tenant) {
			t.Fatal("grant changed")
		}
		guard, stop := context.WithTimeout(ctx, 300*time.Millisecond)
		defer stop()
		if release, err := saasmigrate.LockSource(guard, state); err == nil {
			release()
			t.Fatal("migration source unlocked")
		}
	}
	manage := func(action string) []byte {
		t.Helper()
		return post("/v1/agent", map[string]any{"device_id": b.DeviceID, "action": action, "input": struct{}{}}, 200)
	}
	wait(false)
	manage("service.relaunch")
	wait(true)
	originalInstall, originalOpen := installDaemon, openConnectorConsent
	defer func() { installDaemon, openConnectorConsent = originalInstall, originalOpen }()
	installDaemon = func(context.Context, string, string) error { t.Fatal("started another service"); return errStopped }
	openConnectorConsent = func(_ context.Context, server, tenant, target string) error {
		u, err := url.Parse(target)
		if err != nil || server != origin || tenant != b.TenantID || u.Scheme+"://"+u.Host != origin {
			t.Fatal("consent issuer")
		}
		page, _ := request("GET", u.RequestURI(), "", nil, 200)
		csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page)
		if len(csrf) != 2 || !bytes.Contains(page, []byte(b.DeviceID)) {
			t.Fatal("missing device consent")
		}
		form := url.Values{"csrf": {string(csrf[1])}, "consent": {"yes"}}
		for k, v := range login {
			form.Set(k, v)
		}
		_, cb := request("POST", u.RequestURI(), "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), 302)
		if cb == nil || cb.Scheme+"://"+cb.Host != origin {
			t.Fatal("consent redirect")
		}
		request("GET", cb.RequestURI(), "", nil, 200)
		return nil
	}
	cli := func(args ...string) ([]byte, error) {
		var out bytes.Buffer
		err := run(ctx, append(append([]string{"connector"}, args...), "--server", origin), strings.NewReader(""), &out)
		return out.Bytes(), err
	}
	if _, err := cli("enable", "--workspace", home); err == nil {
		t.Fatal("workspace changed")
	}
	if _, err := cli("enable", "--migrate"); err == nil {
		t.Fatal("migration repeated")
	}
	if _, err := cli("enable", "--readonly", "--workspace", work); err != nil {
		t.Fatal(err)
	}
	var status struct {
		Result struct {
			Workspace, Route string
			Config           struct{ Access string }
			Connector        saasagent.ConnectorStatus
		}
	}
	if json.Unmarshal(manage("status"), &status) != nil || status.Result.Config.Access != "readonly" || status.Result.Workspace != work || status.Result.Route != "relay" || status.Result.Connector.State != "ready" {
		t.Fatal("cloud status after CLI enable")
	}
	for _, action := range []string{"status", "diagnose", "disable"} {
		data, err := cli(action)
		var v struct{ Connector saasagent.ConnectorStatus }
		if err != nil || json.Unmarshal(data, &v) != nil {
			t.Fatalf("CLI %s: %v", action, err)
		}
		if action == "disable" {
			if v.Connector.State != "disabled" || v.Connector.Running {
				t.Fatal("disable")
			}
		} else if v.Connector.URL != status.Result.Connector.URL || !v.Connector.Running || !v.Connector.Authorized {
			t.Fatal("CLI and cloud disagree")
		}
	}
	manage("status")
	t.Log("migration, same-PID exec, both locks reacquired, readonly workspace preserved, CLI OAuth and cloud status verified")
	// An explicitly disabled connector must stay disabled when the user moves
	// from an interactive agent to the login service.
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("foreground agent did not stop")
	}
	// Upgrade a pre-cloud receipt with no local prompt or write permission.
	oldGrant, err := readConsent(state, origin)
	if err != nil {
		t.Fatal(err)
	}
	oldGrant.ReadOnly = true
	if err := saasagent.WritePrivate(filepath.Join(state, "consent.json"), oldGrant); err != nil {
		t.Fatal(err)
	}
	openConnectorConsent = func(context.Context, string, string, string) error {
		t.Fatal("background service requested MCP access")
		return errStopped
	}
	installDaemon = func(ctx context.Context, server, dir string) error {
		if server != origin || dir != state {
			t.Fatal("wrong service registration")
		}
		bg := exec.CommandContext(ctx, exe, "connector", "run", "--server", origin)
		bg.Env, bg.Stderr = cmd.Env, os.Stderr
		if err := bg.Start(); err != nil {
			return err
		}
		t.Cleanup(func() {
			_ = bg.Process.Kill()
			_ = bg.Wait()
		})
		return nil
	}
	if err := run(ctx, []string{"connect", "--server", origin, "--background", "--route", "relay"}, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := cli("status")
	var background struct{ Connector saasagent.ConnectorStatus }
	if err != nil || json.Unmarshal(data, &background) != nil || background.Connector.State != "disabled" || background.Connector.Running {
		t.Fatal("background service changed the MCP preference")
	}
	if c, err := readConsent(state, origin); err != nil || c.ReadOnly || !saasagent.IsReadOnly(state, c.Tenant) || c.Device != b.DeviceID || c.Workspace != work {
		t.Fatal("background service changed the grant")
	}
	t.Log("background agent retained the identity, read-only workspace and disabled MCP state")
}
