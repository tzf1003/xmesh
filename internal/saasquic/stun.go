package saasquic

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/stun/v3"
)

var errSTUN = errors.New("STUN 服务地址无效")

func (e *Endpoint) startDiscovery(server string) error {
	var refresh func()
	if server != "" {
		var err error
		refresh, err = e.stunRefresh(server)
		if err != nil {
			return err
		}
	}
	e.wg.Go(func() {
		// Initial discovery must never delay the management or relay connection.
		if refresh != nil {
			refresh()
		}
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		next := time.Now().Add(20 * time.Second)
		for {
			select {
			case <-e.ctx.Done():
				return
			case now := <-ticker.C:
				e.expireUnused(now)
				changed := !e.loop && e.updateNetworks(localNetworks(false))
				if refresh != nil && (changed || !time.Now().Before(next)) {
					next = time.Now().Add(20 * time.Second)
					refresh()
				}
			}
		}
	})
	return nil
}

// ManagedSTUN distinguishes an owner-supplied public service from a trusted
// private deployment's local setting. The marker stays inside the process.
func ManagedSTUN(server string) string {
	if server == "off" || server == "" {
		return ""
	}
	return "public-stun:" + server
}

func (e *Endpoint) stunRefresh(server string) (func(), error) {
	server, managed := strings.CutPrefix(server, "public-stun:")
	allowed := func(ip netip.Addr) bool {
		return (!managed || publicIP(ip)) && e.allowedIP(ip)
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(server, "stun:"))
	n, perr := strconv.ParseUint(port, 10, 16)
	if err != nil || perr != nil || n == 0 || host == "" || len(host) > 253 || strings.ContainsAny(host, "/?#@% ") {
		return nil, errSTUN
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !allowed(ip) {
			return nil, errSTUN
		}
	} else if e.loop && !strings.EqualFold(host, "localhost") {
		return nil, errSTUN
	}

	// A bounded background round leaves local candidates usable during DNS and packet loss.
	return func() {
		ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return
		}
		var wg sync.WaitGroup
		for _, s := range e.sockets {
			for _, ip := range ips {
				// Resolver results may use the IPv4-mapped form even for A records.
				ip = ip.Unmap()
				if s == e.socket(ip) && allowed(ip) {
					server := netip.AddrPortFrom(ip, uint16(n))
					wg.Go(func() { e.discover(ctx, s, server) })
					break
				}
			}
		}
		wg.Wait()
	}, nil
}

func (e *Endpoint) discover(ctx context.Context, s *socket, server netip.AddrPort) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint)
	var buf [1500]byte
	// quic-go starts dispatching non-QUIC packets on the first read. Enable
	// this before writing so a fast local STUN reply cannot be dropped.
	ready, stop := context.WithCancel(ctx)
	stop()
	s.tr.ReadNonQUICPacket(ready, buf[:])
	// Retry the same transaction on the QUIC socket. A lost initial pair
	// should not cost an entire refresh period on a newly started Agent.
	for _, timeout := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, time.Second} {
		if ctx.Err() != nil {
			return
		}
		if _, err := s.tr.WriteTo(request.Raw, net.UDPAddrFromAddrPort(server)); err != nil {
			return
		}
		wait, cancel := context.WithTimeout(ctx, timeout)
		for wait.Err() == nil {
			n, from, err := s.tr.ReadNonQUICPacket(wait, buf[:])
			if err != nil {
				break
			}
			if udpAddress(from) != server {
				continue
			}
			mapped := e.mapping(buf[:n], request, server.Addr().Is4())
			if mapped.IsValid() {
				cancel()
				e.mu.Lock()
				s.mapped, s.expires = mapped, time.Now().Add(45*time.Second)
				e.mu.Unlock()
				return
			}
		}
		cancel()
	}
}

func (e *Endpoint) mapping(raw []byte, req *stun.Message, v4 bool) netip.AddrPort {
	msg := stun.Message{Raw: raw}
	var mapped stun.XORMappedAddress
	if msg.Decode() != nil || int(msg.Length)+20 != len(raw) || msg.Type != stun.BindingSuccess || msg.TransactionID != req.TransactionID ||
		msg.Contains(stun.AttrFingerprint) && stun.Fingerprint.Check(&msg) != nil || mapped.GetFrom(&msg) != nil || mapped.Port < 1024 {
		return netip.AddrPort{}
	}
	ip, ok := netip.AddrFromSlice(mapped.IP)
	if !ok || ip.Is4() != v4 || !e.allowedIP(ip) || !e.loop && !publicIP(ip) {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(ip, uint16(mapped.Port))
}
