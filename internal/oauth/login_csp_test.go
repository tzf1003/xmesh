package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// conformance: CTR-OAUTH-01
func Test_CTROAUTH01_LoginCSPAllowsOnlyLoopbackCallback(t *testing.T) {
	cases := []struct {
		name, redirect, source string
	}{
		{"loopback with port", "http://127.0.0.1:53682/callback", "'self' http://127.0.0.1:53682"},
		{"loopback without port", "http://127.0.0.1/callback", "'self' http://127.0.0.1"},
		{"loopback empty port", "http://127.0.0.1:/callback", "'self' http://127.0.0.1"},
		{"loopback port re-encoded", "http://127.0.0.1:0080/callback", "'self' http://127.0.0.1:80"},
		{"localhost with port", "http://localhost:53682/callback", "'self' http://localhost:53682"},
		{"localhost without port", "http://localhost/callback", "'self' http://localhost"},
		{"localhost host case is folded", "http://LOCALHOST:53682/callback", "'self' http://localhost:53682"},
		{"https callback stays same-origin", "https://claude.ai/api/mcp/auth_callback", "'self'"},
		{"private LAN address", "http://192.168.1.10:53682/callback", "'self'"},
		{"loopback lookalike host", "http://127.0.0.1.example.com:53682/callback", "'self'"},
		{"localhost lookalike host", "http://localhost.example.com:53682/callback", "'self'"},
		{"IPv6 loopback is not listed", "http://[::1]:53682/callback", "'self'"},
		{"port zero", "http://127.0.0.1:0/callback", "'self'"},
		{"localhost port zero", "http://localhost:0/callback", "'self'"},
		{"port out of range", "http://127.0.0.1:65536/callback", "'self'"},
		{"directive injection through port", "http://127.0.0.1:1234;default-src*/callback", "'self'"},
		{"directive injection through localhost port", "http://localhost:1234;default-src*/callback", "'self'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := "default-src 'none'; style-src " + loginStyleSource + "; form-action " + c.source + "; frame-ancestors 'none'"
			if got := loginCSP(c.redirect); got != want {
				t.Fatalf("loginCSP(%q) = %q, want %q", c.redirect, got, want)
			}
		})
	}
}

// conformance: CTR-OAUTH-01
// Test_CTROAUTH01_RedirectValidLoopbackHosts fixes which redirect URIs registration and authorize
// accept. Loopback callbacks are 127.0.0.1 or localhost over http. [::1] is refused, because Chromium
// does not honor IPv6 host-sources in form-action and the 302 to it would be blocked.
func Test_CTROAUTH01_RedirectValidLoopbackHosts(t *testing.T) {
	valid := []string{
		"https://claude.ai/api/mcp/auth_callback",
		"http://127.0.0.1:53682/callback",
		"http://127.0.0.1/callback",
		"http://localhost:53682/callback",
		"http://localhost/callback",
	}
	invalid := []string{
		"http://example.com/cb",
		"http://localhost.example.com:53682/callback",
		"http://127.0.0.1.example.com:53682/callback",
		"http://[::1]:53682/callback",
		"http://192.168.1.10:53682/callback",
		"http://127.0.0.1:0/callback",
		"http://localhost:65536/callback",
		"http://user@localhost:53682/callback",
		"http://localhost:53682/callback#fragment",
		"ftp://localhost/callback",
		"localhost:53682/callback",
		"javascript:alert(1)",
		"https://x.example/cb#fragment",
	}
	for _, u := range valid {
		if !redirectValid(u) {
			t.Errorf("redirectValid(%q) = false, want true", u)
		}
	}
	for _, u := range invalid {
		if redirectValid(u) {
			t.Errorf("redirectValid(%q) = true, want false", u)
		}
	}
}

// conformance: CTR-OAUTH-01
// Test_CTROAUTH01_LocalhostCallbackAuthorize runs registration and the authorize page for a localhost
// callback. The login page's form-action admits that origin. A [::1] callback is refused at
// registration and at authorize.
func Test_CTROAUTH01_LocalhostCallbackAuthorize(t *testing.T) {
	_, h := oauthFixture(t)
	status, _, body := request(t, h, "POST", "/oauth/register", `{"client_name":"codex","redirect_uris":["http://localhost:1234/callback"],"token_endpoint_auth_method":"none"}`, "application/json")
	if status != 201 {
		t.Fatal(status, body)
	}
	var registered struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal([]byte(body), &registered); err != nil || registered.ClientID == "" {
		t.Fatal(body)
	}
	for _, redirect := range []string{"http://[::1]:1234/callback", "http://localhost.example.com:1234/callback"} {
		reg := `{"client_name":"codex","redirect_uris":["` + redirect + `"],"token_endpoint_auth_method":"none"}`
		if status, _, body := request(t, h, "POST", "/oauth/register", reg, "application/json"); status != 400 {
			t.Fatalf("register %s: status %d body %s", redirect, status, body)
		}
	}
	q := url.Values{"response_type": {"code"}, "client_id": {registered.ClientID}, "redirect_uri": {"http://localhost:1234/callback"}, "state": {"test-state"}, "code_challenge_method": {"S256"}, "code_challenge": {digest(strings.Repeat("v", 43))}, "scope": {"devices:read"}}
	status, headers, body := request(t, h, "GET", "/oauth/authorize?"+q.Encode(), "", "")
	if status != 200 {
		t.Fatal(status, body)
	}
	want := "default-src 'none'; style-src " + loginStyleSource + "; form-action 'self' http://localhost:1234; frame-ancestors 'none'"
	if got := headers.Get("Content-Security-Policy"); got != want {
		t.Fatalf("login CSP = %q, want %q", got, want)
	}
	// The client did not register [::1], so authorize refuses it before any login page is served.
	q.Set("redirect_uri", "http://[::1]:1234/callback")
	if status, headers, body := request(t, h, "GET", "/oauth/authorize?"+q.Encode(), "", ""); status != 400 || headers.Get("Content-Security-Policy") != "" {
		t.Fatalf("authorize with [::1]: status %d CSP %q body %s", status, headers.Get("Content-Security-Policy"), body)
	}
}

// Test_CTROAUTH01_LoginRedirectAllowedByCSP checks, without a browser, the rule Chromium
// enforces on the login page: the 302 that answers the password POST goes to a loopback
// origin, and that origin must be listed in form-action.
// conformance: CTR-OAUTH-01
func Test_CTROAUTH01_LoginRedirectAllowedByCSP(t *testing.T) {
	_, h := oauthFixture(t)
	id := registerClient(t, h)
	// authCode checks that the POST answers 302 to http://127.0.0.1:1234/callback with the state.
	_, path := authCode(t, h, id, strings.Repeat("v", 43))
	status, headers, body := request(t, h, "GET", path, "", "")
	if status != 200 {
		t.Fatal(status, body)
	}
	want := "default-src 'none'; style-src " + loginStyleSource + "; form-action 'self' http://127.0.0.1:1234; frame-ancestors 'none'"
	if got := headers.Get("Content-Security-Policy"); got != want {
		t.Fatalf("login CSP = %q, want %q", got, want)
	}
}

// Test_CTROAUTH01_LoginStyleAllowedByCSP checks that the page's inline stylesheet is the one the
// policy admits. The hash is computed here, not read from loginStyleSource.
// conformance: CTR-OAUTH-01
func Test_CTROAUTH01_LoginStyleAllowedByCSP(t *testing.T) {
	_, h := oauthFixture(t)
	id := registerClient(t, h)
	_, path := authCode(t, h, id, strings.Repeat("v", 43))
	status, headers, body := request(t, h, "GET", path, "", "")
	if status != 200 {
		t.Fatal(status, body)
	}
	if !strings.Contains(body, "<style>"+loginStyle+"</style>") {
		t.Fatalf("login page does not carry its stylesheet:\n%s", body)
	}
	sum := sha256.Sum256([]byte(loginStyle))
	source := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if got := headers.Get("Content-Security-Policy"); !strings.Contains(got, "style-src "+source+";") {
		t.Fatalf("login CSP = %q, want style-src %s", got, source)
	}
}
