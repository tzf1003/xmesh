package hosted

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostbilling"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

const inviteTTL = 10 * time.Minute
const recoveryTTL = time.Minute

var errInvalid = errors.New("invalid_or_expired_link")
var errLimit = errors.New("device_limit")
var errPending = errors.New("pending_link_limit")
var errConflict = errors.New("device_already_bound")

type receipt struct {
	Tenant   string    `json:"tenant_id"`
	Until    time.Time `json:"until"`
	DeviceID string    `json:"device_id,omitempty"`
}
type registration struct {
	Document device.Document `json:"device"`
	BoundAt  time.Time       `json:"bound_at"`
}
type registryState struct {
	Links   map[string]receipt                 `json:"links"`
	Devices map[string]map[string]registration `json:"devices"`
}

// One process owns the registry. Its atomic rename is the commit point for both
// consuming a link and enrolling the device. The per-tenant trust store is a
// derived cache, reconstructed on startup and never an independent enrollment.
type registry struct {
	mu    sync.Mutex
	state registryState
	file  string
	now   func() time.Time
}

func loadRegistry(dir string) (*registry, error) {
	r := &registry{file: filepath.Join(dir, "enrollments.json"), now: time.Now}
	data, e := atomicfile.ReadFile(r.file)
	if os.IsNotExist(e) {
		r.state = registryState{Links: map[string]receipt{}, Devices: map[string]map[string]registration{}}
		return r, nil
	}
	if e != nil {
		return nil, e
	}
	if json.Unmarshal(data, &r.state) != nil || r.state.Links == nil || r.state.Devices == nil {
		return nil, errors.New("invalid enrollment registry")
	}
	for hash, entry := range r.state.Links {
		data, err := hex.DecodeString(hash)
		if err != nil || len(data) != 32 || !hostwire.ValidTenant(entry.Tenant) || entry.Until.IsZero() {
			return nil, errInvalid
		}
		if entry.DeviceID != "" {
			if _, found := r.state.Devices[entry.Tenant][entry.DeviceID]; !found {
				return nil, errInvalid
			}
		}
	}
	for tenant, devices := range r.state.Devices {
		if !hostwire.ValidTenant(tenant) || devices == nil {
			return nil, errInvalid
		}
		for id, d := range devices {
			if id != d.Document.DeviceID || d.Document.Validate() != nil || d.BoundAt.IsZero() {
				return nil, errInvalid
			}
		}
	}
	return r, nil
}
func (r *registry) save() error {
	b, e := json.Marshal(r.state)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(r.file), ".enroll-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return atomicfile.Replace(f.Name(), r.file)
}
func (r *registry) issue(tenant string) (string, time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	count := 0
	for k, v := range r.state.Links {
		if !now.Before(v.Until) {
			delete(r.state.Links, k)
		} else if tenant == v.Tenant && v.DeviceID == "" {
			count++
		}
	}
	if count >= 16 {
		return "", time.Time{}, errPending
	}
	raw := hostwire.NewToken()
	key := hostwire.TokenHash(raw)
	until := now.Add(inviteTTL).UTC()
	r.state.Links[key] = receipt{Tenant: tenant, Until: until}
	if e := r.save(); e != nil {
		delete(r.state.Links, key)
		return "", time.Time{}, e
	}
	return raw, until, nil
}
func (r *registry) owner(hash string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Links[hash].Tenant
}
func (r *registry) active(tenant, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.state.Devices[tenant][id]
	return ok
}
func (r *registry) list(tenant string) []registration {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := make([]registration, 0, len(r.state.Devices[tenant]))
	for _, d := range r.state.Devices[tenant] {
		a = append(a, d)
	}
	slices.SortFunc(a, func(a, b registration) int {
		if byTime := a.BoundAt.Compare(b.BoundAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.Document.DeviceID, b.Document.DeviceID)
	})
	return a
}
func (r *registry) redeem(tenant, hash string, doc device.Document, limit hostbilling.DeviceLimit) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	prev, ok := r.state.Links[hash]
	if !ok || prev.Tenant != tenant || !now.Before(prev.Until) || doc.Validate() != nil {
		return errInvalid
	}
	devices := r.state.Devices[tenant]
	if devices == nil {
		devices = map[string]registration{}
		r.state.Devices[tenant] = devices
	}
	if prev.DeviceID != "" {
		d, exists := devices[doc.DeviceID]
		if !exists || prev.DeviceID != doc.DeviceID || doc.Name != d.Document.Name {
			return errInvalid
		}
		return nil
	}
	if _, ok := devices[doc.DeviceID]; ok {
		return errConflict
	}
	if !limit.Allows(len(devices)) {
		return errLimit
	}
	devices[doc.DeviceID] = registration{doc, now}
	r.state.Links[hash] = receipt{Tenant: tenant, Until: now.Add(recoveryTTL), DeviceID: doc.DeviceID}
	if e := r.save(); e != nil {
		r.state.Links[hash] = prev
		delete(devices, doc.DeviceID)
		return e
	}
	return nil
}
func (r *registry) revoke(tenant, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	devices := r.state.Devices[tenant]
	item, ok := devices[id]
	if !ok {
		return errInvalid
	}
	delete(devices, id)
	old := map[string]receipt{}
	for k, v := range r.state.Links {
		if v.Tenant == tenant && v.DeviceID == id {
			old[k] = v
			delete(r.state.Links, k)
		}
	}
	if e := r.save(); e != nil {
		devices[id] = item
		for k, v := range old {
			r.state.Links[k] = v
		}
		return e
	}
	return nil
}
func (t *tenant) reconcile(ctx context.Context) error {
	for _, d := range t.trust.Snapshot() {
		if !t.reg.active(t.id, d.Document.DeviceID) {
			if e := t.trust.Revoke(ctx, d.Document.DeviceID); e != nil {
				return e
			}
		}
	}
	for _, d := range t.reg.list(t.id) {
		if _, ok := t.trust.Find(d.Document.DeviceID); !ok {
			if e := t.trust.Grant(ctx, d.Document, []string{"tag:peer"}, nil); e != nil {
				return e
			}
		}
	}
	return nil
}
