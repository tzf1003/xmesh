package hostaccount

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	testOrigin   = "https://console.example.test"
	testPassword = "local test passphrase 42"
)

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv("XMESH_SIGNUP_CODE", "")
	return openStore(t, t.TempDir())
}

func handler(s *Store) http.Handler {
	mux := http.NewServeMux()
	s.Register(mux)
	return mux
}

func credentials(email string) string {
	return `{"email":"` + email + `","password":"` + testPassword + `"}`
}

func request(path, body string, cookies ...*http.Cookie) *http.Request {
	method := http.MethodPost
	if path == "/v1/me" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	if method == http.MethodPost {
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	return r
}

func perform(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("response status %d, want %d and non-cacheable JSON", w.Code, status)
	}
	if status >= 400 {
		var data map[string]string
		if json.Unmarshal(w.Body.Bytes(), &data) != nil || len(data) != 1 || data["error"] == "" || w.Header().Get("Set-Cookie") != "" {
			t.Fatal("expected only a public error code and no cookie")
		}
	}
}

func publicAccount(t *testing.T, raw []byte) Account {
	t.Helper()
	var data map[string]string
	if err := json.Unmarshal(raw, &data); err != nil || len(data) != 2 || data["email"] == "" || !regexp.MustCompile(`^t-[0-9a-f]{32}$`).MatchString(data["tenant_id"]) {
		t.Fatal("expected tenant_id and email only")
	}
	return Account{TenantID: data["tenant_id"], Email: data["email"]}
}

func signedIn(t *testing.T, w *httptest.ResponseRecorder) (Account, *http.Cookie) {
	t.Helper()
	checkStatus(t, w, http.StatusOK)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != cookieName || cookies[0].Value == "" {
		t.Fatal("missing session cookie")
	}
	return publicAccount(t, w.Body.Bytes()), cookies[0]
}

// Exercise the same-origin fetch contract over an actual local TLS connection,
// including browser-style automatic storage, attachment and removal of cookies.
func TestHTTPSConsoleLifecycle(t *testing.T) {
	t.Setenv("XMESH_SIGNUP_CODE", "test-invite")
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	s, err := Open(t.TempDir(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.Register(mux)
	client := server.Client()
	client.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(path, body string, want int) ([]byte, []*http.Cookie) {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		r, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			r.Header.Set("Origin", server.URL)
			r.Header.Set("Content-Type", "application/json")
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" || !json.Valid(raw) {
			t.Fatalf("%s %s status %d, want %d and non-cacheable JSON", method, path, res.StatusCode, want)
		}
		return raw, res.Cookies()
	}
	fetch("/v1/me", "", 401)
	body := credentials(" Owner@Example.test ")
	fetch("/v1/signup", body, 403)
	fetch("/v1/signup", strings.TrimSuffix(body, "}")+`,"signup_code":"wrong"}`, 403)
	if len(s.Accounts()) != 0 {
		t.Fatal("registration without a valid code changed the directory")
	}
	raw, cookies := fetch("/v1/signup", strings.TrimSuffix(body, "}")+`,"signup_code":"test-invite"}`, 200)
	a := publicAccount(t, raw)
	if len(cookies) != 1 || a.Email != "owner@example.test" {
		t.Fatal("signup did not set a cookie or normalize the account")
	}
	c := cookies[0]
	if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.MaxAge != int(sessionTTL/time.Second) || c.Expires.IsZero() {
		t.Fatal("session cookie attributes")
	}
	// Go 1.27 treats loopback as a secure context even over HTTP. Check the
	// same cookie against a non-loopback origin in the jar, without dialing it.
	u, _ := url.Parse(testOrigin)
	client.Jar.SetCookies(u, cookies)
	if len(client.Jar.Cookies(u)) != 1 {
		t.Fatal("secure cookie missing on HTTPS")
	}
	u.Scheme = "http"
	if len(client.Jar.Cookies(u)) != 0 {
		t.Fatal("secure cookie available over HTTP")
	}
	raw, _ = fetch("/v1/me", "", 200)
	if publicAccount(t, raw) != a {
		t.Fatal("me lost the signup session")
	}
	_, cleared := fetch("/v1/logout", "{}", 200)
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Value != "" || !cleared[0].Secure || !cleared[0].HttpOnly || cleared[0].Path != "/" {
		t.Fatal("logout did not clear the secure session")
	}
	fetch("/v1/me", "", 401)
	fetch("/v1/logout", "{}", 200)
	fetch("/v1/login", strings.ReplaceAll(body, testPassword, "incorrect passphrase"), 401)
	raw, cookies = fetch("/v1/login", body, 200)
	if publicAccount(t, raw) != a || len(cookies) != 1 || cookies[0].Value == c.Value {
		t.Fatal("login should preserve the tenant and issue a fresh session")
	}
	fetch("/v1/me", "", 200)
}

func TestRequestBoundaries(t *testing.T) {
	s := newStore(t)
	h := handler(s)
	_, cookie := signedIn(t, perform(h, request("/v1/signup", credentials("owner@example.test"))))
	for _, path := range []string{"/v1/signup", "/v1/login", "/v1/logout"} {
		for _, origin := range []string{"", "null", "http://console.example.test", testOrigin + ".other", testOrigin + ":8443", testOrigin + "/", "https://user@console.example.test", testOrigin + "#", testOrigin + "?"} {
			r := request(path, "{}", cookie)
			r.Header.Del("Origin")
			if origin != "" {
				r.Header.Set("Origin", origin)
			}
			r.Header.Set("Referer", testOrigin+"/")
			checkStatus(t, perform(h, r), 403)
		}
		r := request(path, "{}", cookie)
		r.Header.Add("Origin", testOrigin)
		checkStatus(t, perform(h, r), 403)
		r = request(path, "{}", cookie)
		r.Host = "other.example.test"
		r.Header.Set("X-Forwarded-Host", "console.example.test")
		checkStatus(t, perform(h, r), 421)
		r = request(path, "{}", cookie)
		r.Method = "GET"
		checkStatus(t, perform(h, r), 405)
		r = request(path, "{}", cookie)
		r.Header.Set("Content-Type", "text/plain")
		checkStatus(t, perform(h, r), 415)
	}
	for _, body := range []string{"", "null", "[]", "{} {}", `{"tenant_id":"t-fake"}`, `{"email":"a","email":"b"}`, `{"Email":"name"}`, `{"email":123}`, "{\xff}"} {
		checkStatus(t, perform(h, request("/v1/login", body)), 400)
	}
	checkStatus(t, perform(h, request("/v1/login", strings.Repeat(" ", 8193))), 413)
	checkStatus(t, perform(h, request("/v1/logout", `{"all":true}`, cookie)), 400)
	r := request("/v1/me", "", cookie)
	r.Header.Set("Origin", "https://other.example.test")
	checkStatus(t, perform(h, r), 403)
	r.Method = "POST"
	checkStatus(t, perform(h, r), 405)
	checkStatus(t, perform(h, request("/v1/me", "", cookie)), 200)
	r = request("/v1/logout", "{}", cookie)
	r.Header.Set("Origin", "https://CONSOLE.example.test:443")
	checkStatus(t, perform(h, r), 200)
}

func TestSignupValidation(t *testing.T) {
	s := newStore(t)
	h := handler(s)
	for i, body := range []string{credentials("bad"), credentials("Name <me@example.test>"), credentials("a@b@example.test"),
		`{"email":"user@example.test","password":"短密码"}`, `{"email":"user@example.test","password":"          "}`,
		`{"email":"user@example.test","password":"` + strings.Repeat("x", 1025) + `"}`} {
		r := request("/v1/signup", body)
		if i%2 == 0 {
			r.RemoteAddr = "[::1]:1234"
		}
		checkStatus(t, perform(h, r), 400)
	}
	if len(s.Accounts()) != 0 {
		t.Fatal("invalid credentials created an account")
	}
}
