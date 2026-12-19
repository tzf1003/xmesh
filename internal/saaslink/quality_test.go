package saaslink

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestQualityWindows(t *testing.T) {
	var h pathHealth
	h.connected(saasquic.Quality{Sent: 15, Lost: 3})
	if h.observe(saasquic.Quality{Sent: 26, Lost: 5}) || h.bad != 0 {
		t.Fatal("tiny window")
	}
	q := saasquic.Quality{Sent: 40, Lost: 5}
	for range 20 {
		if h.observe(q) || h.bad != 1 || h.stats.LossPct != 8 || h.stats.Quality != "degraded" {
			t.Fatal("duplicate observation", h)
		}
	}
	if h.observe(saasquic.Quality{Sent: 52, Lost: 4}) || h.bad != 0 || h.stats.LossPct != 0 {
		t.Fatal("late ack", h)
	}
	if h.observe(saasquic.Quality{Sent: 64, Lost: 4, RTT: 750 * time.Millisecond}) || !h.observe(saasquic.Quality{Sent: 76, Lost: 4, Jitter: 250 * time.Millisecond}) {
		t.Fatal("consecutive slow windows", h)
	}
	for _, q := range []saasquic.Quality{{Sent: 32, Lost: 8}, {Sent: 12, RTT: 2 * time.Second}} {
		h.connected(saasquic.Quality{})
		if !h.observe(q) {
			t.Fatal("severe", q)
		}
	}
}

func TestQualityBackoffAndBudgets(t *testing.T) {
	var h pathHealth
	now := time.Now()
	for _, seconds := range []int{15, 30, 60, 120, 240, 300, 300} {
		h.backoff(now, "link_lost")
		if h.next.Sub(now) != time.Duration(seconds)*time.Second {
			t.Fatal(h)
		}
		h.connected(saasquic.Quality{})
	}
	h.observe(saasquic.Quality{Sent: 12})
	h.backoff(now, "link_lost")
	if h.delay != 15*time.Second {
		t.Fatal("healthy window failed to reset backoff")
	}
	for _, tt := range []struct{ r, j, ack, stall time.Duration }{{0, 0, 3000, 8000}, {100, 25, 3600, 9800}, {3000, 1000, 8000, 24000}} {
		q := saasquic.Quality{RTT: tt.r * time.Millisecond, Jitter: tt.j * time.Millisecond}
		if ticketWait(q) != tt.ack*time.Millisecond || stallWait(q) != tt.stall*time.Millisecond {
			t.Fatal(tt)
		}
	}
}

func TestTicketResponse(t *testing.T) {
	for _, tt := range []struct {
		code byte
		want error
	}{{0, saaswire.ErrTicket}, {1, nil}, {2, ErrQuota}, {3, context.DeadlineExceeded}} {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			if _, err := readTicket(b); err != nil {
				return
			}
			if tt.code == 3 {
				b.Read(make([]byte, 1))
				return
			}
			b.Write([]byte{tt.code})
		}()
		a.SetDeadline(time.Now().Add(200 * time.Millisecond))
		err := sendTicket(a, saaswire.Ticket{})
		a.Close()
		if tt.code == 3 {
			if !timedOut(err) {
				t.Fatal(err)
			}
		} else if !errors.Is(err, tt.want) {
			t.Fatal(tt.code, err)
		}
	}
}

func TestCooldownReprobeAndStaleCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(saasquic.WithLoopback(t.Context()), 8*time.Second)
	defer cancel()
	endpoint := func() *Network {
		id, err := device.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		e, err := saasquic.New(ctx, id, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		return &Network{ID: id, Endpoint: e}
	}
	a, b := endpoint(), endpoint()
	m := &Monitor{}
	caller := a.Caller(ctx, m)
	id := b.ID.ID
	local, remote := a.Endpoint.Candidates(), b.Endpoint.Candidates()
	ready := func() (*saasquic.Conn, string) { return caller.ready(id, local, remote) }
	probe := func() (*saasquic.Conn, *saasquic.Conn) {
		if c, r := ready(); c != nil || r != "probing" {
			t.Fatal("expected probe", r)
		}
		target, err := b.Endpoint.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for ctx.Err() == nil {
			if c, _ := ready(); c != nil {
				return c, target
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal(ctx.Err())
		return nil, nil
	}
	old, target := probe()
	caller.record(id, old.Path(), "", "a", true, time.Second, 0, 0)
	w, err := old.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err = w.Write([]byte("A")); err != nil {
		t.Fatal(err)
	}
	r, err := target.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	deadline, _ := ctx.Deadline()
	r.SetDeadline(deadline)
	caller.observe(id, old, "stream_stalled")
	if c, why := ready(); c != nil || why != "stream_stalled" {
		t.Fatal("ignored cooldown", why)
	}
	for range 2 {
		caller.record(id, "relay", "", "b", false, time.Second, 0, 0)
	}
	if v := m.Status(); v.Fallbacks != 1 || v.RetryAfter <= 0 || v.Quality != "cooldown" {
		t.Fatal(v)
	}
	if _, err = w.Write([]byte("B")); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 2)
	if _, err = io.ReadFull(r, payload); err != nil || string(payload) != "AB" {
		t.Fatal("active stream interrupted", err)
	}
	caller.mu.Lock()
	caller.peers[id].next = time.Now().Add(-time.Second)
	caller.mu.Unlock()
	fresh, _ := probe()
	if fresh == old {
		t.Fatal("reused retired connection")
	}
	caller.observe(id, old, "link_lost")
	if c, _ := ready(); c != fresh || m.Status().Quality != "healthy" {
		t.Fatal("stale generation", m.Status())
	}
	caller.record("another", "relay", "no_candidates", "c", false, time.Second, 0, 0)
	caller.observe(id, fresh, "stream_stalled")
	if v := m.Status(); v.Trace != "c" || v.Reason != "no_candidates" || v.RetryAfter != 0 {
		t.Fatal(v)
	}
}
