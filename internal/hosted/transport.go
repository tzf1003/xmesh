package hosted

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saaspoll"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// oneConn hands exactly one TLS connection to net/http. The caller owns its
// lifetime, including after the relay handler hijacks the connection.
type oneConn struct {
	conn net.Conn
	addr net.Addr
}

func (l *oneConn) Accept() (net.Conn, error) {
	if l.conn == nil {
		return nil, net.ErrClosed
	}
	c := l.conn
	l.conn = nil
	return c, nil
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return l.addr }

// EnableDeviceWebSocket must be called before serving. The peer has no choice
// of destination. The inner server only accepts allowlisted mTLS device routes.
func (p *Platform) EnableDeviceWebSocket(cert tls.Certificate) {
	config := &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert,
		MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}}
	slots := make(chan struct{}, 512)
	serve := func(wire net.Conn, remote string) {
		// net/http interrupts a pending read during Hijack. A pipe keeps that
		// temporary deadline from closing the outer WebSocket.
		client, server := net.Pipe()
		defer client.Close()

		handler := http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
			if req.TLS == nil || req.TLS.ServerName != hostwire.DeviceSNI || len(req.TLS.PeerCertificates) != 1 ||
				!(req.Method == "POST" && (req.URL.Path == "/v1/bootstrap/redeem" || saaswire.IsConnectorDevicePath(req.URL.Path, "") || strings.HasPrefix(req.URL.Path, "/v1/relay/") && strings.HasSuffix(req.URL.Path, "/negotiate")) || req.Method == "GET" && strings.HasPrefix(req.URL.Path, "/v1/relay/")) {
				reject(out, 403, "invalid_device_route")
				return
			}
			req.RemoteAddr = remote
			p.ServeHTTP(out, req)
		})
		inner := http.Server{Handler: handler, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 25 * time.Second, WriteTimeout: 30 * time.Second,
			IdleTimeout: 20 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0),
			BaseContext: func(net.Listener) context.Context { return p.ctx }}
		inner.SetKeepAlivesEnabled(false)
		defer server.Close()
		_ = inner.Serve(&oneConn{tls.Server(server, config), server.LocalAddr()})
		go func() { _, _ = io.Copy(client, wire); client.Close() }()
		_, _ = io.Copy(wire, client)
	}
	p.router.Handle(saaspoll.Path, saaspoll.Handler(p.ctx, serve))
	p.router.HandleFunc("GET "+hostwire.DevicePath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Origin") != "" || r.URL.RawQuery != "" || r.Header.Get("Sec-WebSocket-Protocol") != hostwire.DeviceProtocol {
			reject(w, 400, "invalid_device_transport")
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			reject(w, 503, "transport_busy")
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{hostwire.DeviceProtocol}})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		wire := websocket.NetConn(p.ctx, ws, websocket.MessageBinary)
		ws.SetReadLimit(64 << 10)
		serve(wire, r.RemoteAddr)
	})
}
