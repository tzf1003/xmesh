package saasquic

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func TestQualityDuringUseAndShutdown(t *testing.T) {
	ctx := testContext(t)
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	x, y := pair(t, ctx, a, b, b.Candidates())
	before, remote := x.Quality(), y.Quality()
	if before.Closed || before.Sent == 0 {
		t.Fatal("handshake stats", before)
	}
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			last := before
			for !last.Closed && ctx.Err() == nil {
				q := x.Quality()
				if q.Sent < last.Sent || q.Jitter < 0 || q.RTT < 0 {
					t.Error("invalid sample", last, q)
					return
				}
				last = q
				time.Sleep(time.Millisecond)
			}
		})
	}
	echo(t, ctx, x, y, 4)
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	readers.Wait()
	if ctx.Err() != nil {
		t.Fatal("quality did not observe shutdown")
	}
	select {
	case <-y.q.Context().Done():
	case <-ctx.Done():
		t.Fatal("remote shutdown", ctx.Err())
	}
	for c, initial := range map[*Conn]Quality{x: before, y: remote} {
		stats := c.q.ConnectionStats()
		want := Quality{
			RTT: stats.SmoothedRTT, Jitter: stats.MeanDeviation,
			Sent: stats.PacketsSent, Lost: stats.PacketsLost, Closed: true,
		}
		if got := c.Quality(); got != want || got.RTT <= 0 || got.Sent <= initial.Sent {
			t.Fatalf("final quality %+v, want %+v after traffic", got, want)
		}
	}
}

func TestRetirePreservesStreamsAndFIN(t *testing.T) {
	ctx := testContext(t)
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	targets := b.Candidates()
	x, y := pair(t, ctx, a, b, targets)
	deadline, _ := ctx.Deadline()
	var writers, readers [2]net.Conn
	for i := range writers {
		w, err := x.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		w.SetDeadline(deadline)
		if _, err := w.Write([]byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		r, err := y.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		r.SetDeadline(deadline)
		writers[i], readers[i] = w, r
	}
	x.Retire()
	if _, err := x.Open(ctx); !errors.Is(err, net.ErrClosed) {
		t.Fatal("open on retired connection", err)
	}
	if _, err := x.Accept(ctx); !errors.Is(err, net.ErrClosed) {
		t.Fatal("accept on retired connection", err)
	}
	next, peer := pair(t, ctx, a, b, targets)
	if next == x || peer == y {
		t.Fatal("reused retired connection")
	}
	for i, w := range writers {
		a.expireUnused(time.Now().Add(quicIdleTimeout))
		if x.Quality().Closed {
			t.Fatal("expired live stream", i)
		}
		body := bytes.Repeat([]byte{byte(i + 1)}, 24<<10)
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(x.Retire)
		for range 2 {
			wg.Go(func() {
				if err := w.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		a.expireUnused(time.Now().Add(quicIdleTimeout / 2))
		data, err := io.ReadAll(readers[i])
		if err != nil || !bytes.Equal(data, append([]byte{byte(i)}, body...)) {
			t.Fatalf("stream %d received %d bytes, err %v", i, len(data), err)
		}
		readers[i].Close()
	}
	a.expireUnused(time.Now().Add(quicIdleTimeout))
	if !x.Quality().Closed || next.Quality().Closed {
		t.Fatal("expected only the retired connection to expire")
	}
	echo(t, ctx, next, peer, 1)
}

func TestRetireAfterStreamClose(t *testing.T) {
	ctx := testContext(t)
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	x, y := pair(t, ctx, a, b, b.Candidates())
	w, err := x.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "final"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	x.Retire()
	r, err := y.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if data, err := io.ReadAll(r); err != nil || string(data) != "final" {
		t.Fatal("missing final data or EOF", string(data), err)
	}
	if err := a.Close(); err != nil || !x.Quality().Closed {
		t.Fatal("endpoint shutdown did not close draining connection", err)
	}
}
