package hostaccount

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConcurrentRegistrationsAcrossStores(t *testing.T) {
	s := newStore(t)
	other := openStore(t, filepath.Dir(s.path))
	handlers := []http.Handler{handler(s), handler(other)}
	emails := []string{"a@example.test", " A@EXAMPLE.TEST ", "b@example.test", "c@example.test", "d@example.test", "a@example.test"}
	results := make([]*httptest.ResponseRecorder, len(emails))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, email := range emails {
		wg.Go(func() {
			<-start
			results[i] = perform(handlers[i%2], request("/v1/signup", credentials(email)))
		})
	}
	// Both handles must see only complete snapshots during every publication.
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				for _, reader := range []*Store{s, other} {
					accounts := reader.Accounts()
					if accounts == nil {
						t.Error("incomplete state during concurrent publication")
						return
					}
					for _, a := range accounts {
						if got, ok := reader.Lookup(a.TenantID); !ok || got != a {
							t.Error("committed account lost during registration")
							return
						}
					}
				}
			}
		}
	}()
	close(start)
	wg.Wait()
	close(stop)
	<-stopped
	registered := make(map[string]Account)
	for i, w := range results {
		if w.Code == http.StatusConflict && normalizeEmail(emails[i]) == "a@example.test" {
			checkStatus(t, w, 409)
			continue
		}
		a, c := signedIn(t, w)
		if _, exists := registered[a.Email]; exists || a.Email != normalizeEmail(emails[i]) {
			t.Fatal("duplicate or mismatched account")
		}
		registered[a.Email] = a
		if got, ok := other.Current(request("/v1/me", "", c)); !ok || got != a {
			t.Fatal("concurrent registration lost its session")
		}
	}
	if len(registered) != 4 || len(openStore(t, filepath.Dir(s.path)).Accounts()) != len(registered) {
		t.Fatal("concurrent account updates were lost")
	}
}

func TestConcurrentSuccessfulLoginsAndLogouts(t *testing.T) {
	s := newStore(t)
	h := handler(s)
	body := credentials("owner@example.test")
	a, initial := signedIn(t, perform(h, request("/v1/signup", body)))
	const devices = 8
	start := make(chan struct{})
	results := make([]*httptest.ResponseRecorder, devices)
	var wg sync.WaitGroup
	for i := range devices {
		wg.Go(func() {
			<-start
			results[i] = perform(h, request("/v1/login", body))
		})
	}
	close(start)
	wg.Wait()
	seen := map[string]bool{initial.Value: true}
	var sessions []*http.Cookie
	for _, result := range results {
		got, c := signedIn(t, result)
		if got != a || seen[c.Value] {
			t.Fatal("concurrent logins must create distinct sessions for the same tenant")
		}
		seen[c.Value] = true
		sessions = append(sessions, c)
	}
	for _, c := range sessions {
		wg.Go(func() {
			w := perform(h, request("/v1/logout", "{}", c))
			if w.Code != 200 {
				t.Errorf("logout returned %d", w.Code)
			}
		})
	}
	wg.Wait()
	reopened := openStore(t, filepath.Dir(s.path))
	for value := range seen {
		_, ok := reopened.Current(request("/v1/me", "", &http.Cookie{Name: cookieName, Value: value}))
		if ok != (value == initial.Value) {
			t.Fatal("concurrent logout affected the wrong session")
		}
	}
}

func TestRateLimitsAndRecovery(t *testing.T) {
	s := newStore(t)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	h := handler(s)
	email := "owner@example.test"
	body := credentials(email)
	a, _ := signedIn(t, perform(h, request("/v1/signup", body)))
	// Source port, IPv4-mapped IPv6, and client-provided forwarding headers
	// must not give a source more than five signup attempts per hour.
	for i := 1; i <= 5; i++ {
		r := request("/v1/signup", "{}")
		r.RemoteAddr = fmt.Sprintf("[::ffff:192.0.2.1]:%d", i)
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i))
		w := perform(h, r)
		if i < 5 {
			checkStatus(t, w, 400)
		} else {
			checkStatus(t, w, 429)
			if w.Header().Get("Retry-After") != "3600" {
				t.Fatal("expected signup retry time in seconds")
			}
		}
	}
	// Successful authentication clears recent failures. Login and the OAuth
	// password callback then consume a common, normalized, cross-IP budget.
	wrong := strings.Replace(body, testPassword, "incorrect passphrase", 1)
	checkStatus(t, perform(h, request("/v1/login", wrong)), 401)
	if got, ok := s.Authenticate(email, testPassword); !ok || got != a {
		t.Fatal("correct password after one failure")
	}
	if _, ok := s.Authenticate(" OWNER@EXAMPLE.TEST ", "incorrect passphrase"); ok {
		t.Fatal("invalid password accepted")
	}
	for i := range 4 {
		r := request("/v1/login", wrong)
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:5000", i+10)
		checkStatus(t, perform(h, r), 401)
	}
	w := perform(h, request("/v1/login", body))
	checkStatus(t, w, 429)
	if w.Header().Get("Retry-After") != "900" {
		t.Fatal("expected login retry time in seconds")
	}
	if _, ok := s.Authenticate(email, testPassword); ok {
		t.Fatal("password callback ignored the lockout")
	}
	now = now.Add(15*time.Minute - time.Millisecond)
	w = perform(h, request("/v1/login", body))
	checkStatus(t, w, 429)
	if w.Header().Get("Retry-After") != "1" {
		t.Fatal("fractional retry time must be rounded up")
	}
	now = now.Add(time.Millisecond)
	checkStatus(t, perform(h, request("/v1/login", body)), 200)
	now = now.Add(45 * time.Minute)
	checkStatus(t, perform(h, request("/v1/signup", credentials("later@example.test"))), 200)
}

func TestConcurrentLoginIPLimit(t *testing.T) {
	s := newStore(t)
	h := handler(s)
	var wg sync.WaitGroup
	statuses := make([]int, 40)
	for i := range statuses {
		wg.Go(func() {
			r := request("/v1/login", "{}")
			r.RemoteAddr = fmt.Sprintf("192.0.2.23:%d", 1000+i)
			r.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i))
			statuses[i] = perform(h, r).Code
		})
	}
	wg.Wait()
	counts := make(map[int]int)
	for _, code := range statuses {
		counts[code]++
	}
	if counts[401] != 30 || counts[429] != 10 {
		t.Fatalf("concurrent login status counts %v", counts)
	}
}
