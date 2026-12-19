package hostwire

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
)

const (
	DevicePath     = "/v1/device-transport"
	DeviceProtocol = "xmesh-mtls-v1"
)

var errNoUpgrade = errors.New("device transport unavailable")

type DeviceTransport struct {
	direct, wrapped *http.Transport
}

// Transport supports both an HTTPS reverse proxy and the original TLS listener.
// The upgrade carries no enrollment data. Only send a device request once, after
// authenticating the inner connection against the operator-confirmed SPKI.
func (l Link) Transport(id *device.Identity) *DeviceTransport {
	direct := &http.Transport{TLSClientConfig: l.TLSConfig(id), Proxy: http.ProxyFromEnvironment,
		DisableKeepAlives: true, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: 10 * time.Second}
	t := &DeviceTransport{direct: direct}
	u, err := url.Parse(l.Server)
	if err != nil || !ValidOrigin(l.Server) || net.ParseIP(u.Hostname()) != nil || u.Hostname() == "localhost" {
		return t
	}
	outer := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}},
		DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.wrapped = l.through(outer, id)
	return t
}

func (l Link) through(outer *http.Client, id *device.Identity) *http.Transport {
	return &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 10 * time.Second,
		DialTLSContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			ws, _, err := websocket.Dial(ctx, "wss://"+strings.TrimPrefix(l.Server, "https://")+DevicePath,
				&websocket.DialOptions{HTTPClient: outer, Subprotocols: []string{DeviceProtocol}})
			if err != nil {
				return nil, errNoUpgrade
			}
			if ws.Subprotocol() != DeviceProtocol {
				ws.CloseNow()
				return nil, errNoUpgrade
			}
			// The upgraded connection outlives the HTTP dial context.
			stream := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
			ws.SetReadLimit(64 << 10)
			secure := tls.Client(stream, l.TLSConfig(id))
			if err = secure.HandshakeContext(ctx); err != nil {
				ws.CloseNow()
				return nil, err
			}
			return secure, nil
		}}
}

func (t *DeviceTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.wrapped != nil {
		// A failed RoundTrip closes its body, even if no bytes went on the wire.
		// Use a separate reader for the prospective WebSocket connection.
		trial := r.Clone(r.Context())
		if r.Body != nil && r.Body != http.NoBody {
			if r.GetBody == nil {
				return t.direct.RoundTrip(r)
			}
			var err error
			trial.Body, err = r.GetBody()
			if err != nil {
				r.Body.Close()
				return nil, err
			}
		}
		resp, err := t.wrapped.RoundTrip(trial)
		if !errors.Is(err, errNoUpgrade) {
			if r.Body != nil {
				r.Body.Close()
			}
			return resp, err
		}
	}
	return t.direct.RoundTrip(r)
}

func (t *DeviceTransport) CloseIdleConnections() {
	t.direct.CloseIdleConnections()
	if t.wrapped != nil {
		t.wrapped.CloseIdleConnections()
	}
}
