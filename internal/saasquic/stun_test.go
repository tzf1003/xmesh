package saasquic

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/pion/stun/v3"
)

func udpFixture(t *testing.T, ip netip.Addr) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip.AsSlice()})
	if err != nil {
		if ip.Is6() {
			t.Skip("IPv6 unavailable")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(3 * time.Second))
	return c
}

func TestSTUNPunchAndQUICSharePort(t *testing.T) {
	for _, ip := range []netip.Addr{loop4, loop6} {
		t.Run(ip.String(), func(t *testing.T) {
			ctx := testContext(t)
			server, other := udpFixture(t, ip), udpFixture(t, ip)
			observed := make(chan netip.AddrPort, 1)
			go func() {
				defer close(observed)
				var buf [1024]byte
				n, addr, err := server.ReadFromUDP(buf[:])
				if err != nil {
					return
				}
				req := stun.Message{Raw: buf[:n]}
				if req.Decode() != nil || req.Type != stun.BindingRequest || stun.Fingerprint.Check(&req) != nil {
					return
				}
				id := stun.NewTransactionIDSetter(req.TransactionID)
				wrong := stun.XORMappedAddress{IP: addr.IP, Port: 12345}
				// A different source with the right transaction, then the right
				// source with a different transaction, must both be ignored.
				other.WriteToUDP(stun.MustBuild(id, stun.BindingSuccess, wrong).Raw, addr)
				server.WriteToUDP(stun.MustBuild(stun.TransactionID, stun.BindingSuccess, wrong).Raw, addr)
				mapped := stun.XORMappedAddress{IP: addr.IP, Port: addr.Port}
				server.WriteToUDP(stun.MustBuild(id, stun.BindingSuccess, mapped, stun.Fingerprint).Raw, addr)
				observed <- udpAddress(addr)
			}()
			a := endpoint(t, ctx, server.LocalAddr().String())
			seen := <-observed
			if !seen.IsValid() || !slices.Contains(a.Candidates(), seen.String()) {
				t.Fatal("STUN request or candidate missing")
			}
			var mapped netip.AddrPort
			for until := time.Now().Add(time.Second); time.Now().Before(until); {
				a.mu.Lock()
				mapped = a.socket(ip).mapped
				a.mu.Unlock()
				if mapped.IsValid() {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if seen != mapped {
				t.Fatalf("mapped address %v differs from observed %v", mapped, seen)
			}
			addr := server.LocalAddr().String()
			a.Punch(ctx, []string{addr, addr, "invalid"})
			for range 3 {
				var buf [1024]byte
				n, from, err := server.ReadFromUDP(buf[:])
				msg := stun.Message{Raw: buf[:n]}
				if err != nil || udpAddress(from) != seen || msg.Decode() != nil || msg.Type != stun.NewType(stun.MethodBinding, stun.ClassIndication) {
					t.Fatal("unexpected UDP punch", err)
				}
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			a.Punch(cancelled, []string{addr})
			server.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			if n, _, _ := server.ReadFromUDP(make([]byte, 1500)); n != 0 {
				t.Fatal("duplicate or canceled punch")
			}
			b := endpoint(t, ctx, "")
			x, y := pair(t, ctx, a, b, []string{b.socket(ip).local.String()})
			if udpAddress(y.q.RemoteAddr()) != seen {
				t.Fatal("QUIC used a different source port")
			}
			echo(t, ctx, x, y, 2)
		})
	}
}

func TestSTUNMappingPolicy(t *testing.T) {
	e := &Endpoint{}
	req := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	for _, tc := range []struct {
		ip    string
		port  int
		valid bool
	}{
		{"1.1.1.1", 41000, true}, {"1.1.1.1", 0, false}, {"127.0.0.1", 41000, false},
		{"100.70.0.1", 41000, false}, {"10.2.3.4", 41000, false}, {"2001:4860:4860::8888", 41000, false},
	} {
		response := stun.MustBuild(stun.NewTransactionIDSetter(req.TransactionID), stun.BindingSuccess,
			stun.XORMappedAddress{IP: net.ParseIP(tc.ip), Port: tc.port}, stun.Fingerprint)
		if e.mapping(response.Raw, req, true).IsValid() != tc.valid {
			t.Error("unexpected mapping", tc.ip)
		}
		response.Raw[len(response.Raw)-1] ^= 1
		if e.mapping(response.Raw, req, true).IsValid() {
			t.Error("invalid fingerprint")
		}
	}
}

func TestSTUNDiscoveryRetriesLostInitialPair(t *testing.T) {
	ctx := testContext(t)
	server := udpFixture(t, loop4)
	a := endpoint(t, ctx, server.LocalAddr().String())
	var transaction [stun.TransactionIDSize]byte
	var remote netip.AddrPort
	for attempt := 0; attempt < 3; attempt++ {
		var buf [1024]byte
		n, addr, err := server.ReadFromUDP(buf[:])
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt+1, err)
		}
		req := stun.Message{Raw: buf[:n]}
		if req.Decode() != nil || req.Type != stun.BindingRequest || stun.Fingerprint.Check(&req) != nil {
			t.Fatal("invalid binding request")
		}
		if attempt == 0 {
			transaction = req.TransactionID
			remote = udpAddress(addr)
		}
		if udpAddress(addr) != remote || transaction != req.TransactionID {
			t.Fatal("mapping retry changed socket or transaction")
		}
		if attempt < 2 {
			continue
		}
		mapped := stun.XORMappedAddress{IP: addr.IP, Port: addr.Port}
		if _, err := server.WriteToUDP(stun.MustBuild(stun.NewTransactionIDSetter(transaction), stun.BindingSuccess, mapped, stun.Fingerprint).Raw, addr); err != nil {
			t.Fatal(err)
		}
	}
	for until := time.Now().Add(time.Second); time.Now().Before(until); {
		a.mu.Lock()
		got := a.socket(loop4).mapped
		a.mu.Unlock()
		if got == remote {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("third response did not restore a mapping")
}
