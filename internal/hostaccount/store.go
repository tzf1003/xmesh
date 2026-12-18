// Package hostaccount manages the hosted console's accounts and browser sessions.
// Each account owns one tenant. Only the server assigns tenant IDs.
package hostaccount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

// Account is the complete public view of a hosted account.
type Account struct {
	TenantID string `json:"tenant_id"`
	Email    string `json:"email"`
}

// Store is safe to share between handlers. Use one Store per hosted issuer.
type Store struct {
	path       string
	host       string
	signupCode [sha256.Size]byte
	now        func() time.Time
	limits     limiter

	mu     sync.Mutex
	info   os.FileInfo
	cached *state // immutable once published
}

// Version 1 fixes the Argon2id parameters in passwordKey and the session digest
// in sessionKey. A new password scheme requires an explicit migration.
type state struct {
	Version  int                   `json:"version"`
	Users    map[string]credential `json:"users"`    // normalized email -> credentials
	Sessions map[string]session    `json:"sessions"` // digest -> session
	byTenant map[string]Account
}

type credential struct {
	TenantID string `json:"tenant_id"`
	Salt     []byte `json:"salt"`
	Hash     []byte `json:"argon2id"`
}

type session struct {
	TenantID string    `json:"tenant_id"`
	Expires  time.Time `json:"expires"`
}

var errInvalidState = errors.New("hostaccount: invalid account state")

// Open opens a private local state directory. issuer is the public HTTPS origin
// of the console. A nonempty XMESH_SIGNUP_CODE gates new registrations only.
func Open(dir string, issuer string) (*Store, error) {
	host := originHost(strings.TrimSuffix(issuer, "/"))
	if host == "" {
		return nil, errors.New("hostaccount: issuer must be an HTTPS origin")
	}
	if dir == "" {
		return nil, errors.New("hostaccount: missing state directory")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(dir); err == nil && !fi.IsDir() {
		return nil, errors.New("hostaccount: expected a private directory")
	}
	if err := privdir.Ensure(dir); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "accounts.json"), host: host, now: time.Now}
	if code := os.Getenv("XMESH_SIGNUP_CODE"); code != "" {
		s.signupCode = sha256.Sum256([]byte(code))
	}
	lock, err := s.lock(context.Background())
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if _, err := os.Lstat(s.path); errors.Is(err, os.ErrNotExist) {
		empty := &state{Version: 1, Users: map[string]credential{}, Sessions: map[string]session{}}
		if err := s.save(empty); err != nil {
			return nil, err
		}
	}
	if _, err := s.snapshot(); err != nil {
		return nil, err
	}
	return s, nil
}

// Lookup returns the account with the exact server-assigned tenant ID.
// It returns false for both missing tenants and unavailable account state.
func (s *Store) Lookup(tenantID string) (Account, bool) {
	a, ok, _ := s.LookupChecked(tenantID)
	return a, ok
}

// LookupChecked returns false with a nil error only when a valid snapshot
// confirms the tenant is absent. Read and validation failures return an error.
func (s *Store) LookupChecked(id string) (Account, bool, error) {
	d, err := s.snapshot()
	if err != nil {
		return Account{}, false, err
	}
	a, ok := d.byTenant[id]
	return a, ok, nil
}

// Accounts returns a detached list in normalized email order.
func (s *Store) Accounts() []Account {
	d, err := s.snapshot()
	if err != nil {
		return nil
	}
	accounts := make([]Account, 0, len(d.Users))
	for _, a := range d.byTenant {
		accounts = append(accounts, a)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Email < accounts[j].Email })
	return accounts
}

func (s *Store) lock(ctx context.Context) (*os.File, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return filelock.Acquire(ctx, s.path+".lock")
}

// Readers can reuse an immutable snapshot until another Store (possibly in a
// different process) publishes a replacement, including a logout revocation.
func (s *Store) snapshot() (*state, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Lstat(s.path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("hostaccount: expected a private regular file")
	}
	if s.info != nil && os.SameFile(s.info, info) && s.info.ModTime() == info.ModTime() && s.info.Size() == info.Size() {
		return s.cached, nil
	}
	d, err := s.read()
	if err != nil {
		return nil, err
	}
	s.info, s.cached = info, d
	return d, nil
}

func (s *Store) read() (*state, error) {
	raw, err := atomicfile.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var d state
	if json.Unmarshal(raw, &d, json.RejectUnknownMembers(true)) != nil || d.Version != 1 || d.Users == nil || d.Sessions == nil {
		return nil, errInvalidState
	}
	d.byTenant = make(map[string]Account, len(d.Users))
	for email, c := range d.Users {
		id, ok := strings.CutPrefix(c.TenantID, "t-")
		if !ok || !validHex(id, tenantBytes) || len(c.Salt) != saltBytes || len(c.Hash) != hashBytes || email == "" || normalizeEmail(email) != email {
			return nil, errInvalidState
		}
		if _, duplicate := d.byTenant[c.TenantID]; duplicate {
			return nil, errInvalidState
		}
		d.byTenant[c.TenantID] = Account{TenantID: c.TenantID, Email: email}
	}
	for key, sess := range d.Sessions {
		if _, ok := d.byTenant[sess.TenantID]; !ok || !validHex(key, sha256.Size) || sess.Expires.IsZero() {
			return nil, errInvalidState
		}
	}
	return &d, nil
}

func validHex(v string, size int) bool {
	if len(v) != 2*size || strings.ToLower(v) != v {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// The file lock covers the complete read-modify-replace operation. A failed
// change or write discards the private copy, leaving readers on the old state.
func (s *Store) update(ctx context.Context, change func(*state) error) error {
	lock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := s.snapshot()
	if err != nil {
		return err
	}
	d := &state{Version: current.Version, Users: maps.Clone(current.Users), Sessions: maps.Clone(current.Sessions), byTenant: current.byTenant}
	if err := change(d); err != nil {
		return err
	}
	now := s.now()
	for k, sess := range d.Sessions {
		if !now.Before(sess.Expires) {
			delete(d.Sessions, k)
		}
	}
	return s.save(d)
}

func (s *Store) save(d *state) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	f, err := os.CreateTemp(dir, ".accounts-*") // 0600, same filesystem as target
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := atomicfile.Replace(f.Name(), s.path); err != nil {
		return err
	}
	// The rename is the commit point. Flush its directory where supported.
	if parent, err := os.Open(dir); err == nil {
		_ = parent.Sync()
		_ = parent.Close()
	}
	return nil
}
