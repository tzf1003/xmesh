// Package saaslink joins authenticated, single-use streams to device sessions.
package saaslink

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Stream struct {
	session *devicelink.Session
	conn    net.Conn
	rx, tx  atomic.Int64
	cancel  context.CancelFunc
	done    chan struct{}
}

func (s *Stream) Transport() mcp.Transport { return &devicelink.Transport{Session: s.session} }
func (s *Stream) Close()                   { s.cancel(); <-s.done }
func (s *Stream) Done() <-chan struct{}    { return s.done }
func (s *Stream) Bytes() (int64, int64)    { return s.rx.Load(), s.tx.Load() }

func start(parent context.Context, c net.Conn, claims saaswire.Claims, budget *devicelink.Budget, target bool) *Stream {
	ctx, cancel := context.WithDeadline(parent, time.Unix(claims.Expires, 0))
	s := &Stream{session: devicelink.NewSession(claims.Session, budget), conn: c, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		stop := context.AfterFunc(ctx, func() { c.Close(); s.session.Close() })
		defer stop()
		wrote := make(chan struct{})
		go func() { defer close(wrote); defer cancel(); s.write(ctx) }()
		s.read(ctx, claims, target)
		cancel()
		s.session.Close()
		c.Close()
		<-wrote
	}()
	return s
}

// A stream is ordered, reliable and never migrated after dispatch. The local
// MCP HTTP session persists across streams. Acknowledging on a successful
// write bounds memory and prevents any replay on an ambiguous disconnect.
func (s *Stream) write(ctx context.Context) {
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
		if _, err := s.conn.Write(h[:]); err != nil {
			return
		}
		if n, err := s.conn.Write(pkt.Payload); err != nil || n != len(pkt.Payload) {
			return
		}
		s.tx.Add(int64(len(pkt.Payload) + 12))
		seq = pkt.Sequence
		if s.session.Acknowledge(seq) != nil {
			return
		}
	}
}
func (s *Stream) read(ctx context.Context, c saaswire.Claims, target bool) {
	called := false
	for seq := uint64(1); seq <= 1024 && ctx.Err() == nil; seq++ {
		var h [12]byte
		if _, err := io.ReadFull(s.conn, h[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(h[8:])
		if binary.BigEndian.Uint64(h[:8]) != seq || n == 0 || n > devicelink.MaxFrameBytes || s.rx.Load()+int64(n) > 120<<20 {
			return
		}
		p := devicelink.Packet{Sequence: seq, Payload: make([]byte, n)}
		if _, err := io.ReadFull(s.conn, p.Payload); err != nil {
			return
		}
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
