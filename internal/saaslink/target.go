package saaslink

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Accept func(context.Context, saaswire.Claims, mcp.Transport) error

type admission struct {
	ticket         saaswire.Ticket
	ctx            context.Context
	stop           context.CancelFunc
	used, relaying bool
}

type Target struct {
	n       *Network
	ctx     context.Context
	cancel  context.CancelFunc
	accept  Accept
	mu      sync.Mutex
	pending map[string]*admission
	wg      sync.WaitGroup
	slots   chan struct{}
}

// Every admission belongs to exactly one authenticated management cycle.
func (n *Network) Target(parent context.Context, accept Accept) *Target {
	ctx, cancel := context.WithCancel(parent)
	t := &Target{n: n, ctx: ctx, cancel: cancel, accept: accept, pending: make(map[string]*admission), slots: make(chan struct{}, 64)}
	if n.Endpoint != nil {
		t.wg.Go(t.listen)
	}
	return t
}
func (t *Target) Close() { t.cancel(); t.wg.Wait() }
func (t *Target) listen() {
	for {
		p, err := t.n.Endpoint.Accept(t.ctx)
		if err != nil {
			return
		}
		t.wg.Go(func() { t.peer(p) })
	}
}
func (t *Target) peer(p *saasquic.Conn) {
	defer p.Close()
	for {
		c, err := p.Accept(t.ctx)
		if err != nil {
			return
		}
		select {
		case t.slots <- struct{}{}:
			t.wg.Go(func() { defer func() { <-t.slots }(); t.serve(c, p.PeerID(), "direct") })
		default:
			c.Close()
		}
	}
}
func (t *Target) valid(ticket saaswire.Ticket, caller string) bool {
	b := t.n.Binding
	return ticket.Verify(b.Peer, b.TenantID, caller, b.DeviceID, time.Now()) == nil
}
func (t *Target) Cancel(session string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a := t.pending[session]; a != nil {
		a.stop()
		delete(t.pending, session)
	}
}
func (t *Target) Command(cmd saaswire.Command) (any, string) {
	const bad = "agent_unavailable"
	switch cmd.Action {
	case "link.prepare":
		var in saaswire.Offer
		if !saaswire.Decode(cmd.Input, &in) || cmd.ID != in.Ticket.Claims.Session || !t.valid(in.Ticket, in.Ticket.Claims.Caller) {
			return nil, bad
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if len(t.pending) >= 256 || t.pending[cmd.ID] != nil || t.ctx.Err() != nil {
			return nil, bad
		}
		ctx, stop := context.WithDeadline(t.ctx, time.Unix(in.Ticket.Claims.Expires, 0))
		a := &admission{ticket: in.Ticket, ctx: ctx, stop: stop}
		t.pending[cmd.ID] = a
		context.AfterFunc(ctx, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.pending[cmd.ID] == a {
				delete(t.pending, cmd.ID)
			}
		})
		var candidates []string
		if e := t.n.Endpoint; e != nil && len(in.Candidates) != 0 {
			candidates = e.Candidates()
			t.wg.Go(func() { e.Punch(ctx, in.Candidates) })
		}
		return map[string]any{"candidates": candidates}, ""
	case "link.relay":
		var ticket saaswire.Ticket
		if !saaswire.Decode(cmd.Input, &ticket) || cmd.ID != ticket.Claims.Session || !t.valid(ticket, ticket.Claims.Caller) {
			return nil, bad
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		a := t.pending[cmd.ID]
		if a == nil || a.used || a.relaying || a.ctx.Err() != nil || !bytes.Equal(a.ticket.Signature, ticket.Signature) {
			return nil, bad
		}
		a.relaying = true
		t.wg.Go(func() {
			if conn, err := t.n.relay(a.ctx, ticket.Claims, true); err == nil {
				t.serve(conn, ticket.Claims.Caller, "relay")
			}
		})
		return struct{}{}, ""
	}
	return nil, bad
}

func (t *Target) serve(conn net.Conn, caller, path string) {
	defer conn.Close()
	interrupt := context.AfterFunc(t.ctx, func() { conn.Close() })
	defer interrupt()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	ticket, err := readTicket(conn)
	if err != nil || !t.valid(ticket, caller) {
		return
	}
	claims := ticket.Claims
	t.mu.Lock()
	a := t.pending[claims.Session]
	if a == nil || a.used || a.relaying != (path == "relay") || a.ctx.Err() != nil || !bytes.Equal(a.ticket.Signature, ticket.Signature) {
		t.mu.Unlock()
		return
	}
	a.used = true
	t.mu.Unlock()
	defer a.stop()
	if err := t.n.Redeem(a.ctx, claims.Session, path, ""); err != nil {
		if errors.Is(err, ErrQuota) {
			_, _ = conn.Write([]byte{2})
		} else if errors.Is(err, saaswire.ErrTicket) {
			_, _ = conn.Write([]byte{0})
		}
		return
	}
	if _, err = conn.Write([]byte{1}); err != nil {
		return
	}
	conn.SetDeadline(time.Time{})
	s := startWithTimeout(a.ctx, conn, claims, t.n.Budget, true, t.n.limits().stall)
	if t.accept(a.ctx, claims, s.Transport()) == nil {
		<-s.Done()
	}
	s.Close()
	rx, tx := s.Bytes()
	t.n.Finish(t.ctx, claims.Session, rx, tx)
}
