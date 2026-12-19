package saasquic

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"sync/atomic"
	"time"

	"github.com/pion/stun/v3"
	"github.com/quic-go/quic-go"
	"github.com/tzf1003/xmesh/internal/device"
)

var deviceID = regexp.MustCompile(`^dev-[0-9a-f]{64}$`)

// Punch sends a bounded burst of STUN binding indications to the peer's
// authorized candidates. It neither expects responses nor processes payloads.
func (e *Endpoint) Punch(ctx context.Context, candidates []string) {
	list := e.targets(candidates)
	if len(list) == 0 || ctx.Err() != nil || e.ctx.Err() != nil || !e.outbound.AllowN(time.Now(), len(list)) {
		return
	}
	for round := range 3 {
		if round != 0 {
			select {
			case <-ctx.Done():
				return
			case <-e.ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		for _, ap := range list {
			if ctx.Err() != nil || e.ctx.Err() != nil {
				return
			}
			msg := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodBinding, stun.ClassIndication))
			e.socket(ap.Addr()).tr.WriteTo(msg.Raw, net.UDPAddrFromAddrPort(ap))
		}
	}
}

// Dial accepts only the ID and exact addresses from an authorized signaling
// exchange. Concurrent calls for that peer share a live connection if its
// address is still in the offer. Close individual streams between requests.
func (e *Endpoint) Dial(ctx context.Context, peerID string, candidates []string) (*Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if peerID == e.id.ID || !deviceID.MatchString(peerID) {
		return nil, device.ErrUntrusted
	}
	list := e.targets(candidates)
	if len(list) == 0 {
		return nil, errUnavailable
	}
	for {
		e.mu.Lock()
		if e.ctx.Err() != nil {
			e.mu.Unlock()
			return nil, net.ErrClosed
		}
		// The remote agent dispatches streams only on its accepted sessions.
		// Keep inbound sessions owned by the local Accept loop.
		for c, outbound := range e.active {
			if outbound && !c.retired && c.peer == peerID && c.q.Context().Err() == nil && slices.Contains(list, udpAddress(c.q.RemoteAddr())) {
				e.mu.Unlock()
				return c, nil
			}
		}
		pending := e.dialing[peerID]
		if pending == nil {
			if len(e.dialing) >= maxConnections || !e.outbound.AllowN(time.Now(), len(list)) {
				e.mu.Unlock()
				return nil, errUnavailable
			}
			e.dialing[peerID] = make(chan struct{})
			e.mu.Unlock()
			defer func() {
				e.mu.Lock()
				close(e.dialing[peerID])
				delete(e.dialing, peerID)
				e.mu.Unlock()
			}()
			return e.connect(ctx, peerID, list)
		}
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ctx.Done():
			return nil, net.ErrClosed
		case <-pending:
		}
	}
}

func udpAddress(addr net.Addr) netip.AddrPort {
	ap := addr.(*net.UDPAddr).AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// Stagger paths so a fast local connection can win without sending a QUIC
// Initial to every candidate. Drain all races and release losing handshakes.
func (e *Endpoint) connect(parent context.Context, peer string, list []netip.AddrPort) (*Conn, error) {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	type result struct {
		q   *quic.Conn
		err error
	}
	results := make(chan result, len(list))
	for i, ap := range list {
		go func() {
			if i > 0 {
				select {
				case <-ctx.Done():
					results <- result{err: ctx.Err()}
					return
				case <-time.After(time.Duration(i) * 80 * time.Millisecond):
				}
			}
			cfg := quicConfig()
			cfg.KeepAlivePeriod = 12 * time.Second
			var requested atomic.Bool
			q, err := e.socket(ap.Addr()).tr.Dial(ctx, net.UDPAddrFromAddrPort(ap), e.tlsConfig(peer, &requested), cfg)
			if err == nil && !requested.Load() {
				q.CloseWithError(1, "")
				q, err = nil, device.ErrUntrusted
			}
			results <- result{q, err}
		}()
	}
	var winner *quic.Conn
	failure := errUnavailable
	for range list {
		r := <-results
		if r.err != nil {
			if errors.Is(r.err, device.ErrUntrusted) {
				failure = device.ErrUntrusted
			}
			continue
		}
		if winner != nil || ctx.Err() != nil {
			r.q.CloseWithError(0, "")
			continue
		}
		winner = r.q
		cancel()
	}
	if err := parent.Err(); err != nil {
		if winner != nil {
			winner.CloseWithError(0, "")
		}
		return nil, err
	}
	if e.ctx.Err() != nil {
		failure = net.ErrClosed
	}
	if winner == nil {
		return nil, failure
	}
	return e.track(winner, true)
}
