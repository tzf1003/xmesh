package saaspoll

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOriginAndOpen(t *testing.T) {
	var count atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		count.Add(1)
		return nil, errors.New("internal details")
	})}
	for _, origin := range []string{"", "http://localhost", "https://", "https://user@host", "https://[::1]:0", "https://host:65536", "https://host:00443", "https://host?", "https://host/path", "https://host#", "https://host:443:443", "https://host%2fother", "https://[test]", "https://a..b"} {
		if _, err := Dial(t.Context(), client, origin); err == nil {
			t.Fatal("accepted malformed origin")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Dial(ctx, client, "https://example.com"); !errors.Is(err, context.Canceled) || count.Load() != 0 {
		t.Fatal("attempted an invalid or cancelled open")
	}
	if _, err := Dial(t.Context(), client, "https://[::1]:9443"); err != errTransport || count.Load() != 1 {
		t.Fatal("transport error exposed or open retried")
	}
}

func TestRejectedResponses(t *testing.T) {
	for _, fault := range []string{"redirect", "receipt", "sequence", "oversize", "heartbeat"} {
		t.Run(fault, func(t *testing.T) {
			var attempts atomic.Int32
			var followed atomic.Bool
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != Path {
					followed.Store(true)
					w.WriteHeader(403)
					return
				}
				w.Header().Set("Content-Type", mediaType)
				switch r.Header.Get(opHeader) {
				case "open":
					w.WriteHeader(201)
					w.Write(make([]byte, keySize))
				case "pull":
					if fault == "receipt" {
						<-r.Context().Done()
						return
					}
					attempts.Add(1)
					w.Header().Set(seqHeader, "1")
					switch fault {
					case "redirect":
						http.Redirect(w, r, "/elsewhere", 307)
					case "sequence":
						w.Header().Set(seqHeader, "2")
						w.Write([]byte{1})
					case "oversize":
						w.Write(make([]byte, blockSize+1))
					case "heartbeat":
						w.Header().Set(seqHeader, "0")
						w.WriteHeader(204)
					}
				case "push":
					attempts.Add(1)
					w.Header().Set(ackHeader, "2")
					w.WriteHeader(204)
				case "close":
					w.WriteHeader(204)
				}
			}))
			defer s.Close()
			conn, err := Dial(t.Context(), s.Client(), s.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if fault == "receipt" {
				conn.Write([]byte{1})
			}
			if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) || attempts.Load() != 1 || followed.Load() {
				t.Fatal("protocol failure allowed data or a retry")
			}
		})
	}
}

// ProxyFromEnvironment caches the process environment. Isolate the fixture so
// other tests never inherit its proxy. The sole destination is a local server.
func TestEnvironmentProxy(t *testing.T) {
	if os.Getenv("XMESH_POLL_PROXY_FIXTURE") != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestEnvironmentProxy$", "-test.timeout=12s")
		cmd.Env = []string{"XMESH_POLL_PROXY_FIXTURE=1", "GORACE=atexit_sleep_ms=0"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("proxy fixture failed: %v\n%s", err, out)
		}
		return
	}
	s, _ := endpoint(t, false, func(c net.Conn, _ string) { io.Copy(c, c) })
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "example.com:443" || r.Header.Get("Authorization") != "" || r.Header.Get(opHeader) != "" {
			t.Error("unexpected proxy envelope")
			w.WriteHeader(403)
			return
		}
		up, err := net.DialTimeout("tcp", s.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Error(err)
			return
		}
		defer up.Close()
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		connects.Add(1)
		io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(up, conn); up.Close() }()
		io.Copy(conn, up)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	tr := s.Client().Transport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	tr.Proxy = http.ProxyFromEnvironment
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != strings.TrimPrefix(proxy.URL, "http://") {
			return nil, errors.New("expected local proxy")
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	c, err := Dial(t.Context(), &http.Client{Transport: tr}, "https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := c.Write([]byte{12}); err != nil {
		t.Fatal(err)
	}
	var reply [1]byte
	if _, err := io.ReadFull(c, reply[:]); err != nil || reply[0] != 12 || connects.Load() < 1 {
		t.Fatalf("HTTPS proxy round trip: %v", err)
	}
}
