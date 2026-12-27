package saasagent_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type testLogin struct{ bearer, local string }

func (l testLogin) Token(context.Context) (string, error) { return l.bearer, nil }
func (l testLogin) LocalToken() string                    { return l.local }
func (l testLogin) LocalTokenRef() string                 { return "keyring://test/local" }

type authorized struct {
	http.RoundTripper
	token string
}

func (a authorized) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header.Set("Authorization", "Bearer "+a.token)
	return a.RoundTripper.RoundTrip(copy)
}

type fixture struct {
	t      *testing.T
	client *http.Client
	origin string
	login  map[string]string
}

func (f fixture) request(path string, data any, code int) []byte {
	f.t.Helper()
	method, media := "GET", "application/json"
	var body []byte
	if data != nil {
		method = "POST"
		if values, ok := data.(url.Values); ok {
			body = []byte(values.Encode())
			media = "application/x-www-form-urlencoded"
		} else {
			body, _ = json.Marshal(data)
		}
	}
	r, _ := http.NewRequest(method, f.origin+path, bytes.NewReader(body))
	r.Header.Set("Content-Type", media)
	if f.login != nil {
		r.Header.Set("Origin", f.origin)
	}
	res, err := f.client.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != code {
		var why struct{ Error string }
		_ = json.Unmarshal(raw, &why)
		f.t.Fatalf("%s: got %d (%s), want %d", strings.Split(path, "?")[0], res.StatusCode, why.Error, code)
	}
	if code == 302 {
		u, _ := res.Location()
		return []byte(u.Query().Get("code"))
	}
	return raw
}
func (f fixture) oauth(tenant string) string {
	prefix := "/t/" + tenant
	callback := "http://127.0.0.1:40404/callback"
	var reg struct {
		ID string `json:"client_id"`
	}
	_ = json.Unmarshal(f.request(prefix+"/oauth/register", map[string]any{"client_name": "connector test", "redirect_uris": []string{callback}, "token_endpoint_auth_method": "none"}, 201), &reg)
	verifier := rand.Text() + rand.Text()
	hash := sha256.Sum256([]byte(verifier))
	v := url.Values{"client_id": {reg.ID}, "redirect_uri": {callback}, "resource": {f.origin + prefix + "/mcp"}, "response_type": {"code"}, "state": {rand.Text()}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}}
	path := prefix + "/oauth/authorize?" + v.Encode()
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(f.request(path, nil, 200))
	if len(csrf) != 2 {
		f.t.Fatal("missing consent")
	}
	form := url.Values{"csrf": {string(csrf[1])}, "consent": {"yes"}}
	for key, value := range f.login {
		form.Set(key, value)
	}
	code := f.request(path, form, 302)
	var access struct {
		Value string `json:"access_token"`
	}
	_ = json.Unmarshal(f.request(prefix+"/oauth/token", url.Values{"client_id": {reg.ID}, "redirect_uri": {callback}, "resource": {f.origin + prefix + "/mcp"}, "grant_type": {"authorization_code"}, "code": {string(code)}, "code_verifier": {verifier}}, 200), &access)
	if access.Value == "" {
		f.t.Fatal("empty grant")
	}
	return access.Value
}
func wait(t *testing.T, fn func() bool) {
	t.Helper()
	until := time.Now().Add(12 * time.Second)
	for time.Now().Before(until) {
		if fn() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("deadline waiting for runtime")
}
func TestConnector(t *testing.T) {
	for _, mode := range []string{"automatic", "relay", "https"} {
		t.Run(mode, func(t *testing.T) { exercise(t, mode) })
	}
}
func exercise(t *testing.T, mode string) {
	for _, name := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_UNLIMITED_TENANTS_FILE", "XMESH_SAAS_CI_ALLOWED_REPOS", "XMESH_SAAS_CI_GITHUB_TOKEN"} {
		t.Setenv(name, "")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	if os.Getenv("XMESH_SAAS_TEST_LAN") != "1" {
		ctx = saasquic.WithLoopback(ctx)
	}
	if mode == "https" {
		ctx = hostwire.WithHTTPS(ctx)
	}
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
	var relays, polls, upgrades atomic.Int64
	var stallRedeem atomic.Bool
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/private") {
			relays.Add(1)
		}
		if r.URL.Path == "/v1/device-poll" {
			polls.Add(1)
		}
		if r.Header.Get("Upgrade") != "" {
			upgrades.Add(1)
			if mode == "https" {
				w.WriteHeader(403)
				return
			}
		}
		if stallRedeem.Load() && strings.HasSuffix(r.URL.Path, "/negotiate") {
			raw, _ := io.ReadAll(r.Body)
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var signal saaswire.Signal
			if json.Unmarshal(raw, &signal) == nil && signal.Op == "redeem" && signal.Path == "direct" && stallRedeem.CompareAndSwap(true, false) {
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				return
			}
		}
		p.ServeHTTP(w, r)
	})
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
		route := "private-direct"
		if mode != "automatic" {
			route = "relay"
		}
		opts = append(opts, saasagent.Options{State: state, Workspace: work, Binding: b, Name: name, Version: "v0.1.0-saas.1", Route: hostwire.Route{Kind: route}, Output: io.Discard})
	}
	login := testLogin{f.oauth(opts[0].Binding.TenantID), rand.Text() + rand.Text()}
	opts[0].Login = login
	marker := rand.Text()
	if os.WriteFile(filepath.Join(opts[1].Workspace, "marker.txt"), []byte(marker), 0600) != nil {
		t.Fatal("workspace")
	}
	busy, _ := net.Listen("tcp4", "127.0.0.1:17689")
	if busy != nil {
		defer busy.Close()
	}
	done := make(chan error, 2)
	defer func() {
		cancel()
		for range 2 {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("agent drain")
			}
		}
	}()
	go func() { done <- saasagent.Run(ctx, opts[0]) }()
	startTarget := func(route string) context.CancelFunc {
		target, stop := context.WithCancel(ctx)
		o := opts[1]
		o.Route.Kind = route
		go func() { done <- saasagent.Run(target, o) }()
		return stop
	}
	stopTarget := startTarget(opts[1].Route.Kind)
	var ep struct {
		URL string `json:"url"`
	}
	wait(t, func() bool {
		select {
		case e := <-done:
			done <- e
			t.Fatalf("early exit: %v", e)
		default:
		}
		for _, o := range opts {
			if _, e := os.Stat(filepath.Join(o.State, "runtime.json")); e != nil {
				return false
			}
		}
		raw, _ := os.ReadFile(filepath.Join(opts[0].State, "connector.json"))
		return json.Unmarshal(raw, &ep) == nil
	})
	f.request("/v1/agent", map[string]any{"device_id": opts[1].Binding.DeviceID, "action": "config.apply", "request_id": "8123456789abcdef0123456789abcdef", "input": map[string]any{"revision": 1, "directory": ".", "retention_days": 30, "access": "developer"}}, 200)
	if !strings.HasPrefix(ep.URL, "http://127.0.0.1:") || strings.Contains(ep.URL, ":17689/") {
		t.Fatal("unexpected MCP binding")
	}
	local := &http.Client{Transport: authorized{&http.Transport{}, login.local}, Timeout: 20 * time.Second}
	statusURL := strings.TrimSuffix(ep.URL, "/mcp") + "/status"
	unauth, err := http.Get(statusURL)
	if err != nil || unauth.StatusCode != 401 {
		t.Fatal("missing local authentication")
	}
	unauth.Body.Close()
	status := func() saaslink.Metrics {
		r, e := local.Get(statusURL)
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		var m saaslink.Metrics
		if json.NewDecoder(r.Body).Decode(&m) != nil {
			t.Fatal("status")
		}
		return m
	}
	open := func(endpoint string, client *http.Client) *mcp.ClientSession {
		cs, e := mcp.NewClient(&mcp.Implementation{Name: "acceptance", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
		if e != nil {
			t.Fatal(e)
		}
		return cs
	}
	session := open(ep.URL, local)
	defer session.Close()
	call := func(cs *mcp.ClientSession, name string, args any, fail bool) *mcp.CallToolResult {
		t.Helper()
		result, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if e != nil {
			t.Fatalf("%s: %v", name, e)
		}
		if result.IsError != fail {
			var why struct{ Error string }
			b, _ := json.Marshal(result.StructuredContent)
			_ = json.Unmarshal(b, &why)
			t.Fatalf("%s error=%v code=%s expected error=%v", name, result.IsError, why.Error, fail)
		}
		return result
	}
	has := func(reply *mcp.CallToolResult, value string) bool {
		raw, _ := json.Marshal(reply.StructuredContent)
		return bytes.Contains(raw, []byte(value))
	}
	if !has(call(session, "devices_list", map[string]any{}, false), "workstation") {
		t.Fatal("directory")
	}
	if !has(call(session, "tools_search", map[string]any{"device": "workstation"}, false), "fs_read") {
		t.Fatal("missing tool")
	}
	if status().Path != "relay" && mode != "https" {
		t.Fatal("first request must be usable on relay")
	}
	read := map[string]any{"device": "workstation", "tool": "fs_read", "arguments": map[string]any{"path": "marker.txt"}}
	before := relays.Load()
	time.Sleep(350 * time.Millisecond)
	if !has(call(session, "tools_call", read, false), marker) {
		t.Fatal("read result mismatch")
	}
	m := status()
	if mode == "automatic" && (m.Path != "lan" && m.Path != "ipv6" || relays.Load() != before || m.DirectBytes == 0) {
		t.Fatalf("missing direct path: %+v", m)
	}
	if mode == "https" && (polls.Load() == 0 || upgrades.Load() != 0 || m.Path != "https") {
		t.Fatal("compatibility path")
	}
	t.Logf("first=relay next=%s backup=%s connect_ms=%d rtt_ms=%d direct_bytes=%d relay_bytes=%d outer_upgrades=%d polls=%d trace=%s", m.Path, m.Backup, m.Connect, m.RTT, m.DirectBytes, m.RelayBytes, upgrades.Load(), polls.Load(), m.Trace)
	requestID := "0123456789abcdef0123456789abcdef"
	write := map[string]any{"device": "workstation", "tool": "fs_write", "request_id": requestID, "arguments": map[string]any{"path": "made.txt", "content": marker}}
	call(session, "tools_call", write, false)
	if raw, e := os.ReadFile(filepath.Join(opts[1].Workspace, "made.txt")); e != nil || string(raw) != marker {
		t.Fatal("write did not reach workspace")
	}
	if !has(call(session, "tools_call", write, false), "complete") {
		t.Fatal("duplicate write")
	}
	if !has(call(session, "request_status", map[string]any{"request_id": requestID}, false), "complete") {
		t.Fatal("write status missing")
	}
	if mode == "automatic" {
		restart := func(route string) {
			t.Helper()
			stopTarget()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("target did not stop")
			}
			stopTarget = startTarget(route)
			wait(t, func() bool {
				_, e := os.Stat(filepath.Join(opts[1].State, "runtime.json"))
				return e == nil
			})
		}
		restart("relay")
		if !has(call(session, "tools_call", read, false), marker) || status().Path != "relay" || status().Fallbacks != 1 {
			t.Fatalf("fallback: %+v", status())
		}
		if e := os.Remove(filepath.Join(opts[1].Workspace, "made.txt")); e != nil {
			t.Fatal(e)
		}
		if !has(call(session, "tools_call", write, false), "complete") {
			t.Fatal("lost operation across fallback")
		}
		if _, e := os.Stat(filepath.Join(opts[1].Workspace, "made.txt")); !os.IsNotExist(e) {
			t.Fatal("write repeated after fallback")
		}
		restart("private-direct")
		if !has(call(session, "tools_call", read, false), marker) || status().Path != "relay" {
			t.Fatal("first request after restart must use relay")
		}
		time.Sleep(350 * time.Millisecond)
		if !has(call(session, "tools_call", read, false), marker) || (status().Path != "lan" && status().Path != "ipv6") {
			t.Fatalf("recovery: %+v", status())
		}
		t.Logf("same_session=relay,direct,relay,relay,direct duplicate_write_replayed=false fallbacks=%d", status().Fallbacks)
		// Lose the direct ticket acknowledgement before any business frame is sent.
		stallRedeem.Store(true)
		delayed := map[string]any{"device": "workstation", "tool": "fs_write", "request_id": "1123456789abcdef0123456789abcdef", "arguments": map[string]any{"path": "delayed.txt", "content": marker}}
		begin := time.Now()
		call(session, "tools_call", delayed, false)
		elapsed := time.Since(begin)
		m = status()
		if stallRedeem.Load() || m.Path != "relay" || m.Fallbacks != 2 || m.Timeouts != 1 || m.Quality != "cooldown" || m.Reason != "setup_timeout" || m.RetryAfter <= 0 || m.RetryAfter > 15000 {
			t.Fatalf("timeout fallback: %+v", m)
		}
		file := filepath.Join(opts[1].Workspace, "delayed.txt")
		if data, err := os.ReadFile(file); err != nil || string(data) != marker {
			t.Fatal("missing write after ticket timeout")
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if !has(call(session, "tools_call", delayed, false), "complete") {
			t.Fatal("missing receipt")
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("replayed delayed write")
		}
		if !has(call(session, "tools_call", read, false), marker) || status().Path != "relay" || status().Fallbacks != 2 {
			t.Fatal("unstable cooldown")
		}
		t.Logf("ticket_blackhole_ms=%d path=%s reason=%s cooldown_ms=%d duplicate_write_replayed=false", elapsed.Milliseconds(), m.Path, m.Reason, m.RetryAfter)

	}
	cloud := *client
	cloud.Transport = authorized{client.Transport, login.bearer}
	cloud.Jar = nil
	cloudSession := open(origin+"/t/"+opts[0].Binding.TenantID+"/mcp", &cloud)
	defer cloudSession.Close()
	if _, err := cloudSession.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !has(call(cloudSession, "fs_read", map[string]any{"device": "workstation", "path": "marker.txt"}, false), marker) {
		t.Fatal("cloud read")
	}
	id := opts[1].Binding.DeviceID
	change := map[string]any{"device_id": id, "action": "config.apply", "request_id": requestID, "input": map[string]any{"revision": 2, "directory": ".", "retention_days": 10, "access": "readonly"}}
	f.request("/v1/agent", change, 200)
	f.request("/v1/agent", change, 200)
	write["request_id"] = "1123456789abcdef0123456789abcdef"
	call(session, "tools_call", write, true)
	f.request("/v1/agent", map[string]any{"device_id": id, "action": "service.restart", "input": map[string]any{}}, 200)
	if !has(call(session, "tools_call", read, false), marker) {
		t.Fatal("read after restart")
	}
	if mode == "automatic" {
		// Use separate enrolled TLS identities, and count only a successful
		// redemption by the target. The server owns the single-use slot.
		peer := func(o saasagent.Options) fixture {
			id, err := device.LoadIdentity(ctx, o.State)
			if err != nil {
				t.Fatal(err)
			}
			tr := hostwire.Link{Server: origin, FP: fp}.Transport(id)
			t.Cleanup(tr.CloseIdleConnections)
			return fixture{t: t, origin: origin, client: &http.Client{Transport: authorized{tr, login.bearer}, Timeout: 10 * time.Second}}
		}
		caller, target := peer(opts[0]), peer(opts[1])
		path := "/v1/relay/" + opts[0].Binding.TenantID + "/negotiate"
		var offered saaswire.SignalResult
		data := caller.request(path, saaswire.Signal{Op: "catalog", Target: id}, 200)
		if json.Unmarshal(data, &offered) != nil || offered.Offer == nil {
			t.Fatal("missing offer")
		}
		sid := offered.Offer.Ticket.Claims.Session
		use := saaswire.Signal{Op: "redeem", Path: "direct", Session: sid}
		caller.request(path, use, 403)
		target.request(path, saaswire.Signal{Op: "redeem", Path: "relay", Session: sid}, 403)
		target.request(path, use, 200)
		target.request(path, use, 403)
		caller.request(path, saaswire.Signal{Op: "fallback", Session: sid}, 403)
		target.request(path, saaswire.Signal{Op: "finish", Session: sid}, 200)
		t.Log("ticket_redeem=403,403,200,403,403 wrong_peer,wrong_path,accepted,replay,late_fallback")
	}
	f.request("/v1/revoke", map[string]any{"device_id": id}, 200)
	call(session, "tools_call", read, true)
	if mode == "https" && upgrades.Load() != 0 {
		t.Fatal("outer upgrade attempted")
	}
	t.Log("PASS workspace write, request deduplication, cloud MCP read, readonly transition, restart, revocation")
}
