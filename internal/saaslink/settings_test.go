package saaslink

import (
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestSettingsNetworkSnapshots(t *testing.T) {
	var n Network
	defaults := timeouts{signal: 12 * time.Second, direct: 3 * time.Second, relay: 10 * time.Second, quality: qualityLimits{rtt: 750 * time.Millisecond, jitter: 250 * time.Millisecond, loss: 8, backoff: 15 * time.Second, maximum: 5 * time.Minute}}
	if got := n.limits(); got != defaults {
		t.Fatal(got)
	}
	custom := saaswire.Config{SignalTimeoutMS: 1000, DirectTimeoutMS: 250, RelayTimeoutMS: 1200, StallTimeoutMS: 4000, MaxRTTMS: 300, MaxJitterMS: 30, MaxLossPct: 3, BackoffMS: 1200, MaxBackoffMS: 3000}
	want := timeouts{signal: time.Second, direct: 250 * time.Millisecond, relay: 1200 * time.Millisecond, stall: 4 * time.Second, quality: qualityLimits{rtt: 300 * time.Millisecond, jitter: 30 * time.Millisecond, loss: 3, backoff: 1200 * time.Millisecond, maximum: 3 * time.Second}}
	n.Configure(custom)
	if got := n.limits(); got != want {
		t.Fatal(got)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 500 {
			n.Configure(custom)
			n.Configure(saaswire.Config{})
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 1000 {
				if got := n.limits(); got != defaults && got != want {
					t.Errorf("partial network update: %+v", got)
					return
				}
			}
		})
	}
	wg.Wait()
	if got := n.limits(); got != defaults {
		t.Fatal(got)
	}
}

func TestSettingsQuality(t *testing.T) {
	var n Network
	n.Configure(saaswire.Config{MaxRTTMS: 300, MaxJitterMS: 30, MaxLossPct: 3, BackoffMS: 1200, MaxBackoffMS: 3000})
	for _, q := range []saasquic.Quality{{RTT: 300 * time.Millisecond}, {Jitter: 30 * time.Millisecond}, {Lost: 1}} {
		h := pathHealth{limits: n.limits().quality}
		q.Sent = 25
		if h.observe(q) || h.stats.Quality != "degraded" {
			t.Fatal(h.stats)
		}
		q.Sent *= 2
		q.Lost *= 2
		if !h.observe(q) {
			t.Fatal(h.stats)
		}
		now := time.Now()
		for _, ms := range []int{1200, 2400, 3000, 3000} {
			h.backoff(now, "weak_network")
			if h.next.Sub(now) != time.Duration(ms)*time.Millisecond {
				t.Fatal(h.next.Sub(now))
			}
		}
		h.connected(q)
		if h.observe(saasquic.Quality{Sent: 75, Lost: q.Lost}) || h.delay != 0 || h.stats.Quality != "healthy" {
			t.Fatal(h.stats)
		}
	}
}
