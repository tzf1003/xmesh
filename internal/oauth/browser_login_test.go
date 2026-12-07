package oauth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// browserIssuerHost is the name Chromium uses for the issuer. host-resolver-rules maps it to loopback.
const browserIssuerHost = "issuer.test"

// conformance: CTR-OAUTH-01
// Test_CTROAUTH01_BrowserFollowsCallbackAfterLogin runs the whole login in a real Chromium: the
// login page, the password POST, the 302 to the CLI's loopback callback (both 127.0.0.1 and
// localhost), and the code exchange. It needs XMESH_TEST_BROWSER set to a Chromium binary and is
// skipped otherwise.
func Test_CTROAUTH01_BrowserFollowsCallbackAfterLogin(t *testing.T) {
	browser := os.Getenv("XMESH_TEST_BROWSER")
	if browser == "" {
		t.Skip("XMESH_TEST_BROWSER is not set; this test needs a Chromium binary")
	}
	chrome, err := exec.LookPath(browser)
	if err != nil {
		t.Fatalf("XMESH_TEST_BROWSER=%q: %v", browser, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// The issuer serves TLS on a loopback port, reached as issuer.test. Chromium is told to trust
	// this one certificate by its public key, so no other certificate check is turned off.
	cert, leaf := issuerTLSCert(t)
	srv := httptest.NewUnstartedServer(nil)
	issuer := fmt.Sprintf("https://%s:%d", browserIssuerHost, srv.Listener.Addr().(*net.TCPAddr).Port)
	const password = "correct horse battery staple"
	server, err := New(Options{Issuer: issuer, Password: password, StateDir: t.TempDir(), DynamicScopes: []string{"devices:read"}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = server.Handler(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	issuerClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// The CLI's loopback listener. It records the navigation that carries the code.
	type callbackHit struct{ mode, dest, state, code string }
	hits := make(chan callbackHit, 4)
	callbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		select {
		case hits <- callbackHit{mode: r.Header.Get("Sec-Fetch-Mode"), dest: r.Header.Get("Sec-Fetch-Dest"), state: q.Get("state"), code: q.Get("code")}:
		default:
		}
		fmt.Fprint(w, "signed in")
	}))
	t.Cleanup(callbackSrv.Close)
	callback := callbackSrv.URL + "/callback"

	// register creates a public client with one redirect URI and returns its client_id.
	register := func(redirect string) string {
		t.Helper()
		reg, _ := json.Marshal(map[string]any{"client_name": "xmesh-browser-e2e", "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none"})
		status, body := postIssuer(t, issuerClient, issuer+"/oauth/register", "application/json", reg)
		var registered struct {
			ClientID string `json:"client_id"`
		}
		if status != 201 || json.Unmarshal(body, &registered) != nil || registered.ClientID == "" {
			t.Fatalf("register %s: status %d body %s", redirect, status, body)
		}
		return registered.ClientID
	}
	loopbackClient := register(callback)
	// RFC 8252 also names localhost. The same listener serves it: the listener is on 127.0.0.1,
	// which Chromium reaches when it cannot connect to ::1.
	callbackPort := callbackSrv.Listener.Addr().(*net.TCPAddr).Port
	localhostOrigin := fmt.Sprintf("http://localhost:%d", callbackPort)
	localhostCallback := localhostOrigin + "/callback"
	localhostClient := register(localhostCallback)

	const state = "browser-state"
	verifier := strings.Repeat("v", 43)
	resource := issuer + "/mcp"
	authorizeURL := func(clientID, redirect string) string {
		return issuer + "/oauth/authorize?" + url.Values{
			"response_type":         {"code"},
			"client_id":             {clientID},
			"redirect_uri":          {redirect},
			"state":                 {state},
			"scope":                 {"devices:read"},
			"resource":              {resource},
			"code_challenge_method": {"S256"},
			"code_challenge":        {digest(verifier)},
		}.Encode()
	}
	// An external https callback is registered too. Its login page names the origin and stays on
	// the issuer: nothing is submitted, so the code is not sent to that origin.
	externalOrigin := "https://" + strings.Repeat("abcdefghij", 6) + ".example.test:8443"
	externalCallback := externalOrigin + "/callback"
	externalClient := register(externalCallback)

	spkiPin := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	c := startChrome(t, chrome, base64.StdEncoding.EncodeToString(spkiPin[:]))
	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := c.callInto(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &target); err != nil {
		t.Fatalf("start a browser page: %v", err)
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.callInto(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached); err != nil {
		t.Fatalf("attach to the browser page: %v", err)
	}
	session := attached.SessionID
	diagnose := func() string {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return c.diagnostics(dctx, session)
	}
	for _, method := range []string{"Page.enable", "Runtime.enable", "Log.enable"} {
		if err := c.callInto(ctx, session, method, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// A 360px-wide viewport, the narrowest a phone shows, so overflow from a long origin shows up.
	if err := c.callInto(ctx, session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 360, "height": 640, "deviceScaleFactor": 1, "mobile": false}, nil); err != nil {
		t.Fatal(err)
	}
	// shot saves the viewport as a PNG when XMESH_E2E_SHOT_DIR names a directory, for review.
	shot := func(name string) {
		t.Helper()
		dir := os.Getenv("XMESH_E2E_SHOT_DIR")
		if dir == "" {
			return
		}
		var out struct {
			Data string `json:"data"`
		}
		if err := c.callInto(ctx, session, "Page.captureScreenshot", map[string]any{"format": "png"}, &out); err != nil {
			t.Fatal(err)
		}
		img, err := base64.StdEncoding.DecodeString(out.Data)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, img, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("screenshot: %s", path)
	}
	// openLogin loads an authorize URL and waits for the login page that names want as its callback
	// origin. The page must still be on the issuer and must fit the viewport without sideways scroll.
	openLogin := func(authorize, want, shotName string) {
		t.Helper()
		if err := c.callInto(ctx, session, "Page.navigate", map[string]any{"url": authorize}, nil); err != nil {
			t.Fatal(err)
		}
		pageCtx, cancelPage := context.WithTimeout(ctx, 60*time.Second)
		defer cancelPage()
		wantJS, _ := json.Marshal(want)
		if err := pollUntil(pageCtx, "the login page for "+want, func() (bool, error) {
			v, err := c.eval(pageCtx, session, fmt.Sprintf(`(() => {
				const origin = document.querySelector('#callback');
				return origin !== null && origin.textContent === %s && document.querySelector('input[name=password]') !== null;
			})()`, wantJS))
			ok, _ := v.(bool)
			return ok, err
		}); err != nil {
			t.Fatalf("%v\n%s", err, diagnose())
		}
		where, err := c.eval(ctx, session, "location.origin")
		if s, _ := where.(string); err != nil || s != issuer {
			t.Fatalf("the login page left the issuer: location.origin=%v err=%v\n%s", where, err, diagnose())
		}
		fits, err := c.eval(ctx, session, "document.documentElement.scrollWidth <= window.innerWidth")
		if ok, _ := fits.(bool); err != nil || !ok {
			t.Fatalf("the login page is wider than the 360px viewport: fits=%v err=%v\n%s", fits, err, diagnose())
		}
		shot(shotName)
	}
	// finish submits the password on the login page the browser shows, waits for the CLI's callback
	// to receive the code, and exchanges the code for a token with the PKCE verifier.
	finish := func(clientID, redirect string) {
		t.Helper()
		pw, _ := json.Marshal(password)
		submitted, err := c.eval(ctx, session, fmt.Sprintf(`(() => {
			const pw = document.querySelector('input[name=password]');
			const submit = document.querySelector('button[type=submit]');
			if (!pw || !submit) return 'no login form';
			pw.value = %s;
			submit.click();
			return 'submitted';
		})()`, pw))
		if err != nil || submitted != "submitted" {
			t.Fatalf("submit the login form: %v %v\n%s", submitted, err, diagnose())
		}

		var hit callbackHit
		select {
		case hit = <-hits:
		case <-time.After(60 * time.Second):
			t.Fatalf("login succeeded but the browser never reached %s\n%s", redirect, diagnose())
		case <-ctx.Done():
			t.Fatalf("login: %v\n%s", ctx.Err(), diagnose())
		}
		if hit.mode != "navigate" || hit.dest != "document" {
			t.Errorf("callback was not a page navigation: Sec-Fetch-Mode=%q Sec-Fetch-Dest=%q", hit.mode, hit.dest)
		}
		if hit.state != state || hit.code == "" {
			t.Fatalf("callback query: state=%q code=%q", hit.state, hit.code)
		}

		// The CLI side: exchanging the code with the PKCE verifier yields an access token.
		form := url.Values{"grant_type": {"authorization_code"}, "code": {hit.code}, "client_id": {clientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {resource}}
		status, body := postIssuer(t, issuerClient, issuer+"/oauth/token", "application/x-www-form-urlencoded", []byte(form.Encode()))
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if status != 200 || json.Unmarshal(body, &token) != nil || token.AccessToken == "" {
			t.Fatalf("token exchange: status %d body %s", status, body)
		}
	}

	openLogin(authorizeURL(externalClient, externalCallback), externalOrigin, "login-external-https.png")
	openLogin(authorizeURL(loopbackClient, callback), callbackSrv.URL, "login-loopback.png")
	finish(loopbackClient, callback)
	openLogin(authorizeURL(localhostClient, localhostCallback), localhostOrigin, "login-localhost.png")
	finish(localhostClient, localhostCallback)
}

// postIssuer posts to the TLS issuer and returns the status and body.
func postIssuer(t *testing.T, client *http.Client, target, contentType string, body []byte) (int, []byte) {
	t.Helper()
	resp, err := client.Post(target, contentType, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// issuerTLSCert makes a self-signed certificate for issuer.test.
func issuerTLSCert(t *testing.T) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: browserIssuerHost},
		DNSNames:     []string{browserIssuerHost},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, leaf
}

// startChrome launches Chromium with the DevTools protocol on pipes: commands arrive on fd 3 and
// responses leave on fd 4. spkiPin is the base64 SHA-256 of the issuer certificate's public key.
func startChrome(t *testing.T, chrome, spkiPin string) *cdpClient {
	t.Helper()
	profile := t.TempDir()
	toChromeR, toChromeW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fromChromeR, fromChromeW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &lockedBuffer{}
	cmd := exec.Command(chrome,
		"--headless=new",
		"--no-sandbox",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disable-extensions",
		"--disable-background-networking",
		"--no-first-run",
		"--no-default-browser-check",
		"--user-data-dir="+profile,
		"--proxy-server=direct://",
		"--proxy-bypass-list=*",
		"--host-resolver-rules=MAP "+browserIssuerHost+" 127.0.0.1",
		"--ignore-certificate-errors-spki-list="+spkiPin,
		"--remote-debugging-pipe",
		"about:blank",
	)
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	cmd.ExtraFiles = []*os.File{toChromeR, fromChromeW}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", chrome, err)
	}
	toChromeR.Close()
	fromChromeW.Close()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		toChromeW.Close()
		fromChromeR.Close()
	})
	c := &cdpClient{in: toChromeW, stderr: stderr, waiting: map[int]chan cdpMessage{}}
	go c.readLoop(fromChromeR)
	return c
}

// pollUntil calls check until it reports true. Errors during navigation are expected, so they are
// retried until the deadline, and the last one is reported if the deadline passes.
func pollUntil(ctx context.Context, what string, check func() (bool, error)) error {
	var last error
	for {
		ok, err := check()
		if ok {
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w (last error: %v)", what, ctx.Err(), last)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// cdpClient is a minimal Chrome DevTools Protocol client over --remote-debugging-pipe. Each
// message is JSON terminated by a NUL byte, in both directions.
type cdpClient struct {
	in      io.Writer
	stderr  *lockedBuffer
	mu      sync.Mutex
	nextID  int
	waiting map[int]chan cdpMessage
	console []string
}

type cdpMessage struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Params json.RawMessage `json:"params"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c *cdpClient) readLoop(r io.Reader) {
	br := bufio.NewReader(r)
	for {
		raw, err := br.ReadBytes(0)
		if err != nil {
			c.mu.Lock()
			for id, ch := range c.waiting {
				ch <- cdpMessage{ID: id, Error: &struct {
					Message string `json:"message"`
				}{Message: "browser closed the protocol pipe"}}
				delete(c.waiting, id)
			}
			c.mu.Unlock()
			return
		}
		var m cdpMessage
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil {
			continue
		}
		c.mu.Lock()
		if ch := c.waiting[m.ID]; m.ID != 0 && ch != nil {
			ch <- m
			delete(c.waiting, m.ID)
		} else if m.Method == "Log.entryAdded" {
			c.console = append(c.console, string(m.Params))
		}
		c.mu.Unlock()
	}
}

func (c *cdpClient) call(ctx context.Context, session, method string, params map[string]any) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	ch := make(chan cdpMessage, 1)
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.waiting[id] = ch
	c.mu.Unlock()
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if _, err := c.in.Write(append(b, 0)); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

// callInto runs a command and decodes its result into out, which may be nil.
func (c *cdpClient) callInto(ctx context.Context, session, method string, params map[string]any, out any) error {
	raw, err := c.call(ctx, session, method, params)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// eval runs a page script and returns its by-value result.
func (c *cdpClient) eval(ctx context.Context, session, expression string) (any, error) {
	raw, err := c.call(ctx, session, "Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true})
	if err != nil {
		return nil, err
	}
	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.Exception != nil {
		return nil, fmt.Errorf("script %q: %s", expression, out.Exception.Text)
	}
	return out.Result.Value, nil
}

// diagnostics reports where the page is, the console log (which carries CSP violations), and the
// tail of Chromium's stderr, so a CI failure shows why the redirect was not followed.
func (c *cdpClient) diagnostics(ctx context.Context, session string) string {
	page, _ := c.eval(ctx, session, "location.href")
	c.mu.Lock()
	console := strings.Join(c.console, "\n")
	c.mu.Unlock()
	return fmt.Sprintf("page: %v\nconsole:\n%s\nchromium stderr (tail):\n%s", page, console, c.stderr.tail(4096))
}

// lockedBuffer collects Chromium's stderr, which exec writes from its own goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) tail(n int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return s
}
