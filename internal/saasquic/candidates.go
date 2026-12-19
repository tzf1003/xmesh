package saasquic

import (
	"context"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

// MaxCandidates bounds both an advertisement and a single authorized offer.
const MaxCandidates = 8

type loopbackKey struct{}

// WithLoopback restricts New to 127.0.0.1 and ::1 for same-machine tests.
// Use it on both endpoints. It also confines STUN to the loopback interface.
func WithLoopback(ctx context.Context) context.Context {
	return context.WithValue(ctx, loopbackKey{}, true)
}

var (
	loop4     = netip.MustParseAddr("127.0.0.1")
	loop6     = netip.IPv6Loopback()
	overlayV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	// Windows adapter aliases and numbered Linux interfaces.
	overlayNIC = regexp.MustCompile(`(?i)^tailscale(?:[0-9]+|[ _-].*)?$`)
)

func physicalInterface(i net.Interface) bool {
	if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 ||
		i.Flags&(net.FlagBroadcast|net.FlagMulticast) == 0 || overlayNIC.MatchString(i.Name) {
		return false
	}
	name := strings.ToLower(i.Name)
	for _, prefix := range []string{"utun", "tun", "tap", "wg", "wireguard", "zerotier", "docker", "veth", "vmnet", "vboxnet", "br-", "awdl", "llw"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// Keep the interface address as well as its prefix. Private peers must be
// on a directly connected subnet. Host routes never authorize a whole LAN.
func localNetworks(loop bool) []netip.Prefix {
	if loop {
		return []netip.Prefix{netip.PrefixFrom(loop4, 32), netip.PrefixFrom(loop6, 128)}
	}
	var nets []netip.Prefix
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if !physicalInterface(i) {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err == nil && p.Bits() > 0 && (private(p.Addr()) || publicIP(p.Addr())) {
				nets = append(nets, p)
			}
		}
	}
	slices.SortFunc(nets, func(a, b netip.Prefix) int {
		if cmp := a.Addr().Compare(b.Addr()); cmp != 0 {
			return cmp
		}
		return b.Bits() - a.Bits()
	})
	return slices.Compact(nets)
}

// Replace the complete snapshot at once. Wildcard sockets remain bound as
// interfaces change. A path whose source network disappeared needs a new dial.
func (e *Endpoint) updateNetworks(nets []netip.Prefix) bool {
	e.mu.Lock()
	if slices.Equal(e.nets, nets) {
		e.mu.Unlock()
		return false
	}
	var stale []*Conn
	for c := range e.active {
		ip := udpAddress(c.q.RemoteAddr()).Addr()
		stillLocal := slices.ContainsFunc(e.nets, func(p netip.Prefix) bool {
			return p.Addr().Is4() == ip.Is4() && slices.Contains(nets, p)
		})
		if !stillLocal || !e.allowedOn(nets, ip) {
			stale = append(stale, c)
			delete(e.active, c)
		}
	}
	e.nets = nets
	for _, s := range e.sockets {
		s.mapped, s.expires = netip.AddrPort{}, time.Time{}
	}
	e.mu.Unlock()
	for _, c := range stale {
		c.Close()
	}
	return true
}

func private(ip netip.Addr) bool {
	return ip.IsPrivate() && ip.Zone() == "" && !ip.Is4In6() && !overlayV6.Contains(ip)
}

func (e *Endpoint) allowedIP(ip netip.Addr) bool {
	e.mu.Lock()
	nets := e.nets
	e.mu.Unlock()
	return e.allowedOn(nets, ip)
}

func (e *Endpoint) allowedOn(nets []netip.Prefix, ip netip.Addr) bool {
	if e.loop {
		return ip == loop4 || ip == loop6
	}
	if !private(ip) && !publicIP(ip) {
		return false
	}
	for _, p := range nets {
		if !p.Contains(ip) {
			continue
		}
		if ip.Is4() && p.Bits() < 31 {
			// Subnet and directed broadcast addresses are not peers.
			return ip != p.Masked().Addr() && p.Contains(ip.Next())
		}
		return true
	}
	return publicIP(ip)
}

func path(ip netip.Addr) string {
	if ip.Is6() {
		return "ipv6"
	}
	if ip.IsPrivate() || ip.IsLoopback() {
		return "lan"
	}
	return "udp"
}

func priority(ip netip.Addr) int {
	if ip.IsPrivate() || ip.IsLoopback() {
		return 0
	}
	if ip.Is6() {
		return 1
	}
	return 2
}

func order(list []netip.AddrPort) {
	slices.SortStableFunc(list, func(a, b netip.AddrPort) int {
		return priority(a.Addr()) - priority(b.Addr())
	})
}

func (e *Endpoint) socket(ip netip.Addr) *socket {
	for _, s := range e.sockets {
		if s.local.Addr().Is4() == ip.Is4() {
			return s
		}
	}
	return nil
}

// Candidates returns a fresh snapshot. Reserve space for confirmed STUN
// mappings even on machines with many local addresses.
func (e *Endpoint) Candidates() []string {
	if e.ctx.Err() != nil {
		return nil
	}
	var list []netip.AddrPort
	e.mu.Lock()
	nets := e.nets
	for _, s := range e.sockets {
		if time.Now().Before(s.expires) {
			list = append(list, s.mapped)
		}
	}
	e.mu.Unlock()
	for _, p := range nets {
		ip := p.Addr()
		if s := e.socket(ip); s != nil && e.allowedOn(nets, ip) {
			ap := netip.AddrPortFrom(ip, s.local.Port())
			if !slices.Contains(list, ap) {
				list = append(list, ap)
			}
		}
		if len(list) == MaxCandidates {
			break
		}
	}
	order(list)
	out := make([]string, len(list))
	for i, ap := range list {
		out[i] = ap.String()
	}
	return out
}

// Only accept literal addresses from the authenticated signaling response.
// Discard unsupported paths without expanding ranges, names or port lists.
func (e *Endpoint) targets(candidates []string) []netip.AddrPort {
	if len(candidates) > MaxCandidates {
		return nil
	}
	var list []netip.AddrPort
	for _, raw := range candidates {
		if len(raw) > 64 {
			continue
		}
		ap, err := netip.ParseAddrPort(raw)
		if err != nil || ap.Port() < 1024 || !e.allowedIP(ap.Addr()) || e.socket(ap.Addr()) == nil || slices.Contains(list, ap) {
			continue
		}
		list = append(list, ap)
	}
	order(list)
	return list
}
