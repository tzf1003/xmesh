package saasagent_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saaslogin"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"github.com/zalando/go-keyring"
)

func TestConnectorCloudConsent(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	for _, name := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_UNLIMITED_TENANTS_FILE", "XMESH_SAAS_CI_ALLOWED_REPOS", "XMESH_SAAS_CI_GITHUB_TOKEN"} {
		t.Setenv(name, "")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	ctx = saasquic.WithLoopback(ctx)
	example := httptest.NewTLSServer(http.NotFoundHandler())
	cert := example.TLS.Certificates[0]
	fp := hostwire.Fingerprint(example.Certificate())
	example.Close()
	srv := httptest.NewUnstartedServer(nil)
	origin := "https://" + srv.Listener.Addr().String()
	p, err := hosted.Open(ctx, hosted.Options{Dir: t.TempDir(), Issuer: origin, Fingerprint: fp, Scopes: []string{"devices:read", "sys:*", "fs:*"}})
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
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 12 * time.Second
	f := fixture{t, client, origin, map[string]string{"email": "exercise@example.test", "password": rand.Text()}}
	f.request("/v1/signup", f.login, 200)
	var opts []saasagent.Options
	for _, name := range []string{"desktop", "workstation"} {
		var invite struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(f.request("/v1/bootstrap", struct{}{}, 201), &invite)
		link, err := hostwire.ParseLink(invite.URL)
		if err != nil {
			t.Fatal(err)
		}
		state, _ := filepath.EvalSymlinks(t.TempDir())
		work, _ := filepath.EvalSymlinks(t.TempDir())
		b, err := hostclient.Bind(ctx, state, link, name)
		if err != nil {
			t.Fatal(err)
		}
		opts = append(opts, saasagent.Options{State: state, Workspace: work, Binding: b, Name: name, Version: "test", ReadOnly: true, Route: hostwire.Route{Kind: "relay"}, Output: io.Discard})
	}
	// Use the test CA for the public discovery, registration and token endpoints.
	old := http.DefaultTransport
	http.DefaultTransport = client.Transport
	defer func() { http.DefaultTransport = old }()
	target, stopTarget := context.WithCancel(ctx)
	targetDone := make(chan error, 1)
	go func() { targetDone <- saasagent.Run(target, opts[1]) }()
	defer func() {
		stopTarget()
		select {
		case <-targetDone:
		case <-time.After(5 * time.Second):
			t.Error("target drain timeout")
		}
	}()
	wait(t, func() bool {
		select {
		case err := <-targetDone:
			targetDone <- err
			t.Fatalf("target exited: %v", err)
		default:
		}
		_, err := os.Stat(filepath.Join(opts[1].State, "runtime.json"))
		return err == nil
	})
	o := opts[0]
	b := o.Binding
	var stop context.CancelFunc
	var done chan error
	start := func() {
		var run context.Context
		run, stop = context.WithCancel(ctx)
		done = make(chan error, 1)
		go func() { done <- saasagent.Run(run, o) }()
		wait(t, func() bool {
			select {
			case err := <-done:
				done <- err
				t.Fatalf("Agent exited: %v", err)
			default:
			}
			_, err := os.Stat(filepath.Join(o.State, "runtime.json"))
			return err == nil
		})
	}
	drain := func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Agent drain timeout")
		}
	}
	defer func() { drain() }()
	start()
	t.Run("two_device_profiles", func(t *testing.T) {
		f := f
		f.t = t
		type obj = map[string]any
		post := func(req obj) obj {
			t.Helper()
			var out obj
			if json.Unmarshal(f.request("/v1/control", req, 200), &out) != nil {
				t.Fatal("invalid reply")
			}
			return out
		}
		for n, devices := range [][]string{{b.DeviceID}, {b.DeviceID, opts[1].Binding.DeviceID}} {
			profile := obj{"provider": "openai", "protocol": saaswire.PiCompletions, "base_url": "https://models.example.test/v1", "name": []string{"solo", "team"}[n], "models": []string{"one", "two"}, "secret": rand.Text(), "default_model": "one"}
			id := post(obj{"op": "save", "kind": "pi", "data": profile})["item"].(obj)["id"]
			for _, op := range []string{"deploy", "revoke"} {
				res := post(obj{"op": op, "kind": "pi", "id": id, "revision": 1, "devices": devices, "input": obj{"models": []string{"two"}}})
				pending := map[string]bool{}
				for _, v := range res["items"].([]any) {
					pending[v.(obj)["id"].(string)] = true
				}
				if len(pending) != len(devices) {
					t.Fatal("missing tasks")
				}
				wait(t, func() bool {
					for _, v := range post(obj{"op": "tasks"})["items"].([]any) {
						item := v.(obj)
						key := item["id"].(string)
						if !pending[key] {
							continue
						}
						switch item["state"] {
						case "succeeded":
							delete(pending, key)
						case "queued", "running":
						default:
							t.Fatalf("%s: %s %s", op, item["state"], item["error"])
						}
					}
					return len(pending) == 0
				})
			}
		}
	})
	ipc := func(action string) saasagent.ConnectorStatus {
		t.Helper()
		var st saasagent.ConnectorStatus
		if err := saasdaemon.CallIPC(ctx, o.State, "connector."+action, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	cloud := func(action string) saasagent.ConnectorStatus {
		t.Helper()
		var v struct{ Result saasagent.ConnectorStatus }
		raw := f.request("/v1/devices/"+b.DeviceID+"/connector", map[string]any{"device_id": b.DeviceID, "action": "connector." + action, "input": struct{}{}}, 200)
		if json.Unmarshal(raw, &v) != nil || v.Result.State == "" {
			t.Fatal("missing status")
		}
		return v.Result
	}
	if st := ipc("status"); st.State != "disabled" || st.Running || st.URL != "" || st.Path != "" {
		t.Fatal("idle connector advertised a path")
	}
	st := cloud("enable")
	if st.State != "authorizing" || st.Authorized || st.Running || st.AuthorizationURL == "" {
		t.Fatalf("pending state %s %s", st.State, st.Error)
	}
	if ipc("enable").AuthorizationURL != st.AuthorizationURL {
		t.Fatal("duplicate enrollment")
	}
	u, err := url.Parse(st.AuthorizationURL)
	if err != nil || u.Scheme+"://"+u.Host != origin {
		t.Fatal("issuer mismatch")
	}
	pending := saaswire.ConnectorRequest{State: u.Query().Get("state")}
	poll := func(i, code int) {
		t.Helper()
		id, e := device.LoadIdentity(ctx, opts[i].State)
		if e != nil {
			t.Fatal(e)
		}
		tr := hostwire.Link{Server: origin, FP: fp}.Transport(id)
		defer tr.CloseIdleConnections()
		peer := fixture{t: t, client: &http.Client{Transport: tr, Timeout: 5 * time.Second}, origin: origin}
		peer.request("/v1/connector/"+b.TenantID+"/poll", pending, code)
	}
	poll(1, 410)
	page := f.request(u.RequestURI(), nil, 200)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page)
	if len(csrf) != 2 || !bytes.Contains(page, []byte(b.DeviceID)) || !bytes.Contains(page, []byte("devices:read")) || !bytes.Contains(page, []byte(`name="consent"`)) {
		t.Fatal("device and scope consent missing")
	}
	if _, err := os.Stat(filepath.Join(o.State, "connector.json")); !os.IsNotExist(err) {
		t.Fatal("management alone enabled MCP")
	}
	form := url.Values{"csrf": {string(csrf[1])}, "consent": {"yes"}}
	for k, v := range f.login {
		form.Set(k, v)
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", u.String(), strings.NewReader(form.Encode()))
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal("OAuth confirmation")
	}
	res.Body.Close()
	callback, err := res.Location()
	if err != nil || res.StatusCode != 302 || callback.Scheme+"://"+callback.Host+callback.Path != u.Query().Get("redirect_uri") {
		t.Fatalf("OAuth redirect %d", res.StatusCode)
	}
	f.request(callback.RequestURI(), nil, 200)
	f.request(callback.RequestURI(), nil, 410)
	wait(t, func() bool {
		st = ipc("status")
		if st.State == "error" || st.State == "expired" {
			t.Fatalf("activation %s %s", st.State, st.Error)
		}
		return st.Running && st.Authorized && st.State == "ready"
	})
	if st.Path != "" || st.Trace != "" {
		t.Fatal("idle MCP advertised a route")
	}
	poll(0, 410)
	if v := cloud("diagnose"); v.URL != st.URL || v.AuthorizationURL != "" {
		t.Fatal("inconsistent status")
	}
	login, err := saaslogin.Restore(origin, b.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	token, err := login.Token(ctx)
	if err != nil || token == login.LocalToken() {
		t.Fatal("separate local token required")
	}
	local := &http.Client{Transport: authorized{&http.Transport{}, login.LocalToken()}, Timeout: 10 * time.Second}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: st.URL, HTTPClient: local, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "devices_list", Arguments: struct{}{}})
	if err != nil || result.IsError {
		t.Fatal("MCP directory")
	}
	marker := rand.Text()
	file := filepath.Join(opts[1].Workspace, "proof.txt")
	if err := os.WriteFile(file, []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]string, denied bool) []byte {
		t.Helper()
		in := map[string]any{"device": "workstation", "tool": tool, "arguments": args}
		reply, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "tools_call", Arguments: in})
		if err != nil || reply.IsError != denied {
			t.Fatalf("%s expected error=%v, transport error=%v", tool, denied, err)
		}
		data, err := json.Marshal(reply.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if !bytes.Contains(call("fs_read", map[string]string{"path": "proof.txt"}, false), []byte(marker)) {
		t.Fatal("target file content mismatch")
	}
	live := ipc("status")
	if live.Path != "relay" || live.Trace == "" || live.RelayBytes == 0 || cloud("status").Trace != live.Trace {
		t.Fatalf("inconsistent read metrics: path=%s bytes=%d", live.Path, live.RelayBytes)
	}
	outside := rand.Text()
	if err := os.WriteFile(filepath.Join(o.Workspace, "outside.txt"), []byte(outside), 0600); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(opts[1].Workspace, filepath.Join(o.Workspace, "outside.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(call("fs_read", map[string]string{"path": filepath.ToSlash(rel)}, true), []byte(outside)) {
		t.Fatal("read escaped target workspace")
	}
	if !bytes.Contains(call("fs_write", map[string]string{"path": "proof.txt", "content": "changed"}, true), []byte("policy_denied")) {
		t.Fatal("expected readonly policy denial")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != marker {
		t.Fatal("target file changed")
	}
	t.Logf("hot MCP fs_read verified on second device, path=%s relay_bytes=%d, out-of-workspace read and readonly write rejected", live.Path, live.RelayBytes)
	cs.Close()
	local.CloseIdleConnections()
	drain()
	start()
	wait(t, func() bool { return ipc("status").Running })
	addr := ipc("status").URL
	if v := ipc("disable"); v.Enabled || v.Running || v.State != "disabled" || v.URL != "" {
		t.Fatal("disable")
	}
	if res, err := local.Get(strings.TrimSuffix(addr, "/mcp") + "/healthz"); err == nil {
		res.Body.Close()
		t.Fatal("listener remained open")
	}
	if cloud("status").State != "disabled" {
		t.Fatal("management unavailable")
	}
	drain()
	start()
	if ipc("status").Enabled {
		t.Fatal("disabled preference lost")
	}
	if ipc("enable").State != "authorizing" || cloud("disable").State != "disabled" {
		t.Fatal("cancel pending consent")
	}
	t.Log("cloud enable, device-bound PKCE, MCP, restart, IPC disable, management retained, IPC enable and cloud cancellation")
}
