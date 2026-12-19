// Package saaslink joins authenticated, single-use streams to device sessions.
package saaslink

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Allow the full direct-path stall window on the target, which has no RTT estimate.
const defaultStall = 24 * time.Second

type Stream struct {
	session  *devicelink.Session
	conn     net.Conn
	rx, tx   atomic.Int64
	stall    time.Duration
	timedOut atomic.Bool
	cancel   context.CancelFunc
	done     chan struct{}
}

func (s *Stream) Transport() mcp.Transport { return &devicelink.Transport{Session: s.session} }
func (s *Stream) Close()                   { s.cancel(); <-s.done }
func (s *Stream) Done() <-chan struct{}    { return s.done }
func (s *Stream) Bytes() (int64, int64)    { return s.rx.Load(), s.tx.Load() }

// TimedOut reports a stalled transfer, excluding ticket expiry and caller cancellation.
func (s *Stream) TimedOut() bool { return s.timedOut.Load() }

func start(parent context.Context, c net.Conn, claims saaswire.Claims, budget *devicelink.Budget, target bool) *Stream {
	return startWithTimeout(parent, c, claims, budget, target, defaultStall)
}

func startWithTimeout(parent context.Context, c net.Conn, claims saaswire.Claims, budget *devicelink.Budget, target bool, stall time.Duration) *Stream {
	if stall <= 0 {
		stall = defaultStall
	}
	ctx, cancel := context.WithDeadline(parent, time.Unix(claims.Expires, 0))
	s := &Stream{
		session: devicelink.NewSession(claims.Session, budget),
		conn:    c,
		stall:   stall,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		// Each direction renews only its own timer. Record a stall before
		// closing the transport, which can surface as cancellation on WSS.
		r, w := time.NewTimer(stall), time.NewTimer(stall)
		r.Stop()
		w.Stop()
		var workers sync.WaitGroup
		workers.Go(func() { defer cancel(); s.read(ctx, claims, target, r) })
		workers.Go(func() { defer cancel(); s.write(ctx, w) })
		select {
		case <-ctx.Done():
		case <-r.C:
		case <-w.C:
		}
		// The absolute deadline wins if its callback and a stall race.
		deadline, _ := ctx.Deadline()
		if ctx.Err() == nil && time.Now().Before(deadline) {
			s.timedOut.Store(true)
		}
		cancel()
		c.Close()
		s.session.Close()
		workers.Wait()
		r.Stop()
		w.Stop()
	}()
	return s
}

func (s *Stream) writeAll(ctx context.Context, timer *time.Timer, p []byte) bool {
	// Bound each Write so large frames expose progress even when the transport
	// waits for flow-control credit internally before returning.
	const chunk = 16 << 10
	for len(p) > 0 {
		if ctx.Err() != nil {
			return false
		}
		timer.Reset(s.stall)
		n, err := s.conn.Write(p[:min(len(p), chunk)])
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

// A stream is ordered, reliable and never migrated after dispatch. The local
// MCP HTTP session persists across streams. Acknowledging on a successful
// write bounds memory and prevents any replay on an ambiguous disconnect.
func (s *Stream) write(ctx context.Context, timer *time.Timer) {
	var seq uint64
	for ctx.Err() == nil {
		changed := s.session.Changed()
		pkt, ok := s.session.Next(seq)
		if !ok {
			if s.session.Closed() {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
				continue
			}
		}
		var h [12]byte
		binary.BigEndian.PutUint64(h[:8], pkt.Sequence)
		binary.BigEndian.PutUint32(h[8:], uint32(len(pkt.Payload)))
		if !s.writeAll(ctx, timer, h[:]) || !s.writeAll(ctx, timer, pkt.Payload) {
			return
		}
		timer.Stop()
		s.tx.Add(int64(len(pkt.Payload) + 12))
		seq = pkt.Sequence
		if s.session.Acknowledge(seq) != nil {
			return
		}
	}
}

// Waiting for the first byte of a frame includes time spent executing a tool.
// Once a frame starts, every successful read renews the same window.
type frameReader struct {
	io.Reader
	timer *time.Timer
	stall time.Duration
}

func (r *frameReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.timer.Reset(r.stall)
	}
	return n, err
}

func (s *Stream) read(ctx context.Context, c saaswire.Claims, target bool, timer *time.Timer) {
	r := &frameReader{s.conn, timer, s.stall}
	called := false
	for seq := uint64(1); seq <= 1024 && ctx.Err() == nil; seq++ {
		var h [12]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(h[8:])
		if binary.BigEndian.Uint64(h[:8]) != seq || n == 0 || n > devicelink.MaxFrameBytes || s.rx.Load()+int64(n) > 120<<20 {
			return
		}
		p := devicelink.Packet{Sequence: seq, Payload: make([]byte, n)}
		if _, err := io.ReadFull(r, p.Payload); err != nil {
			return
		}
		timer.Stop()
		s.rx.Add(int64(n + 12))
		if target && !allow(c, p.Payload, &called) {
			return
		}
		for {
			changed := s.session.Changed()
			_, err := s.session.Receive(p)
			if err == nil {
				break
			}
			if !errors.Is(err, devicelink.ErrBackpressure) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
	}
}

// The Agent, not the caller's tool list, enforces both the OAuth grant and
// one operation per ticket before handing an unmodified frame to the SDK.
func allow(c saaswire.Claims, raw []byte, called *bool) bool {
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if !saaswire.Decode(raw, &req) || req.JSONRPC != "2.0" {
		return false
	}
	switch req.Method {
	case "initialize", "notifications/initialized", "notifications/cancelled", "ping", "tools/list":
		return true
	case "tools/call":
		var p struct {
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
			Meta      mcp.Meta                   `json:"_meta"`
		}
		if *called || c.Purpose != "call" || !saaswire.Decode(req.Params, &p) || mcpmux.TraceID(p.Meta) != c.Session || !oauth.Allows(c.Scopes, c.Alias, p.Name, "") || !oauth.AllowsArguments(c.Scopes, c.Alias, p.Name, p.Arguments) {
			return false
		}
		*called = true
		return true
	}
	return false
}
