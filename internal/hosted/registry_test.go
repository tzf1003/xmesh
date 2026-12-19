package hosted

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostbilling"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

const (
	registryA = "t-aaaaaaaaaaaa"
	registryB = "t-bbbbbbbbbbbb"
)

func registryAt(t *testing.T, dir string, now *time.Time) *registry {
	t.Helper()
	r, err := loadRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return *now }
	return r
}

func registryKey(t *testing.T) *device.Identity {
	t.Helper()
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func issueInvite(t *testing.T, r *registry, tenantID string) string {
	t.Helper()
	raw, until, err := r.issue(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	hash := hostwire.TokenHash(raw)
	if raw == "" || r.owner(hash) != tenantID || !until.Equal(r.now().Add(10*time.Minute)) {
		t.Fatal("invite owner or ten-minute deadline mismatch")
	}
	return hash
}

// Release all callers together. Each uses a separate key, so an idempotent
// receipt for the winner cannot mask a second successful enrollment.
func concurrentRedeems(t *testing.T, r *registry, hashes []string, limit hostbilling.DeviceLimit, rejected error) (accepted, refused []int) {
	t.Helper()
	start := make(chan struct{})
	results := make([]error, len(hashes))
	var wg sync.WaitGroup
	for i, hash := range hashes {
		doc := registryKey(t).Document(fmt.Sprintf("device-%d", i))
		wg.Go(func() {
			<-start
			results[i] = r.redeem(registryA, hash, doc, limit)
		})
	}
	close(start)
	wg.Wait()
	for i, err := range results {
		switch {
		case err == nil:
			accepted = append(accepted, i)
		case errors.Is(err, rejected):
			refused = append(refused, i)
		default:
			t.Fatalf("redeem %d: got %v, want success or %v", i, err, rejected)
		}
	}
	return accepted, refused
}

func TestRegistryConcurrentSingleUse(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC()
	r := registryAt(t, dir, &now)
	hash := issueInvite(t, r, registryA)
	hashes := make([]string, 24)
	for i := range hashes {
		hashes[i] = hash
	}
	winners, _ := concurrentRedeems(t, r, hashes, hostbilling.DeviceLimit(len(hashes)), errInvalid)
	if len(winners) != 1 {
		t.Fatalf("one invite admitted %d distinct devices", len(winners))
	}
	r = registryAt(t, dir, &now)
	bound := r.list(registryA)
	if len(bound) != 1 || bound[0].Document.Name != fmt.Sprintf("device-%d", winners[0]) || !bound[0].BoundAt.Equal(now) {
		t.Fatal("persisted enrollment does not match the winning request")
	}
	if err := r.redeem(registryA, hash, bound[0].Document, 1); err != nil || len(r.list(registryA)) != 1 {
		t.Fatalf("winner recovery at capacity: %v", err)
	}
}

func TestRegistryInviteAndRecoveryDeadlines(t *testing.T) {
	dir := t.TempDir()
	issued := time.Date(2028, 2, 29, 23, 59, 59, 123, time.FixedZone("east", 8*3600))
	now := issued
	r := registryAt(t, dir, &now)
	raw, expiry, err := r.issue(registryA)
	if err != nil || !expiry.Equal(issued.Add(10*time.Minute)) {
		t.Fatalf("issue: deadline %v, error %v", expiry, err)
	}
	hash := hostwire.TokenHash(raw)
	data, err := os.ReadFile(r.file)
	if err != nil || bytes.Contains(data, []byte(raw)) || !bytes.Contains(data, []byte(hash)) {
		t.Fatalf("expected only the token digest on disk: %v", err)
	}
	unused := issueInvite(t, r, registryA)
	doc := registryKey(t).Document("laptop")
	other := registryKey(t).Document("laptop")
	boundAt := expiry.Add(-time.Nanosecond)
	now = boundAt
	r = registryAt(t, dir, &now)
	if err := r.redeem(registryA, hash, doc, 2); err != nil {
		t.Fatal(err)
	}
	now = expiry
	if err := r.redeem(registryA, unused, other, 2); !errors.Is(err, errInvalid) {
		t.Fatalf("unused link at 10m: %v", err)
	}
	// Recovery starts at redemption, even if the original invite is now expired.
	now = boundAt.Add(60*time.Second - time.Nanosecond)
	r = registryAt(t, dir, &now)
	renamed := doc
	renamed.Name = "renamed"
	for _, wrong := range []device.Document{other, renamed} {
		if err := r.redeem(registryA, hash, wrong, 2); !errors.Is(err, errInvalid) {
			t.Fatalf("recovery with different key or name: %v", err)
		}
	}
	if err := r.redeem(registryA, hash, doc, 2); err != nil {
		t.Fatalf("recovery before 60s: %v", err)
	}
	now = boundAt.Add(60 * time.Second)
	if err := r.redeem(registryA, hash, doc, 2); !errors.Is(err, errInvalid) {
		t.Fatalf("retry extended recovery beyond its fixed deadline: %v", err)
	}
	issueInvite(t, r, registryB)
	r = registryAt(t, dir, &now)
	bound := r.list(registryA)
	if r.owner(hash) != "" || r.owner(unused) != "" || len(bound) != 1 || !bound[0].BoundAt.Equal(boundAt) {
		t.Fatal("cleanup should remove expired receipts and preserve the original enrollment")
	}
}

func TestRegistryPendingAndConcurrentDeviceLimits(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC()
	r := registryAt(t, dir, &now)
	hashes := make([]string, 16)
	for i := range hashes {
		hashes[i] = issueInvite(t, r, registryA)
	}
	r = registryAt(t, dir, &now)
	if _, _, err := r.issue(registryA); !errors.Is(err, errPending) {
		t.Fatalf("17th pending link: %v", err)
	}
	issueInvite(t, r, registryB)
	winners, refused := concurrentRedeems(t, r, hashes, 2, errLimit)
	if len(winners) != 2 || len(r.list(registryA)) != 2 {
		t.Fatalf("device limit admitted %d devices", len(winners))
	}
	// Only unspent links occupy pending slots.
	issueInvite(t, r, registryA)
	issueInvite(t, r, registryA)
	if _, _, err := r.issue(registryA); !errors.Is(err, errPending) {
		t.Fatalf("pending limit after two enrollments: %v", err)
	}
	r = registryAt(t, dir, &now)
	if err := r.revoke(registryA, r.list(registryA)[0].Document.DeviceID); err != nil {
		t.Fatal(err)
	}
	if err := r.redeem(registryA, hashes[refused[0]], registryKey(t).Document("replacement"), 2); err != nil {
		t.Fatalf("limit refusal consumed a link: %v", err)
	}
	now = now.Add(10 * time.Minute)
	issueInvite(t, r, registryA)
	if len(r.list(registryA)) != 2 {
		t.Fatal("pending link expiry changed active device count")
	}
}

func TestRegistrySameKeyTenantIsolationAndRevocation(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC()
	r := registryAt(t, dir, &now)
	id := registryKey(t)
	a, b := id.Document("work"), id.Document("home")
	first, second := issueInvite(t, r, registryA), issueInvite(t, r, registryB)
	if err := r.redeem(registryB, first, b, 1); !errors.Is(err, errInvalid) {
		t.Fatalf("wrong tenant accepted invite: %v", err)
	}
	if err := r.redeem(registryA, first, a, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.redeem(registryB, second, b, 1); err != nil {
		t.Fatal(err)
	}
	spare := issueInvite(t, r, registryA)
	if err := r.redeem(registryA, spare, a, 2); !errors.Is(err, errConflict) {
		t.Fatalf("duplicate enrollment: %v", err)
	}
	// Trust is derived from the authoritative registry, including after restart.
	checkTrust := func(tenantID, name string, want bool) {
		t.Helper()
		trust, err := device.OpenTrust(filepath.Join(dir, tenantID))
		if err != nil {
			t.Fatal(err)
		}
		owner := tenant{id: tenantID, reg: r, trust: trust}
		if err := owner.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		peer, err := trust.VerifyCertificate(id.TLSCertificate().Leaf, id.ID)
		if r.active(tenantID, id.ID) != want || (want && (err != nil || peer.Document.Name != name)) || (!want && !errors.Is(err, device.ErrUntrusted)) {
			t.Fatalf("tenant %s: expected trusted=%t name=%q, got %q, %v", tenantID, want, name, peer.Document.Name, err)
		}
	}
	r = registryAt(t, dir, &now)
	checkTrust(registryA, a.Name, true)
	checkTrust(registryB, b.Name, true)
	if err := r.revoke(registryA, id.ID); err != nil {
		t.Fatal(err)
	}
	r = registryAt(t, dir, &now)
	checkTrust(registryA, "", false)
	checkTrust(registryB, b.Name, true)
	if err := r.redeem(registryB, second, b, 1); err != nil {
		t.Fatalf("another tenant lost its receipt: %v", err)
	}
	if err := r.redeem(registryA, spare, a, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.redeem(registryA, first, a, 1); !errors.Is(err, errInvalid) {
		t.Fatalf("old receipt revived after re-enrollment: %v", err)
	}
}

func TestRegistryFailedPublicationRollsBack(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC()
	r := registryAt(t, dir, &now)
	hash := issueInvite(t, r, registryA)
	doc := registryKey(t).Document("laptop")
	file := r.file
	blocked := filepath.Join(dir, "blocked")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	r.file = blocked // Force atomic replacement to fail after writing the temporary file.
	if err := r.redeem(registryA, hash, doc, 1); err == nil || r.active(registryA, doc.DeviceID) {
		t.Fatal("failed save left an in-memory enrollment")
	}
	r.file = file
	if err := r.redeem(registryA, hash, doc, 1); err != nil {
		t.Fatalf("retry after publication failure: %v", err)
	}
	r.file = blocked
	if err := r.revoke(registryA, doc.DeviceID); err == nil || !r.active(registryA, doc.DeviceID) || r.owner(hash) != registryA {
		t.Fatal("failed revocation lost the device or its receipt")
	}
	if disk := registryAt(t, dir, &now); !disk.active(registryA, doc.DeviceID) || disk.owner(hash) != registryA {
		t.Fatal("failed revocation changed the committed registry")
	}
}

func TestRegistryRejectsDamagedEnrollmentsOnRestart(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC()
	r := registryAt(t, dir, &now)
	doc := registryKey(t).Document("laptop")
	if err := r.redeem(registryA, issueInvite(t, r, registryA), doc, 1); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(r.file)
	if err != nil {
		t.Fatal(err)
	}
	other := registryKey(t)
	for name, damaged := range map[string][]byte{
		"truncated":       data[:len(data)/2],
		"null":            []byte(`null`),
		"missing maps":    []byte(`{}`),
		"missing devices": []byte(`{"links":{}}`),
		"missing links":   []byte(`{"devices":{}}`),
		"bad tenant":      bytes.ReplaceAll(data, []byte(registryA), []byte("invalid")),
		"mismatched key":  bytes.ReplaceAll(data, []byte(doc.DeviceID), []byte(other.ID)),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(r.file, damaged, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadRegistry(dir); err == nil {
				t.Error("accepted an incomplete or inconsistent enrollment registry")
			}
			if after, err := os.ReadFile(r.file); err != nil || !bytes.Equal(after, damaged) {
				t.Fatalf("failed load overwrote persisted state: %v", err)
			}
		})
	}
}
