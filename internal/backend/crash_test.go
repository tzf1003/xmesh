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

// Issue #291: a failed call records the crash before it returns, so a caller that learns of the failure
// cannot acquire a lease on the dead bridge. While the marker exists every restart is refused, so the
// supervisor cannot reconnect (100 ms backoff) and overtake the assertions. Uses only APIs that exist
// before the fix, so the same test measures the race against the pre-fix code.
// conformance: CTR-BE-01 CTR-LEASE-01
func Test_CTRBE01_FailedCallRecordsCrashBeforeReturning(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "refuse-restart")
	m, _ := fixture(t, "exclusive", "--xmesh-refuse-start="+marker)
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
	if _, e = m.Control(ctx, "n/b", "backend.acquire", raw(map[string]any{"name": "ida", "ttl": "1m"})); errCode(e) != "backend_unavailable" {
		t.Fatalf("acquire after the failed call returned %v, want backend_unavailable", e)
	}
}
