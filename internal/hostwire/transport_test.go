package hostwire

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

func TestDeviceUpgradeCarriesOnlyPinnedMTLS(t *testing.T) {
	id, edge := bindingIdentity(t), bindingIdentity(t)
	var attempts, inner atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != DevicePath || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.URL.RawQuery != "" || len(r.TLS.PeerCertificates) != 0 {
			t.Error("outer transport received device metadata")
			return
		}
		attempts.Add(1)
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{DeviceProtocol}})
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		raw := websocket.NetConn(r.Context(), ws, websocket.MessageBinary)
		secure := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{*edge.TLSCertificate()}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})
		if err := secure.HandshakeContext(r.Context()); err != nil {
			return
		}
		peer := secure.ConnectionState()
		if peer.ServerName != DeviceSNI || len(peer.PeerCertificates) != 1 || !peer.PeerCertificates[0].Equal(id.TLSCertificate().Leaf) {
			t.Error("inner mTLS missing")
			return
		}
		req, err := http.ReadRequest(bufio.NewReader(secure))
		if err != nil {
			t.Error(err)
			return
		}
		rawBody, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil || string(rawBody) != "message" {
			t.Error("unexpected inner body")
		}
		inner.Add(1)
		io.WriteString(secure, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
	}))
	defer srv.Close()
	for _, ok := range []bool{true, false} {
		l := Link{Server: srv.URL, FP: Fingerprint(edge.TLSCertificate().Leaf)}
		if !ok {
			l.FP = strings.Repeat("0", 64)
		}
		tr := &DeviceTransport{direct: l.Transport(id).direct, wrapped: l.through(srv.Client(), id)}
		req, _ := http.NewRequestWithContext(t.Context(), "POST", srv.URL+"/v1/bootstrap/redeem", strings.NewReader("message"))
		req.Header.Set("Authorization", "private")
		res, err := tr.RoundTrip(req)
		if res != nil {
			res.Body.Close()
		}
		tr.CloseIdleConnections()
		if ok && (err != nil || res.StatusCode != 204) || !ok && err == nil {
			t.Fatalf("valid pin %t: %v", ok, err)
		}
	}
	if inner.Load() != 1 || attempts.Load() != 2 {
		t.Errorf("unexpected outer %d inner %d", attempts.Load(), inner.Load())
	}
}

func TestDeviceUpgradeUnavailableKeepsOriginalRequest(t *testing.T) {
	id := bindingIdentity(t)
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == DevicePath {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "hello" || len(r.TLS.PeerCertificates) != 1 {
			t.Error("lost direct request")
		}
		calls.Add(1)
		w.WriteHeader(204)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	defer srv.Close()
	l := Link{Server: srv.URL, FP: Fingerprint(srv.Certificate())}
	tr := l.Transport(id)
	tr.wrapped = l.through(srv.Client(), id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/v1/bootstrap/redeem", strings.NewReader("hello"))
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if calls.Load() != 1 || res.StatusCode != 204 {
		t.Fatal("direct delivery count")
	}
}

func TestDeviceHandshakeRetryStopsBeforeRedemption(t *testing.T) {
	for _, tc := range []struct {
		name            string
		drop            string
		attempts, posts int32
		success         bool
	}{
		{"edge temporarily unavailable", "upgrade", 2, 1, true},
		{"upgrade closed before inner TLS", "handshake", 2, 1, true},
		{"upgrade unavailable twice", "both", 2, 0, false},
		{"response lost after POST", "response", 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, edge := bindingIdentity(t), bindingIdentity(t)
			var attempts, posts atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != DevicePath || r.Method != http.MethodGet {
					t.Error("unexpected direct request")
					w.WriteHeader(400)
					return
				}
				n := attempts.Add(1)
				if tc.drop == "both" || (tc.drop == "upgrade" && n == 1) {
					w.WriteHeader(502)
					return
				}
				ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{DeviceProtocol}})
				if err != nil {
					t.Error(err)
					return
				}
				defer ws.CloseNow()
				if tc.drop == "handshake" && n == 1 {
					return
				}
				raw := websocket.NetConn(r.Context(), ws, websocket.MessageBinary)
				secure := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{*edge.TLSCertificate()}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})
				req, err := http.ReadRequest(bufio.NewReader(secure))
				if err != nil {
					t.Error(err)
					return
				}
				data, err := io.ReadAll(req.Body)
				req.Body.Close()
				if err != nil || req.Method != "POST" || string(data) != "once" {
					t.Error("bad retry body")
					return
				}
				posts.Add(1)
				if tc.drop != "response" {
					io.WriteString(secure, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
				}
			}))
			defer srv.Close()
			link := Link{Server: srv.URL, FP: Fingerprint(edge.TLSCertificate().Leaf)}
			tr := link.Transport(id)
			tr.wrapped = link.through(srv.Client(), id)
			defer tr.CloseIdleConnections()
			req, _ := http.NewRequestWithContext(t.Context(), "POST", srv.URL+"/v1/bootstrap/redeem", strings.NewReader("once"))
			res, err := tr.RoundTrip(req)
			if res != nil {
				res.Body.Close()
			}
			if (err == nil) != tc.success || (err == nil && res.StatusCode != 204) || attempts.Load() != tc.attempts || posts.Load() != tc.posts {
				t.Fatalf("attempts %d, posts %d, error %v", attempts.Load(), posts.Load(), err)
			}
		})
	}
}
