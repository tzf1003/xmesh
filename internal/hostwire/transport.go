package hostwire

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/saaspoll"
)

const (
	DevicePath     = "/v1/device-transport"
	DeviceProtocol = "xmesh-mtls-v1"
)

var (
	errNoUpgrade = errors.New("device transport unavailable")
	errHandshake = errors.New("device transport interrupted before request")
)

type DeviceTransport struct {
	direct, wrapped, https *http.Transport
	pollClient             *http.Client
	autoPoll               bool
	server, fp             string
	id                     *device.Identity
}

// Transport supports both an HTTPS reverse proxy and the original TLS listener.
// The upgrade carries no enrollment data. Only send a device request once, after
// authenticating the inner connection against the operator-confirmed SPKI.
func (l Link) Transport(id *device.Identity) *DeviceTransport {
	direct := &http.Transport{TLSClientConfig: l.TLSConfig(id), Proxy: http.ProxyFromEnvironment,
		DisableKeepAlives: true, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: 10 * time.Second}
	t := &DeviceTransport{direct: direct, server: l.Server, fp: l.FP, id: id}
	if !ValidOrigin(l.Server) {
		return t
	}
	u, _ := url.Parse(l.Server)
	local := net.ParseIP(u.Hostname()) != nil || strings.EqualFold(u.Hostname(), "localhost")
	pollTLS := &tls.Config{MinVersion: tls.VersionTLS13}
	if local {
		// Local installations can use their enrolled self-signed certificate.
		// Only the inner TLS connection carries the device certificate.
		pollTLS = l.TLSConfig(nil)
	} else {
		t.wrapped = l.through(deviceClient(), id)
		t.autoPoll = true
	}
	t.pollClient = &http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSClientConfig: pollTLS, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 8 * time.Second, IdleConnTimeout: 30 * time.Second,
	}}
	t.https = l.deviceTLS(id, func(ctx context.Context) (net.Conn, error) {
		return dialHTTPS(ctx, t.pollClient, l.Server)
	})
	return t
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func deviceClient() *http.Client {
	return &http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true, TLSHandshakeTimeout: 8 * time.Second,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}},
	}}
}

// Observe only the outer open result. A 404 during use of an established
// stream must never cause another device request.
type pollOpen struct {
	http.RoundTripper
	missing atomic.Bool
}

func (o *pollOpen) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := o.RoundTripper.RoundTrip(r)
	if err == nil && resp.StatusCode == http.StatusNotFound && r.Header.Get("X-Xmesh-Poll") == "open" {
		o.missing.Store(true)
	}
	return resp, err
}

func dialHTTPS(ctx context.Context, client *http.Client, origin string) (net.Conn, error) {
	probe := &pollOpen{RoundTripper: client.Transport}
	c := *client
	c.Transport = probe
	conn, err := saaspoll.Dial(ctx, &c, origin)
	if err != nil && probe.missing.Load() {
		return nil, errNoUpgrade
	}
	return conn, err
}

func dialDeviceWS(ctx context.Context, outer *http.Client, authority string) (net.Conn, error) {
	ws, resp, err := websocket.Dial(ctx, "wss://"+authority+DevicePath,
		&websocket.DialOptions{HTTPClient: outer, Subprotocols: []string{DeviceProtocol}})
	if err != nil {
		// Only the default route uses this distinction to select direct TLS.
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) || (resp != nil && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout) {
			return nil, errNoUpgrade
		}
		return nil, errors.Join(errHandshake, err)
	}
	if ws.Subprotocol() != DeviceProtocol {
		ws.CloseNow()
		return nil, errNoUpgrade
	}
	return deviceStream(ws), nil
}

type wsStream struct {
	net.Conn
	ws *websocket.Conn
}

func (s *wsStream) Close() error { return s.ws.CloseNow() }

func deviceStream(ws *websocket.Conn) net.Conn {
	// The upgraded connection outlives the HTTP dial context.
	stream := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	ws.SetReadLimit(64 << 10)
	return &wsStream{stream, ws}
}

func (l Link) through(outer *http.Client, id *device.Identity) *http.Transport {
	return l.deviceTLS(id, func(ctx context.Context) (net.Conn, error) {
		ctx, stop := context.WithTimeout(ctx, 4*time.Second)
		defer stop()
		return dialDeviceWS(ctx, outer, strings.TrimPrefix(l.Server, "https://"))
	})
}

func (l Link) deviceTLS(id *device.Identity, dial func(context.Context) (net.Conn, error)) *http.Transport {
	return &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 10 * time.Second,
		DialTLSContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			stream, err := dial(ctx)
			if err != nil {
				return nil, err
			}
			cfg := l.TLSConfig(id)
			requested := false
			if id != nil {
				cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
					requested = true
					return id.TLSCertificate(), nil
				}
			}
			secure := tls.Client(stream, cfg)
			if err = secure.HandshakeContext(ctx); err != nil {
				stream.Close()
				if errors.Is(err, ErrCertificate) || errors.Is(err, ErrLink) {
					return nil, err
				}
				return nil, errors.Join(errHandshake, err)
			}
			if id == nil || !requested {
				stream.Close()
				return nil, device.ErrUntrusted
			}
			return secure, nil
		}}
}

func (t *DeviceTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.server != "" && (r.URL.Scheme != "https" || "https://"+r.URL.Host != t.server || r.Host != "" && r.Host != r.URL.Host || r.URL.User != nil || r.URL.Opaque != "") {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, errRoute
	}
	if route, ok := r.Context().Value(routeKey{}).(*activeRoute); ok {
		if err := route.check(t, r); err != nil {
			if r.Body != nil {
				r.Body.Close()
			}
			return nil, err
		}
		resp, err := t.defaultRoundTrip(r)
		if err == nil && resp.StatusCode == http.StatusSwitchingProtocols {
			// WebSockets live beyond the dial context, but never beyond the binding.
			if body, ok := resp.Body.(io.ReadWriteCloser); ok {
				resp.Body = &routeBody{body, context.AfterFunc(route.ctx, func() { body.Close() })}
			}
		}
		return resp, err
	}
	return t.defaultRoundTrip(r)
}

type routeBody struct {
	io.ReadWriteCloser
	stop func() bool
}

func (b *routeBody) Close() error {
	b.stop()
	return b.ReadWriteCloser.Close()
}

func (t *DeviceTransport) defaultRoundTrip(r *http.Request) (*http.Response, error) {
	forced, _ := r.Context().Value(httpsKey{}).(bool)
	if !forced && t.wrapped == nil {
		resp, err := t.direct.RoundTrip(r)
		if err == nil {
			recordPath(t.server, false)
		}
		return resp, err
	}
	// Each attempt gets a new HTTP transport connection. Only errors created
	// in DialTLSContext, before net/http can write the request, allow a switch.
	// Keep the original reader intact even when the body has no GetBody.
	if r.Body != nil && r.Body != http.NoBody {
		defer r.Body.Close()
	}
	try := func(tr *http.Transport) (*http.Response, error) {
		req := r.Clone(r.Context())
		if r.Body != nil && r.Body != http.NoBody {
			req.Body = io.NopCloser(r.Body)
			req.GetBody = nil
		}
		return tr.RoundTrip(req)
	}
	if !forced && !skipUpgrade(t.server) {
		resp, err := try(t.wrapped)
		if err == nil {
			recordPath(t.server, false)
			return resp, nil
		}
		if r.Context().Err() != nil || !errors.Is(err, errNoUpgrade) && !errors.Is(err, errHandshake) {
			return resp, err
		}
		// An explicitly installed upgrade transport on an IP listener also
		// supports a fresh upgrade after an interrupted handshake.
		if !t.autoPoll {
			if errors.Is(err, errHandshake) {
				return try(t.wrapped)
			}
			return try(t.direct)
		}
		deferUpgrade(t.server)
	}
	if t.https == nil {
		return nil, ErrLink
	}
	resp, err := try(t.https)
	if errors.Is(err, errNoUpgrade) && !forced && r.Context().Err() == nil {
		resp, err = try(t.direct)
		if err == nil {
			recordPath(t.server, false)
		}
	} else if err == nil {
		recordPath(t.server, true)
	}
	return resp, err
}

func (t *DeviceTransport) CloseIdleConnections() {
	t.direct.CloseIdleConnections()
	if t.wrapped != nil {
		t.wrapped.CloseIdleConnections()
	}
	if t.https != nil {
		t.https.CloseIdleConnections()
		t.pollClient.CloseIdleConnections()
	}
}
