package saaslogin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

const secondTenant = "t-" + "fdecba9876543210"

func TestCallbackBinding(t *testing.T) {
	issuer, state, code := "https://example.invalid/t/"+testTenant, randomValue(), randomValue()
	c, err := newCallback(issuer, state)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	valid := url.Values{"state": {state}, "iss": {issuer}, "code": {code}}.Encode()
	check := func(query, host, origin, path string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path+"?"+query, nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		c.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Referrer-Policy") != "no-referrer" || strings.Contains(w.Body.String(), code) || strings.Contains(w.Body.String(), state) {
			t.Fatal("unexpected callback status or body")
		}
	}
	host := c.listener.Addr().String()
	for _, query := range []string{
		strings.Replace(valid, state, randomValue(), 1), strings.Replace(valid, testTenant, secondTenant, 1),
		valid + "&state=" + state, valid + "&iss=" + url.QueryEscape(issuer), valid + "&error=access_denied", valid + "&code=" + code,
		valid + "&x=%ZZ", "code=" + code + "&state=" + state, "state=" + state + "&iss=" + url.QueryEscape(issuer),
	} {
		check(query, host, "", "/callback", 400)
	}
	check(valid, "other.invalid", "", "/callback", 400)
	check(valid, host, "https://other.invalid", "/callback", 400)
	check(valid, host, "", "/other", 400)
	check(valid, host, "", "/callback", 200)
	check(valid, host, "", "/callback", 400)
	if <-c.code != code {
		t.Fatal("wrong code selected")
	}
}

func TestCallbackFailure(t *testing.T) {
	for _, want := range []error{errBrowser, context.Canceled, errDenied} {
		c, err := newCallback("https://example.invalid/t/"+testTenant, randomValue())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		open := func(context.Context, string) error {
			switch want {
			case errBrowser:
				return errors.New(randomValue())
			case context.Canceled:
				cancel()
			case errDenied:
				query := url.Values{"error": {"access_denied"}, "state": {c.state}, "iss": {c.issuer}}
				r := httptest.NewRequest(http.MethodGet, "/callback?"+query.Encode(), nil)
				r.Host = c.listener.Addr().String()
				c.ServeHTTP(httptest.NewRecorder(), r)
			}
			return nil
		}
		code, err := c.wait(ctx, open, "", nil)
		cancel()
		c.close()
		if code != "" || !errors.Is(err, want) {
			t.Fatal("expected a safe callback failure")
		}
	}
}

func TestKeyringUnavailable(t *testing.T) {
	f := newHostedLogin(t)
	keyring.MockInitWithError(errors.New(randomValue()))
	if s, err := Login(t.Context(), f.origin, testTenant, nil); s != nil || err != ErrStorageUnavailable {
		t.Fatal("login accepted keyring failure")
	}
	if s, err := Restore(f.origin, testTenant); s != nil || err != ErrStorageUnavailable || Forget(f.origin, testTenant) != ErrStorageUnavailable {
		t.Fatal("expected sanitized keyring errors")
	}
	if f.requests.Load() != 0 || f.opened.Load() != 0 {
		t.Fatal("attempted authorization before keyring check")
	}
	keyring.MockInit()
	defaultClient.open = func(ctx context.Context, target string) error {
		err := f.open(ctx, target)
		keyring.MockInitWithError(errors.New(randomValue()))
		return err
	}
	if s, err := Login(t.Context(), f.origin, testTenant, nil); s != nil || err != ErrStorageUnavailable {
		t.Fatal("login activated a grant after a failed write")
	}
}

func TestTenantBoundStorage(t *testing.T) {
	f := newHostedLogin(t)
	if _, err := Login(t.Context(), "http://example.invalid", testTenant, nil); err != errTarget {
		t.Fatal("expected HTTPS validation")
	}
	if _, err := Restore(f.origin, "../other"); err != errTarget {
		t.Fatal("expected tenant validation")
	}
	s, err := Login(t.Context(), f.origin, testTenant, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := s.account
	b, _ := defaultClient.account(f.origin, secondTenant)
	raw, err := keyring.Get(service, a.user)
	if err != nil || strings.Contains(raw, s.LocalToken()) || keyring.Set(service, b.user, raw) != nil {
		t.Fatal("expected a separate local bearer item")
	}
	if _, err := Restore(f.origin, secondTenant); err != errInvalid || Forget(f.origin, secondTenant) != nil {
		t.Fatal("accepted a grant for another tenant")
	}
	if _, err := Restore(f.origin, testTenant); err != nil {
		t.Fatal("cleanup crossed tenants")
	}
	if keyring.Set(localService, a.user, randomValue()) != nil {
		t.Fatal("setting mock item")
	}
	if s, err := Restore(f.origin, testTenant); s != nil || err != errInvalid {
		t.Fatal("accepted mismatched keyring items")
	}
}

func TestRevokedGrant(t *testing.T) {
	f := newHostedLogin(t)
	ctx := t.Context()
	s, err := Login(ctx, f.origin, testTenant, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := s.current.Load()
	if ok, err := f.server.RevokeClient(before.Client); !ok || err != nil {
		t.Fatal("revoking test grant")
	}
	defaultClient.now = func() time.Time { return time.Unix(before.Expires-10, 0) }
	if token, err := s.Token(ctx); token != "" || err != ErrLoginRequired || f.opened.Load() != 1 || s.LocalToken() != "" {
		t.Fatal("rejected refresh must invalidate the session and require interactive login")
	}
	s, err = Login(ctx, f.origin, testTenant, nil)
	if err != nil || f.opened.Load() != 2 || s.LocalToken() == before.Local {
		t.Fatal("expected a new interactive grant")
	}
}

func TestDiscoveryFailure(t *testing.T) {
	for _, mode := range []string{"redirect", "resource", "issuer", "challenge", "callback", "response"} {
		t.Run(mode, func(t *testing.T) {
			f := newHostedLogin(t)
			target := map[string]string{"issuer": "/oauth-authorization-server/", "challenge": "/oauth-authorization-server/", "callback": "/oauth/register", "response": "/oauth/token"}[mode]
			var hits int
			defaultClient.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				resp, err := f.browser.Transport.RoundTrip(r)
				if err != nil || !strings.Contains(r.URL.Path, target) {
					return resp, err
				}
				hits++
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				body := string(raw)
				switch mode {
				case "redirect":
					resp.StatusCode = 307
					resp.Header.Set("Location", f.origin+"/other")
				case "resource", "issuer":
					body = strings.ReplaceAll(body, testTenant, secondTenant)
				case "challenge":
					body = strings.ReplaceAll(body, "S256", "plain")
				case "callback":
					body = strings.ReplaceAll(body, "/callback", "/other")
				case "response":
					body = strings.ReplaceAll(body, `"expires_in":3600`, `"expires_in":0`)
				}
				resp.Body = io.NopCloser(strings.NewReader(body))
				return resp, nil
			})
			s, err := Login(t.Context(), f.origin, testTenant, nil)
			if s != nil || (err != errDiscover && err != errResponse) || hits != 1 || mode != "response" && f.opened.Load() != 0 {
				t.Fatal("expected an early, sanitized authorization failure")
			}
			if _, err := Restore(f.origin, testTenant); err != ErrLoginRequired {
				t.Fatal("failed login left a usable grant")
			}
		})
	}
}
