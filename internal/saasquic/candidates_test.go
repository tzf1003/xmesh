package saasquic

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestCandidatePolicy(t *testing.T) {
	const lan = net.FlagUp | net.FlagBroadcast | net.FlagMulticast
	for _, name := range []string{"Tailscale", "tailscale0", "tailscale12", "Tailscale Tunnel", "utun2", "wg0", "tun0", "veth123", "docker0"} {
		if physicalInterface(net.Interface{Name: name, Flags: lan}) {
			t.Error("advertised virtual interface", name)
		}
	}
	if !physicalInterface(net.Interface{Name: "Wi-Fi", Flags: lan}) || physicalInterface(net.Interface{Name: "Ethernet"}) ||
		physicalInterface(net.Interface{Name: "custom", Flags: lan | net.FlagPointToPoint}) || physicalInterface(net.Interface{Name: "anonymous", Flags: net.FlagUp}) {
		t.Fatal("interface state")
	}
	e := &Endpoint{ctx: t.Context(), nets: []netip.Prefix{netip.MustParsePrefix("192.168.10.3/24"), netip.MustParsePrefix("fd00::a/64")},
		sockets: []*socket{{local: netip.MustParseAddrPort("0.0.0.0:40300")}, {local: netip.MustParseAddrPort("[::]:40301")}}}
	for _, dest := range []string{
		"", "localhost:3000", "host.example:3000", "192.168.10.2:0", "192.168.10.2:53", "192.168.10.0:3030", "192.168.10.255:3030",
		"192.168.11.3:9000", "10.0.0.1:9000", "0.0.0.0:3030", "127.0.0.1:3030", "[::1]:3030", "[::ffff:1.1.1.1]:3030",
		"100.64.0.1:3000", "100.127.255.255:9000", "[fd7a:115c:a1e0::1]:3000", "[fd00::2%en0]:3030", "[fe80::1]:3030",
		"169.254.169.254:3000", "224.0.0.1:5000", "[ff02::1]:5000", "[2001:db8::1]:5000", "[2002::1]:5000", "192.0.2.1:5000",
		"203.0.113.1:5000", "198.18.0.1:5000", "[64:ff9b::1]:5000", "255.255.255.255:5000",
	} {
		if len(e.targets([]string{dest})) != 0 {
			t.Errorf("unexpected target %s", dest)
		}
	}
	list := []string{"1.1.1.1:41000", "192.168.10.8:41000", "1.1.1.1:41000", "[2606:4700::1]:41000", "[fd00::b]:41000"}
	got := e.targets(list)
	if len(got) != 4 || got[0].String() != list[1] || got[1].String() != list[4] || got[2].String() != list[3] || got[3].String() != list[0] {
		t.Fatal("unexpected candidate order", got)
	}
	if len(e.targets(slices.Repeat(list, 2))) != 0 {
		t.Fatal("accepted oversized offer")
	}
	loop := endpoint(t, testContext(t), "")
	if len(loop.targets(list)) != 0 || len(loop.targets([]string{"127.0.0.2:5000"})) != 0 {
		t.Fatal("loopback endpoint accepted an external candidate")
	}
}

func TestNetworkChange(t *testing.T) {
	s := &socket{local: netip.MustParseAddrPort("0.0.0.0:45123"), mapped: netip.MustParseAddrPort("1.1.1.1:52124"), expires: time.Now().Add(time.Minute)}
	e := &Endpoint{ctx: t.Context(), nets: []netip.Prefix{netip.MustParsePrefix("192.168.10.3/24")}, sockets: []*socket{s}}
	if e.updateNetworks(slices.Clone(e.nets)) || len(e.Candidates()) != 2 {
		t.Fatal("mapping lost despite unchanged interfaces")
	}
	if !e.updateNetworks([]netip.Prefix{netip.MustParsePrefix("192.168.11.5/24")}) || !slices.Equal(e.Candidates(), []string{"192.168.11.5:45123"}) {
		t.Fatal("stale interface or mapping advertised", e.Candidates())
	}
	if e.allowedIP(netip.MustParseAddr("192.168.10.5")) || !e.allowedIP(netip.MustParseAddr("192.168.11.6")) {
		t.Fatal("stale private candidate policy")
	}
	s.mapped = netip.MustParseAddrPort("1.1.1.1:52124")
	s.expires = time.Now().Add(-time.Second)
	if len(e.Candidates()) != 1 {
		t.Fatal("expired mapping advertised")
	}
}

func TestLocalInterfaceQUIC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := endpoint(t, ctx, ""), endpoint(t, ctx, "")
	for _, raw := range b.Candidates() {
		ip := netip.MustParseAddrPort(raw).Addr()
		if ip.IsLoopback() || overlayV6.Contains(ip) {
			t.Fatal("unexpected local candidate")
		}
		if ip.Is4() && ip.IsPrivate() {
			x, y := pair(t, ctx, a, b, []string{raw})
			if x.Path() != "lan" {
				t.Fatal("wrong path", x.Path())
			}
			echo(t, ctx, x, y, 2)
			return
		}
	}
	t.Skip("no local LAN IPv4 interface")
}

func TestDialCancellation(t *testing.T) {
	ctx := testContext(t)
	sink := udpFixture(t, loop4)
	a := endpoint(t, ctx, "")
	deadline, stop := context.WithTimeout(ctx, 60*time.Millisecond)
	defer stop()
	if _, err := a.Dial(deadline, identity(t).ID, []string{sink.LocalAddr().String()}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("dial did not time out", err)
	}
	if len(a.dialing) != 0 {
		t.Fatal("unfinished dial after timeout")
	}
}
