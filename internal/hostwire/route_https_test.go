package hostwire

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/saaspoll"
)

// Use the test server's CA and a local socket for the public DNS origin.
// The client still checks the origin name on both outer transports.
func edgeTransport(srv *httptest.Server, link Link, id *device.Identity) *DeviceTransport {
	tr := link.Transport(id)
	ws := deviceClient()
	for _, c := range []*http.Client{ws, tr.pollClient} {
		t := c.Transport.(*http.Transport)
		t.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
		t.Proxy = nil
		t.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}
	}
	tr.wrapped = link.through(ws, id)
	tr.direct.Proxy = nil
	tr.direct.DialContext = ws.Transport.(*http.Transport).DialContext
	return tr
}

func negotiation(ctx context.Context, b Binding) *http.Request {
	// A one-shot reader deliberately has no GetBody.
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, b.Server+"/v1/relay/"+b.TenantID+"/negotiate", io.NopCloser(strings.NewReader("once")))
	r.Header.Set("Authorization", "inner only")
	return r
}

func TestHTTPSPolling(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		forced, h2, drop, wrongKey, noAuth bool
	}{
		{name: "upgrade rejected"},
		{name: "upgrade rejected h2", h2: true},
		{name: "forced localhost", forced: true},
		{name: "forced localhost h2", forced: true, h2: true},
		{name: "response lost", drop: true},
		{name: "inner pin mismatch", wrongKey: true},
		{name: "missing client authentication", noAuth: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			b, id, edge, _ := routeBinding(t, "")
			var upgrades, opens, deliveries, direct atomic.Int32
			var cert tls.Certificate
			poll := saaspoll.Handler(parent, func(wire net.Conn, _ string) {
				cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert}
				if tc.noAuth {
					cfg.ClientAuth = tls.NoClientCert
				}
				conn := tls.Server(wire, cfg)
				r, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				deliveries.Add(1)
				cs := conn.ConnectionState()
				body, err := io.ReadAll(r.Body)
				r.Body.Close()
				if err != nil || string(body) != "once" || !relayRequest(r, b.TenantID) || r.Header.Get("Authorization") != "inner only" ||
					cs.Version != tls.VersionTLS13 || cs.ServerName != DeviceSNI || len(cs.PeerCertificates) != 1 || !cs.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) {
					t.Error("invalid device request")
				}
				if !tc.drop {
					io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
				}
			})
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "inner only" || len(r.TLS.PeerCertificates) != 0 || r.TLS.ServerName == DeviceSNI {
					t.Error("device data on outer connection")
				}
				switch r.URL.Path {
				case DevicePath:
					upgrades.Add(1)
					w.WriteHeader(403)
				case saaspoll.Path:
					if r.Header.Get("X-Xmesh-Poll") == "open" {
						opens.Add(1)
					}
					if (r.ProtoMajor == 2) != tc.h2 {
						t.Errorf("outer protocol %s", r.Proto)
					}
					poll.ServeHTTP(w, r)
				default:
					direct.Add(1)
					w.WriteHeader(404)
				}
			}))
			srv.EnableHTTP2 = tc.h2
			srv.StartTLS()
			defer srv.Close()
			cert = *edge.TLSCertificate()
			b.Server = strings.Replace(srv.URL, "127.0.0.1", "example.com", 1)
			if tc.forced {
				b.Server = srv.URL
				parent = WithHTTPS(parent)
				cert = srv.TLS.Certificates[0]
				b.FP = Fingerprint(srv.Certificate())
			}
			if tc.wrongKey {
				cert = *bindingIdentity(t).TLSCertificate()
			}
			ctx, stop, err := StartRoute(parent, Route{Kind: "relay"}, b, id)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			link := Link{Server: b.Server, FP: b.FP}
			fail := tc.drop || tc.wrongKey || tc.noAuth
			for i := range 2 {
				var tr *DeviceTransport
				if tc.forced {
					tr = link.Transport(id)
				} else {
					tr = edgeTransport(srv, link, id)
				}
				resp, err := tr.RoundTrip(negotiation(ctx, b))
				if resp != nil {
					resp.Body.Close()
				}
				tr.CloseIdleConnections()
				if (err != nil) != fail || err == nil && resp.StatusCode != 204 || tc.wrongKey && !errors.Is(err, ErrCertificate) || tc.noAuth && !errors.Is(err, device.ErrUntrusted) {
					t.Fatalf("attempt %d: %v", i, err)
				}
				if fail {
					break
				}
				if !Compatibility(b.Server) {
					t.Fatal("HTTPS mode not reported")
				}
			}
			wantOpen, wantDeliver, wantWS := int32(2), int32(2), int32(1)
			if fail {
				wantOpen, wantDeliver = 1, 1
			}
			if tc.noAuth || tc.wrongKey {
				wantDeliver = 0
			}
			if tc.forced {
				wantWS = 0
			}
			if upgrades.Load() != wantWS || opens.Load() != wantOpen || deliveries.Load() != wantDeliver || direct.Load() != 0 {
				t.Fatalf("upgrades=%d opens=%d deliveries=%d direct=%d", upgrades.Load(), opens.Load(), deliveries.Load(), direct.Load())
			}
		})
	}
}

func TestHTTPSLegacyListener(t *testing.T) {
	b, id, _, _ := routeBinding(t, "")
	var delivered atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == DevicePath || r.URL.Path == saaspoll.Path {
			w.WriteHeader(404)
			return
		}
		delivered.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "once" || r.TLS.ServerName != DeviceSNI || len(r.TLS.PeerCertificates) != 1 || !r.TLS.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) {
			t.Error("unexpected legacy request")
		}
		w.WriteHeader(204)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	defer srv.Close()
	b.Server = strings.Replace(srv.URL, "127.0.0.1", "example.com", 1)
	b.FP = Fingerprint(srv.Certificate())
	tr := edgeTransport(srv, Link{Server: b.Server, FP: b.FP}, id)
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(negotiation(t.Context(), b))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 || delivered.Load() != 1 || Compatibility(b.Server) {
		t.Fatal("expected a single direct device request")
	}
}
