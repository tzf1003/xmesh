package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

func serverKeyPair(t *testing.T, dir string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	cert, err := localCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return cert, leaf
}

func serverTestDevice(t *testing.T) *device.Identity {
	t.Helper()
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func tlsTestClient(t *testing.T, config *tls.Config) *http.Client {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: config}, Timeout: 5 * time.Second}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func TestLocalCertificateRestartPreservesPin(t *testing.T) {
	dir := t.TempDir()
	_, first := serverKeyPair(t, dir)
	_, reloaded := serverKeyPair(t, dir)
	_, independent := serverKeyPair(t, t.TempDir())
	if hostwire.Fingerprint(first) != hostwire.Fingerprint(reloaded) || hostwire.Fingerprint(first) == hostwire.Fingerprint(independent) {
		t.Fatal("expected a stable, state-directory-specific server key")
	}
	for _, name := range []string{"localhost", "127.0.0.1", "::1"} {
		if err := reloaded.VerifyHostname(name); err != nil {
			t.Error(err)
		}
	}
}

func TestSharedListenerSelectsDeviceMTLSBySNI(t *testing.T) {
	cert, leaf := serverKeyPair(t, t.TempDir())
	id := serverTestDevice(t)
	var handled atomic.Int32
	srv := httptest.NewUnstartedServer(nil)
	authority := srv.Listener.Addr().String()
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled.Add(1)
		if r.Host != authority || r.TLS.Version != tls.VersionTLS13 {
			t.Errorf("unexpected Host %q or TLS version %x", r.Host, r.TLS.Version)
		}
		switch r.URL.Path {
		case "/browser":
			if len(r.TLS.PeerCertificates) != 0 {
				t.Error("browser presented a device certificate")
			}
		case "/device":
			if r.TLS.ServerName != "device.xmesh.invalid" || r.ProtoMajor != 1 || r.ProtoMinor != 1 ||
				len(r.TLS.PeerCertificates) != 1 || !r.TLS.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) {
				t.Error("expected device SNI, HTTP/1.1 and the device leaf")
			}
		default:
			t.Errorf("unexpected request path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv.TLS = hosted.TLS(cert)
	srv.StartTLS()
	defer srv.Close()
	link := hostwire.Link{Server: srv.URL, FP: hostwire.Fingerprint(leaf)}
	// TLS 1.3 can report a missing client certificate on the first read.
	// Complete an HTTP exchange and verify whether the handler was reached.
	check := func(cfg *tls.Config, path string, wantSuccess bool) {
		t.Helper()
		before := handled.Load()
		res, err := tlsTestClient(t, cfg).Get(srv.URL + path)
		if res != nil {
			defer res.Body.Close()
		}
		if !wantSuccess {
			if err == nil || handled.Load() != before {
				t.Fatal("rejected TLS connection reached the HTTP handler")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusNoContent || handled.Load() != before+1 || !res.TLS.PeerCertificates[0].Equal(leaf) {
			t.Fatal("expected one authenticated HTTP exchange with the local server")
		}
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	for _, sni := range []string{"localhost", ""} {
		var prompts atomic.Int32
		browser := &tls.Config{RootCAs: pool, ServerName: sni, GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			prompts.Add(1)
			return id.TLSCertificate(), nil
		}}
		check(browser, "/browser", true)
		if prompts.Load() != 0 {
			t.Fatalf("browser SNI %q received a CertificateRequest", sni)
		}
	}
	// No ALPN marker is supplied by a WebSocket upgrade.
	deviceTLS := link.TLSConfig(id)
	deviceTLS.NextProtos = nil
	check(deviceTLS, "/device", true)
	var requested atomic.Int32
	missing := link.TLSConfig(nil)
	missing.ServerName = "device.xmesh.invalid"
	missing.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		requested.Add(1)
		return &tls.Certificate{}, nil
	}
	check(missing, "/device", false)
	if requested.Load() != 1 {
		t.Fatal("device SNI must request a client certificate")
	}
	wrong := link
	wrong.FP = hostwire.Fingerprint(id.TLSCertificate().Leaf)
	check(wrong.TLSConfig(id), "/device", false)
}

func TestDeviceEnrollmentAndRelayIdentity(t *testing.T) {
	for _, key := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	cert, leaf := serverKeyPair(t, dir)
	srv := httptest.NewUnstartedServer(nil)
	origin := "https://" + srv.Listener.Addr().String()
	platform, err := hosted.Open(t.Context(), hosted.Options{Dir: dir, Issuer: origin, Fingerprint: hostwire.Fingerprint(leaf)})
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	defer platform.Close()
	srv.Config.Handler, srv.TLS = platform, hosted.TLS(cert)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	browser := srv.Client()
	browser.Timeout = 5 * time.Second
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
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if client == browser {
			req.Header.Set("Origin", origin)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s status %d, want %d", path, resp.StatusCode, status)
		}
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	var account struct {
		TenantID string `json:"tenant_id"`
	}
	post(browser, "/v1/signup", map[string]string{"email": "owner@example.test", "password": rand.Text()}, 200, &account)
	var invite struct {
		URL string `json:"url"`
	}
	post(browser, "/v1/bootstrap", struct{}{}, 201, &invite)
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil || link.Server != origin || link.FP != hostwire.Fingerprint(leaf) {
		t.Fatal("issued link does not identify this listener")
	}
	id, other := serverTestDevice(t), serverTestDevice(t)
	proof, err := hostwire.NewRequest(link, id, "agent")
	if err != nil {
		t.Fatal(err)
	}
	// A valid signed document also needs the matching TLS private key.
	for _, client := range []*http.Client{browser, tlsTestClient(t, link.TLSConfig(other))} {
		var failure struct {
			Error string `json:"error"`
		}
		post(client, "/v1/bootstrap/redeem", proof, 403, &failure)
		if failure.Error != "invalid_proof" {
			t.Fatalf("expected invalid_proof, got %q", failure.Error)
		}
	}
	binding, err := hostwire.Redeem(t.Context(), link, id, "agent")
	if err != nil || binding.TenantID != account.TenantID || binding.DeviceID != id.ID {
		t.Fatalf("redeem with matching certificate: %v", err)
	}
	relay := "wss://" + srv.Listener.Addr().String() + "/v1/relay/" + binding.TenantID + devicelink.LinkPath
	checkRelay := func(clientID *device.Identity, allowed bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, relay, &websocket.DialOptions{
			HTTPClient: tlsTestClient(t, link.TLSConfig(clientID)), Subprotocols: []string{devicelink.Subprotocol},
		})
		if conn != nil {
			defer conn.CloseNow()
		}
		if !allowed {
			if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("expected HTTP 401 for an unbound device, got %v", err)
			}
			return
		}
		if err != nil || conn.Subprotocol() != devicelink.Subprotocol {
			t.Fatalf("device WebSocket upgrade: %v", err)
		}
		hello, err := json.Marshal(map[string]string{"type": "hello", "device_id": clientID.ID, "boot_id": rand.Text()})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(ctx, websocket.MessageBinary, hello); err != nil {
			t.Fatal(err)
		}
		_, raw, err := conn.Read(ctx)
		var peer struct {
			Type string `json:"type"`
			ID   string `json:"device_id"`
		}
		if err != nil || json.Unmarshal(raw, &peer) != nil || peer.Type != "hello" || peer.ID != binding.Peer.DeviceID {
			t.Fatalf("relay hello must identify the enrolled server peer: %v", err)
		}
	}
	checkRelay(other, false)
	checkRelay(id, true)
	post(browser, "/v1/revoke", map[string]string{"device_id": id.ID}, 200, nil)
	checkRelay(id, false)
}
