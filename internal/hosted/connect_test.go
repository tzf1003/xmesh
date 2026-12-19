package hosted

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/hostaccount"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

func connectPost(p *Platform, path, body string, cookie *http.Cookie, origins ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, p.opts.Issuer+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for _, origin := range origins {
		r.Header.Add("Origin", origin)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

func checkConnect(t *testing.T, w *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("expected HTTP %d JSON with no-store, received HTTP %d", status, w.Code)
	}
	if body != "" && strings.TrimSpace(w.Body.String()) != body {
		t.Fatalf("unexpected response body for HTTP %d", status)
	}
}

func connectAccount(t *testing.T, p *Platform, email string) (hostaccount.Account, *http.Cookie) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"email": email, "password": rand.Text()})
	if err != nil {
		t.Fatal(err)
	}
	w := connectPost(p, "/v1/signup", string(body), nil, p.opts.Issuer)
	checkConnect(t, w, 200, "")
	var a hostaccount.Account
	cookies := w.Result().Cookies()
	if json.Unmarshal(w.Body.Bytes(), &a) != nil || a.TenantID == "" || a.Email != email || len(cookies) != 1 {
		t.Fatal("expected one signed-in browser session")
	}
	return a, cookies[0]
}

func startConnect(t *testing.T, p *Platform) connectChallenge {
	t.Helper()
	w := connectPost(p, "/v1/connect/start", `{}`, nil)
	checkConnect(t, w, 201, "")
	var ch connectChallenge
	if json.Unmarshal(w.Body.Bytes(), &ch) != nil || ch.Interval != 2 || ch.ExpiresAt.IsZero() ||
		len(ch.Code) != 10 || strings.Trim(ch.Code, "ABCDEFGHJKMNPQRSTUVWXYZ23456789") != "" {
		t.Fatal("bad code, expiration or polling interval")
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(ch.DeviceCode)
	if err != nil || len(secret) != 32 || len(ch.DeviceCode) != 43 {
		t.Fatal("expected 32 random bytes encoded as raw base64url")
	}
	return ch
}

func (ch connectChallenge) approve(p *Platform, cookie *http.Cookie) *httptest.ResponseRecorder {
	return connectPost(p, "/v1/connect/approve", `{"code":"`+ch.Code+`"}`, cookie, p.opts.Issuer)
}

func (ch connectChallenge) poll(p *Platform) *httptest.ResponseRecorder {
	return connectPost(p, "/v1/connect/poll", `{"device_code":"`+ch.DeviceCode+`"}`, nil)
}

func TestConnectEnrollment(t *testing.T) {
	srv, endpoint := deviceTransportServer(t, true)
	p := srv.Config.Handler.(*Platform)
	ch := startConnect(t, p)
	checkConnect(t, ch.poll(p), 202, `{"pending":true}`)
	checkConnect(t, ch.approve(p, nil), 401, `{"error":"login_required"}`)
	_, stale := connectAccount(t, p, "former@example.test")
	checkConnect(t, connectPost(p, "/v1/logout", `{}`, stale, srv.URL), 200, `{"ok":true}`)
	checkConnect(t, ch.approve(p, stale), 401, `{"error":"login_required"}`)
	owner, cookie := connectAccount(t, p, "owner@example.test")
	checkConnect(t, (connectChallenge{Code: ch.DeviceCode}).approve(p, cookie), 409, `{"error":"invalid_connect_code"}`)
	checkConnect(t, ch.approve(p, cookie), 200, `{"ok":true}`)
	checkConnect(t, ch.approve(p, cookie), 409, `{"error":"invalid_connect_code"}`)
	checkConnect(t, (connectChallenge{DeviceCode: ch.Code}).poll(p), 410, `{"error":"connect_expired"}`)
	w := ch.poll(p)
	checkConnect(t, w, 200, "")
	var result connectResult
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Email != owner.Email {
		t.Fatal("expected the approving account's email")
	}
	link, err := hostwire.ParseLink(result.URL)
	if err != nil || link.Server != endpoint.Server || link.FP != endpoint.FP || link.URL() != result.URL {
		t.Fatal("expected a canonical link pinned to the device endpoint")
	}
	data, err := os.ReadFile(p.reg.file)
	if err != nil || !bytes.Contains(data, []byte(hostwire.TokenHash(link.Token))) {
		t.Fatal("missing bootstrap token digest")
	}
	for _, secret := range []string{ch.Code, ch.DeviceCode, link.Token, result.Email} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("private connect data persisted in enrollment registry")
		}
	}

	// Redeem through the real device WebSocket and pinned inner mTLS endpoint.
	for _, status := range []int{200, 409} {
		id := registryKey(t)
		proof, err := hostwire.NewRequest(link, id, "laptop")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(proof)
		if err != nil {
			t.Fatal(err)
		}
		client := deviceTransportClient(t, srv, link.TLSConfig(id))
		resp, err := client.Post(srv.URL+"/v1/bootstrap/redeem", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if status == 409 {
			checkTransportError(t, resp, status, "invalid_or_expired_link")
			continue
		}
		var binding hostwire.Binding
		err = json.NewDecoder(resp.Body).Decode(&binding)
		resp.Body.Close()
		if err != nil || resp.StatusCode != status || binding.TenantID != owner.TenantID || binding.DeviceID != id.ID || binding.Peer.Validate() != nil {
			t.Fatal("device was not bound to the approving tenant")
		}
	}
}

func TestConnectRequestBoundary(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	_, cookie := connectAccount(t, p, "owner@example.test")
	ch := startConnect(t, p)
	for _, tc := range []struct {
		path, body string
		cookie     *http.Cookie
		origins    []string
	}{
		{"/v1/connect/start", `{}`, nil, nil},
		{"/v1/connect/poll", `{"device_code":"` + ch.DeviceCode + `"}`, nil, nil},
		{"/v1/connect/approve", `{"code":"` + ch.Code + `"}`, cookie, []string{srv.URL}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			for _, query := range []string{"?", "?extra=1"} {
				checkConnect(t, connectPost(p, tc.path+query, tc.body, tc.cookie, tc.origins...), 400, `{"error":"invalid_request"}`)
			}
			for _, body := range []string{
				"", `null`, `[]`, `{"extra":1}`, tc.body + `{}`, strings.Repeat(" ", 1024) + tc.body,
				`{"code":"a","code":"b"}`, `{"device_code":"a","device_code":"b"}`,
				`{"CODE":"a"}`, `{"code":null}`, `{"device_code":null}`, `{"code":"a","tenant_id":"other"}`,
			} {
				checkConnect(t, connectPost(p, tc.path, body, tc.cookie, tc.origins...), 400, `{"error":"invalid_request"}`)
			}
			invalid := [][]string{{""}, {"https://other.example.test"}, {srv.URL, "https://other.example.test"}}
			if tc.cookie == nil {
				invalid = append(invalid, []string{srv.URL})
			} else {
				invalid = append(invalid, nil)
			}
			for _, origins := range invalid {
				checkConnect(t, connectPost(p, tc.path, tc.body, tc.cookie, origins...), 403, `{"error":"invalid_origin"}`)
			}
			for _, headers := range []struct {
				contentType string
				plainHTTP   bool
				status      int
			}{
				{"text/plain", false, 400},
				{"application/json; charset=latin1", false, 400},
				{"application/json", true, 421},
			} {
				r := httptest.NewRequest(http.MethodPost, srv.URL+tc.path, strings.NewReader(tc.body))
				if tc.cookie != nil {
					r.AddCookie(tc.cookie)
					r.Header.Set("Origin", srv.URL)
				}
				r.Header.Set("Content-Type", headers.contentType)
				if headers.plainHTTP {
					r.TLS = nil
				}
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				checkConnect(t, w, headers.status, "")
			}
		})
	}
	checkConnect(t, ch.poll(p), 202, `{"pending":true}`)
	checkConnect(t, ch.approve(p, cookie), 200, `{"ok":true}`)
}

func setConnectTime(p *Platform, now time.Time) {
	p.connect.mu.Lock()
	p.connect.now = func() time.Time { return now }
	p.connect.mu.Unlock()
}

func TestConnectDeadlines(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	_, cookie := connectAccount(t, p, "owner@example.test")
	now := time.Now().UTC()
	setConnectTime(p, now)
	pending, ready, late := startConnect(t, p), startConnect(t, p), startConnect(t, p)
	if !pending.ExpiresAt.Equal(now.Add(10 * time.Minute)) {
		t.Fatal("expected ten-minute challenge lifetime")
	}
	checkConnect(t, ready.approve(p, cookie), 200, `{"ok":true}`)
	first := now.Add(2 * time.Minute)
	setConnectTime(p, first)
	w := ready.poll(p)
	checkConnect(t, w, 200, "")
	setConnectTime(p, first.Add(60*time.Second-time.Nanosecond))
	checkConnect(t, ready.poll(p), 200, strings.TrimSpace(w.Body.String()))
	setConnectTime(p, first.Add(60*time.Second))
	checkConnect(t, ready.poll(p), 410, `{"error":"connect_expired"}`)
	p.connect.mu.Lock()
	p.connect.sweep(p.connect.now())
	s := p.connect.byCode[hostwire.TokenHash(ready.Code)]
	retired := s != nil && s.result == (connectResult{})
	p.connect.mu.Unlock()
	if !retired {
		t.Fatal("expected the link to be discarded and code to remain reserved")
	}
	checkConnect(t, ready.approve(p, cookie), 409, `{"error":"invalid_connect_code"}`)
	setConnectTime(p, pending.ExpiresAt.Add(-time.Nanosecond))
	checkConnect(t, pending.poll(p), 202, `{"pending":true}`)
	checkConnect(t, late.approve(p, cookie), 200, `{"ok":true}`)
	checkConnect(t, late.poll(p), 200, "")
	setConnectTime(p, pending.ExpiresAt)
	for _, ch := range []connectChallenge{pending, late} {
		checkConnect(t, ch.approve(p, cookie), 409, `{"error":"invalid_connect_code"}`)
		checkConnect(t, ch.poll(p), 410, `{"error":"connect_expired"}`)
	}
}

func TestConnectExpiresWhileAwaitingIssue(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	_, cookie := connectAccount(t, p, "owner@example.test")
	ch := startConnect(t, p)
	// Advance the clock once the request has reserved the code, before issue.
	p.connect.mu.Lock()
	s := p.connect.byCode[hostwire.TokenHash(ch.Code)]
	p.connect.now = func() time.Time {
		if s.approving {
			return ch.ExpiresAt
		}
		return ch.ExpiresAt.Add(-time.Nanosecond)
	}
	p.connect.mu.Unlock()
	checkConnect(t, ch.approve(p, cookie), 409, `{"error":"invalid_connect_code"}`)
	if len(p.reg.state.Links) != 0 {
		t.Fatal("expired approval occupied a pending link slot")
	}
}

func TestConnectConcurrentApprovalAndPoll(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	a, ca := connectAccount(t, p, "first@example.test")
	b, cb := connectAccount(t, p, "second@example.test")
	ch := startConnect(t, p)
	var approvals, polls [24]*httptest.ResponseRecorder
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range approvals {
		wg.Go(func() {
			<-start
			approvals[i] = ch.approve(p, []*http.Cookie{ca, cb}[i%2])
		})
		wg.Go(func() {
			<-start
			polls[i] = ch.poll(p)
		})
	}
	close(start)
	wg.Wait()
	var winner hostaccount.Account
	for i, w := range approvals {
		if w.Code == 200 && winner.TenantID == "" {
			winner = []hostaccount.Account{a, b}[i%2]
			checkConnect(t, w, 200, `{"ok":true}`)
		} else {
			checkConnect(t, w, 409, `{"error":"invalid_connect_code"}`)
		}
	}
	w := ch.poll(p)
	checkConnect(t, w, 200, "")
	var result connectResult
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || winner.TenantID == "" || result.Email != winner.Email {
		t.Fatal("poll does not identify the single approving account")
	}
	for _, poll := range polls {
		if poll.Code == 202 {
			checkConnect(t, poll, 202, `{"pending":true}`)
		} else {
			checkConnect(t, poll, 200, strings.TrimSpace(w.Body.String()))
		}
	}
	link, err := hostwire.ParseLink(result.URL)
	if err != nil || len(p.reg.state.Links) != 1 || p.reg.owner(hostwire.TokenHash(link.Token)) != winner.TenantID {
		t.Fatal("expected exactly one invite for the winning tenant")
	}
}

func TestConnectSharesBootstrapLimitsAndRetriesFailedIssue(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	owner, cookie := connectAccount(t, p, "owner@example.test")
	bootstrap := func() *httptest.ResponseRecorder {
		return connectPost(p, "/v1/bootstrap", `{}`, cookie, srv.URL)
	}
	ch := startConnect(t, p)
	file := p.reg.file
	p.reg.file = t.TempDir() // A directory prevents atomic publication.
	checkConnect(t, ch.approve(p, cookie), 500, `{"error":"storage_unavailable"}`)
	p.reg.file = file
	checkConnect(t, ch.poll(p), 202, `{"pending":true}`)
	checkConnect(t, ch.approve(p, cookie), 200, `{"ok":true}`)
	for range 15 {
		checkConnect(t, bootstrap(), 201, "")
	}
	other := startConnect(t, p)
	checkConnect(t, bootstrap(), 429, `{"error":"pending_link_limit"}`)
	checkConnect(t, other.approve(p, cookie), 429, `{"error":"pending_link_limit"}`)
	checkConnect(t, other.poll(p), 202, `{"pending":true}`)

	limit := p.usage.Snapshot(owner.TenantID).DeviceLimit
	for hash := range p.reg.state.Links {
		doc := registryKey(t).Document("work")
		if err := p.reg.redeem(owner.TenantID, hash, doc, limit); err != nil {
			t.Fatal(err)
		}
		if len(p.reg.list(owner.TenantID)) == int(limit) {
			break
		}
	}
	checkConnect(t, bootstrap(), 409, `{"error":"device_limit"}`)
	checkConnect(t, other.approve(p, cookie), 409, `{"error":"device_limit"}`)
	if err := p.reg.revoke(owner.TenantID, p.reg.list(owner.TenantID)[0].Document.DeviceID); err != nil {
		t.Fatal(err)
	}
	checkConnect(t, other.approve(p, cookie), 200, `{"ok":true}`)
}

func TestConnectRateLimitsBehindSharedProxy(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	_, first := connectAccount(t, p, "first@example.test")
	_, second := connectAccount(t, p, "second@example.test")
	now := time.Now()
	setConnectTime(p, now)
	limited := func(w *httptest.ResponseRecorder) {
		t.Helper()
		checkConnect(t, w, 429, `{"error":"rate_limited"}`)
		if w.Header().Get("Retry-After") != "60" {
			t.Fatal("missing retry interval")
		}
	}
	busy, normal := startConnect(t, p), startConnect(t, p)
	for range connectPollsPerMinute {
		checkConnect(t, busy.poll(p), 202, `{"pending":true}`)
	}
	for range connectApprovalsPerMinute {
		checkConnect(t, (connectChallenge{Code: "invalid"}).approve(p, first), 409, `{"error":"invalid_connect_code"}`)
	}
	limited(busy.poll(p))
	limited(normal.approve(p, first))
	for range connectMissesPerMinute {
		if _, status := p.connect.poll("unknown"); status != 410 {
			t.Fatalf("unknown poll returned HTTP %d", status)
		}
	}
	limited((connectChallenge{DeviceCode: "unknown"}).poll(p))
	for i := 2; i < connectStartsPerMinute; i++ {
		startConnect(t, p)
	}
	limited(connectPost(p, "/v1/connect/start", `{}`, nil))

	// All requests use httptest's same RemoteAddr, including bootstrap and redeem.
	checkConnect(t, normal.poll(p), 202, `{"pending":true}`)
	checkConnect(t, normal.approve(p, second), 200, `{"ok":true}`)
	checkConnect(t, normal.poll(p), 200, "")
	checkConnect(t, connectPost(p, "/v1/bootstrap", `{}`, first, srv.URL), 201, "")
	checkConnect(t, connectPost(p, "/v1/bootstrap/redeem", `{}`, nil), 403, `{"error":"invalid_proof"}`)
	setConnectTime(p, now.Add(time.Minute))
	startConnect(t, p)
	checkConnect(t, busy.approve(p, first), 200, `{"ok":true}`)
	checkConnect(t, busy.poll(p), 200, "")
}

func TestConnectCapacityAndShutdown(t *testing.T) {
	srv, _ := deviceTransportServer(t, false)
	p := srv.Config.Handler.(*Platform)
	_, cookie := connectAccount(t, p, "owner@example.test")
	now := time.Now()
	for i := range connectCapacity {
		if i%connectStartsPerMinute == 0 {
			setConnectTime(p, now.Add(time.Duration(i/connectStartsPerMinute)*time.Minute))
		}
		if _, ok := p.connect.start(); !ok {
			t.Fatalf("capacity exhausted after %d challenges", i)
		}
	}
	checkConnect(t, connectPost(p, "/v1/connect/start", `{}`, nil), 429, `{"error":"rate_limited"}`)
	setConnectTime(p, now.Add(10*time.Minute))
	ch := startConnect(t, p)
	checkConnect(t, ch.approve(p, cookie), 200, `{"ok":true}`)
	p.cancel()
	select {
	case <-p.connect.done:
	case <-time.After(5 * time.Second):
		t.Fatal("connect store did not stop")
	}
	if len(p.connect.byCode)+len(p.connect.byDevice)+len(p.connect.approvals) != 0 {
		t.Fatal("connect state retained on shutdown")
	}
	checkConnect(t, ch.poll(p), 410, `{"error":"connect_expired"}`)
	if _, ok := p.connect.start(); ok {
		t.Fatal("issued a challenge after shutdown")
	}
}
