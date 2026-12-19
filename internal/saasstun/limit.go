package saasstun

import (
	"net/netip"
	"time"

	"golang.org/x/time/rate"
)

const (
	sourceRate  = 8
	sourceBurst = 16
	totalRate   = 512
	totalBurst  = 1024
	maxSources  = 4096
	sourceTTL   = 30 * time.Second
)

type source struct {
	bucket *rate.Limiter
	last   time.Time
}

// Only the packet loop accesses this table. Charging before attribute decoding
// also bounds work on malformed requests with plausible STUN headers.
type limits struct {
	total     *rate.Limiter
	sources   map[netip.Addr]source
	nextSweep time.Time
}

func newLimits() *limits {
	return &limits{total: rate.NewLimiter(totalRate, totalBurst), sources: make(map[netip.Addr]source)}
}

func (l *limits) allow(now time.Time, peer netip.AddrPort) bool {
	ip := peer.Addr().Unmap()
	if peer.Port() == 0 || !(ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
		return false
	}
	// Group IPv6 privacy addresses on one /64. IPv4-mapped addresses and
	// different source ports share the same IPv4 budget.
	if ip.Is6() {
		ip = netip.PrefixFrom(ip, 64).Masked().Addr()
	}
	if !now.Before(l.nextSweep) {
		for key, src := range l.sources {
			if now.Sub(src.last) >= sourceTTL {
				delete(l.sources, key)
			}
		}
		l.nextSweep = now.Add(5 * time.Second)
	}
	src, found := l.sources[ip]
	if found && !src.bucket.AllowN(now, 1) || !found && len(l.sources) >= maxSources {
		return false
	}
	if !l.total.AllowN(now, 1) {
		return false
	}
	if !found {
		src.bucket = rate.NewLimiter(sourceRate, sourceBurst)
		src.bucket.AllowN(now, 1)
	}
	src.last = now
	l.sources[ip] = src
	return true
}
