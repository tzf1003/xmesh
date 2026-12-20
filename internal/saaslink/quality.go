package saaslink

import (
	"time"

	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// PathStats describes the most recent direct path for the selected peer.
// Ticket RTT includes the control plane, so it is never a QUIC RTT sample.
type PathStats struct {
	Quality        string  `json:"quality,omitempty"`
	QUICRTT        int64   `json:"quic_rtt_ms"`
	Jitter         int64   `json:"jitter_ms"`
	LossPct        float64 `json:"loss_pct"`
	SampledPackets uint64  `json:"sampled_packets"`
	Stall          int64   `json:"stall_ms"`
	RetryAfter     int64   `json:"retry_after_ms"`
}

type qualityLimits struct {
	rtt, jitter, backoff, maximum time.Duration
	loss                          float64
}

func thresholds(c saaswire.Config) qualityLimits {
	rtt, jitter, loss, backoff, maximum := c.QualityLimits()
	return qualityLimits{rtt: time.Duration(rtt) * time.Millisecond, jitter: time.Duration(jitter) * time.Millisecond, loss: float64(loss), backoff: time.Duration(backoff) * time.Millisecond, maximum: time.Duration(maximum) * time.Millisecond}
}

type pathHealth struct {
	limits   qualityLimits
	stats    PathStats
	baseline saasquic.Quality
	bad      int
	delay    time.Duration
	next     time.Time
	reason   string
}

func (h *pathHealth) backoff(now time.Time, reason string) {
	if h.limits.maximum == 0 {
		h.limits = thresholds(saaswire.Config{})
	}
	h.delay = min(h.limits.maximum, max(h.limits.backoff, 2*h.delay))
	h.next = now.Add(h.delay)
	h.reason = reason
	h.stats.Quality = "cooldown"
}

func (h *pathHealth) connected(q saasquic.Quality) {
	// Keep the failure backoff across successful handshakes. Only a usable
	// data path clears it, otherwise a flapping peer wins every probe.
	h.baseline = q
	h.bad = 0
	h.stats = PathStats{Quality: "healthy"}
	h.reason = ""
	h.next = time.Time{}
	h.latency(q)
}

func (h *pathHealth) latency(q saasquic.Quality) {
	h.stats.QUICRTT = q.RTT.Milliseconds()
	h.stats.Jitter = q.Jitter.Milliseconds()
}

// Sample at stream selection and completion. Accumulate small samples and count
// each packet at most once, even if many concurrent streams close together.
func (h *pathHealth) observe(q saasquic.Quality) bool {
	h.latency(q)
	if q.Sent < h.baseline.Sent {
		h.baseline = q
		return false
	}
	n := q.Sent - h.baseline.Sent
	if n < 12 {
		return false
	}
	// QUIC can reclassify a previously lost packet after a late ACK.
	lost := min(n, max(h.baseline.Lost, q.Lost)-h.baseline.Lost)
	h.baseline = q
	h.stats.SampledPackets = n
	h.stats.LossPct = float64(lost) * 100 / float64(n)
	severe := n >= 32 && h.stats.LossPct >= 25 || q.RTT >= 2*time.Second
	if h.limits.maximum == 0 {
		h.limits = thresholds(saaswire.Config{})
	}
	poor := h.stats.LossPct >= h.limits.loss || q.RTT >= h.limits.rtt || q.Jitter >= h.limits.jitter
	if poor {
		h.bad++
		h.stats.Quality = "degraded"
	} else {
		h.bad = 0
		h.delay = 0
		h.stats.Quality = "healthy"
	}
	return severe || h.bad >= 2
}

// Leave room for target-side ticket redemption. Bound a dead direct path
// independently from the progress timeout on a live bulk transfer.
func ticketWait(q saasquic.Quality) time.Duration {
	return min(8*time.Second, 3*time.Second+4*q.RTT+8*q.Jitter)
}
func stallWait(q saasquic.Quality) time.Duration {
	return min(24*time.Second, 8*time.Second+12*q.RTT+24*q.Jitter)
}
