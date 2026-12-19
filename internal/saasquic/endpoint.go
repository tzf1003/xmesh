// Package saasquic carries authorized device streams over QUIC. Signaling
// supplies the peer ID and candidate set. Application authorization is per stream.
package saasquic

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/tzf1003/xmesh/internal/device"
	"golang.org/x/time/rate"
)

const (
	maxConnections = 32
	maxUnused      = 2 * time.Minute
)

var errUnavailable = errors.New("设备直连暂不可用")

// Endpoint owns one socket per available IP family. A socket is shared by
// discovery, punching, listening and outbound QUIC handshakes.
type Endpoint struct {
	ctx      context.Context
	cancel   context.CancelFunc
	id       *device.Identity
	loop     bool
	sockets  []*socket
	incoming chan *Conn
	slots    chan struct{}
	inbound  *rate.Limiter
	outbound *rate.Limiter

	mu       sync.Mutex // connections, pending dials and network snapshot
	nets     []netip.Prefix
	active   map[*Conn]bool // true for connections opened by Dial
	dialing  map[string]chan struct{}
	wg       sync.WaitGroup
	once     sync.Once
	closeErr error
}

type socket struct {
	udp      *net.UDPConn
	local    netip.AddrPort
	tr       *quic.Transport
	listener *quic.Listener
	mapped   netip.AddrPort
	expires  time.Time
}

// New starts a device endpoint until ctx is canceled or Close is called.
// stunAddr is a trusted STUN server host:port. An empty value disables discovery.
func New(ctx context.Context, id *device.Identity, stunAddr string) (*Endpoint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id == nil || id.ID == "" || verifiedID(id.TLSCertificate().Leaf) != id.ID || id.TLSCertificate().PrivateKey == nil {
		return nil, device.ErrUntrusted
	}
	loop, _ := ctx.Value(loopbackKey{}).(bool)
	e := &Endpoint{
		id: id, loop: loop, nets: localNetworks(loop), incoming: make(chan *Conn, 16),
		slots: make(chan struct{}, maxConnections), inbound: rate.NewLimiter(8, 16), outbound: rate.NewLimiter(8, 32),
		active: make(map[*Conn]bool), dialing: make(map[string]chan struct{}),
	}
	e.ctx, e.cancel = context.WithCancel(ctx)
	var listenErr error
	for _, family := range []string{"udp4", "udp6"} {
		a := &net.UDPAddr{}
		if loop {
			a.IP = loop4.AsSlice()
			if family == "udp6" {
				a.IP = loop6.AsSlice()
			}
		}
		s, err := e.listen(family, a)
		if err != nil {
			listenErr = errors.Join(listenErr, err)
			continue
		}
		e.sockets = append(e.sockets, s)
	}
	if len(e.sockets) == 0 {
		e.cancel()
		return nil, listenErr
	}
	for _, s := range e.sockets {
		e.wg.Go(func() { e.serve(s) })
	}
	if err := e.startDiscovery(stunAddr); err != nil {
		e.Close()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		e.Close()
		return nil, err
	}
	context.AfterFunc(e.ctx, func() { e.Close() })
	return e, nil
}

func (e *Endpoint) listen(family string, addr *net.UDPAddr) (*socket, error) {
	udp, err := net.ListenUDP(family, addr)
	if err != nil {
		return nil, err
	}
	tr := &quic.Transport{
		Conn: udp, ConnContext: e.admit,
		VerifySourceAddress: func(net.Addr) bool { return true },
	}
	ln, err := tr.Listen(e.tlsConfig("", nil), quicConfig())
	if err != nil {
		tr.Close()
		udp.Close()
		return nil, err
	}
	return &socket{udp: udp, local: udp.LocalAddr().(*net.UDPAddr).AddrPort(), tr: tr, listener: ln}, nil
}

// Bound the cost of incomplete handshakes as well as accepted connections.
func (e *Endpoint) admit(ctx context.Context, info *quic.ClientInfo) (context.Context, error) {
	a, ok := info.RemoteAddr.(*net.UDPAddr)
	if !ok || !info.AddrVerified || e.ctx.Err() != nil || !e.allowedIP(a.AddrPort().Addr().Unmap()) || !e.inbound.Allow() {
		return nil, errUnavailable
	}
	select {
	case e.slots <- struct{}{}:
		context.AfterFunc(ctx, func() { <-e.slots })
		return ctx, nil
	default:
		return nil, errUnavailable
	}
}

func (e *Endpoint) track(q *quic.Conn, outbound bool) (*Conn, error) {
	// Both Listen and Dial return only after the device certificate check.
	c := &Conn{q: q, peer: q.ConnectionState().TLS.PeerCertificates[0].Subject.CommonName, endpoint: e, idleSince: time.Now()}
	e.mu.Lock()
	if e.ctx.Err() != nil || q.Context().Err() != nil || len(e.active) >= maxConnections {
		e.mu.Unlock()
		c.Close()
		return nil, errUnavailable
	}
	e.active[c] = outbound
	e.mu.Unlock()
	context.AfterFunc(q.Context(), func() {
		e.mu.Lock()
		delete(e.active, c)
		e.mu.Unlock()
	})
	return c, nil
}

// A peer can keep a QUIC session alive with PING frames alone. Reclaim
// unused sessions while preserving even quiet long-running streams.
func (e *Endpoint) expireUnused(now time.Time) {
	var expired []*Conn
	e.mu.Lock()
	for c := range e.active {
		limit := maxUnused
		if c.retired {
			// Stream.Close queues FIN. Allow one idle interval for delivery
			// and retransmission even if keepalives prevent QUIC timeout.
			limit = quicIdleTimeout
		}
		if c.streams == 0 && now.Sub(c.idleSince) >= limit {
			delete(e.active, c)
			expired = append(expired, c)
		}
	}
	e.mu.Unlock()
	for _, c := range expired {
		c.Close()
	}
}

func (e *Endpoint) serve(s *socket) {
	for {
		q, err := s.listener.Accept(e.ctx)
		if err != nil {
			return
		}
		c, err := e.track(q, false)
		if err != nil {
			continue
		}
		select {
		case e.incoming <- c:
		default:
			c.Close()
		}
	}
}

// Accept returns a connection with a verified key identity. Each accepted
// stream must still present a valid ticket for that identity.
func (e *Endpoint) Accept(ctx context.Context) (*Conn, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.ctx.Err() != nil {
			return nil, net.ErrClosed
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ctx.Done():
			return nil, net.ErrClosed
		case c := <-e.incoming:
			if c.q.Context().Err() == nil && e.ctx.Err() == nil {
				return c, nil
			}
		}
	}
}

func (e *Endpoint) Close() error {
	e.once.Do(func() {
		e.cancel()
		e.mu.Lock()
		var active []*Conn
		for c := range e.active {
			active = append(active, c)
		}
		e.mu.Unlock()
		for _, c := range active {
			c.Close()
		}
		for _, s := range e.sockets {
			e.closeErr = errors.Join(e.closeErr, s.tr.Close(), s.udp.Close())
		}
		e.wg.Wait()
	})
	return e.closeErr
}
