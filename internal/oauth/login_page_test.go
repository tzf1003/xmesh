package oauth

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// Test_CTROAUTH01_LoginPageShowsCallbackOrigin checks that the login page names the origin the code
// will be sent to, for loopback and external https callbacks alike, and that the origin is escaped.
// conformance: CTR-OAUTH-01
func Test_CTROAUTH01_LoginPageShowsCallbackOrigin(t *testing.T) {
	long := "https://" + strings.Repeat("abcdefghij", 6) + ".example.test"
	cases := []struct {
		name, redirect, shown string
	}{
		{"loopback with port", "http://127.0.0.1:53682/callback", "http://127.0.0.1:53682"},
		{"loopback without port", "http://127.0.0.1/callback", "http://127.0.0.1"},
		{"external https", "https://claude.ai/api/mcp/auth_callback", "https://claude.ai"},
		{"external https with port and query", "https://callback.example:8443/cb?x=1", "https://callback.example:8443"},
		{"empty port", "https://callback.example:/cb", "https://callback.example"},
		{"long host", long + "/callback", long},
		{"markup in host is escaped", `https://a"b<c>&d.example/cb`, "https://a&#34;b&lt;c&gt;&amp;d.example"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, h := oauthFixture(t)
			reg, _ := json.Marshal(map[string]any{"client_name": "codex", "redirect_uris": []string{c.redirect}, "token_endpoint_auth_method": "none"})
			status, _, body := request(t, h, "POST", "/oauth/register", string(reg), "application/json")
			if status != 201 {
				t.Fatal(status, body)
			}
			var client struct {
				ClientID string `json:"client_id"`
			}
			if err := json.Unmarshal([]byte(body), &client); err != nil {
				t.Fatal(err)
			}
			query := url.Values{"response_type": {"code"}, "client_id": {client.ClientID}, "redirect_uri": {c.redirect}, "state": {"test-state"}, "code_challenge_method": {"S256"}, "code_challenge": {digest(strings.Repeat("v", 43))}}
			status, _, body = request(t, h, "GET", "/oauth/authorize?"+query.Encode(), "", "")
			if status != 200 {
				t.Fatal(status, body)
			}
			if want := `<code id="callback">` + c.shown + "</code>"; !strings.Contains(body, want) {
				t.Fatalf("login page does not show %s:\n%s", want, body)
			}
		})
	}
}
