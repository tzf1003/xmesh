package saasquic

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
)

func identity(t *testing.T) *device.Identity {
	t.Helper()
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func endpoint(t *testing.T, ctx context.Context, stunAddr string) *Endpoint {
	t.Helper()
	e, err := New(ctx, identity(t), stunAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	return WithLoopback(ctx)
}

func pair(t *testing.T, ctx context.Context, a, b *Endpoint, targets []string) (*Conn, *Conn) {
	t.Helper()
	x, err := a.Dial(ctx, b.id.ID, targets)
	if err != nil {
		t.Fatal("dial", err)
	}
	y, err := b.Accept(ctx)
	if err != nil {
		t.Fatal("accept", err)
	}
	if x.PeerID() != b.id.ID || y.PeerID() != a.id.ID || x.Path() != y.Path() {
		t.Fatalf("unexpected peers or paths %s %s", x.Path(), y.Path())
	}
	for _, c := range []*Conn{x, y} {
		cs := c.q.ConnectionState()
		if cs.TLS.Version != tls.VersionTLS13 || cs.TLS.NegotiatedProtocol != protocol || !cs.TLS.HandshakeComplete || cs.Used0RTT {
			t.Fatal("expected a full TLS 1.3 handshake")
		}
	}
	return x, y
}

func echo(t *testing.T, ctx context.Context, a, b *Conn, count int) {
	t.Helper()
	var wg sync.WaitGroup
	deadline, _ := ctx.Deadline()
	for i := range count {
		wg.Go(func() {
			s, err := b.Accept(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			s.SetDeadline(deadline)
			data := make([]byte, 48<<10)
			if _, err := io.ReadFull(s, data); err != nil {
				t.Error(err)
				return
			}
			if _, err := s.Write(data); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			s, err := a.Open(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			s.SetDeadline(deadline)
			want := bytes.Repeat([]byte{byte(i + 1)}, 48<<10)
			if _, err := s.Write(want); err != nil {
				t.Error(err)
				return
			}
			got := make([]byte, len(want))
			if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, want) {
				t.Error("stream mismatch", err)
			}
		})
	}
	wg.Wait()
}

func TestLoopbackQUIC(t *testing.T) {
	for _, ip := range []netip.Addr{loop4, loop6} {
		t.Run(ip.String(), func(t *testing.T) {
			ctx := testContext(t)
			a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
			if a.socket(ip) == nil || b.socket(ip) == nil {
				t.Skip("address family unavailable")
			}
			targets := []string{b.socket(ip).local.String()}
			if !slices.Contains(b.Candidates(), targets[0]) {
				t.Fatal("missing local candidate")
			}
			x, y := pair(t, ctx, a, b, targets)
			if x.Path() != path(ip) || udpAddress(y.q.RemoteAddr()) != a.socket(ip).local {
				t.Fatal("wrong path or socket")
			}
			echo(t, ctx, x, y, 12)
			echo(t, ctx, y, x, 3)
			if err := x.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := y.Accept(ctx); err == nil || ctx.Err() != nil {
				t.Fatal("remote close not observed", err)
			}
			redial, accepted := pair(t, ctx, a, b, targets)
			if redial == x || accepted == y {
				t.Fatal("closed session reused")
			}
			echo(t, ctx, redial, accepted, 1)
		})
	}
}

func TestConcurrentDial(t *testing.T) {
	ctx := testContext(t)
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	var wg sync.WaitGroup
	var results [16]*Conn
	for i := range results {
		wg.Go(func() {
			var err error
			results[i], err = a.Dial(ctx, b.id.ID, b.Candidates())
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if results[0] == nil {
		t.Fatal("dial failed")
	}
	for _, c := range results {
		if c != results[0] {
			t.Fatal("parallel dials did not reuse one connection")
		}
	}
	if _, err := a.Dial(ctx, b.id.ID, []string{"127.0.0.1:53"}); err == nil {
		t.Fatal("reused outside current offer")
	}
	in, err := b.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	back, accepted := pair(t, ctx, b, a, a.Candidates())
	if back == in {
		t.Fatal("reverse dial must reach the other agent's Accept loop")
	}
	echo(t, ctx, back, accepted, 2)
}

func TestQUICPeerIdentity(t *testing.T) {
	ctx := testContext(t)
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	for _, id := range []string{identity(t).ID, a.id.ID, "", "dev-wrong"} {
		if c, err := a.Dial(ctx, id, b.Candidates()); err == nil || c != nil {
			t.Error("accepted mismatched server identity")
		}
	}
	wrong := identity(t)
	wrong.ID = a.id.ID
	if e, err := New(ctx, wrong, ""); !errors.Is(err, device.ErrUntrusted) || e != nil {
		t.Error("local ID mismatch")
	}
	if _, err := New(ctx, nil, ""); !errors.Is(err, device.ErrUntrusted) {
		t.Error("missing identity")
	}
	// The same key at both ends must be rejected by the listener too.
	client := a.tlsConfig(b.id.ID, nil)
	client.GetClientCertificate = nil
	client.Certificates = []tls.Certificate{*b.id.TLSCertificate()}
	for _, sendCert := range []bool{true, false} {
		if !sendCert {
			client.Certificates = nil
		}
		q, err := a.socket(loop4).tr.Dial(ctx, b.socket(loop4).udp.LocalAddr(), client, quicConfig())
		if err == nil {
			select {
			case <-q.Context().Done():
			case <-ctx.Done():
				t.Fatal("client authentication was not enforced")
			}
		}
	}
	if len(b.incoming) != 0 || ctx.Err() != nil {
		t.Fatal("unexpected accepted connection", ctx.Err())
	}
}

func TestCancellationAndRelease(t *testing.T) {
	ctx := testContext(t)
	parent, stop := context.WithCancel(ctx)
	defer stop()
	a, b := endpoint(t, ctx, ""), endpoint(t, parent, "")
	x, y := pair(t, ctx, a, b, b.Candidates())
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := a.Accept(canceled); !errors.Is(err, context.Canceled) {
		t.Error("canceled accept", err)
	}
	if _, err := a.Dial(canceled, b.id.ID, b.Candidates()); !errors.Is(err, context.Canceled) {
		t.Error("canceled dial", err)
	}
	if _, err := x.Open(canceled); !errors.Is(err, context.Canceled) {
		t.Error("canceled open", err)
	}
	if _, err := y.Accept(canceled); !errors.Is(err, context.Canceled) {
		t.Error("canceled stream accept", err)
	}
	stop()
	if _, err := x.Accept(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("peer did not observe parent cancellation")
	}
	if _, err := b.Accept(ctx); !errors.Is(err, net.ErrClosed) || len(b.Candidates()) != 0 {
		t.Fatal("closed endpoint", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for _, s := range b.sockets {
		udp, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(s.local))
		if err != nil {
			t.Fatal("socket not released", err)
		}
		udp.Close()
	}
}

func TestIdleReclamationAndConcurrentStreamClose(t *testing.T) {
	ctx := testContext(t)
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	x, y := pair(t, ctx, a, b, b.Candidates())
	w, err := x.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := w.Write(make([]byte, 2<<20))
		result <- err
	}()
	r, err := y.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.expireUnused(time.Now().Add(maxUnused))
	if x.q.Context().Err() != nil {
		t.Fatal("live stream expired")
	}
	w.Close()
	select {
	case err := <-result:
		if err == nil {
			t.Error("flow-controlled writer was not interrupted")
		}
	case <-ctx.Done():
		t.Fatal("stream close did not release the writer")
	}
	r.Close()
	echo(t, ctx, x, y, 1)
	a.expireUnused(time.Now().Add(maxUnused))
	if x.q.Context().Err() == nil {
		t.Fatal("unused connection retained")
	}
}
