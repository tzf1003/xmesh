package hostclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/identity"
)

func TestBindingSurvives503AndRelayReconnects(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	state := t.TempDir()
	id, err := device.LoadIdentity(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	edge, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	trust, err := device.OpenTrust(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.Grant(ctx, id.Document("agent"), []string{"tag:peer"}, nil); err != nil {
		t.Fatal(err)
	}
	dir := device.NewDirectory(ctx, trust, edge.ID)
	defer dir.Close()
	if err := dir.SetProvider(device.ServerRelay, 1, true); err != nil {
		t.Fatal(err)
	}
	m, err := devicelink.NewManager(ctx, devicelink.Options{
		Identity: edge, Trust: trust, Directory: dir,
		PathOrder: func() []device.PathKind { return []device.PathKind{device.ServerRelay} },
		Dial: func(context.Context, string, device.Path) (*websocket.Conn, error) {
			t.Error("unexpected outbound dial by relay server")
			return nil, devicelink.ErrUnavailable
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()
	const tenant = "t-123456789abc"
	link := hostwire.Link{Server: srv.URL, FP: hostwire.Fingerprint(srv.Certificate()), Token: hostwire.NewToken()}
	var redeems, attempts atomic.Int32
	mux.HandleFunc("POST /v1/bootstrap/redeem", func(w http.ResponseWriter, r *http.Request) {
		if redeems.Add(1) > 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(hostwire.Binding{Server: srv.URL, FP: link.FP, DeviceID: id.ID, TenantID: tenant, Peer: edge.Document("edge")})
	})
	prefix := "/v1/relay/" + tenant
	handler := http.StripPrefix(prefix, m.Handler(device.ServerRelay))
	mux.HandleFunc("GET "+prefix+devicelink.LinkPath, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	})
	if _, err := Bind(ctx, state, link, "agent"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(hostedDir(state), bindingFile)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stop := Start(ctx, state, id, func(context.Context, identity.Principal, mcp.Transport) error { return device.ErrUntrusted }, nil)
	defer stop()
	waitOnline := func(minAttempts int32) devicelink.Activity {
		t.Helper()
		for {
			if a := m.Activity(id.ID); a.State == "online" && !a.Outgoing && attempts.Load() >= minAttempts {
				return a
			}
			select {
			case <-ctx.Done():
				t.Fatalf("relay failed to connect after %d attempts", attempts.Load())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	first := waitOnline(1)
	next := link
	next.Token = hostwire.NewToken()
	if _, err := Bind(ctx, state, next, "agent"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatal("expected a transient redemption failure", err)
	}
	if b, err := Resume(ctx, state); err != nil || b.TenantID != tenant || b.Peer.DeviceID != edge.ID {
		t.Fatal("original binding unavailable after 503", err)
	}
	m.DisablePath(device.ServerRelay)
	if reconnected := waitOnline(3); reconnected.Epoch <= first.Epoch || redeems.Load() != 2 {
		t.Fatal("expected a fresh carrier using the original binding")
	}
	if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
		t.Fatal("transient failures changed the published binding")
	}
}

func TestRelayDialChecksOriginPinAndProtocol(t *testing.T) {
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Sec-WebSocket-Protocol") != devicelink.Subprotocol || len(r.TLS.PeerCertificates) != 1 || !r.TLS.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) {
			t.Error("unexpected relay handshake")
		}
		switch r.URL.RequestURI() {
		case "/v1/relay/t-aaaaaaaaaaaa/mesh/v2/link":
			http.Redirect(w, r, "/v1/relay/t-bbbbbbbbbbbb/mesh/v2/link", http.StatusTemporaryRedirect)
		case "/v1/relay/t-bbbbbbbbbbbb/mesh/v2/link":
			conn, err := websocket.Accept(w, r, nil)
			if err == nil {
				_ = conn.CloseNow()
			}
		default:
			t.Error("unexpected relay path")
		}
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	server.StartTLS()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b := hostwire.Binding{Server: server.URL, FP: strings.Repeat("0", 64), TenantID: "t-aaaaaaaaaaaa"}
	for _, want := range []int32{0, 1, 2} {
		conn, err := dialRelay(ctx, b, id, func() { t.Error("transport failure classified as revocation") })
		if err == nil || conn != nil || requests.Load() != want {
			t.Fatalf("expected handshake failure after %d HTTPS requests, saw %d", want, requests.Load())
		}
		b.FP = hostwire.Fingerprint(server.Certificate())
		if want == 1 {
			b.TenantID = "t-bbbbbbbbbbbb"
		}
	}
}

func TestWatchRejectsStaleAndRefusedBindings(t *testing.T) {
	state := t.TempDir()
	id, err := device.LoadIdentity(t.Context(), state)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 8)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	accept := func(context.Context, identity.Principal, mcp.Transport) error { return device.ErrUntrusted }
	stop := Start(t.Context(), state, id, accept, nil)
	defer stop()
	dir := hostedDir(state)
	lock, err := lockState(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	r := record{Generation: "first", Binding: hostwire.Binding{Server: server.URL, TenantID: "t-aaaaaaaaaaaa", FP: hostwire.Fingerprint(server.Certificate()), Peer: peer.Document("edge"), DeviceID: id.ID}}
	update := func() {
		t.Helper()
		if err := writeRecord(dir, bindingFile, r); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(path string, timeout time.Duration) {
		t.Helper()
		select {
		case got := <-requests:
			if got != path {
				t.Fatal("unexpected dial", got)
			}
		case <-time.After(timeout):
			if path != "" {
				t.Fatal("missing dial", path)
			}
		}
	}
	update()
	expect("", 350*time.Millisecond)
	r.Enabled = true
	r.DeviceID = "dev-" + strings.Repeat("0", 64)
	update()
	expect("", 350*time.Millisecond)
	r.DeviceID = id.ID
	update()
	expect("/v1/relay/t-aaaaaaaaaaaa/mesh/v2/link", 4*time.Second)
	expect("", 1500*time.Millisecond)
	r.Generation, r.TenantID = "second", "t-bbbbbbbbbbbb"
	update()
	expect("/v1/relay/t-bbbbbbbbbbbb/mesh/v2/link", 4*time.Second)
}
