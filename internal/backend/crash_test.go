package backend

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/lease"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

// A failed call records the crash before it returns, so a caller that learns of the failure cannot acquire
// a lease on the dead bridge. While the marker exists every restart is refused, so the supervisor cannot
// reconnect (100 ms backoff) before the assertions run.
// conformance: CTR-BE-01 CTR-LEASE-01
func Test_CTRBE01_FailedCallRecordsCrashBeforeReturning(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "refuse-restart")
	m, leases := fixture(t, "exclusive", "--xmesh-refuse-start="+marker)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	granted, e := m.Control(ctx, "n/a", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"}))
	if e != nil {
		t.Fatal(e)
	}
	token := granted.(lease.Lease).Token
	if e = os.WriteFile(marker, nil, 0600); e != nil {
		t.Fatal(e)
	}
	_, e = m.Call(ctx, "n/a", "ida.crash", raw(map[string]any{"_lease_token": token}), mcpmux.Progress{})
	if errCode(e) != "backend_unavailable" {
		t.Fatalf("crash call returned %v, want backend_unavailable", e)
	}
	if state := m.States()["ida"]; state != "crashed" {
		t.Fatalf("state %q right after the failed call, want crashed", state)
	}
	// The crash fences the exclusive lease (CTR-BE-01 step 2): the token granted before it is stale.
	if e = leases.Validate("backend:ida", "n/a", token); e == nil {
		t.Fatal("token granted before the crash still validates")
	}
	if _, e = m.Control(ctx, "n/b", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"})); errCode(e) != "backend_unavailable" {
		t.Fatalf("acquire after the failed call returned %v, want backend_unavailable", e)
	}
}

// A failure reported by a bridge that has already been replaced must not fence the lease held on the current
// bridge.
// conformance: CTR-BE-01 CTR-LEASE-01
func Test_CTRBE01_StaleBridgeFailureKeepsCurrentLease(t *testing.T) {
	m, leases := fixture(t, "exclusive")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	granted, e := m.Control(ctx, "n/a", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"}))
	if e != nil {
		t.Fatal(e)
	}
	token := granted.(lease.Lease).Token
	if m.instances["ida"].crash(&mcpmux.Bridge{}) {
		t.Fatal("a bridge that is not the current connection was marked crashed")
	}
	if state := m.States()["ida"]; state != "running" {
		t.Fatalf("state %q after a stale bridge failed, want running", state)
	}
	if e = leases.Validate("backend:ida", "n/a", token); e != nil {
		t.Fatalf("a stale bridge failure fenced the lease of the current bridge: %v", e)
	}
}
