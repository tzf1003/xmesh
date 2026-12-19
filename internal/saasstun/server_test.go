package saasstun

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/stun/v3"
)

func listen(t *testing.T, addr string) *server {
	t.Helper()
	closer, err := Listen(t.Context(), addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closer.Close(); err != nil {
			t.Error(err)
		}
	})
	return closer.(*server)
}

func dial(t *testing.T, s *server) *net.UDPConn {
	t.Helper()
	c, err := net.DialUDP("udp", nil, s.Addr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func send(t *testing.T, c *net.UDPConn, raw []byte) {
	t.Helper()
	if n, err := c.Write(raw); err != nil || n != len(raw) {
		t.Fatalf("UDP write %d/%d, %v", n, len(raw), err)
	}
}

func receive(t *testing.T, c *net.UDPConn, request *stun.Message) {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var buf [1024]byte
	n, err := c.Read(buf[:])
	if err != nil {
		t.Fatal(err)
	}
	res := &stun.Message{Raw: buf[:n]}
	if res.Decode() != nil || res.Type != stun.BindingSuccess || res.TransactionID != request.TransactionID || int(res.Length)+20 != n {
		t.Fatal("response did not match Binding request")
	}
	local := c.LocalAddr().(*net.UDPAddr)
	var mapped stun.XORMappedAddress
	if mapped.GetFrom(res) != nil || !local.IP.Equal(mapped.IP) || mapped.Port != local.Port {
		t.Fatalf("mapped address %v, socket %v", mapped, local)
	}
	size, attrs := 32, 1
	if local.IP.To4() == nil {
		size = 44
	}
	if request.Contains(stun.AttrFingerprint) {
		if stun.Fingerprint.Check(res) != nil {
			t.Fatal("response fingerprint")
		}
		size += 8
		attrs++
	}
	if len(res.Attributes) != attrs || n != size || n > 52 || n > len(request.Raw)+24 {
		t.Fatalf("unexpected %d bytes, %d attributes", n, len(res.Attributes))
	}
}

func TestUDPBinding(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(addr, func(t *testing.T) {
			if addr == "[::1]:0" {
				probe, err := net.ListenPacket("udp6", addr)
				if err != nil {
					t.Skipf("IPv6 loopback unavailable: %v", err)
				}
				probe.Close()
			}
			c := dial(t, listen(t, addr))
			for _, request := range []*stun.Message{
				stun.MustBuild(stun.TransactionID, stun.BindingRequest),
				// The discovery request emitted by internal/saasquic.
				stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint),
				stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewSoftware("XMesh"), stun.Fingerprint),
				stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewSoftware(strings.Repeat("🌐", 122))),
			} {
				send(t, c, request.Raw)
				receive(t, c, request)
			}
		})
	}
}

func TestUDPReject(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	corrupt := func(raw []byte, i int) []byte {
		b := bytes.Clone(raw)
		b[i] ^= 0x80
		return b
	}
	attr := func(typ stun.AttrType, data []byte) []byte {
		m := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
		m.Add(typ, data)
		return m.Raw
	}
	full := attr(stun.AttrSoftware, []byte(strings.Repeat("🌐", 122)))
	if len(full) != maxRequest {
		t.Fatal("expected full buffer")
	}
	badLength := bytes.Clone(request.Raw)
	binary.BigEndian.PutUint16(badLength[2:], 4)
	badAttr := attr(stun.AttrSoftware, nil)
	binary.BigEndian.PutUint16(badAttr[22:], 8)
	for name, packets := range map[string][][]byte{
		"framing": {
			[]byte("invalid"), request.Raw[:19], corrupt(request.Raw, 0), corrupt(request.Raw, 4), badLength,
			append(bytes.Clone(request.Raw), 0, 0, 0, 0), append(full, make([]byte, 2048)...), badAttr,
		},
		"type": {
			stun.MustBuild(stun.TransactionID, stun.BindingSuccess).Raw,
			stun.MustBuild(stun.TransactionID, stun.BindingError).Raw,
			stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodBinding, stun.ClassIndication)).Raw,
			stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodAllocate, stun.ClassRequest)).Raw,
		},
		"attributes": {
			attr(stun.AttrResponsePort, []byte{0x34, 0x56, 0, 0}), attr(stun.AttrChangeRequest, make([]byte, 4)),
			attr(stun.AttrPadding, make([]byte, 128)), attr(stun.AttrMessageIntegrity, make([]byte, 20)),
			attr(stun.AttrSoftware, []byte{0xff}), attr(stun.AttrSoftware, make([]byte, 128)),
			stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewSoftware("a"), stun.NewSoftware("b")).Raw,
		},
		"fingerprint": {
			attr(stun.AttrFingerprint, []byte{1}),
			corrupt(stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint).Raw, 27),
			stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint, stun.Fingerprint).Raw,
			stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint, stun.NewSoftware("a")).Raw,
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := dial(t, listen(t, "127.0.0.1:0"))
			for _, packet := range packets {
				send(t, c, packet)
			}
			// The valid final request must produce the only response.
			last := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint)
			send(t, c, last.Raw)
			receive(t, c, last)
			if n := countReplies(t, c, time.Now().Add(40*time.Millisecond)); n != 0 {
				t.Fatalf("received %d extra responses", n)
			}
		})
	}
}

func countReplies(t *testing.T, c *net.UDPConn, until time.Time) int {
	t.Helper()
	if err := c.SetReadDeadline(until); err != nil {
		t.Fatal(err)
	}
	var buf [128]byte
	for n := 0; ; n++ {
		if _, err := c.Read(buf[:]); errors.Is(err, os.ErrDeadlineExceeded) {
			return n
		} else if err != nil {
			t.Fatal(err)
		}
	}
}

func TestUDPRateSharedAcrossPorts(t *testing.T) {
	s := listen(t, "127.0.0.1:0")
	a, b := dial(t, s), dial(t, s)
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint)
	start := time.Now()
	for range sourceBurst * 2 {
		send(t, a, request.Raw)
		send(t, b, request.Raw)
	}
	n := countReplies(t, a, time.Now().Add(80*time.Millisecond))
	n += countReplies(t, b, time.Now().Add(80*time.Millisecond))
	if n == 0 || n > sourceBurst+int(time.Since(start).Seconds()*sourceRate) {
		t.Fatalf("got %d replies across two source ports", n)
	}
}

func TestListenAndClose(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, addr := range []string{"", "127.0.0.1:65536"} {
		if closer, err := Listen(ctx, addr); err == nil || closer != nil {
			t.Fatal("invalid address accepted")
		}
	}
	closer, err := Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := closer.(*server)
	addr := s.Addr().String()
	if duplicate, err := Listen(ctx, addr); err == nil {
		duplicate.Close()
		t.Fatal("socket already in use")
	}
	cancel()
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation left the read loop running")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if closer, err := Listen(ctx, addr); !errors.Is(err, context.Canceled) || closer != nil {
		t.Fatal("canceled listen succeeded")
	}
	rebound := listen(t, addr)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := rebound.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	listen(t, addr)
}

func FuzzBinding(f *testing.F) {
	f.Add(stun.MustBuild(stun.TransactionID, stun.BindingRequest).Raw)
	f.Add(stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint).Raw)
	f.Add(stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewSoftware("XMesh")).Raw)
	peer := netip.MustParseAddrPort("[::1]:3478")
	f.Fuzz(func(t *testing.T, raw []byte) {
		res := stun.New()
		if !bindingHeader(raw) || !answer(&stun.Message{Raw: raw}, res, peer) {
			return
		}
		if len(res.Raw) > 52 || len(res.Raw) > len(raw)+24 || !bytes.Equal(res.Raw[8:20], raw[8:20]) || res.Type != stun.BindingSuccess {
			t.Fatal("invalid Binding response")
		}
	})
}
