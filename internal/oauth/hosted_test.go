package oauth

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const (
	hostedOrigin   = "https://mesh.example:8443"
	hostedCallback = "http://127.0.0.1:4321/callback?app=cli"
	hostedDefaults = "devices:read sys:* fs:read:* exec:*"
)

func hostedOptions(t *testing.T, prefix, email string) Options {
	t.Helper()
	return Options{
		Issuer: hostedOrigin, HostedPrefix: prefix, StateDir: t.TempDir(),
		HostedLogin: func(e, password string) bool { return e == email && password == "test password" },
	}
}

func TestHostedOptions(t *testing.T) {
	o := hostedOptions(t, "/t/t-abc123", "one@example.test")
	o.Password = random()
	for _, prefix := range []string{"", "/", "/t/", "/t/t-", "t/t-aa", "/t/aa", "/t/t-A", "/t/t-0g", "/t/t-1/", "/t/t-1/../t-2", "/t/t-1?x", "/t/t-1#x", "/t/t-%61", "/t/t-a\n"} {
		bad := o
		bad.HostedPrefix = prefix
		if _, err := New(bad); err == nil {
			t.Errorf("accepted prefix %q", prefix)
		}
	}
	for _, origin := range []string{
		"http://mesh.example", hostedOrigin + "/", hostedOrigin + o.HostedPrefix, hostedOrigin + "?", hostedOrigin + "#",
		"https://:8443", "https://mesh.example:", "https://mesh.example:0", "https://mesh.example:65536",
	} {
		bad := o
		bad.Issuer = origin
		if _, err := New(bad); err == nil {
			t.Errorf("accepted issuer %q", origin)
		}
	}
	o.HostedLogin = nil
	if _, err := New(o); err == nil {
		t.Fatal("accepted a hosted prefix with a missing login callback")
	}
}

// Match the outer router: all requests carry the public URL, but Handler sees
// the standard endpoint path. The MCP stub reports the scopes it actually gets.
type hostedFixture struct {
	*Server
	handler http.Handler
}

func serveHosted(t *testing.T, o Options) hostedFixture {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	mcp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := FromContext(r.Context())
		if !ok || r.URL.Path != "/mcp" {
			t.Fatal("missing MCP identity or wrong path")
		}
		writeJSON(w, 200, strings.Join(token.Scopes, " "))
	})
	return hostedFixture{s, http.StripPrefix(o.HostedPrefix, s.Handler(mcp))}
}

func (h hostedFixture) send(t *testing.T, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	if w.Code != want {
		var result struct{ Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		t.Fatalf("%s %s: got %d (%s), want %d", r.Method, r.URL.Path, w.Code, result.Error, want)
	}
	return w
}

func (h hostedFixture) get(t *testing.T, path string, want int) *httptest.ResponseRecorder {
	t.Helper()
	return h.send(t, httptest.NewRequest("GET", h.Issuer()+path, nil), want)
}

func (h hostedFixture) post(t *testing.T, path string, form url.Values, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", h.Issuer()+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return h.send(t, r, want)
}

func (h hostedFixture) registerClient(t *testing.T, scope, wantScope string, want int) string {
	t.Helper()
	client := map[string]any{"client_name": "CLI", "redirect_uris": []string{hostedCallback}, "token_endpoint_auth_method": "none"}
	if scope != "" {
		client["scope"] = scope
	}
	body, _ := json.Marshal(client)
	r := httptest.NewRequest("POST", h.Issuer()+"/oauth/register", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	w := h.send(t, r, want)
	if want != 201 {
		return ""
	}
	var registered struct {
		ID    string `json:"client_id"`
		Scope string `json:"scope"`
	}
	if json.Unmarshal(w.Body.Bytes(), &registered) != nil || registered.ID == "" || registered.Scope != wantScope {
		t.Fatalf("registered scope %q, want %q", registered.Scope, wantScope)
	}
	return registered.ID
}

func hostedQuery(id, verifier string) url.Values {
	return url.Values{
		"client_id": {id}, "redirect_uri": {hostedCallback}, "response_type": {"code"}, "state": {"cli state"},
		"code_challenge": {digest(verifier)}, "code_challenge_method": {"S256"},
	}
}

func (h hostedFixture) page(t *testing.T, path, email, scope string) (url.Values, *http.Cookie) {
	t.Helper()
	w := h.get(t, path, 200)
	page := w.Body.String()
	action := regexp.MustCompile(`<form method="post" action="([^"]+)"`).FindStringSubmatch(page)
	if len(action) != 2 || html.UnescapeString(action[1]) != h.hostedPrefix+path {
		t.Fatal("form action changed the tenant or authorization query")
	}
	for _, text := range []string{
		`<code id="scopes">` + scope + `</code>`, `<code id="resource">` + h.Issuer() + `/mcp</code>`,
		`<code id="callback">http://127.0.0.1:4321</code>`, `type="email" name="email"`, `type="password" name="password"`,
		`type="checkbox" name="consent" value="yes" required>`,
	} {
		if !strings.Contains(page, text) {
			t.Fatalf("missing consent page element %q", text)
		}
	}
	cookies := w.Result().Cookies()
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)
	if len(cookies) != 1 || len(csrf) != 2 || cookies[0].Name != "xmesh_csrf" || cookies[0].Value != csrf[1] ||
		cookies[0].Path != h.hostedPrefix+"/oauth/authorize" || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("invalid hosted CSRF cookie or hidden field")
	}
	return url.Values{"csrf": {csrf[1]}, "email": {email}, "password": {"test password"}, "consent": {"yes"}}, cookies[0]
}

func (h hostedFixture) authorizeCode(t *testing.T, path string, form url.Values, cookie *http.Cookie) string {
	t.Helper()
	w := h.post(t, path, form, cookie, 302)
	target, err := url.Parse(w.Header().Get("Location"))
	if err != nil || target.Scheme+"://"+target.Host+target.Path != "http://127.0.0.1:4321/callback" {
		t.Fatal("wrong callback")
	}
	q := target.Query()
	if q.Get("app") != "cli" || q.Get("iss") != h.Issuer() || q.Get("state") != "cli state" || q.Get("code") == "" {
		t.Fatal("invalid authorization response")
	}
	return q.Get("code")
}

func (h hostedFixture) tokens(t *testing.T, form url.Values, scope string) (string, string) {
	t.Helper()
	w := h.post(t, "/oauth/token", form, nil, 200)
	var result struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Scope   string `json:"scope"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Scope != scope || result.Access == "" || result.Refresh == "" {
		t.Fatalf("token response scope %q, want %q", result.Scope, scope)
	}
	return result.Access, result.Refresh
}

func (h hostedFixture) mcp(t *testing.T, bearer string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", h.Issuer()+"/mcp", nil)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := h.send(t, r, want)
	if want == 401 && w.Header().Get("WWW-Authenticate") != `Bearer resource_metadata="`+h.Issuer()+`/.well-known/oauth-protected-resource"` {
		t.Fatal("wrong resource metadata challenge")
	}
	return w
}

func TestHostedDiscoveryAndDefaultConsent(t *testing.T) {
	o := hostedOptions(t, "/t/t-abc123", "one@example.test")
	calls := 0
	login := o.HostedLogin
	o.HostedLogin = func(email, password string) bool {
		calls++
		return login(email, password)
	}
	h := serveHosted(t, o)
	issuer := hostedOrigin + o.HostedPrefix
	if h.Issuer() != issuer {
		t.Fatal(h.Issuer())
	}
	h.mcp(t, "", 401)
	r := httptest.NewRequest("GET", issuer+"/.well-known/oauth-authorization-server", nil)
	r.Host = "other.example:8443"
	h.send(t, r, 421)
	metadata := h.get(t, "/.well-known/oauth-authorization-server", 200)
	var doc map[string]any
	if json.Unmarshal(metadata.Body.Bytes(), &doc) != nil || doc["issuer"] != issuer || doc["authorization_response_iss_parameter_supported"] != true ||
		doc["authorization_endpoint"] != issuer+"/oauth/authorize" || doc["token_endpoint"] != issuer+"/oauth/token" || doc["registration_endpoint"] != issuer+"/oauth/register" {
		t.Fatal("wrong authorization metadata", doc)
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		var resource struct {
			Resource string
			Servers  []string `json:"authorization_servers"`
			Scopes   []string `json:"scopes_supported"`
		}
		if json.Unmarshal(h.get(t, p, 200).Body.Bytes(), &resource) != nil || resource.Resource != issuer+"/mcp" ||
			len(resource.Servers) != 1 || resource.Servers[0] != issuer || strings.Join(resource.Scopes, " ") != hostedDefaults {
			t.Fatal("wrong protected resource metadata", resource)
		}
	}
	id := h.registerClient(t, "", hostedDefaults, 201)
	verifier := random()
	q := hostedQuery(id, verifier)
	q.Set("resource", issuer+"/mcp")
	path := "/oauth/authorize?" + q.Encode()
	form, cookie := h.page(t, path, "one@example.test", hostedDefaults)
	form.Del("consent")
	h.post(t, path, form, cookie, 400)
	form.Set("consent", "yes")
	h.post(t, path, form, nil, 400)
	h.post(t, path+"&scope=devices%3Aread", form, cookie, 400)
	if calls != 0 {
		t.Fatal("checked credentials before consent and CSRF")
	}
	code := h.authorizeCode(t, path, form, cookie)
	h.post(t, path, form, cookie, 400)
	if calls != 1 {
		t.Fatal("unexpected login count", calls)
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "code": {code}, "redirect_uri": {hostedCallback}, "resource": {issuer + "/mcp"}, "code_verifier": {random()}}
	h.post(t, "/oauth/token", exchange, nil, 400)
	exchange.Set("code_verifier", verifier)
	access, _ := h.tokens(t, exchange, hostedDefaults)
	h.post(t, "/oauth/token", exchange, nil, 400)
	var granted string
	if json.Unmarshal(h.mcp(t, access, 200).Body.Bytes(), &granted) != nil || granted != hostedDefaults {
		t.Fatal("MCP received unexpected scopes", granted)
	}
}

func TestHostedTenantIsolation(t *testing.T) {
	const emailA, emailB = "one@example.test", "two@example.test"
	aOpts := hostedOptions(t, "/t/t-aa", emailA)
	bOpts := hostedOptions(t, "/t/t-bb", emailB)
	// Hold every OAuth client parameter constant so a foreign credential
	// cannot be rejected merely because the client IDs or PKCE values differ.
	aOpts.Clients = map[string][]string{"cli": {"devices:read"}}
	bOpts.Clients = aOpts.Clients
	a, b := serveHosted(t, aOpts), serveHosted(t, bOpts)
	verifier := random()
	dynamic := a.registerClient(t, "", hostedDefaults, 201)
	b.get(t, "/oauth/authorize?"+hostedQuery(dynamic, verifier).Encode(), 400)
	q := hostedQuery("cli", verifier)
	path := "/oauth/authorize?" + q.Encode()
	for _, resource := range []string{hostedOrigin + "/mcp", b.Issuer() + "/mcp", a.Issuer() + "/mcp?x"} {
		q.Set("resource", resource)
		a.get(t, "/oauth/authorize?"+q.Encode(), 400)
	}
	q.Set("resource", a.Issuer()+"/mcp")
	q.Add("resource", b.Issuer()+"/mcp")
	a.get(t, "/oauth/authorize?"+q.Encode(), 400)

	formA, cookieA := a.page(t, path, emailA, "devices:read")
	formB, cookieB := b.page(t, path, emailB, "devices:read")
	a.post(t, path, formB, cookieB, 400)
	b.post(t, path, formA, cookieA, 400)
	formA.Set("email", emailB)
	a.post(t, path, formA, cookieA, 401)
	formA.Set("email", emailA)
	codeA := a.authorizeCode(t, path, formA, cookieA)
	codeB := b.authorizeCode(t, path, formB, cookieB)
	exchange := url.Values{"grant_type": {"authorization_code"}, "client_id": {"cli"}, "code_verifier": {verifier}, "redirect_uri": {hostedCallback}, "code": {codeA}}
	b.post(t, "/oauth/token", exchange, nil, 400)
	// Even when authorize omitted resource, exchange and refresh stay local.
	exchange.Set("resource", b.Issuer()+"/mcp")
	a.post(t, "/oauth/token", exchange, nil, 400)
	exchange.Set("resource", a.Issuer()+"/mcp")
	accessA, refreshA := a.tokens(t, exchange, "devices:read")
	exchange.Del("resource")
	exchange.Set("code", codeB)
	a.post(t, "/oauth/token", exchange, nil, 400)
	accessB, refreshB := b.tokens(t, exchange, "devices:read")

	checkAccess := func() {
		t.Helper()
		a.mcp(t, accessA, 200)
		b.mcp(t, accessA, 401)
		b.mcp(t, accessB, 200)
		a.mcp(t, accessB, 401)
	}
	checkAccess()
	a, b = serveHosted(t, aOpts), serveHosted(t, bOpts)
	checkAccess()
	a.get(t, "/oauth/authorize?"+hostedQuery(dynamic, verifier).Encode(), 200)
	b.get(t, "/oauth/authorize?"+hostedQuery(dynamic, verifier).Encode(), 400)
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {"cli"}, "refresh_token": {refreshA}}
	b.post(t, "/oauth/token", refresh, nil, 400)
	refresh.Set("resource", b.Issuer()+"/mcp")
	a.post(t, "/oauth/token", refresh, nil, 400)
	refresh.Set("resource", a.Issuer()+"/mcp")
	newAccess, _ := a.tokens(t, refresh, "devices:read")
	a.post(t, "/oauth/token", refresh, nil, 400)
	b.mcp(t, newAccess, 401)
	refresh.Del("resource")
	refresh.Set("refresh_token", refreshB)
	a.post(t, "/oauth/token", refresh, nil, 400)
	b.tokens(t, refresh, "devices:read")
}

func TestHostedScopeLimits(t *testing.T) {
	o := hostedOptions(t, "/t/t-01", "one@example.test")
	o.DynamicScopes = []string{"devices:read", "fs:read:mac"}
	h := serveHosted(t, o)
	h.registerClient(t, "fs:write:*", "", 400)
	id := h.registerClient(t, "", "devices:read fs:read:mac", 201)
	q := hostedQuery(id, random())
	q.Set("scope", "fs:read:mac")
	h.page(t, "/oauth/authorize?"+q.Encode(), "one@example.test", "fs:read:mac")
	q.Set("scope", "fs:read:*")
	h.get(t, "/oauth/authorize?"+q.Encode(), 400)
	id = h.registerClient(t, "devices:read", "devices:read", 201)
	q = hostedQuery(id, random())
	h.page(t, "/oauth/authorize?"+q.Encode(), "one@example.test", "devices:read")
	q.Set("scope", "fs:read:mac")
	h.get(t, "/oauth/authorize?"+q.Encode(), 400)
	q.Del("scope")
	q.Del("code_challenge")
	h.get(t, "/oauth/authorize?"+q.Encode(), 400)
	o.DynamicScopes = []string{}
	h = serveHosted(t, o)
	id = h.registerClient(t, "", "", 201)
	h.page(t, "/oauth/authorize?"+hostedQuery(id, random()).Encode(), "one@example.test", "")
}

func TestHostedLoginLimitPerTenant(t *testing.T) {
	o := hostedOptions(t, "/t/t-a", "one@example.test")
	o.Password = random()
	o.Clients = map[string][]string{"cli": {"devices:read"}}
	calls := 0
	o.HostedLogin = func(email, password string) bool {
		calls++
		return false
	}
	h := serveHosted(t, o)
	path := "/oauth/authorize?" + hostedQuery("cli", random()).Encode()
	form, cookie := h.page(t, path, "one@example.test", "devices:read")
	form.Set("password", o.Password)
	h.post(t, path, form, cookie, 401)
	h.SetPassword("replacement")
	form.Set("password", "replacement")
	for range 4 {
		h.post(t, path, form, cookie, 401)
	}
	w := h.post(t, path, form, cookie, 429)
	if calls != 5 || w.Header().Get("Retry-After") == "" {
		t.Fatal("login lock did not protect hosted callback")
	}
	other := hostedOptions(t, "/t/t-b", "two@example.test")
	other.Clients = o.Clients
	b := serveHosted(t, other)
	form, cookie = b.page(t, path, "two@example.test", "devices:read")
	b.authorizeCode(t, path, form, cookie)
}

func TestHostedRevocationDuringLogin(t *testing.T) {
	o := hostedOptions(t, "/t/t-12", "one@example.test")
	o.Clients = map[string][]string{"cli": {"devices:read"}}
	var h hostedFixture
	o.HostedLogin = func(email, password string) bool {
		if revoked, err := h.RevokeClient("cli"); err != nil || !revoked {
			t.Fatal("revoke during login", err)
		}
		return true
	}
	h = serveHosted(t, o)
	path := "/oauth/authorize?" + hostedQuery("cli", random()).Encode()
	form, cookie := h.page(t, path, "one@example.test", "devices:read")
	h.post(t, path, form, cookie, 400)
	if len(h.Clients()) != 0 || len(h.codes) != 0 {
		t.Fatal("issued a grant to a revoked client")
	}
}

func TestHostedHTTPSConsentCallback(t *testing.T) {
	s, err := New(hostedOptions(t, "/t/t-abc", "test@example.test"))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"https://*.example.test/callback", "https://:8000/", "https://example.test:0/callback", "https://example.test:99999/callback", "https://abc;example.test/path"} {
		if s.validRedirect(raw) {
			t.Errorf("accepted invalid HTTPS callback %s", raw)
		}
	}
	raw := "https://client.example.test:9443/path?opaque=some-value"
	if !s.validRedirect(raw) || !strings.HasSuffix(s.consentCSP(raw), "form-action 'self' https://client.example.test:9443; frame-ancestors 'none'") {
		t.Fatal("CSP must allow exactly the selected HTTPS origin after consent")
	}
}
