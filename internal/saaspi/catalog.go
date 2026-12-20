package saaspi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/nacl/box"
)

const (
	keyService  = "XMesh.SaaS.Pi.v2"
	catalogName = "catalog.json"
	// Keep entries below native Windows and macOS keychain item limits.
	keyChunk = 1024
	keySlots = 5
)

type result map[string]any

type profileView struct {
	saaswire.PiProfile
	HasSecret bool `json:"has_secret"`
}

type catalog struct {
	Profiles map[string]profileView `json:"profiles"`
	Revoked  map[string]uint64      `json:"revoked"`
	// Pending cleanup survives an interrupted credential rotation.
	Pending []string `json:"pending,omitempty"`
}

func (m *Manager) load(name string, maxSize int64, dst any) error {
	path := filepath.Join(m.dir, name)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return os.ErrNotExist
	}
	if err != nil || !regular(info) || info.Size() > maxSize {
		return ErrState
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return ErrState
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || int64(len(raw)) > maxSize || !saaswire.Decode(raw, dst) {
		return ErrState
	}
	return nil
}
func (m *Manager) save(ctx context.Context, name string, value any, maxSize int) error {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > maxSize {
		return ErrState
	}
	return m.publish(ctx, name, raw)
}
func (m *Manager) catalog(ctx context.Context) (*catalog, error) {
	c := &catalog{}
	err := m.load(catalogName, maxState, c)
	if errors.Is(err, os.ErrNotExist) {
		c.Profiles = make(map[string]profileView)
		c.Revoked = make(map[string]uint64)
		if err = m.migrate(ctx); err != nil {
			return nil, err
		}
		if err = m.save(ctx, catalogName, c, maxState); err != nil {
			return nil, err
		}
	} else if err != nil || c.Profiles == nil || c.Revoked == nil {
		return nil, ErrState
	}
	for id, p := range c.Profiles {
		if p.ID != id || !p.Valid() || p.Secret != "" || p.DefaultModel == "" || p.Revision <= c.Revoked[id] {
			return nil, ErrState
		}
	}
	// A previous process may have exited after staging a new credential or
	// revoking an old one. Never report a successful sync until cleanup succeeds.
	return c, m.clean(ctx, c)
}
func (m *Manager) account(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(m.dir+"\x00"+s)))
}
func (m *Manager) deviceKey(create bool) (*[32]byte, *[32]byte, error) {
	account := m.account("receive")
	value, err := getKey(account)
	if errors.Is(err, keyring.ErrNotFound) && create {
		pub, priv, err := box.GenerateKey(rand.Reader)
		if err != nil || setKey(account, base64.StdEncoding.EncodeToString(priv[:])) != nil {
			return nil, nil, ErrState
		}
		return pub, priv, nil
	}
	raw, decodeErr := base64.StdEncoding.DecodeString(value)
	if err != nil || decodeErr != nil || len(raw) != 32 {
		return nil, nil, ErrState
	}
	priv := (*[32]byte)(raw)
	pub := new([32]byte)
	curve25519.ScalarBaseMult(pub, priv)
	return pub, priv, nil
}
func (m *Manager) unseal(in saaswire.PiSealed) (saaswire.PiProfile, error) {
	var p saaswire.PiProfile
	pub, priv, err := m.deviceKey(false)
	if err != nil {
		return p, err
	}
	raw, ok := box.OpenAnonymous(nil, in.Sealed, pub, priv)
	if !ok || !saaswire.Decode(raw, &p) || !p.Valid() {
		return p, ErrInvalid
	}
	return p, nil
}
func destination(p saaswire.PiProfile) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(p.Provider+"\x00"+p.Protocol+"\x00"+p.BaseURL)))
}
func keyID(p saaswire.PiProfile) string {
	return fmt.Sprintf("%s/%d/%s", p.ID, p.Revision, destination(p))
}
func (m *Manager) chunkAccount(id string, i int) string {
	return m.account(fmt.Sprintf("credential/%s/%d", id, i))
}
func (m *Manager) secret(p profileView) (string, error) {
	if !p.HasSecret {
		return "", nil
	}
	var b strings.Builder
	for i := 0; i < keySlots; i++ {
		part, err := getKey(m.chunkAccount(keyID(p.PiProfile), i))
		if err != nil || len(part) < 2 || len(part) > keyChunk+1 {
			return "", ErrNotConfigured
		}
		b.WriteString(part[1:])
		if part[0] == '=' {
			return b.String(), nil
		}
		if part[0] != '+' {
			return "", ErrState
		}
	}
	return "", ErrState
}
func (m *Manager) clean(ctx context.Context, c *catalog) error {
	if len(c.Pending) == 0 {
		return nil
	}
	for _, active := range c.Profiles {
		if active.HasSecret && slices.Contains(c.Pending, keyID(active.PiProfile)) {
			return ErrState
		}
	}
	for _, id := range c.Pending {
		for i := 0; i < keySlots; i++ {
			account := m.chunkAccount(id, i)
			if err := deleteKey(account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
				return ErrState
			}
		}
	}
	c.Pending = nil
	return m.save(ctx, catalogName, c, maxState)
}
func (m *Manager) stage(ctx context.Context, c *catalog, p saaswire.PiProfile, key string) error {
	id := keyID(p)
	c.Pending = []string{id}
	if err := m.save(ctx, catalogName, c, maxState); err != nil {
		return err
	}
	for i := 0; len(key) > 0; i++ {
		n := min(len(key), keyChunk)
		prefix := "="
		if n < len(key) {
			prefix = "+"
		}
		if setKey(m.chunkAccount(id, i), prefix+key[:n]) != nil {
			return ErrState
		}
		key = key[n:]
	}
	c.Pending = nil
	return nil
}
func (m *Manager) deploy(ctx context.Context, c *catalog, p saaswire.PiProfile) (result, error) {
	p.BaseURL = strings.TrimSuffix(p.BaseURL, "/")
	if p.DefaultModel == "" {
		p.DefaultModel = p.Models[0]
	}
	if len(p.ModelNames) == 0 {
		p.ModelNames = nil
	}
	old := c.Profiles[p.ID]
	if p.Revision < c.Revoked[p.ID] || p.Revision < old.Revision {
		return nil, errConflict
	}
	key := p.Secret
	p.Secret = ""
	// Deployments carry a complete snapshot. Only the platform can retain a
	// credential on edit. An empty key in a new revision clears the old one.
	view := profileView{p, key != ""}
	if key != "" {
		fields := []string{p.ID, p.Name, p.Provider, p.Protocol, p.BaseURL}
		for _, model := range p.Models {
			fields = append(fields, model, p.ModelNames[model])
		}
		for _, field := range fields {
			if strings.Contains(field, key) {
				return nil, ErrInvalid
			}
		}
	}
	if old.Revision == p.Revision {
		oldKey, err := m.secret(old)
		if err != nil {
			return nil, err
		}
		if oldKey != key {
			return nil, errConflict
		}
		// A device assignment may select a different subset of the same version.
		old.Models, old.ModelNames, old.DefaultModel = p.Models, p.ModelNames, p.DefaultModel
		if !reflect.DeepEqual(old, view) {
			return nil, errConflict
		}
		if reflect.DeepEqual(c.Profiles[p.ID], view) {
			return result{"profile": view}, nil
		}
	}
	// The platform verifies every assignment against one complete list.
	preview := catalog{Profiles: maps.Clone(c.Profiles)}
	preview.Profiles[p.ID] = view
	raw, err := json.Marshal(preview.list())
	if err != nil || len(raw) > saaswire.MaxMessage-512 {
		return nil, ErrInvalid
	}
	if old.Revision != p.Revision && key != "" {
		if err := m.stage(ctx, c, p, key); err != nil {
			return nil, err
		}
	}
	c.Profiles[p.ID] = view
	delete(c.Revoked, p.ID)
	if old.Revision != p.Revision && old.HasSecret {
		c.Pending = []string{keyID(old.PiProfile)}
	}
	if err := m.save(ctx, catalogName, c, maxState); err != nil {
		return nil, err
	}
	m.cancelProfile(p.ID)
	return result{"profile": view}, m.clean(ctx, c)
}
func (m *Manager) remove(ctx context.Context, c *catalog, p saaswire.PiRemove) (result, error) {
	old := c.Profiles[p.ProfileID]
	if p.Revision < max(old.Revision, c.Revoked[p.ProfileID]) {
		return nil, errConflict
	}
	delete(c.Profiles, p.ProfileID)
	c.Revoked[p.ProfileID] = p.Revision
	if old.HasSecret {
		c.Pending = []string{keyID(old.PiProfile)}
	}
	if err := m.save(ctx, catalogName, c, maxState); err != nil {
		return nil, err
	}
	m.cancelProfile(p.ProfileID)
	return result{"ok": true}, m.clean(ctx, c)
}
func (c *catalog) list() result {
	profiles := make([]profileView, 0, len(c.Profiles))
	for _, v := range c.Profiles {
		profiles = append(profiles, v)
	}
	slices.SortFunc(profiles, func(a, b profileView) int { return strings.Compare(a.ID, b.ID) })
	return result{"profiles": profiles}
}

// Keyring providers are process-wide. Multiple embedded Agents can share one
// provider, including providers without internal locking. Never hold the lock
// during model requests or file I/O.
var keyringMu sync.Mutex

func getKey(account string) (string, error) {
	keyringMu.Lock()
	defer keyringMu.Unlock()
	return keyring.Get(keyService, account)
}
func setKey(account, value string) error {
	keyringMu.Lock()
	defer keyringMu.Unlock()
	return keyring.Set(keyService, account, value)
}
func deleteKey(account string) error {
	keyringMu.Lock()
	defer keyringMu.Unlock()
	return keyring.Delete(keyService, account)
}
