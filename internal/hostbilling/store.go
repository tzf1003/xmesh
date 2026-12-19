// Package hostbilling meters hosted requests and manages tenant subscriptions.
package hostbilling

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
)

// ErrQuotaExceeded is returned before dispatch when the monthly budget is spent.
var ErrQuotaExceeded = errors.New("monthly request quota exceeded")

// Unlimited is the explicit wire value for an uncapped quota. A zero limit
// still denies admission, including when the usage snapshot is unavailable.
const Unlimited = -1

type DeviceLimit int

// Allows checks the zero-based position of an existing or prospective device.
func (l DeviceLimit) Allows(index int) bool {
	return index >= 0 && (l == Unlimited || index < int(l))
}

// Eligible returns the size of the oldest eligible prefix of the registry.
func (l DeviceLimit) Eligible(count int) int {
	if l == Unlimited {
		return count
	}
	return min(count, max(0, int(l)))
}

// Usage exposes only the current UTC month's counters and effective limits.
type Usage struct {
	Plan            string      `json:"plan"`
	Period          string      `json:"period"`
	DeviceLimit     DeviceLimit `json:"device_limit"`
	RequestLimit    int64       `json:"request_limit"`
	Requests        int64       `json:"requests"`
	RxBytes         int64       `json:"rx_bytes"`
	TxBytes         int64       `json:"tx_bytes"`
	CheckoutEnabled bool        `json:"checkout_enabled"`
	PortalEnabled   bool        `json:"portal_enabled"`
}

type counters struct {
	Period   string `json:"period"`
	Requests int64  `json:"requests"`
	RxBytes  int64  `json:"rx_bytes"`
	TxBytes  int64  `json:"tx_bytes"`
}

// Store shares persistent metering and payment state across local processes.
type Store struct {
	dir       string
	stripe    *stripeClient
	unlimited map[string]bool
	now       func() time.Time
	// Serialize local contenders before taking the inter-process file lock.
	meters [256]sync.Mutex
}

// Open keeps billing data in a private subdirectory of the server state dir.
func Open(dir, issuer string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("billing state directory is required")
	}
	stripe, err := newStripe(issuer)
	if err != nil {
		return nil, err
	}
	unlimited, err := unlimitedTenants(os.Getenv("XMESH_UNLIMITED_TENANTS_FILE"))
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "hostbilling")
	if err := privdir.Ensure(path); err != nil {
		return nil, err
	}
	return &Store{dir: path, stripe: stripe, unlimited: unlimited, now: time.Now}, nil
}

// Operators provision exact tenant IDs at startup. Match by the same digest as
// the meter so account names and changing subscriptions never select a grant.
func unlimitedTenants(path string) (map[string]bool, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read XMESH_UNLIMITED_TENANTS_FILE")
	}
	grants := make(map[string]bool)
	for line := range strings.Lines(string(raw)) {
		id := strings.TrimSpace(line)
		if id == "" {
			continue
		}
		if !hostwire.ValidTenant(id) {
			return nil, errors.New("invalid tenant ID in XMESH_UNLIMITED_TENANTS_FILE")
		}
		grants[tenantKey(id)] = true
	}
	return grants, nil
}

// Tenant IDs are opaque. Only their fixed-length digests enter paths and Stripe.
func tenantKey(id string) string {
	if strings.TrimSpace(id) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func (s *Store) month(key string, now time.Time) (counters, string, error) {
	period := now.UTC().Format("2006-01")
	path := filepath.Join(s.dir, key+"-"+period+".json")
	var c counters
	if err := readJSON(path, &c); errors.Is(err, os.ErrNotExist) {
		c.Period = period
	} else if err != nil {
		return counters{}, "", err
	}
	if c.Period != period || c.Requests < 0 || c.RxBytes < 0 || c.TxBytes < 0 {
		return counters{}, "", errors.New("invalid monthly usage")
	}
	return c, path, nil
}

func (s *Store) usage(key string, c counters, now time.Time) (Usage, error) {
	u := Usage{Plan: "free", Period: c.Period, DeviceLimit: 2, RequestLimit: 10_000,
		Requests: c.Requests, RxBytes: c.RxBytes, TxBytes: c.TxBytes}
	if s.stripe != nil {
		a, err := s.readAccount(key)
		if err != nil {
			return Usage{}, err
		}
		u.CheckoutEnabled = a.Subscription == ""
		u.PortalEnabled = a.Customer != ""
		if a.Subscription != "" && a.Price == s.stripe.price && a.Until > now.Unix() {
			u.Plan, u.DeviceLimit, u.RequestLimit = "pro", 20, 1_000_000
		}
	}
	if s.unlimited[key] {
		u.Plan, u.DeviceLimit, u.RequestLimit = "unlimited", Unlimited, Unlimited
		u.CheckoutEnabled = false
	}
	return u, nil
}

// Snapshot returns zero limits on a storage error so new device bindings fail closed.
func (s *Store) Snapshot(tenantID string) Usage {
	key := tenantKey(tenantID)
	if key == "" {
		return Usage{}
	}
	now := s.now()
	c, _, err := s.month(key, now)
	if err != nil {
		return Usage{}
	}
	u, _ := s.usage(key, c, now)
	return u
}

// Admit checks the limit and commits exactly one request under the same lock.
func (s *Store) Admit(tenantID string) error {
	return s.update(tenantID, func(key string, c *counters, now time.Time) error {
		u, err := s.usage(key, *c, now)
		if err != nil {
			return err
		}
		if u.RequestLimit != Unlimited && c.Requests >= u.RequestLimit {
			return ErrQuotaExceeded
		}
		if c.Requests == math.MaxInt64 {
			return errors.New("request counter overflow")
		}
		c.Requests++
		return nil
	})
}

// Record adds traffic independently of admission, including after the last slot.
func (s *Store) Record(tenantID string, rx, tx int64) error {
	if rx < 0 || tx < 0 {
		return errors.New("negative traffic count")
	}
	return s.update(tenantID, func(_ string, c *counters, _ time.Time) error {
		if rx > math.MaxInt64-c.RxBytes || tx > math.MaxInt64-c.TxBytes {
			return errors.New("traffic counter overflow")
		}
		c.RxBytes += rx
		c.TxBytes += tx
		return nil
	})
}

func (s *Store) update(id string, change func(string, *counters, time.Time) error) error {
	key := tenantKey(id)
	if key == "" {
		return errors.New("missing billing tenant")
	}
	shard, _ := strconv.ParseUint(key[:2], 16, 8)
	mu := &s.meters[shard]
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(ctx, filepath.Join(s.dir, key+".lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	now := s.now()
	c, path, err := s.month(key, now)
	if err != nil {
		return err
	}
	if err := change(key, &c, now); err != nil {
		return err
	}
	return writeJSON(path, c)
}

func readJSON(path string, dst any) error {
	data, err := atomicfile.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func writeJSON(path string, src any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".billing-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := json.NewEncoder(f).Encode(src); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return atomicfile.Replace(f.Name(), path)
}
