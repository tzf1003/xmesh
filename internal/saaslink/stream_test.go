package saaslink

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func streamClaims() saaswire.Claims {
	return saaswire.Claims{Session: "test", Expires: time.Now().Add(45 * time.Second).Unix()}
}

func streamFrame(t *testing.T, msg *jsonrpc.Request) []byte {
	t.Helper()
	raw, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		t.Fatal(err)
	}
	h := make([]byte, 12)
	binary.BigEndian.PutUint64(h, 1)
	binary.BigEndian.PutUint32(h[8:], uint32(len(raw)))
	return append(h, raw...)
}

func checkStreamEnd(t *testing.T, s *Stream, after time.Duration, stalled bool) {
	t.Helper()
	start := time.Now()
	<-s.Done()
	if elapsed := time.Since(start); elapsed != after || s.TimedOut() != stalled || !s.session.Closed() {
		t.Fatalf("after %v: timed out=%v, closed=%v, want %v, %v, true", elapsed, s.TimedOut(), s.session.Closed(), after, stalled)
	}
}

func TestStreamPartialReadStalls(t *testing.T) {
	for name, size := range map[string]int{"header": 1, "before payload": 12, "payload": 15} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, peer := net.Pipe()
				defer peer.Close()
				s := start(t.Context(), c, streamClaims(), nil, true)
				defer s.Close()
				frame := streamFrame(t, &jsonrpc.Request{Method: "ping"})
				if _, err := peer.Write(frame[:size]); err != nil {
					t.Fatal(err)
				}
				checkStreamEnd(t, s, defaultStall, true)
				if rx, _ := s.Bytes(); rx != 0 {
					t.Fatalf("counted %d bytes of an incomplete frame", rx)
				}
			})
		})
	}
}

func TestStreamReadProgressAndIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := net.Pipe()
		defer peer.Close()
		s := startWithTimeout(t.Context(), c, streamClaims(), nil, false, time.Second)
		defer s.Close()
		time.Sleep(10 * time.Second)
		frame := streamFrame(t, &jsonrpc.Request{Method: "ping"})
		for _, b := range frame {
			time.Sleep(500 * time.Millisecond)
			if _, err := peer.Write([]byte{b}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(5 * time.Second)
		if _, err := s.session.Read(t.Context()); err != nil {
			t.Fatal(err)
		}
		if rx, _ := s.Bytes(); rx != int64(len(frame)) || s.TimedOut() {
			t.Fatalf("rx=%d, timed out=%v", rx, s.TimedOut())
		}
	})
}

func TestStreamCancelDuringBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := net.Pipe()
		defer peer.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		frame := streamFrame(t, &jsonrpc.Request{Method: "ping"})
		// The receive budget holds exactly one payload.
		budget := devicelink.NewBudget(2 * (len(frame) - 12))
		s := startWithTimeout(ctx, c, streamClaims(), budget, false, time.Second)
		defer s.Close()
		for seq := uint64(1); seq <= 2; seq++ {
			binary.BigEndian.PutUint64(frame, seq)
			if _, err := peer.Write(frame); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(5 * time.Second)
		if rx, _ := s.Bytes(); rx != int64(2*len(frame)) || s.session.Received() != 1 || s.session.Closed() {
			t.Fatal("expected second complete frame waiting for receive capacity")
		}
		cancel()
		checkStreamEnd(t, s, 0, false)
		if budget.Used() != 0 {
			t.Fatalf("retained %d bytes", budget.Used())
		}
	})
}

func TestStreamBlockedWrite(t *testing.T) {
	for name, size := range map[string]int{"header": 0, "payload": 12, "partial payload": 15} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, peer := net.Pipe()
				defer peer.Close()
				budget := devicelink.NewBudget(1024)
				s := startWithTimeout(t.Context(), c, streamClaims(), budget, false, time.Second)
				defer s.Close()
				if err := s.session.Write(t.Context(), &jsonrpc.Request{Method: "ping"}); err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadFull(peer, make([]byte, size)); err != nil {
					t.Fatal(err)
				}
				// Traffic in the opposite direction must not extend the write window.
				time.Sleep(750 * time.Millisecond)
				if _, err := peer.Write([]byte{0}); err != nil {
					t.Fatal(err)
				}
				checkStreamEnd(t, s, 250*time.Millisecond, true)
				if _, tx := s.Bytes(); tx != 0 || budget.Used() != 0 {
					t.Fatalf("tx=%d, retained=%d", tx, budget.Used())
				}
			})
		})
	}
}

type shortWriteConn struct{ net.Conn }

func (c shortWriteConn) Write(p []byte) (int, error) {
	time.Sleep(750 * time.Millisecond)
	return c.Conn.Write(p[:min(4, len(p))])
}

func TestStreamShortWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := net.Pipe()
		defer peer.Close()
		s := startWithTimeout(t.Context(), shortWriteConn{c}, streamClaims(), nil, false, time.Second)
		defer s.Close()
		msg := &jsonrpc.Request{Method: "ping"}
		if err := s.session.Write(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		want := streamFrame(t, msg)
		got := make([]byte, len(want))
		if _, err := io.ReadFull(peer, got); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("received %x, want %x, err=%v", got, want, err)
		}
	})
}

func TestStreamWriteProgressAndToolWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := net.Pipe()
		defer peer.Close()
		s := startWithTimeout(t.Context(), c, streamClaims(), nil, false, time.Second)
		defer s.Close()
		msg := &jsonrpc.Request{Method: "tools/call", Params: []byte(`{"data":"` + strings.Repeat("x", 128<<10) + `"}`)}
		if err := s.session.Write(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		want := streamFrame(t, msg)
		got := make([]byte, len(want))
		for off := 0; off < len(got); {
			time.Sleep(500 * time.Millisecond)
			n, err := peer.Read(got[off:min(off+(16<<10), len(got))])
			if err != nil {
				t.Fatal(err)
			}
			off += n
		}
		time.Sleep(20 * time.Second)
		if _, tx := s.Bytes(); tx != int64(len(want)) || !bytes.Equal(got, want) || !s.session.Idle() || s.session.Closed() {
			t.Fatalf("tx=%d, idle=%v, closed=%v", tx, s.session.Idle(), s.session.Closed())
		}
	})
}

func TestStreamLifetime(t *testing.T) {
	for _, name := range []string{"cancel", "parent deadline", "ticket expiry"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, peer := net.Pipe()
				defer peer.Close()
				claims := streamClaims()
				limit := 5 * time.Second
				if name == "ticket expiry" {
					claims.Expires = time.Now().Add(limit).Unix()
					limit = 10 * time.Second
				}
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				s := startWithTimeout(ctx, c, claims, nil, false, 2*time.Second)
				defer s.Close()
				for range 4 {
					time.Sleep(time.Second)
					if _, err := peer.Write([]byte{0}); err != nil {
						t.Fatal(err)
					}
				}
				if name == "cancel" {
					if err := s.session.Write(ctx, &jsonrpc.Request{Method: "ping"}); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					cancel()
					checkStreamEnd(t, s, 0, false)
					return
				}
				checkStreamEnd(t, s, time.Second, false)
			})
		})
	}
}
