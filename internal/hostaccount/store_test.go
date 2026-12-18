package hostaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPrivateStateAndTenantIsolation(t *testing.T) {
	const code = "test-only-invitation"
	t.Setenv("XMESH_SIGNUP_CODE", code)
	dir := filepath.Join(t.TempDir(), "accounts")
	s := openStore(t, dir)
	h := handler(s)
	signup := func(email string) *http.Request {
		return request("/v1/signup", strings.TrimSuffix(credentials(email), "}")+`,"signup_code":"`+code+`"}`)
	}
	b, cookieB := signedIn(t, perform(h, signup("bob@example.test")))
	a, cookieA := signedIn(t, perform(h, signup("Alice@Example.Test")))
	checkStatus(t, perform(h, signup(" ALICE@example.test ")), 409)
	if a.TenantID == b.TenantID || a.Email != "alice@example.test" || cookieA.Value == cookieB.Value {
		t.Fatal("duplicate identities or sessions")
	}
	if runtime.GOOS != "windows" {
		for name, want := range map[string]os.FileMode{dir: 0700, s.path: 0600, s.path + ".lock": 0600} {
			info, err := os.Stat(name)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("private mode %o for %s", want, filepath.Base(name))
			}
		}
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{code, testPassword, cookieA.Value, cookieB.Value} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("found a plaintext secret in the state file")
		}
	}
	var disk state
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	ca, cb := disk.Users[a.Email], disk.Users[b.Email]
	if len(ca.Salt) != 16 || len(ca.Hash) != 32 || bytes.Equal(ca.Salt, cb.Salt) || bytes.Equal(ca.Hash, cb.Hash) {
		t.Fatal("equal passwords need independent salts and Argon2id hashes")
	}
	if len(disk.Sessions) != 2 || disk.Sessions[s.sessionKey(cookieA.Value)].TenantID != a.TenantID || disk.Sessions[s.sessionKey(cookieB.Value)].TenantID != b.TenantID {
		t.Fatal("persisted session digest must select the correct tenant")
	}
	reopened := openStore(t, dir)
	accounts := reopened.Accounts()
	if len(accounts) != 2 || accounts[0] != a || accounts[1] != b {
		t.Fatal("directory did not survive reopen in stable email order")
	}
	accounts[0] = b
	if got, ok := reopened.Lookup(a.TenantID); !ok || got != a {
		t.Fatal("lookup changed after client mutation of Accounts")
	}
	if _, ok := reopened.Lookup(a.Email); ok {
		t.Fatal("lookup accepted an email in place of a tenant ID")
	}
	if got, ok := reopened.Authenticate(" Alice@EXAMPLE.test ", testPassword); !ok || got != a {
		t.Fatal("password authentication after reopen")
	}
	for _, email := range []string{a.Email, "unknown@example.test"} {
		if got, ok := reopened.Authenticate(email, "a different password"); ok || got != (Account{}) {
			t.Fatal("invalid credentials disclosed an account")
		}
	}
	r := request("/v1/me", "", cookieA)
	r.URL.RawQuery = "tenant_id=" + b.TenantID
	r.Header.Set("X-Tenant-ID", b.TenantID)
	if got, ok := reopened.Current(r); !ok || got != a {
		t.Fatal("client hints changed the authenticated tenant")
	}
	checkStatus(t, perform(handler(reopened), request("/v1/logout", "{}", cookieA)), 200)
	for _, store := range []*Store{s, reopened, openStore(t, dir)} {
		if _, ok := store.Current(r); ok {
			t.Fatal("revoked session still valid in another Store")
		}
		if got, ok := store.Current(request("/v1/me", "", cookieB)); !ok || got != b {
			t.Fatal("logout crossed tenant boundaries")
		}
	}
	if names, err := filepath.Glob(filepath.Join(dir, ".accounts-*")); err != nil || len(names) != 0 {
		t.Fatal("temporary state left after atomic replacement")
	}
}

func TestLookupCheckedDistinguishesMissingTenantFromUnavailableState(t *testing.T) {
	s := newStore(t)
	missing := "t-" + strings.Repeat("0", 2*tenantBytes)
	check := func(id string, want Account, found bool, wantErr error) {
		t.Helper()
		got, ok, err := s.LookupChecked(id)
		if got != want || ok != found || !errors.Is(err, wantErr) {
			t.Fatalf("LookupChecked account match=%t, found=%t (want %t), err=%v (want %v)", got == want, ok, found, err, wantErr)
		}
		if got, ok := s.Lookup(id); got != want || ok != found {
			t.Fatalf("Lookup account match=%t, found=%t (want %t)", got == want, ok, found)
		}
	}
	check(missing, Account{}, false, nil)
	a, _ := signedIn(t, perform(handler(s), request("/v1/signup", credentials("owner@example.test"))))
	check(a.TenantID, a, true, nil)

	// A cached account must not mask a storage outage or invalid replacement.
	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.path); err != nil {
		t.Fatal(err)
	}
	check(a.TenantID, Account{}, false, os.ErrNotExist)
	check(missing, Account{}, false, os.ErrNotExist)
	if err := os.WriteFile(s.path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	check(a.TenantID, Account{}, false, errInvalidState)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	check(a.TenantID, a, true, nil)
}

func TestSessionRotationAndExpiration(t *testing.T) {
	s := newStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	s.now = func() time.Time { return now }
	h := handler(s)
	body := credentials("owner@example.test")
	a, first := signedIn(t, perform(h, request("/v1/signup", body)))
	_, second := signedIn(t, perform(h, request("/v1/login", body)))
	_, rotated := signedIn(t, perform(h, request("/v1/login", body, first)))
	if rotated.Value == first.Value || !rotated.Expires.Equal(now.Add(sessionTTL)) {
		t.Fatal("login must rotate the session and set an absolute expiry")
	}
	for _, c := range []*http.Cookie{second, rotated} {
		if got, ok := s.Current(request("/v1/me", "", c)); !ok || got != a {
			t.Fatal("unrelated device or rotated session missing")
		}
	}
	badHost := request("/v1/me", "", rotated)
	badHost.Host = "another.example.test"
	for _, r := range []*http.Request{nil, request("/v1/me", ""), request("/v1/me", "", first), badHost,
		request("/v1/me", "", rotated, second), request("/v1/me", "", &http.Cookie{Name: cookieName, Value: "short"}),
		request("/v1/me", "", &http.Cookie{Name: cookieName, Value: s.sessionKey(rotated.Value)})} {
		if _, ok := s.Current(r); ok {
			t.Fatal("accepted a missing, ambiguous, tampered or replaced session")
		}
	}
	other, err := Open(filepath.Dir(s.path), "https://another.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := other.Current(badHost); ok {
		t.Fatal("session portable between issuers")
	}
	checkStatus(t, perform(h, request("/v1/logout", "{}", second)), 200)
	now = rotated.Expires.Add(-time.Nanosecond)
	checkStatus(t, perform(h, request("/v1/me", "", rotated)), 200)
	now = rotated.Expires
	checkStatus(t, perform(h, request("/v1/me", "", rotated)), 401)
	_, next := signedIn(t, perform(h, request("/v1/login", body)))
	d, err := s.snapshot()
	if err != nil || len(d.Sessions) != 1 || d.Sessions[s.sessionKey(next.Value)].TenantID != a.TenantID {
		t.Fatal("expired sessions were not pruned on write")
	}
}

func TestSessionCapIsPerTenant(t *testing.T) {
	s := newStore(t)
	h := handler(s)
	now := time.Now()
	s.now = func() time.Time { return now }
	_, unrelated := signedIn(t, perform(h, request("/v1/signup", credentials("b@example.test"))))
	a, first := signedIn(t, perform(h, request("/v1/signup", credentials("a@example.test"))))
	var latest *http.Cookie
	for range maxSessions {
		now = now.Add(time.Second)
		c, err := s.issue(request("/v1/login", ""), a, nil)
		if err != nil {
			t.Fatal(err)
		}
		latest = c
	}
	if _, ok := s.Current(request("/v1/me", "", first)); ok {
		t.Fatal("oldest session was retained beyond the cap")
	}
	for _, c := range []*http.Cookie{latest, unrelated} {
		if _, ok := s.Current(request("/v1/me", "", c)); !ok {
			t.Fatal("session eviction affected another device or tenant")
		}
	}
}

func TestStateFailureKeepsLastCommit(t *testing.T) {
	s := newStore(t)
	h := handler(s)
	a, cookie := signedIn(t, perform(h, request("/v1/signup", credentials("owner@example.test"))))
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("abort update")
	err = s.update(context.Background(), func(d *state) error {
		delete(d.Sessions, s.sessionKey(cookie.Value))
		delete(d.Users, a.Email)
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal("update swallowed the error")
	}
	// A directory at the lock path causes a real filesystem error even as root.
	if err := os.Remove(s.path + ".lock"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.path+".lock", 0700); err != nil {
		t.Fatal(err)
	}
	checkStatus(t, perform(h, request("/v1/logout", "{}", cookie)), 500)
	checkStatus(t, perform(h, request("/v1/signup", credentials("new@example.test"))), 500)
	after, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed transactions changed the state file")
	}
	if got, ok := s.Current(request("/v1/me", "", cookie)); !ok || got != a || len(s.Accounts()) != 1 {
		t.Fatal("failed change leaked to readers")
	}
}

func TestOpenRejectsInvalidState(t *testing.T) {
	t.Setenv("XMESH_SIGNUP_CODE", "")
	dir := t.TempDir()
	for _, issuer := range []string{"", "http://console.example.test", "https://", "https://user@console.example.test", testOrigin + "/path", testOrigin + "?query", testOrigin + "#fragment", testOrigin + ":65536"} {
		if _, err := Open(dir, issuer); err == nil {
			t.Errorf("accepted invalid issuer %q", issuer)
		}
	}
	s := openStore(t, dir)
	for _, raw := range []string{"{", `{"version":1}`, `{"version":2,"users":{},"sessions":{}}`,
		`{"version":1,"users":{"u@example.test":{"tenant_id":"../x"}},"sessions":{}}`,
		`{"version":1,"users":{},"sessions":{"` + strings.Repeat("a", 64) + `":{"tenant_id":"t-unknown","expires":"2030-01-01T00:00:00Z"}}}`} {
		if err := os.WriteFile(s.path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir, testOrigin); !errors.Is(err, errInvalidState) {
			t.Fatal("malformed state did not fail closed")
		}
		if got, err := os.ReadFile(s.path); err != nil || string(got) != raw {
			t.Fatal("invalid state was overwritten")
		}
	}
}
