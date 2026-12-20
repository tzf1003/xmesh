package saaslink

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

var ErrOffline = errors.New("agent unavailable")
var ErrQuota = errors.New("quota unavailable")

type Network struct {
	timeouts atomic.Pointer[timeouts]
	Binding  hostwire.Binding
	ID       *device.Identity
	Endpoint *saasquic.Endpoint
	Budget   *devicelink.Budget
}

type timeouts struct {
	signal, direct, relay, stall time.Duration
	quality                      qualityLimits
}

// Configure applies to new operations. Existing streams keep their original
// deadlines, including the absolute expiry from the signed ticket.
func (n *Network) Configure(c saaswire.Config) {
	n.timeouts.Store(&timeouts{
		quality: thresholds(c),
		signal:  time.Duration(c.SignalTimeoutMS) * time.Millisecond,
		direct:  time.Duration(c.DirectTimeoutMS) * time.Millisecond,
		relay:   time.Duration(c.RelayTimeoutMS) * time.Millisecond,
		stall:   time.Duration(c.StallTimeoutMS) * time.Millisecond,
	})
}

func (n *Network) limits() timeouts {
	var v timeouts
	if current := n.timeouts.Load(); current != nil {
		v = *current
	} else {
		v.quality = thresholds(saaswire.Config{})
	}
	if v.signal == 0 {
		v.signal = 12 * time.Second
	}
	if v.direct == 0 {
		v.direct = 3 * time.Second
	}
	if v.relay == 0 {
		v.relay = 10 * time.Second
	}
	return v
}

func (n *Network) client() *http.Client {
	b := n.Binding
	return &http.Client{Transport: hostwire.Link{Server: b.Server, FP: b.FP}.Transport(n.ID), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (n *Network) signal(ctx context.Context, bearer string, in saaswire.Signal) (saaswire.SignalResult, error) {
	var out saaswire.SignalResult
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	call, cancel := context.WithTimeout(ctx, n.limits().signal)
	defer cancel()
	req, err := http.NewRequestWithContext(call, "POST", n.Binding.Server+"/v1/relay/"+n.Binding.TenantID+"/negotiate", bytes.NewReader(raw))
	if err != nil {
		return out, ErrOffline
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	client := n.client()
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return out, ErrOffline
	}
	defer res.Body.Close()
	if res.StatusCode == 429 {
		return out, ErrQuota
	}
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return out, saaswire.ErrTicket
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil || res.StatusCode != 200 || !saaswire.Decode(raw, &out) || !out.OK {
		return out, ErrOffline
	}
	return out, nil
}
func (n *Network) Devices(ctx context.Context, token string) ([]saaswire.Device, error) {
	out, err := n.signal(ctx, token, saaswire.Signal{Op: "devices"})
	return out.Devices, err
}
func (n *Network) Redeem(ctx context.Context, session, path, action string) error {
	_, err := n.signal(ctx, "", saaswire.Signal{Op: "redeem", Session: session, Path: path, Action: action})
	return err
}
func (n *Network) Finish(ctx context.Context, session string, rx, tx int64) {
	_, _ = n.signal(ctx, "", saaswire.Signal{Op: "finish", Session: session, Rx: rx, Tx: tx})
}

func (n *Network) relay(ctx context.Context, c saaswire.Claims, target bool) (net.Conn, error) {
	side, peer := "caller", c.Target
	if target {
		side, peer = "target", c.Caller
	}
	h := http.Header{}
	h.Set("X-XMesh-Session", c.Session)
	h.Set("X-XMesh-Side", side)
	client := n.client()
	defer client.CloseIdleConnections()
	dial, stop := context.WithTimeout(ctx, n.limits().relay)
	defer stop()
	u := "wss://" + strings.TrimPrefix(n.Binding.Server, "https://") + "/v1/relay/" + c.Tenant + "/private"
	ws, _, err := websocket.Dial(dial, u, &websocket.DialOptions{HTTPClient: client, HTTPHeader: h, Subprotocols: []string{saaswire.PrivateProtocol}})
	if err != nil {
		return nil, ErrOffline
	}
	if ws.Subprotocol() != saaswire.PrivateProtocol {
		ws.CloseNow()
		return nil, ErrOffline
	}
	wire := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ws.SetReadLimit(64 << 10)
	// The TLS endpoints authenticate device IDs (SHA-256 SPKI) from the signed
	// ticket. The WSS relay cannot act as either end of this inner TLS stream.
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*n.ID.TLSCertificate()}, SessionTicketsDisabled: true, NextProtos: []string{saaswire.PrivateProtocol}, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) != 1 || s.NegotiatedProtocol != saaswire.PrivateProtocol {
			return device.ErrUntrusted
		}
		cert := s.PeerCertificates[0]
		id, err := device.IDFromKey(cert.PublicKey)
		now := time.Now()
		if err != nil || id != peer || cert.Subject.CommonName != id || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) || cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
			return device.ErrUntrusted
		}
		return nil
	}}
	var conn *tls.Conn
	if target {
		cfg.ClientAuth = tls.RequireAnyClientCert
		conn = tls.Server(wire, cfg)
	} else {
		cfg.InsecureSkipVerify = true
		conn = tls.Client(wire, cfg)
	}
	if err := conn.HandshakeContext(dial); err != nil {
		ws.CloseNow()
		return nil, device.ErrUntrusted
	}
	return &tunnel{conn, ws}, nil
}

type tunnel struct {
	net.Conn
	ws *websocket.Conn
}

func (t *tunnel) Close() error { return t.ws.CloseNow() }
func sendTicket(c net.Conn, t saaswire.Ticket) error {
	raw, err := json.Marshal(t)
	if err != nil || len(raw) > 16384 {
		return saaswire.ErrTicket
	}
	var header [2]byte
	binary.BigEndian.PutUint16(header[:], uint16(len(raw)))
	if _, err = c.Write(append(header[:], raw...)); err != nil {
		return err
	}
	var ack [1]byte
	if _, err = io.ReadFull(c, ack[:]); err != nil {
		return err
	}
	if ack[0] != 1 {
		if ack[0] == 2 {
			return ErrQuota
		}
		return saaswire.ErrTicket
	}
	return nil
}
func readTicket(c net.Conn) (saaswire.Ticket, error) {
	var t saaswire.Ticket
	var header [2]byte
	if _, err := io.ReadFull(c, header[:]); err != nil {
		return t, err
	}
	size := binary.BigEndian.Uint16(header[:])
	if size > 16384 {
		return t, saaswire.ErrTicket
	}
	raw := make([]byte, size)
	if _, err := io.ReadFull(c, raw); err != nil || !saaswire.Decode(raw, &t) {
		return t, saaswire.ErrTicket
	}
	return t, nil
}
