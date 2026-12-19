package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tzf1003/xmesh/internal/hostwire"
)

type connectTransport func(*http.Request) (*http.Response, error)

func (f connectTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testConnectChallenge() connectChallenge {
	var key [32]byte
	rand.Read(key[:])
	return connectChallenge{Code: "ABCD234567", DeviceCode: base64.RawURLEncoding.EncodeToString(key[:]), ExpiresAt: time.Now().UTC().Add(time.Minute), Interval: 2}
}

func TestConnectTLSAndRedirects(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/connect/start" {
			t.Error("followed a redirect")
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if _, _, err := pairConnect(t.Context(), server.URL, io.Discard, nil); err == nil || hits.Load() != 0 {
		t.Fatal("accepted a certificate outside system trust")
	}
	if _, _, err := pairConnect(t.Context(), server.URL, io.Discard, server.Client().Transport); err == nil || !strings.Contains(err.Error(), "307") || hits.Load() != 1 {
		t.Fatal("redirect policy", err)
	}
}

func TestConnectProtocol(t *testing.T) {
	const server = "https://mesh.example.test"
	link := hostwire.Link{Server: server, Token: hostwire.NewToken(), FP: strings.Repeat("a", 64)}
	wrong := link
	wrong.Server += ":8443"
	for _, name := range []string{"code", "poll key", "expiry", "interval", "duplicate", "oversize", "pending", "gone", "other origin", "email", "reflected key", "invalid link", "network", "cancel", "deadline", "ok"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				challenge := testConnectChallenge()
				calls := 0
				transport := connectTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					w := httptest.NewRecorder()
					if calls == 1 {
						switch name {
						case "code":
							challenge.Code = "abCD-23456"
						case "poll key":
							challenge.DeviceCode += "="
						case "expiry":
							challenge.ExpiresAt = start
						case "deadline":
							challenge.ExpiresAt = start.Add(time.Second)
						case "interval":
							challenge.Interval = -1
						case "cancel":
							cancel()
						}
						w.WriteHeader(201)
						raw, _ := json.Marshal(challenge)
						if name == "duplicate" {
							raw = append([]byte(fmt.Sprintf(`{"code":%q,`, challenge.Code)), raw[1:]...)
						}
						if name == "oversize" {
							raw = append(raw, bytes.Repeat([]byte(" "), 1<<15)...)
						}
						_, _ = w.Write(raw)
						return w.Result(), nil
					}
					if time.Since(start) != time.Duration(calls-1)*2*time.Second || !strings.Contains(out.String(), challenge.Code) {
						t.Fatal("poll started before showing the code or outside the server interval")
					}
					if calls == 2 && name == "ok" {
						w.WriteHeader(202)
						fmt.Fprint(w, `{"pending":true}`)
						return w.Result(), nil
					}
					approval := map[string]string{"url": link.URL(), "email": "alice@example.test"}
					switch name {
					case "gone":
						http.Error(w, challenge.DeviceCode, 410)
						return w.Result(), nil
					case "network":
						return nil, errors.New(challenge.DeviceCode)
					case "pending":
						w.WriteHeader(202)
						fmt.Fprint(w, `{"pending":false}`)
						return w.Result(), nil
					case "other origin":
						approval["url"] = wrong.URL()
					case "email":
						approval["email"] = "a\x1b[31m@example.test"
					case "reflected key":
						approval["email"] = challenge.DeviceCode + "@example.test"
					case "invalid link":
						approval["url"] = link.URL() + "&extra=1"
					}
					_ = json.NewEncoder(w).Encode(approval)
					return w.Result(), nil
				})
				got, email, err := pairConnect(ctx, server, &out, transport)
				if name == "ok" {
					if err != nil || got != link || email != "alice@example.test" || calls != 3 {
						t.Fatal("pairing failed", err)
					}
				} else if err == nil || got.Token != "" || email != "" {
					t.Fatal("invalid approval accepted")
				}
				if (name == "gone" || name == "deadline" || name == "expiry") && !errors.Is(err, errConnectExpired) {
					t.Fatal("unexpected expiry handling")
				}
				visible := fmt.Sprint(err) + out.String()
				if strings.Contains(visible, challenge.DeviceCode) || strings.Contains(visible, link.Token) {
					t.Fatal("sensitive response data echoed")
				}
			})
		})
	}
}

func TestConnectCancelBeforeBind(t *testing.T) {
	_, root := connectHome(t)
	challenge := testConnectChallenge()
	link := hostwire.Link{Token: hostwire.NewToken(), FP: strings.Repeat("a", 64)}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/connect/start":
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(challenge)
		case "/v1/connect/poll":
			local := link
			local.Server = "https://" + r.Host
			_ = json.NewEncoder(w).Encode(map[string]string{"url": local.URL(), "email": "alice@example.test"})
		default:
			t.Error("request after cancellation")
		}
	}))
	defer server.Close()
	var out bytes.Buffer
	err := connectCommand(t.Context(), []string{"--server", server.URL}, strings.NewReader("n\n"), &out, server.Client().Transport)
	if err == nil || !strings.Contains(err.Error(), "已取消") || !strings.Contains(out.String(), "授权邮箱: alice@example.test") || !strings.Contains(out.String(), link.FP) || strings.Contains(out.String(), challenge.DeviceCode) || strings.Contains(out.String(), link.Token) {
		t.Fatal("bad local cancellation or unsafe preview")
	}
	if err := filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != "connect.lock" {
			t.Fatal("unexpected state before consent", d.Name())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
