package hosted

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

func deviceTransportServer(t *testing.T, enabled bool) (*httptest.Server, hostwire.Link) {
	t.Helper()
	for _, key := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID"} {
		t.Setenv(key, "")
	}
	// The public HTTPS listener and the pinned device endpoint use distinct keys.
	cert := registryKey(t).TLSCertificate()
	srv := httptest.NewUnstartedServer(nil)
	link := hostwire.Link{Server: "https://" + srv.Listener.Addr().String(), FP: hostwire.Fingerprint(cert.Leaf)}
	p, err := Open(t.Context(), Options{Dir: t.TempDir(), Issuer: link.Server, Fingerprint: link.FP})
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	t.Cleanup(srv.Close)
	if enabled {
		p.EnableDeviceWebSocket(*cert)
	}
	srv.Config.Handler = p
	srv.StartTLS()
	srv.Client().Timeout = 5 * time.Second
	srv.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return srv, link
}

func checkTransportError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	defer resp.Body.Close()
	var got struct{ Error string }
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != status || got.Error != code {
		t.Fatalf("got HTTP %d %q (decode: %v), want %d %q", resp.StatusCode, got.Error, err, status, code)
	}
}

func TestDeviceTransportUpgrade(t *testing.T) {
	disabled, _ := deviceTransportServer(t, false)
	srv, _ := deviceTransportServer(t, true)
	valid := []string{hostwire.DeviceProtocol}
	for _, tc := range []struct {
		name          string
		server        *httptest.Server
		query, origin string
		protocols     []string
		status        int
		code          string
	}{
		{"disabled by default", disabled, "", "", valid, 404, "unknown_endpoint"},
		{"query", srv, "?extra=1", "", valid, 400, "invalid_device_transport"},
		{"same origin", srv, "", srv.URL, valid, 400, "invalid_device_transport"},
		{"cross origin", srv, "", "https://other.example.test", valid, 400, "invalid_device_transport"},
		{"missing protocol", srv, "", "", nil, 400, "invalid_device_transport"},
		{"wrong protocol", srv, "", "", []string{devicelink.Subprotocol}, 400, "invalid_device_transport"},
		{"multiple protocols", srv, "", "", []string{hostwire.DeviceProtocol, devicelink.Subprotocol}, 400, "invalid_device_transport"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &websocket.DialOptions{HTTPClient: tc.server.Client(), Subprotocols: tc.protocols}
			if tc.origin != "" {
				opts.HTTPHeader = http.Header{"Origin": {tc.origin}}
			}
			url := "wss://" + tc.server.Listener.Addr().String() + hostwire.DevicePath + tc.query
			ws, resp, err := websocket.Dial(t.Context(), url, opts)
			if ws != nil {
				ws.CloseNow()
				t.Fatal("unexpected device upgrade")
			}
			if err == nil || resp == nil {
				t.Fatalf("expected HTTP rejection, got %v", err)
			}
			checkTransportError(t, resp, tc.status, tc.code)
		})
	}
}

// Link.Transport uses direct TLS on loopback. Dial WSS explicitly to exercise
// the outer upgrade and the inner mTLS handshake on every request.
func deviceTransportClient(t *testing.T, srv *httptest.Server, cfg *tls.Config) *http.Client {
	t.Helper()
	url := "wss://" + srv.Listener.Addr().String() + hostwire.DevicePath
	tr := &http.Transport{DisableKeepAlives: true, DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: srv.Client(), Subprotocols: []string{hostwire.DeviceProtocol}})
		if err != nil {
			return nil, err
		}
		if ws.Subprotocol() != hostwire.DeviceProtocol {
			ws.CloseNow()
			return nil, fmt.Errorf("unexpected device protocol %q", ws.Subprotocol())
		}
		return tls.Client(websocket.NetConn(t.Context(), ws, websocket.MessageBinary), cfg), nil
	}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: srv.Client().CheckRedirect}
}

func TestDeviceTransportRequiresClientCertificate(t *testing.T) {
	srv, link := deviceTransportServer(t, true)
	cfg := link.TLSConfig(nil)
	cfg.ServerName = hostwire.DeviceSNI
	var requested atomic.Bool
	cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		requested.Store(true)
		return &tls.Certificate{}, nil
	}
	// TLS 1.3 can deliver the certificate alert on the first HTTP read.
	resp, err := deviceTransportClient(t, srv, cfg).Get(srv.URL + "/v1/relay/" + registryA + devicelink.LinkPath)
	if resp != nil {
		resp.Body.Close()
		t.Fatalf("expected TLS rejection, got HTTP %d", resp.StatusCode)
	}
	if !requested.Load() || err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a client certificate request and TLS rejection, got %v", err)
	}
}

func TestDeviceTransportInnerRoutes(t *testing.T) {
	srv, link := deviceTransportServer(t, true)
	id := registryKey(t)
	deviceTLS := link.TLSConfig(id)
	wrongSNI := deviceTLS.Clone()
	wrongSNI.ServerName = "mesh.example.test"
	chain := *id.TLSCertificate()
	chain.Certificate = [][]byte{chain.Leaf.Raw, registryKey(t).TLSCertificate().Leaf.Raw}
	chainTLS := deviceTLS.Clone()
	chainTLS.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &chain, nil }
	const redeem = "/v1/bootstrap/redeem"
	const relay = "/v1/relay/" + registryA + devicelink.LinkPath
	for _, tc := range []struct {
		name, method, path string
		cfg                *tls.Config
		status             int
		code               string
	}{
		{"health", "GET", "/healthz", deviceTLS, 403, "invalid_device_route"},
		{"console", "GET", "/v1/overview", deviceTLS, 403, "invalid_device_route"},
		{"tenant MCP", "POST", "/t/" + registryA + "/mcp", deviceTLS, 403, "invalid_device_route"},
		{"nested transport", "GET", hostwire.DevicePath, deviceTLS, 403, "invalid_device_route"},
		{"redeem method", "GET", redeem, deviceTLS, 403, "invalid_device_route"},
		{"relay method", "POST", relay, deviceTLS, 403, "invalid_device_route"},
		{"wrong SNI", "GET", relay, wrongSNI, 403, "invalid_device_route"},
		{"multiple client certificates", "GET", relay, chainTLS, 403, "invalid_device_route"},
		{"redeem requires proof", "POST", redeem, deviceTLS, 403, "invalid_proof"},
		{"relay requires tenant", "GET", relay, deviceTLS, 401, "device_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := deviceTransportClient(t, srv, tc.cfg).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			checkTransportError(t, resp, tc.status, tc.code)
		})
	}
}

func TestDeviceTransportEnrollmentAndRelay(t *testing.T) {
	srv, endpoint := deviceTransportServer(t, true)
	browser := *srv.Client()
	var err error
	browser.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	post := func(client *http.Client, path string, body any, status int, out any) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if client == &browser {
			req.Header.Set("Origin", srv.URL)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s got HTTP %d, want %d", path, resp.StatusCode, status)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	var account struct {
		TenantID string `json:"tenant_id"`
	}
	post(&browser, "/v1/signup", map[string]string{"email": "owner@example.test", "password": rand.Text()}, 200, &account)
	var invite struct{ URL string }
	post(&browser, "/v1/bootstrap", struct{}{}, 201, &invite)
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil || link.Server != endpoint.Server || link.FP != endpoint.FP {
		t.Fatal("expected a binding link for the pinned device endpoint")
	}
	id := registryKey(t)
	proof, err := hostwire.NewRequest(link, id, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	other := deviceTransportClient(t, srv, link.TLSConfig(registryKey(t)))
	var rejected struct{ Error string }
	post(other, "/v1/bootstrap/redeem", proof, 403, &rejected)
	if rejected.Error != "invalid_proof" {
		t.Fatalf("proof with a different device certificate returned %q", rejected.Error)
	}
	client := deviceTransportClient(t, srv, link.TLSConfig(id))
	var binding hostwire.Binding
	post(client, "/v1/bootstrap/redeem", proof, 200, &binding)
	if binding.Server != link.Server || binding.FP != link.FP || binding.TenantID != account.TenantID || binding.DeviceID != id.ID || binding.Peer.Validate() != nil {
		t.Fatal("binding identity mismatch")
	}

	// Exchange a frame after the inner HTTP server has hijacked the connection.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	relay := "wss://" + srv.Listener.Addr().String() + "/v1/relay/" + binding.TenantID + devicelink.LinkPath
	conn, _, err := websocket.Dial(ctx, relay, &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{devicelink.Subprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if conn.Subprotocol() != devicelink.Subprotocol {
		t.Fatalf("unexpected relay protocol %q", conn.Subprotocol())
	}
	hello, err := json.Marshal(map[string]string{"type": "hello", "device_id": id.ID, "boot_id": rand.Text()})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, hello); err != nil {
		t.Fatal(err)
	}
	kind, raw, err := conn.Read(ctx)
	var peer struct {
		Type string
		ID   string `json:"device_id"`
	}
	if err != nil || kind != websocket.MessageBinary || json.Unmarshal(raw, &peer) != nil || peer.Type != "hello" || peer.ID != binding.Peer.DeviceID {
		t.Fatalf("expected a binary hello from the bound peer, read error %v", err)
	}
}
