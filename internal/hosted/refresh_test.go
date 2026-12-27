package hosted

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
)

func TestListDoesNotBlockHealthyDeviceBehindSlowPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	edge := mcp.NewServer(&mcp.Implementation{Name: "edge", Version: "1"}, nil)
	v := &view{tenant: &tenant{ctx: ctx, surface: "full"}, token: oauth.Token{Scopes: []string{"sys:*"}}, server: edge, jobs: map[string]*refreshJob{}, peers: map[string]downstream{}, answered: map[string]bool{}, missed: map[string]time.Time{}, exposed: map[string][32]byte{}}
	defer v.close()
	waiting, release := make(chan struct{}), make(chan struct{})
	var lists atomic.Int32
	devices := []deviceView{{ID: "slow", Name: "slow", Online: true, Generation: 1}, {ID: "fast", Name: "fast", Online: true, Generation: 1}}
	for _, d := range devices {
		srv := mcp.NewServer(&mcp.Implementation{Name: d.ID, Version: "1"}, nil)
		srv.AddTool(&mcp.Tool{Name: "sys_info", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return result(map[string]string{"source": d.ID}, false), nil
		})
		if d.ID == "slow" {
			srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					if method == "tools/list" {
						if lists.Add(1) == 1 {
							close(waiting)
						}
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-release:
						}
					}
					return next(ctx, method, req)
				}
			})
		}
		left, right := mcp.NewInMemoryTransports()
		session, err := srv.Connect(ctx, left, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		bridge, err := mcpmux.Connect(ctx, right, mcpmux.Options{})
		if err != nil {
			t.Fatal(err)
		}
		v.peers[d.ID] = downstream{d.Generation, bridge, devicelink.NewSession(d.ID, nil)}
	}
	pending, _ := v.schedule(devices, nil)
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("slow list did not start")
	}
	select {
	case <-pending["fast"].done:
	case <-ctx.Done():
		t.Fatal("healthy device blocked")
	}
	v.mu.Lock()
	published := len(v.catalog) == 1 && v.catalog[0].device.ID == "fast"
	v.mu.Unlock()
	if !published {
		t.Fatal("healthy device missing from catalog")
	}
	again, _ := v.schedule(devices, nil)
	if again["slow"] != pending["slow"] || lists.Load() != 1 {
		t.Fatal("duplicate refresh while first request pending")
	}
	close(release)
	for _, job := range again {
		select {
		case <-job.done:
		case <-ctx.Done():
			t.Fatal("refresh did not drain")
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.catalog) != 2 {
		t.Fatal("late device did not join catalog")
	}
	t.Log("healthy peer published during blocked tools/list, repeated refresh coalesced, late peer joined")
}

func TestRelayTemporaryAccountStoreFailure(t *testing.T) {
	for _, key := range []string{"XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_PRICE_ID", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_SIGNUP_CODE"} {
		t.Setenv(key, "")
	}
	const origin = "https://mesh.example.test"
	dir := t.TempDir()
	p, err := Open(t.Context(), Options{Issuer: origin, Dir: dir, Fingerprint: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	id := registryKey(t)
	check := func(want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, origin+"/v1/relay/"+registryA+"/mesh/v2/link", nil)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{id.TLSCertificate().Leaf}}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("relay status %d, want %d", w.Code, want)
		}
	}
	check(401)
	accountDir := filepath.Join(dir, "accounts")
	if err := os.Rename(accountDir, accountDir+"-backup"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(accountDir, []byte("temporarily unavailable"), 0600); err != nil {
		t.Fatal(err)
	}
	check(503)
}
