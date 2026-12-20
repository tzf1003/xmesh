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
	PathStats
	Timeouts    int    `json:"timeouts"`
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
	selected    *peer // identity only, state is protected by Caller.mu
	connections int
	retryAt     time.Time
}

func (m *Monitor) Status() Metrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.data
	x.RetryAfter = max(0, time.Until(m.retryAt).Milliseconds())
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
	m.selected = nil
	m.data.Reason = ""
	m.data.Trace = ""
	m.data.PathStats = PathStats{}
	m.retryAt = time.Time{}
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
	m.data.PathStats = PathStats{}
	m.retryAt = time.Time{}
	m.data.Reason = reason
	m.selected = nil
}

type peer struct {
	conn          *saasquic.Conn
	local, remote []string
	dialing       bool
	pathHealth
	served bool
	stop   context.CancelFunc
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
		if p.stop != nil {
			p.stop()
		}
		if p.conn != nil {
			p.conn.Retire()
		}
		p = &peer{local: slices.Clone(local), remote: slices.Clone(remote), served: p.served}
		a.peers[id] = p
	}
	if len(local) == 0 || len(remote) == 0 {
		return nil, "no_candidates"
	}
	if p.conn != nil {
		a.observeLocked(p, "")
		return p.conn, p.reason
	}
	if p.dialing {
		return nil, "probing"
	}
	if time.Now().Before(p.next) {
		return nil, p.reason
	}
	p.dialing = true
	p.stats.Quality = "probing"
	p.reason = "probing"
	ctx, stop := context.WithTimeout(a.ctx, a.n.limits().direct)
	p.stop = stop
	go func() {
		defer stop()
		conn, err := a.n.Endpoint.Dial(ctx, id, p.remote)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.peers[id] != p {
			return
		}
		defer a.publishLocked(p)
		p.dialing = false
		p.stop = nil
		if err != nil {
			p.limits = a.n.limits().quality
			p.backoff(time.Now(), "udp_unavailable")
			return
		}
		p.conn = conn
		p.connected(conn.Quality())
	}()
	return nil, "probing"
}

// Detach only this generation. Retiring a connection preserves other calls
// already in flight, including requests whose effects cannot be replayed.
func (a *Caller) observe(id string, conn *saasquic.Conn, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.peers[id]
	if p == nil || p.conn != conn || conn == nil {
		return
	}
	a.observeLocked(p, reason)
}

func (a *Caller) observeLocked(p *peer, reason string) {
	defer a.publishLocked(p)
	p.limits = a.n.limits().quality
	conn := p.conn
	q := conn.Quality()
	if reason == "" {
		if q.Closed {
			reason = "link_lost"
		} else if p.observe(q) {
			reason = "weak_network"
		} else {
			return
		}
	}
	p.backoff(time.Now(), reason)
	p.conn = nil
	conn.Retire()
}

// Caller.mu precedes Monitor.mu. A delayed probe or a different peer's
// completion must never overwrite the currently selected path.
func (a *Caller) publishLocked(p *peer) {
	m := a.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.selected == p {
		stall := m.data.Stall
		m.data.PathStats = p.stats
		m.data.Stall = stall
		m.retryAt = p.next
		m.data.Reason = p.reason
	}
}

func (a *Caller) record(id, path, reason, trace string, attempted bool, stall, ack, connect time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.m
	m.mu.Lock()
	defer m.mu.Unlock()
	p := a.peers[id]
	m.selected = p
	m.data.PathStats = PathStats{}
	m.retryAt = time.Time{}
	if p != nil {
		m.data.PathStats = p.stats
		m.retryAt = p.next
		if path == "relay" && (attempted || p.served) {
			m.data.Fallbacks++
		}
		p.served = path != "relay"
		if reason == "probing" || p.reason != "" {
			reason = p.reason
		}
	}
	m.data.Stall = stall.Milliseconds()
	m.data.Path = path
	m.data.Reason = reason
	m.data.Trace = trace
	m.data.RTT = ack.Milliseconds()
	m.data.Connect = connect.Milliseconds()
}

func (m *Monitor) timeout() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data.Timeouts++
}

func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

type Link struct {
	*Stream
	Claims saaswire.Claims
	path   string
	caller *Caller
	direct *saasquic.Conn
	parent context.Context

	once sync.Once
}

func (l *Link) Direct() bool { return l.direct != nil }

// SetupTimeout bounds MCP initialization and catalog lookup before dispatch.
func (l *Link) SetupTimeout() time.Duration { return l.stall }

// CloseWithError distinguishes caller cancellation from a broken stream.
func (l *Link) CloseWithError(err error) {
	l.close(err)
}
func (l *Link) Close() { l.close(nil) }
func (l *Link) close(err error) {
	l.once.Do(func() {
		l.Stream.Close()
		rx, tx := l.Bytes()
		reason := ""
		timeout := l.TimedOut() || timedOut(err)
		if l.parent.Err() == nil {
			if timeout {
				reason = "stream_stalled"
			} else if err != nil {
				reason = "direct_failed"
			}
			if l.direct != nil {
				l.caller.observe(l.Claims.Target, l.direct, reason)
			}
		} else {
			timeout = false
		}

		m := l.caller.m
		m.mu.Lock()
		defer m.mu.Unlock()
		if timeout {
			m.data.Timeouts++
		}
		if timeout && l.direct == nil && m.data.Trace == l.Claims.Session {
			m.data.Reason = "stream_stalled"
		}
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
	reason := ""
	attempted := false
	for attempt := 0; attempt < 2; attempt++ {
		out, err := n.signal(ctx, token, saaswire.Signal{Op: op, Target: d.ID, Candidates: candidates})
		if errors.Is(err, ErrQuota) || errors.Is(err, saaswire.ErrTicket) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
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
		path := "relay"
		if attempt == 0 {
			direct, reason = a.ready(d.ID, candidates, out.Offer.Candidates)
		}
		if direct != nil {
			attempted = true
			wait, stop := context.WithTimeout(ctx, 2*time.Second)
			conn, err = direct.Open(wait)
			stop()
			if err == nil {
				path = direct.Path()
			} else {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				reason = "link_lost"
				if timedOut(err) {
					reason = "direct_timeout"
					a.m.timeout()
				}
				a.observe(d.ID, direct, reason)
				direct = nil
			}
		}
		if direct == nil {
			if _, err = n.signal(ctx, "", saaswire.Signal{Op: "fallback", Session: c.Session}); err != nil {
				return nil, err
			}
			conn, err = n.relay(ctx, c, false)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				a.m.failed("relay_unavailable")
				return nil, err
			}
		}
		started := time.Now()
		wait, stall := 8*time.Second, 16*time.Second
		if direct != nil {
			q := direct.Quality()
			wait = ticketWait(q)
			stall = stallWait(q)
		}
		if configured := n.limits().stall; configured > 0 {
			stall = configured
		}
		conn.SetDeadline(started.Add(wait))
		interrupt := context.AfterFunc(ctx, func() { conn.Close() })
		err = sendTicket(conn, ticket)
		interrupt()
		if err != nil {
			conn.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, ErrQuota) || errors.Is(err, saaswire.ErrTicket) {
				return nil, err
			}
			reason = "link_lost"
			if timedOut(err) {
				reason = "setup_timeout"
				a.m.timeout()
			}
			if direct != nil {
				a.observe(d.ID, direct, reason)
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			a.m.failed("relay_unavailable")
			return nil, err
		}
		conn.SetDeadline(time.Time{})
		a.record(d.ID, path, reason, c.Session, attempted, stall, time.Since(started), time.Since(begin))
		return &Link{Stream: startWithTimeout(ctx, conn, c, n.Budget, false, stall), Claims: c, path: path, caller: a, direct: direct, parent: ctx}, nil
	}
	return nil, ErrOffline
}
func (m *Monitor) Offline() { m.failed("agent_unavailable") }
