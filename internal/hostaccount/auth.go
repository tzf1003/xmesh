package hostaccount

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	tenantBytes = 16
	saltBytes   = 16
	hashBytes   = 32
	tokenBytes  = 32
	cookieName  = "__Host-xmesh_session"
	sessionTTL  = 7 * 24 * time.Hour
	maxSessions = 16 // per tenant
)

var (
	errInvalidCredentials = errors.New("invalid_credentials")
	errEmailTaken         = errors.New("email_in_use")
	// Bound memory use across stores, without holding any state locks during Argon2id.
	passwordSlots = make(chan struct{}, 2)
)

func normalizeEmail(raw string) string {
	email := strings.ToLower(strings.TrimSpace(raw))
	if len(email) > 254 || !utf8.ValidString(email) {
		return ""
	}
	a, err := mail.ParseAddress(email)
	if err != nil || a.Name != "" || a.Address != email || strings.LastIndexByte(email, '@') > 64 {
		return ""
	}
	return email
}

func validPassword(password string) bool {
	return len(password) <= 1024 && utf8.ValidString(password) && utf8.RuneCountInString(password) >= 8 && strings.TrimSpace(password) != ""
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func acquirePasswordSlot(ctx context.Context) error {
	select {
	case passwordSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RFC 9106, second recommended Argon2id profile, with a 256-bit tag.
func passwordKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, hashBytes)
}

func newCredential(ctx context.Context, password string) (*credential, error) {
	if err := acquirePasswordSlot(ctx); err != nil {
		return nil, err
	}
	defer func() { <-passwordSlots }()
	salt := make([]byte, saltBytes)
	rand.Read(salt)
	return &credential{TenantID: "t-" + randomHex(tenantBytes), Salt: salt, Hash: passwordKey(password, salt)}, nil
}

// Authenticate checks credentials without creating a browser session. It shares
// the per-email failure budget with POST /v1/login.
func (s *Store) Authenticate(email, password string) (Account, bool) {
	a, err := s.authenticate(context.Background(), normalizeEmail(email), password)
	return a, err == nil
}

func (s *Store) authenticate(ctx context.Context, email, password string) (Account, error) {
	if email == "" || !validPassword(password) {
		return Account{}, errInvalidCredentials
	}
	// Waiting for a KDF slot is not a password failure. Reserve the attempt
	// immediately before checking, and reset on success before yielding the slot.
	if err := acquirePasswordSlot(ctx); err != nil {
		return Account{}, err
	}
	defer func() { <-passwordSlots }()
	d, err := s.snapshot()
	if err != nil {
		return Account{}, err
	}
	c, found := d.Users[email]
	if !found {
		// Unknown addresses consume the same KDF work and failure budget.
		c.Salt, c.Hash = make([]byte, saltBytes), make([]byte, hashBytes)
	}
	key := "email:" + email
	if err := s.limits.take(s.now(), key, 5, 15*time.Minute); err != nil {
		return Account{}, err
	}
	actual := passwordKey(password, c.Salt)
	if subtle.ConstantTimeCompare(actual, c.Hash) != 1 || !found {
		return Account{}, errInvalidCredentials
	}
	s.limits.reset(key)
	return d.byTenant[c.TenantID], nil
}

func (s *Store) acceptsCode(code string) bool {
	if s.signupCode == [sha256.Size]byte{} {
		return true
	}
	sum := sha256.Sum256([]byte(code))
	return subtle.ConstantTimeCompare(sum[:], s.signupCode[:]) == 1
}

// Current validates the single host-bound session cookie and its absolute
// expiration. Request parameters and other authorization headers play no role.
func (s *Store) Current(r *http.Request) (Account, bool) {
	key := s.requestKey(r)
	if key == "" {
		return Account{}, false
	}
	d, err := s.snapshot()
	if err != nil {
		return Account{}, false
	}
	sess, ok := d.Sessions[key]
	if !ok || !s.now().Before(sess.Expires) {
		return Account{}, false
	}
	a, ok := d.byTenant[sess.TenantID]
	return a, ok
}

func (s *Store) requestKey(r *http.Request) string {
	if r == nil || hostKey(r.Host) != s.host {
		return ""
	}
	cookies := r.CookiesNamed(cookieName)
	if len(cookies) != 1 || !validHex(cookies[0].Value, tokenBytes) {
		return ""
	}
	return s.sessionKey(cookies[0].Value)
}

func (s *Store) sessionKey(token string) string {
	sum := sha256.Sum256([]byte(s.host + "\x00" + token))
	return hex.EncodeToString(sum[:])
}

// A signup publishes both the new user and first session in a single commit.
// A login replaces the presented session, preserving other signed-in devices.
func (s *Store) issue(r *http.Request, a Account, signup *credential) (*http.Cookie, error) {
	token := randomHex(tokenBytes)
	previous := s.requestKey(r)
	var expires time.Time
	err := s.update(r.Context(), func(d *state) error {
		if signup != nil {
			if _, exists := d.Users[a.Email]; exists {
				return errEmailTaken
			}
			if _, exists := d.byTenant[a.TenantID]; exists {
				return errors.New("hostaccount: tenant ID collision")
			}
			d.Users[a.Email] = *signup
		} else if d.byTenant[a.TenantID] != a {
			return errInvalidCredentials
		}
		delete(d.Sessions, previous)
		var oldest string
		count := 0
		for key, sess := range d.Sessions {
			if sess.TenantID == a.TenantID {
				count++
				if oldest == "" || sess.Expires.Before(d.Sessions[oldest].Expires) {
					oldest = key
				}
			}
		}
		if count >= maxSessions {
			delete(d.Sessions, oldest)
		}
		expires = s.now().UTC().Add(sessionTTL)
		d.Sessions[s.sessionKey(token)] = session{TenantID: a.TenantID, Expires: expires}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sessionCookie(token, expires, int(sessionTTL/time.Second)), nil
}

func sessionCookie(token string, expires time.Time, maxAge int) *http.Cookie {
	return &http.Cookie{Name: cookieName, Value: token, Path: "/", Expires: expires, MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}
