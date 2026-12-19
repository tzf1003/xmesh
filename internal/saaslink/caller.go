package saaslink

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Metrics struct {
	URL         string `json:"url"`
	Path        string `json:"path"`
	Backup      string `json:"backup"`
	RTT         int64  `json:"rtt_ms"`
	Connect     int64  `json:"connect_ms"`
	Reconnects  int    `json:"reconnects"`
	Fallbacks   int    `json:"fallbacks"`
	RX          int64  `json:"rx_bytes"`
	TX          int64  `json:"tx_bytes"`
	DirectBytes int64  `json:"direct_bytes"`
	RelayBytes  int64  `json:"relay_bytes"`
	Reason      string `json:"reason,omitempty"`
	Trace       string `json:"trace_id,omitempty"`
}
type Monitor struct {
	mu          sync.Mutex
	data        Metrics
	origin      string
	connections int
}

func (m *Monitor) Status() Metrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.data
	x.Backup = "wss"
	if hostwire.Compatibility(m.origin) {
		x.Backup = "https"
		if x.Path == "relay" {
			x.Path = "https"
		}
	}
	return x
}
func (m *Monitor) Init(origin, url string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.origin = origin
	m.data.URL = url
	m.data.Path = "connecting"
}
func (m *Monitor) Online(online bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if online {
		m.connections++
		if m.connections > 1 {
			m.data.Reconnects++
		}
		m.data.Path = "relay"
	} else {
		m.data.Path = "offline"
	}
}
func (m *Monitor) failed(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data.Path = "offline"
	m.data.Reason = reason
}

type peer struct {
	conn          *saasquic.Conn
	local, remote []string
	dialing       bool
	next          time.Time
	delay         time.Duration
}
type Caller struct {
	ctx   context.Context
	n     *Network
	m     *Monitor
	mu    sync.Mutex
	peers map[string]*peer
}

func (n *Network) Caller(ctx context.Context, m *Monitor) *Caller {
	return &Caller{ctx: ctx, n: n, m: m, peers: make(map[string]*peer)}
}

// The first request proceeds on the cloud path immediately. A successful
// authenticated probe is used at the next request boundary. Each subsequent
// stream still gets its own ticket and policy check.
func (a *Caller) ready(id string, local, remote []string) (*saasquic.Conn, string) {
	if a.n.Endpoint == nil {
		return nil, "relay_only"
	}
	if len(remote) == 0 || len(local) == 0 {
		return nil, "no_candidates"
	}
	if id == a.n.ID.ID {
		return nil, "local_device"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.peers[id]
	if p == nil {
		if len(a.peers) >= 256 {
			return nil, "capacity"
		}
		p = &peer{}
		a.peers[id] = p
	}
	if !slices.Equal(local, p.local) || !slices.Equal(remote, p.remote) {
		p = &peer{local: slices.Clone(local), remote: slices.Clone(remote)}
		a.peers[id] = p
	}
	if p.conn != nil {
		return p.conn, ""
	}
	if p.dialing {
		return nil, "probing"
	}
	if time.Now().Before(p.next) {
		return nil, "udp_unavailable"
	}
	p.dialing = true
	go func() {
		ctx, stop := context.WithTimeout(a.ctx, 3*time.Second)
		defer stop()
		conn, err := a.n.Endpoint.Dial(ctx, id, remote)
		a.mu.Lock()
		defer a.mu.Unlock()
		p.dialing = false
		if err != nil {
			p.delay = min(5*time.Minute, max(15*time.Second, p.delay*2))
			p.next = time.Now().Add(p.delay)
			return
		}
		p.conn = conn
		p.delay = 0
	}()
	return nil, "probing"
}
func (a *Caller) drop(id string, p *saasquic.Conn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if q := a.peers[id]; q != nil && q.conn == p {
		q.conn = nil
		q.next = time.Time{}
	}
	p.Close()
}

type Link struct {
	*Stream
	Claims  saaswire.Claims
	path    string
	monitor *Monitor
	once    sync.Once
}

func (l *Link) Close() {
	l.once.Do(func() {
		l.Stream.Close()
		rx, tx := l.Bytes()
		m := l.monitor
		m.mu.Lock()
		defer m.mu.Unlock()
		m.data.RX += rx
		m.data.TX += tx
		if l.path == "relay" {
			m.data.RelayBytes += rx + tx
		} else {
			m.data.DirectBytes += rx + tx
		}
	})
}
func (a *Caller) Open(ctx context.Context, token string, d saaswire.Device, op string) (*Link, error) {
	begin := time.Now()
	n := a.n
	b := n.Binding
	var candidates []string
	if n.Endpoint != nil && d.ID != b.DeviceID {
		candidates = n.Endpoint.Candidates()
	}
	for attempt := 0; attempt < 2; attempt++ {
		out, err := n.signal(ctx, token, saaswire.Signal{Op: op, Target: d.ID, Candidates: candidates})
		if err != nil || out.Offer == nil {
			a.m.failed("agent_unavailable")
			return nil, ErrOffline
		}
		ticket := out.Offer.Ticket
		c := ticket.Claims
		if c.Purpose != op || c.Alias != d.Name || ticket.Verify(b.Peer, b.TenantID, b.DeviceID, d.ID, time.Now()) != nil {
			return nil, saaswire.ErrTicket
		}
		var conn net.Conn
		var direct *saasquic.Conn
		path, reason := "relay", "link_lost"
		if attempt == 0 {
			direct, reason = a.ready(d.ID, candidates, out.Offer.Candidates)
		}
		if direct != nil {
			wait, stop := context.WithTimeout(ctx, 2*time.Second)
			conn, err = direct.Open(wait)
			stop()
			if err == nil {
				path = direct.Path()
			} else {
				a.drop(d.ID, direct)
				direct = nil
				reason = "link_lost"
			}
		}
		if direct == nil {
			if _, err = n.signal(ctx, "", saaswire.Signal{Op: "fallback", Session: c.Session}); err != nil {
				return nil, err
			}
			conn, err = n.relay(ctx, c, false)
			if err != nil {
				a.m.failed("relay_unavailable")
				return nil, err
			}
		}
		started := time.Now()
		conn.SetDeadline(started.Add(8 * time.Second))
		interrupt := context.AfterFunc(ctx, func() { conn.Close() })
		err = sendTicket(conn, ticket)
		interrupt()
		if err != nil {
			conn.Close()
			if direct != nil && !errors.Is(err, ErrQuota) && ctx.Err() == nil {
				a.drop(d.ID, direct)
				continue
			}
			return nil, err
		}
		conn.SetDeadline(time.Time{})
		m := a.m
		m.mu.Lock()
		if path == "relay" && (reason == "link_lost" || m.data.Path == "lan" || m.data.Path == "ipv6" || m.data.Path == "udp") {
			m.data.Fallbacks++
		}
		m.data.Path = path
		m.data.Reason = reason
		m.data.Trace = c.Session
		m.data.RTT = time.Since(started).Milliseconds()
		m.data.Connect = time.Since(begin).Milliseconds()
		m.mu.Unlock()
		return &Link{Stream: start(ctx, conn, c, n.Budget, false), Claims: c, path: path, monitor: m}, nil
	}
	return nil, ErrOffline
}
func (m *Monitor) Offline() { m.failed("agent_unavailable") }
