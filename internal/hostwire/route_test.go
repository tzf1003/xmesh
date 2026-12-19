package hostwire

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func routeBinding(t *testing.T, origin string) (Binding, *device.Identity, *device.Identity, *device.Identity) {
	t.Helper()
	id, edge, peer := bindingIdentity(t), bindingIdentity(t), bindingIdentity(t)
	b := Binding{Server: origin, DeviceID: id.ID, TenantID: "t-aaaaaaaaaaaa", FP: Fingerprint(edge.TLSCertificate().Leaf), Peer: peer.Document("edge")}
	return b, id, edge, peer
}

func routeRequest(ctx context.Context, b Binding) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, b.Server+"/v1/relay/"+b.TenantID+"/agent", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Protocol", saaswire.Protocol)
	return r
}

func TestRouteKinds(t *testing.T) {
	b, id, _, _ := routeBinding(t, "https://edge.example.test")
	for _, kind := range []string{"tailnet", "cloudflare", "public", "other"} {
		if _, stop, err := StartRoute(t.Context(), Route{Kind: kind}, b, id); err == nil {
			stop()
			t.Errorf("unexpected route %s", kind)
		}
	}
}

func TestRoutePerRequest(t *testing.T) {
	b, id, edge, _ := routeBinding(t, "")
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.TLS.ServerName != DeviceSNI || len(r.TLS.PeerCertificates) != 1 || !r.TLS.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) ||
			"https://"+r.Host != b.Server || !relayRequest(r, b.TenantID) {
			t.Error("unexpected inner request")
		}
		w.WriteHeader(204)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{*edge.TLSCertificate()}, ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()
	b.Server = srv.URL
	tr := (Link{Server: b.Server, FP: b.FP}).Transport(id)
	defer tr.CloseIdleConnections()
	for _, kind := range []string{"", "auto", "private-direct", "relay"} {
		ctx, stop, err := StartRoute(t.Context(), Route{Kind: kind}, b, id)
		if err != nil {
			t.Fatal(err)
		}
		r := routeRequest(ctx, b)
		r.URL.Path = "/v1/relay/" + b.TenantID + devicelink.LinkPath
		r.Header.Set("Sec-WebSocket-Protocol", devicelink.Subprotocol)
		for _, req := range []*http.Request{r, routeRequest(ctx, b)} {
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		}
		stop()
	}
	if calls.Load() != 8 {
		t.Fatal("a route leaked into another request context")
	}
}

func TestRouteRequiresBoundPlatformAndRequest(t *testing.T) {
	b, id, _, peer := routeBinding(t, "https://127.0.0.1:9443")
	ctx, stop, err := StartRoute(t.Context(), Route{}, b, id)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link := Link{Server: b.Server, FP: b.FP}
	tr := link.Transport(id)
	defer tr.CloseIdleConnections()
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.URL.Scheme = "http" },
		func(r *http.Request) { r.URL.Host = "other.example.test" },
		func(r *http.Request) { r.Host = "other.example.test" },
		func(r *http.Request) { r.URL.Path = "/v1/relay/t-bbbbbbbbbbbb/agent" },
		func(r *http.Request) { r.URL.Path = "/v1/bootstrap/redeem" },
		func(r *http.Request) { r.Header.Set("Origin", b.Server) },
		func(r *http.Request) { r.URL.RawQuery = "address=other" },
	} {
		r := routeRequest(ctx, b)
		change(r)
		if _, err := tr.RoundTrip(r); !errors.Is(err, errRoute) {
			t.Fatalf("unexpected request accepted: %v", err)
		}
	}
	if _, err := link.Transport(peer).RoundTrip(routeRequest(ctx, b)); !errors.Is(err, errRoute) {
		t.Fatal("wrong local device")
	}
	stop()
	if _, err := tr.RoundTrip(routeRequest(ctx, b)); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed route: %v", err)
	}
}

func TestRouteNegotiationAndPrivate(t *testing.T) {
	b, id, edge, _ := routeBinding(t, "")
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if len(r.TLS.PeerCertificates) != 1 || !r.TLS.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) {
			t.Error("wrong device certificate")
		}
		if r.Method == http.MethodPost {
			if body, err := io.ReadAll(r.Body); err != nil || string(body) != "{}" {
				t.Error("negotiation body lost")
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{*edge.TLSCertificate()}, ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()
	b.Server = srv.URL
	tr := (Link{Server: b.Server, FP: b.FP}).Transport(id)
	defer tr.CloseIdleConnections()
	for _, kind := range []string{"private-direct", "relay", "auto"} {
		ctx, stop, err := StartRoute(t.Context(), Route{Kind: kind}, b, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			method, tenant, path string
			allow                bool
		}{
			{"POST", b.TenantID, "/negotiate", true}, {"GET", b.TenantID, "/private", true},
			{"GET", b.TenantID, "/negotiate", false}, {"POST", b.TenantID, "/private", false},
			{"POST", "t-bbbbbbbbbbbb", "/negotiate", false}, {"GET", "t-bbbbbbbbbbbb", "/private", false},
			{"GET", b.TenantID, "/private/other", false}, {"POST", b.TenantID, "/negotiate?addr=foo", false},
		} {
			var body io.Reader
			if tc.method == "POST" {
				body = strings.NewReader("{}")
			}
			req, _ := http.NewRequestWithContext(ctx, tc.method, b.Server+"/v1/relay/"+tc.tenant+tc.path, body)
			resp, err := tr.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
			if tc.allow && err != nil || !tc.allow && !errors.Is(err, errRoute) {
				t.Fatalf("%s %+v: %v", kind, tc, err)
			}
		}
		stop()
	}
	if calls.Load() != 6 {
		t.Fatal("unexpected negotiation request count", calls.Load())
	}
}
