// Package saaslogin authenticates the local connector to a hosted tenant.
// The caller selects the tenant from the Agent's verified binding and holds
// its instance lock across login, request handling and credential rotation.
package saaslogin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/zalando/go-keyring"
)

const (
	service      = "xmesh-saas-connector"
	localService = "xmesh-saas-connector-local"
)

// ErrLoginRequired means the connector needs an interactive Login before use.
var ErrLoginRequired = errors.New("连接器需要重新登录")

var (
	errTarget = errors.New("请核对已绑定设备的平台地址和租户")
	// ErrStorageUnavailable means the system credential service cannot be used yet.
	ErrStorageUnavailable = errors.New("无法安全读写系统钥匙串，请检查系统凭据服务和访问授权")
	errInvalid            = errors.New("连接器登录记录无效，请清除本机登录后重试")
	// CTR-OAUTH-01 issues opaque identifiers and bearer values using base64url.
	opaque        = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,512}$`)
	defaultClient = newClient(nil, openBrowser)
)

type client struct {
	http     *http.Client
	open     func(context.Context, string) error
	now      func() time.Time
	accounts sync.Map // tenant issuer -> *account
}

func newClient(transport http.RoundTripper, open func(context.Context, string) error) *client {
	return &client{open: open, now: time.Now, http: &http.Client{
		Transport: transport, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// A refresh token is single-use. Login, refresh and deletion share one gate
// per issuer, while a browser consent for one tenant leaves others available.
type account struct {
	issuer string
	user   string
	gate   chan struct{}
	active *Session
	client *client
}

func (c *client) account(origin, tenant string) (*account, error) {
	if !hostwire.ValidOrigin(origin) || !hostwire.ValidTenant(tenant) {
		return nil, errTarget
	}
	issuer := strings.ToLower(origin) + "/t/" + tenant
	key := sha256.Sum256([]byte(issuer))
	v, _ := c.accounts.LoadOrStore(issuer, &account{
		issuer: issuer, user: hex.EncodeToString(key[:]), gate: make(chan struct{}, 1), client: c,
	})
	return v.(*account), nil
}

func (a *account) lock(ctx context.Context) error {
	select {
	case a.gate <- struct{}{}:
		if ctx.Err() != nil {
			a.unlock()
			return ctx.Err()
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *account) unlock() { <-a.gate }

type credential struct {
	Version   int    `json:"version"`
	Issuer    string `json:"issuer"`
	Client    string `json:"client_id"`
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	Expires   int64  `json:"expires_at"`
	LocalHash string `json:"local_sha256"`
	Local     string `json:"-"`
}

func (credential) String() string   { return "[connector credential]" }
func (credential) GoString() string { return "[connector credential]" }

func randomValue() string {
	var data [32]byte
	rand.Read(data[:])
	return base64.RawURLEncoding.EncodeToString(data[:])
}

func localHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (a *account) readLocal() (string, error) {
	value, err := keyring.Get(localService, a.user)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrLoginRequired
	}
	if err != nil {
		return "", ErrStorageUnavailable
	}
	if len(value) != 43 {
		return "", errInvalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || len(data) != 32 {
		return "", errInvalid
	}
	return value, nil
}

func (a *account) load() (*credential, error) {
	raw, err := keyring.Get(service, a.user)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrStorageUnavailable
	}
	var cred credential
	if len(raw) > 2560 || jsonv2.Unmarshal([]byte(raw), &cred, jsonv2.RejectUnknownMembers(true)) != nil ||
		cred.Version != 1 || cred.Issuer != a.issuer || !opaque.MatchString(cred.Client) ||
		!opaque.MatchString(cred.Access) || !opaque.MatchString(cred.Refresh) || cred.Expires <= 0 ||
		cred.Access == cred.Refresh {
		return nil, errInvalid
	}
	cred.Local, err = a.readLocal()
	if errors.Is(err, ErrStorageUnavailable) {
		return nil, err
	}
	if err != nil || localHash(cred.Local) != cred.LocalHash || cred.Local == cred.Access || cred.Local == cred.Refresh {
		return nil, errInvalid
	}
	return &cred, nil
}

// The two keyring services let a local client retrieve just its own bearer.
// Rotations update only the grant. Verify both items before activation.
func (a *account) save(cred *credential, initial bool) error {
	cred.LocalHash = localHash(cred.Local)
	data, err := json.Marshal(cred)
	if err != nil || len(data) > 2560 {
		return ErrStorageUnavailable
	}
	if initial && keyring.Set(localService, a.user, cred.Local) != nil {
		return ErrStorageUnavailable
	}
	if keyring.Set(service, a.user, string(data)) == nil {
		if stored, err := a.load(); err == nil && stored != nil && *stored == *cred {
			return nil
		}
	}
	if initial {
		_ = a.forget()
	}
	return ErrStorageUnavailable
}

// Session keeps its local bearer separate from its rotating OAuth grant.
// Only use Token for this tenant's HTTPS resource and LocalToken for the
// connector's loopback listener.
type Session struct {
	account *account
	current atomic.Pointer[credential]
}

func (*Session) String() string   { return "[connector session]" }
func (*Session) GoString() string { return "[connector session]" }

// LocalToken returns the stable local bearer, or an empty string after Forget.
func (s *Session) LocalToken() string {
	if cred := s.current.Load(); cred != nil {
		return cred.Local
	}
	return ""
}

func (a *account) ref() string { return "keyring://" + localService + "/" + a.user }

// LocalTokenRef returns a non-secret reference suitable for connector config.
// The reference itself is never accepted as a bearer.
func (s *Session) LocalTokenRef() string {
	if s.current.Load() == nil {
		return ""
	}
	return s.account.ref()
}

// ResolveLocalToken resolves only the local keyring item for the expected
// binding. Use the result in memory for loopback HTTP, never in CLI output.
func ResolveLocalToken(origin, tenant, ref string) (string, error) {
	a, err := defaultClient.account(origin, tenant)
	if err != nil || ref != a.ref() {
		return "", errTarget
	}
	a.gate <- struct{}{}
	defer a.unlock()
	return a.readLocal()
}

// Restore reads a saved session offline, even if its access token has expired.
// Token performs any necessary refresh on the first upstream request.
func Restore(origin, tenant string) (*Session, error) {
	a, err := defaultClient.account(origin, tenant)
	if err != nil {
		return nil, err
	}
	a.gate <- struct{}{}
	defer a.unlock()
	cred, err := a.load()
	if err != nil {
		return nil, err
	}
	if cred == nil {
		a.invalidate()
		return nil, ErrLoginRequired
	}
	return a.activate(cred), nil
}

// Login restores a keyring entry or opens the user's browser for consent.
// The writer receives status messages only. A refresh failure caused by an
// expired grant starts a new authorization here, never in a request handler.
func Login(ctx context.Context, origin, tenant string, out io.Writer) (*Session, error) {
	a, err := defaultClient.account(origin, tenant)
	if err != nil {
		return nil, err
	}
	if err := a.lock(ctx); err != nil {
		return nil, err
	}
	defer a.unlock()
	cred, err := a.load()
	if err != nil {
		return nil, err
	}
	if cred != nil && !a.fresh(cred) {
		cred, err = a.refresh(ctx, cred)
		if err != nil && !errors.Is(err, ErrLoginRequired) {
			return nil, err
		}
	}
	if cred == nil {
		a.invalidate()
		cred, err = a.authorize(ctx, out)
		if err != nil {
			return nil, err
		}
	}
	return a.activate(cred), nil
}

func (a *account) activate(cred *credential) *Session {
	if a.active != nil && a.active.LocalToken() != cred.Local {
		a.invalidate()
	}
	if a.active == nil {
		a.active = &Session{account: a}
	}
	a.active.current.Store(cred)
	return a.active
}

func (a *account) fresh(cred *credential) bool {
	return cred.Expires > a.client.now().Add(30*time.Second).Unix()
}

func (a *account) refresh(ctx context.Context, old *credential) (*credential, error) {
	cred, err := a.exchange(ctx, old.Client, old.Local, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {old.Refresh},
	})
	if errors.Is(err, ErrLoginRequired) {
		if e := a.forget(); e != nil {
			return nil, e
		}
	}
	return cred, err
}

// Token refreshes shortly before expiry. Concurrent callers share a single
// rotation and never launch a browser from the request path.
func (s *Session) Token(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a := s.account
	cred := s.current.Load()
	if cred == nil {
		return "", ErrLoginRequired
	}
	if a.fresh(cred) {
		return cred.Access, nil
	}
	if err := a.lock(ctx); err != nil {
		return "", err
	}
	defer a.unlock()
	if s != a.active {
		return "", ErrLoginRequired
	}
	cred = s.current.Load()
	if a.fresh(cred) {
		return cred.Access, nil
	}
	// A separate cleanup or completed rotation may have happened since the
	// last request. Never re-create a deleted keyring entry from memory.
	stored, err := a.load()
	if err != nil {
		return "", err
	}
	if stored == nil || stored.Local != cred.Local || stored.Client != cred.Client {
		a.invalidate()
		return "", ErrLoginRequired
	}
	if !a.fresh(stored) {
		stored, err = a.refresh(ctx, stored)
		if err != nil {
			return "", err
		}
	}
	s.current.Store(stored)
	return stored.Access, nil
}

func (a *account) invalidate() {
	if a.active != nil {
		a.active.current.Store(nil)
		a.active = nil
	}
}

// Forget invalidates this process's session and removes both local and OAuth
// credentials for this issuer. It is safe to repeat after successful cleanup.
func Forget(origin, tenant string) error {
	a, err := defaultClient.account(origin, tenant)
	if err != nil {
		return err
	}
	a.gate <- struct{}{}
	defer a.unlock()
	return a.forget()
}

func (a *account) forget() error {
	a.invalidate()
	var result error
	for _, name := range []string{localService, service} {
		if err := keyring.Delete(name, a.user); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			result = ErrStorageUnavailable
		}
		if _, err := keyring.Get(name, a.user); !errors.Is(err, keyring.ErrNotFound) {
			result = ErrStorageUnavailable
		}
	}
	return result
}
