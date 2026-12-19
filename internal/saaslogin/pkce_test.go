package saaslogin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/zalando/go-keyring"
)

const testTenant = "t-0123456789abcdef"

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Fail closed even if a test forgets to install its own fixture. The keyring
// mock is process-wide, so these tests intentionally run sequentially.
func TestMain(m *testing.M) {
	keyring.MockInit()
	defaultClient = newClient(transportFunc(func(*http.Request) (*http.Response, error) {
		return nil, errNetwork
	}), func(context.Context, string) error { return errBrowser })
	os.Exit(m.Run())
}

func useClient(t *testing.T, c *client) {
	t.Helper()
	previous := defaultClient
	keyring.MockInit()
	defaultClient = c
	t.Cleanup(func() {
		defaultClient = previous
		keyring.MockInit()
	})
}

type hostedLogin struct {
	origin                      string
	server                      *oauth.Server
	browser                     *http.Client
	formValue                   string
	opened, requests, rotations atomic.Int32
}

// newHostedLogin uses the hosted OAuth implementation with memory-only state,
// a private test CA, an in-memory keyring and a simulated browser. The real
// browser callback and the OAuth server both listen on ephemeral loopback ports.
func newHostedLogin(t *testing.T) *hostedLogin {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	f := &hostedLogin{origin: server.URL, formValue: randomValue()}
	const prefix = "/t/" + testTenant
	var err error
	f.server, err = oauth.New(oauth.Options{
		Issuer: f.origin, HostedPrefix: prefix,
		HostedLogin: func(email, value string) bool {
			return email == "test@example.invalid" && value == f.formValue
		},
	})
	if err != nil {
		t.Fatal("initializing hosted test issuer")
	}
	handler := f.server.Handler(http.NotFoundHandler())
	mux.Handle(prefix+"/", http.StripPrefix(prefix, handler))
	for _, path := range []string{"/.well-known/oauth-protected-resource" + prefix + "/mcp", "/.well-known/oauth-authorization-server" + prefix} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			r.URL.Path = strings.Replace(r.URL.Path, prefix, "", 1)
			handler.ServeHTTP(w, r)
		})
	}
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme+"://"+r.URL.Host != f.origin {
			return nil, errTarget
		}
		f.requests.Add(1)
		if r.URL.Path == prefix+"/oauth/token" {
			if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.GetBody == nil {
				return nil, errTarget
			}
			body, err := r.GetBody()
			if err != nil {
				return nil, errTarget
			}
			defer body.Close()
			data, err := io.ReadAll(body)
			form, parseErr := url.ParseQuery(string(data))
			if err != nil || parseErr != nil || form.Get("resource") != f.server.Issuer()+"/mcp" {
				return nil, errTarget
			}
			if form.Get("grant_type") == "refresh_token" {
				f.rotations.Add(1)
			}
		}
		return server.Client().Transport.RoundTrip(r)
	})
	f.browser = newClient(transport, nil).http
	useClient(t, newClient(transport, f.open))
	return f
}

var (
	csrfInput  = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	loginInput = regexp.MustCompile(`name="([^"]+)" autocomplete="current-[^"]+"`)
)

// open follows the same consent form as scripts/accept_hosted.py. Keep the
// raw query intact because the server binds its CSRF cookie to that query.
func (f *hostedLogin) open(ctx context.Context, target string) error {
	f.opened.Add(1)
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil || get.URL.Scheme+"://"+get.URL.Host+get.URL.Path != f.server.Issuer()+"/oauth/authorize" {
		return errTarget
	}
	q := get.URL.Query()
	if q.Get("resource") != f.server.Issuer()+"/mcp" || q.Get("code_challenge_method") != "S256" ||
		len(q.Get("code_challenge")) != 43 || len(q.Get("state")) != 43 || q.Has("code_verifier") || q.Has("access_token") {
		return errTarget
	}
	page, err := f.browser.Do(get)
	if err != nil {
		return errNetwork
	}
	defer page.Body.Close()
	html, err := io.ReadAll(page.Body)
	csrf, field := csrfInput.FindSubmatch(html), loginInput.FindSubmatch(html)
	if err != nil || page.StatusCode != http.StatusOK || csrf == nil || field == nil {
		return errResponse
	}
	form := url.Values{"email": {"test@example.invalid"}, string(field[1]): {f.formValue}, "csrf": {string(csrf[1])}, "consent": {"yes"}}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return errTarget
	}
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range page.Cookies() {
		post.AddCookie(cookie)
	}
	consent, err := f.browser.Do(post)
	if err != nil {
		return errNetwork
	}
	defer consent.Body.Close()
	location, err := consent.Location()
	if err != nil || consent.StatusCode != http.StatusFound || location.Scheme != "http" || location.Hostname() != "127.0.0.1" ||
		location.Port() == "" || location.Path != "/callback" || "http://"+location.Host+location.Path != q.Get("redirect_uri") ||
		location.Query().Get("state") != q.Get("state") || location.Query().Get("iss") != f.server.Issuer() {
		return errResponse
	}
	returnToCLI, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return errTarget
	}
	loopback := newClient(&http.Transport{DisableKeepAlives: true}, nil).http
	resp, err := loopback.Do(returnToCLI)
	if err != nil {
		return errCallback
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		return errCallback
	}
	return nil
}

func (f *hostedLogin) validBearer(token string) bool {
	r := httptest.NewRequest(http.MethodPost, f.server.Issuer()+"/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	_, valid := f.server.Authenticate(r)
	return valid
}

func TestHostedPKCE(t *testing.T) {
	f := newHostedLogin(t)
	ctx := t.Context()
	var out bytes.Buffer
	first, err := Login(ctx, f.origin, testTenant, &out)
	if err != nil {
		t.Fatal(err)
	}
	access, err := first.Token(ctx)
	local, ref := first.LocalToken(), first.LocalTokenRef()
	if err != nil || len(local) != 43 || !f.validBearer(access) || f.validBearer(local) || f.opened.Load() != 1 {
		t.Fatal("expected separate local and upstream credentials")
	}
	cred := first.current.Load()
	printed := fmt.Sprintf("%s %s %v %#v %v %#v", out.String(), ref, first, first, cred, cred)
	for _, private := range []string{access, local, cred.Refresh, f.formValue, "state=", "code_challenge=", "https://"} {
		if strings.Contains(printed, private) {
			t.Fatal("unsafe connector status output")
		}
	}
	if resolved, err := ResolveLocalToken(f.origin, testTenant, ref); err != nil || resolved != local {
		t.Fatal("local keyring reference did not resolve")
	}
	if _, err := ResolveLocalToken(f.origin, "t-111111111111", ref); err == nil {
		t.Fatal("accepted reference for a different tenant")
	}
	if _, err := ResolveLocalToken(f.origin, testTenant, strings.Replace(ref, localService, service, 1)); err == nil {
		t.Fatal("accepted reference to the grant service")
	}
	// Simulate a process restart with an expired access token. Only the
	// in-memory keyring and test issuer persist across the restart.
	requests := f.requests.Load()
	defaultClient = newClient(f.browser.Transport, f.open)
	defaultClient.now = func() time.Time { return time.Unix(cred.Expires+1, 0) }
	s, err := Restore(f.origin, testTenant)
	if err != nil || s.LocalToken() != local || s.LocalTokenRef() != ref || f.requests.Load() != requests || f.opened.Load() != 1 {
		t.Fatal("offline restore changed credentials or attempted a network request")
	}
	var group sync.WaitGroup
	results := make([]string, 20)
	for i := range results {
		group.Go(func() {
			value, err := s.Token(ctx)
			if err != nil {
				t.Error("refresh failed")
			}
			results[i] = value
		})
	}
	group.Wait()
	for _, value := range results {
		if value == access || value != results[0] || !f.validBearer(value) {
			t.Fatal("concurrent requests did not share a fresh grant")
		}
	}
	if f.rotations.Load() != 1 || s.current.Load().Refresh == cred.Refresh || s.LocalToken() != local {
		t.Fatal("expected one refresh rotation preserving the local bearer")
	}
	restored, err := Login(ctx, f.origin, testTenant, nil)
	if err != nil || restored != s || restored.current.Load().Access != results[0] || f.opened.Load() != 1 || f.rotations.Load() != 1 {
		t.Fatal("login did not reuse the persisted rotation")
	}
	if Forget(f.origin, testTenant) != nil || Forget(f.origin, testTenant) != nil || s.LocalToken() != "" || s.LocalTokenRef() != "" {
		t.Fatal("local cleanup failed")
	}
	if value, err := s.Token(ctx); value != "" || !errors.Is(err, ErrLoginRequired) {
		t.Fatal("forgotten session remained active")
	}
	if value, err := ResolveLocalToken(f.origin, testTenant, ref); value != "" || !errors.Is(err, ErrLoginRequired) {
		t.Fatal("forgotten local reference remained usable")
	}
	if _, err := Restore(f.origin, testTenant); !errors.Is(err, ErrLoginRequired) {
		t.Fatal("forgotten grant remained usable")
	}
}
