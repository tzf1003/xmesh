package hostbilling

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const issuer = "https://console.example.test"

func freeEnv(t *testing.T) {
	t.Helper()
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", "")
	t.Setenv("XMESH_STRIPE_SECRET_KEY", "")
	t.Setenv("XMESH_STRIPE_WEBHOOK_SECRET", "")
	t.Setenv("XMESH_STRIPE_PRICE_ID", "")
}

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, issuer)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMonthsPersistenceAndUsageContract(t *testing.T) {
	freeEnv(t)
	dir := t.TempDir()
	s := openStore(t, dir)
	// Local March 1, one second before the end of February in UTC.
	now := time.Date(2028, 3, 1, 7, 59, 59, 0, time.FixedZone("east", 8*3600))
	s.now = func() time.Time { return now }
	const tenant = "tenant/../A"
	if err := s.Admit(tenant); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(tenant, 7, 11); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(tenant, 5, 3); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	s.now = func() time.Time { return now }
	previous := s.Snapshot(tenant)
	b, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"plan":"free","period":"2028-02","device_limit":2,"request_limit":10000,"requests":1,"rx_bytes":12,"tx_bytes":14,"checkout_enabled":false,"portal_enabled":false}`
	if string(b) != want {
		t.Fatalf("usage JSON = %s", b)
	}
	fresh := s.Snapshot("A")
	if fresh.Requests != 0 || fresh.RxBytes != 0 || fresh.TxBytes != 0 {
		t.Fatalf("unrelated tenant = %+v", fresh)
	}
	now = now.Add(time.Second)
	fresh.Period = "2028-03"
	if got := s.Snapshot(tenant); got != fresh {
		t.Fatalf("new month = %+v", got)
	}
	if err := s.Record(tenant, 1, 2); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-time.Second)
	if got := s.Snapshot(tenant); got != previous {
		t.Fatalf("old month overwritten: %+v", got)
	}
	if runtime.GOOS != "windows" {
		for name, mode := range map[string]os.FileMode{s.dir: 0700, filepath.Join(s.dir, tenantKey(tenant)+"-2028-02.json"): 0600} {
			if st, err := os.Stat(name); err != nil || st.Mode().Perm() != mode {
				t.Errorf("expected private permissions %o, got %v, %v", mode, st, err)
			}
		}
	}
}

func TestAtomicAdmissionAcrossStores(t *testing.T) {
	freeEnv(t)
	dir := t.TempDir()
	a, b := openStore(t, dir), openStore(t, dir)
	now := time.Now()
	a.now = func() time.Time { return now }
	b.now = a.now
	const slots = 7
	c, path, err := a.month(tenantKey("A"), now)
	if err != nil {
		t.Fatal(err)
	}
	c.Requests = a.Snapshot("A").RequestLimit - slots
	if err := writeJSON(path, c); err != nil {
		t.Fatal(err)
	}
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for i := range 40 {
		s := []*Store{a, b}[i%2]
		wg.Go(func() {
			if err := s.Admit("A"); err == nil {
				admitted.Add(1)
				if err := s.Record("A", 3, 5); err != nil {
					t.Error(err)
				}
			} else if !errors.Is(err, ErrQuotaExceeded) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := a.Record("A", 1, 2); err != nil {
		t.Fatal(err)
	}
	u := b.Snapshot("A")
	if admitted.Load() != slots || u.Requests != u.RequestLimit || u.RxBytes != slots*3+1 || u.TxBytes != slots*5+2 {
		t.Fatalf("admitted %d, usage %+v", admitted.Load(), u)
	}
	if err := b.Admit("B"); err != nil || a.Snapshot("B").Requests != 1 {
		t.Fatalf("independent admission: %v", err)
	}
}

func TestInvalidMeterChangesFailClosed(t *testing.T) {
	freeEnv(t)
	s := openStore(t, t.TempDir())
	if s.Admit("") == nil || s.Record(" ", 1, 1) == nil || s.Snapshot("").DeviceLimit != 0 {
		t.Fatal("accepted empty tenant")
	}
	if err := s.Record("A", math.MaxInt64, 1); err != nil {
		t.Fatal(err)
	}
	before := s.Snapshot("A")
	if s.Record("A", -1, 2) == nil || s.Record("A", 0, -1) == nil || s.Record("A", 1, 5) == nil || s.Snapshot("A") != before {
		t.Fatal("invalid byte counts changed usage")
	}
	file := filepath.Join(s.dir, tenantKey("A")+"-"+before.Period+".json")
	if err := os.WriteFile(file, []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if s.Admit("A") == nil || s.Record("A", 1, 2) == nil || s.Snapshot("A").DeviceLimit != 0 {
		t.Fatal("corrupt month allowed admission or reset")
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "null" {
		t.Fatal("corrupt file was overwritten")
	}
}

func TestUnlimitedTenantMeteringAndRemoval(t *testing.T) {
	freeEnv(t)
	const owner = "t-0123456789abcdef"
	const neighbor = owner + "0"
	dir := t.TempDir()
	grants := filepath.Join(dir, "tenants")
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", grants)
	if err := os.WriteFile(grants, []byte("\n  "+owner+" \r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2028, 3, 30, 12, 0, 0, 0, time.UTC)
	open := func() *Store { s := openStore(t, dir); s.now = func() time.Time { return now }; return s }
	s := open()
	for _, id := range []string{owner, neighbor} {
		c, path, err := s.month(tenantKey(id), now)
		if err != nil {
			t.Fatal(err)
		}
		c.Requests = 1_000_000
		if err := writeJSON(path, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Admit(neighbor); !errors.Is(err, ErrQuotaExceeded) || s.Snapshot(neighbor).Plan != "free" {
		t.Fatalf("unrelated tenant admission: %v", err)
	}
	if err := s.Admit(owner); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(owner, 1<<40, 3<<40); err != nil {
		t.Fatal(err)
	}
	u := open().Snapshot(owner)
	if u.Plan != "unlimited" || u.RequestLimit != Unlimited || u.DeviceLimit != Unlimited || u.CheckoutEnabled || u.Requests != 1_000_001 || u.RxBytes != 1<<40 || u.TxBytes != 3<<40 {
		t.Fatalf("unlimited usage: %+v", u)
	}
	now = now.AddDate(0, 0, 2)
	if next := s.Snapshot(owner); next.Plan != "unlimited" || next.Requests != 0 || next.RxBytes != 0 || next.TxBytes != 0 {
		t.Fatalf("month rollover: %+v", next)
	}
	now = now.AddDate(0, 0, -2)
	if err := os.WriteFile(grants, nil, 0600); err != nil {
		t.Fatal(err)
	}
	restored := open()
	if got := restored.Snapshot(owner); got.Plan != "free" || got.Requests != u.Requests || got.TxBytes != u.TxBytes || !errors.Is(restored.Admit(owner), ErrQuotaExceeded) {
		t.Fatalf("restored quota: %+v", got)
	}
}

func TestUnlimitedGrantsAndStorageFailures(t *testing.T) {
	freeEnv(t)
	const id = "t-0123456789abcdef"
	dir := t.TempDir()
	grants := filepath.Join(dir, "tenants")
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", grants)
	if _, err := Open(dir, issuer); err == nil {
		t.Fatal("missing configuration accepted")
	}
	for _, invalid := range []string{"*", "user@example.test", id + ",other", "t-ABCDEF123456"} {
		if err := os.WriteFile(grants, []byte(id+"\n"+invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir, issuer); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	if err := os.WriteFile(grants, []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, dir)
	now := time.Now()
	s.now = func() time.Time { return now }
	c, path, err := s.month(tenantKey(id), now)
	if err != nil {
		t.Fatal(err)
	}
	c.Requests = math.MaxInt64
	if err := writeJSON(path, c); err != nil {
		t.Fatal(err)
	}
	if s.Admit(id) == nil || s.Snapshot(id).Requests != c.Requests {
		t.Fatal("request counter wrapped")
	}
	if err := os.WriteFile(path, []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if limit := s.Snapshot(id).DeviceLimit; limit.Allows(0) || limit.Eligible(22) != 0 || s.Admit(id) == nil {
		t.Fatal("unreadable usage allowed admission")
	}
}

func TestUnlimitedRetainsBillingPortal(t *testing.T) {
	const owner = "t-0123456789abcdef"
	file := filepath.Join(t.TempDir(), "grants")
	if err := os.WriteFile(file, []byte(owner), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", file)
	f := newFixture(t)
	if u := f.s.Snapshot(owner); u.CheckoutEnabled || u.PortalEnabled || u.Plan != "unlimited" {
		t.Fatalf("unexpected payment options: %+v", u)
	}
	post(t, f.s, owner, "checkout", 409)
	key := tenantKey(owner)
	sub := account{Tenant: key, Customer: "cus_existing", Subscription: "sub_existing", Price: testPrice, Until: f.now.Add(time.Hour).Unix()}
	if err := writeJSON(f.s.accountPath(key), sub); err != nil {
		t.Fatal(err)
	}
	if u := f.s.Snapshot(owner); u.Plan != "unlimited" || !u.PortalEnabled || u.CheckoutEnabled {
		t.Fatalf("existing subscription: %+v", u)
	}
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", "")
	f.reopen()
	if u := f.s.Snapshot(owner); u.Plan != "pro" || !u.PortalEnabled {
		t.Fatalf("restored subscription: %+v", u)
	}
}
