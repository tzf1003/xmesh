package hostaccount

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

type retryAfter time.Duration

func (retryAfter) Error() string { return "rate_limited" }

// Keep short sliding windows in memory. Expiration and a hard cap bound the
// space consumed by requests for arbitrary (including nonexistent) addresses.
type limiter struct {
	mu        sync.Mutex
	expires   map[string][]time.Time
	nextSweep time.Time
}

func (l *limiter) take(now time.Time, key string, maxCount int, window time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.expires == nil {
		l.expires = make(map[string][]time.Time)
	}
	if !now.Before(l.nextSweep) {
		for k, times := range l.expires {
			if !now.Before(times[len(times)-1]) {
				delete(l.expires, k)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	times := l.expires[key]
	if times == nil && len(l.expires) >= 16384 {
		return retryAfter(l.nextSweep.Sub(now))
	}
	for len(times) > 0 && !now.Before(times[0]) {
		times = times[1:]
	}
	if len(times) >= maxCount {
		return retryAfter(times[0].Sub(now))
	}
	l.expires[key] = append(times, now.Add(window))
	return nil
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.expires, key)
}

// Only trust the socket peer. A trusted proxy adapter can set RemoteAddr after
// verifying its upstream. Client-supplied forwarding headers are ignored here.
func peerIP(remote string) string {
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	if addr, err := netip.ParseAddr(remote); err == nil {
		return addr.Unmap().String()
	}
	return "unknown"
}
