package saaspoll

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func endpoint(t *testing.T, h2 bool, serve func(net.Conn, string)) (*httptest.Server, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	inner := Handler(ctx, serve)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.ProtoMajor == 2) != h2 || r.Method != "POST" || r.RequestURI != Path || r.TLS == nil || len(r.TLS.PeerCertificates) > 0 || r.Header.Get("Upgrade") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected outer HTTPS request")
		}
		if (r.Header.Get(opHeader) == "open") != (r.Header.Get("Authorization") == "") {
			t.Error("unexpected credential scope")
		}
		inner.ServeHTTP(w, r)
	}))
	s.EnableHTTP2 = h2
	s.StartTLS()
	t.Cleanup(func() { cancel(); s.Close() })
	return s, cancel
}

func dialTest(t *testing.T, s *httptest.Server, client *http.Client) net.Conn {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	conn, err := Dial(ctx, client, s.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestDeviceTLS(t *testing.T) {
	for _, name := range []string{"HTTP1", "HTTP2", "MissingDevice"} {
		t.Run(name, func(t *testing.T) {
			id, err := device.NewIdentity()
			if err != nil {
				t.Fatal(err)
			}
			peer, err := device.NewIdentity()
			if err != nil {
				t.Fatal(err)
			}
			roots := x509.NewCertPool()
			roots.AddCert(id.TLSCertificate().Leaf)
			const sni = "device.xmesh.invalid"
			payload := make([]byte, 4*blockSize+13)
			rand.Read(payload)
			served := make(chan bool, 1)
			s, _ := endpoint(t, name == "HTTP2", func(wire net.Conn, remote string) {
				host, _, err := net.SplitHostPort(remote)
				if err != nil || !net.ParseIP(host).IsLoopback() {
					t.Error("initial remote address missing")
				}
				inner := tls.Server(wire, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*peer.TLSCertificate()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots})
				if err := inner.Handshake(); err != nil {
					served <- false
					return
				}
				if inner.ConnectionState().ServerName != sni {
					t.Error("wrong device SNI")
				}
				buf := make([]byte, len(payload))
				if _, err := io.ReadFull(inner, buf); err != nil || !bytes.Equal(buf, payload) {
					t.Error("corrupt upload")
					served <- false
					return
				}
				_, err = inner.Write(buf)
				served <- err == nil
				inner.Close()
			})
			conn := dialTest(t, s, s.Client())
			cfg := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: sni, InsecureSkipVerify: true, VerifyConnection: func(state tls.ConnectionState) error {
				if len(state.PeerCertificates) != 1 || !state.PeerCertificates[0].Equal(peer.TLSCertificate().Leaf) {
					return errors.New("device peer mismatch")
				}
				return nil
			}}
			if name != "MissingDevice" {
				cfg.Certificates = []tls.Certificate{*id.TLSCertificate()}
			}
			inner := tls.Client(conn, cfg)
			defer inner.Close()
			if name == "MissingDevice" {
				_, err := inner.Read(make([]byte, 1))
				if err == nil || errors.Is(err, os.ErrDeadlineExceeded) || <-served {
					t.Fatal("inner listener must require the enrolled certificate")
				}
				return
			}
			if _, err := inner.Write(payload); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(inner)
			if err != nil || !bytes.Equal(got, payload) || !<-served {
				t.Fatalf("download %d bytes: %v", len(got), err)
			}
		})
	}
}

func TestLostReceipts(t *testing.T) {
	var total atomic.Int64
	s, _ := endpoint(t, true, func(c net.Conn, _ string) {
		buf := make([]byte, blockSize)
		for {
			n, err := c.Read(buf)
			if err != nil {
				return
			}
			total.Add(int64(n))
			if _, err := c.Write(buf[:n]); err != nil {
				return
			}
		}
	})
	var pushes, pulls, opens atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := s.Client().Transport.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		switch r.Header.Get(opHeader) {
		case "open":
			opens.Add(1)
		case "push":
			if r.Header.Get(seqHeader) == "1" && pushes.Add(1) == 1 {
				resp.Body.Close()
				return nil, io.ErrUnexpectedEOF
			}
		case "pull":
			if r.Header.Get(ackHeader) == "0" && pulls.Add(1) == 1 {
				resp.Body.Close()
				return nil, io.ErrUnexpectedEOF
			}
		}
		return resp, nil
	})}
	conn := dialTest(t, s, client)
	for _, payload := range []string{"first", "next"} {
		if _, err := io.WriteString(conn, payload); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != payload {
			t.Fatalf("incorrect stream after lost receipt: %v", err)
		}
	}
	if opens.Load() != 1 || pushes.Load() != 2 || pulls.Load() != 2 || total.Load() != 9 {
		t.Fatal("duplicate delivery or new stream on retransmission")
	}
}

func TestStreamLifetime(t *testing.T) {
	for _, name := range []string{"client", "server"} {
		t.Run(name, func(t *testing.T) {
			exited := make(chan struct{})
			s, cancel := endpoint(t, false, func(c net.Conn, _ string) { defer close(exited); io.Copy(c, c) })
			conn := dialTest(t, s, s.Client())
			conn.SetReadDeadline(time.Now().Add(-time.Second))
			if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal("missing deadline")
			}
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := conn.Write([]byte{7}); err != nil {
				t.Fatal(err)
			}
			var data [1]byte
			if _, err := io.ReadFull(conn, data[:]); err != nil || data[0] != 7 {
				t.Fatalf("deadline reset or dial context cancellation: %v", err)
			}
			if name == "server" {
				cancel()
			} else {
				conn.Close()
				conn.Close()
			}
			if _, err := conn.Read(data[:]); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal("stream stayed open")
			}
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				t.Fatal("device listener stayed open")
			}
		})
	}
}

// Opt in to wall-clock coverage in addition to the deterministic timer tests.
func TestLiveLongPoll(t *testing.T) {
	if os.Getenv("XMESH_POLL_LIVE_WAIT") != "1" {
		t.Skip("set XMESH_POLL_LIVE_WAIT=1 for real-time HTTPS heartbeat checks")
	}
	for _, name := range []string{"HTTP1", "HTTP2"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := endpoint(t, name == "HTTP2", func(c net.Conn, _ string) { io.Copy(c, c) })
			heartbeat := make(chan time.Duration, 1)
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				start := time.Now()
				resp, err := s.Client().Transport.RoundTrip(r)
				if err == nil && r.Header.Get(opHeader) == "pull" && resp.StatusCode == 204 {
					heartbeat <- time.Since(start)
				}
				return resp, err
			})}
			c := dialTest(t, s, client)
			c.SetDeadline(time.Now().Add(30 * time.Second))
			for _, b := range []byte{1, 2} {
				if _, err := c.Write([]byte{b}); err != nil {
					t.Fatal(err)
				}
				var result [1]byte
				if _, err := io.ReadFull(c, result[:]); err != nil || result[0] != b {
					t.Fatal("round trip failed", err)
				}
				if b == 1 {
					select {
					case elapsed := <-heartbeat:
						if elapsed < pollWait || elapsed > pollWait+4*time.Second {
							t.Fatalf("heartbeat after %v", elapsed)
						}
						t.Logf("HTTPS heartbeat after %v", elapsed)
					case <-time.After(pollWait + 5*time.Second):
						t.Fatal("missed heartbeat")
					}
				}
			}
		})
	}
}
