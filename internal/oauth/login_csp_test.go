package oauth

import (
	"crypto/sha256"
	"encoding/base64"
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
		{"https callback stays same-origin", "https://claude.ai/api/mcp/auth_callback", "'self'"},
		{"private LAN address", "http://192.168.1.10:53682/callback", "'self'"},
		{"loopback lookalike host", "http://127.0.0.1.example.com:53682/callback", "'self'"},
		{"port zero", "http://127.0.0.1:0/callback", "'self'"},
		{"port out of range", "http://127.0.0.1:65536/callback", "'self'"},
		{"directive injection through port", "http://127.0.0.1:1234;default-src*/callback", "'self'"},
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
