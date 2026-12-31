package saasagent

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
	"github.com/tzf1003/xmesh/internal/sysinfo"
)

const (
	metricsEvery = 30 * time.Second
	// Rates and CPU shares need two readings. A connection settles before the
	// first one, and the first report follows the second, so a freshly connected
	// device does not look empty for long.
	metricsSettle = 2 * time.Second
)

// metricsSource keeps the previous counters across reconnects. A connection
// that is closing can overlap with its successor, hence the lock.
type metricsSource struct {
	sync.Mutex
	collector sysinfo.Collector
}

// sample reads the machine off the connection's goroutine. Some system queries
// ignore cancellation, and closing a connection must not wait for them.
func (s *Service) sample(ctx context.Context) (saaswire.Metrics, bool) {
	out := make(chan saaswire.Metrics, 1)
	go func() {
		s.metrics.Lock()
		defer s.metrics.Unlock()
		if ctx.Err() == nil {
			out <- s.metrics.collector.Sample(ctx)
		}
	}()
	select {
	case m := <-out:
		return m, true
	case <-ctx.Done():
		return saaswire.Metrics{}, false
	}
}

// reportMetrics sends the resource report until the connection ends. Job
// records travel only when they changed, and always on a new connection.
func (s *Service) reportMetrics(ctx context.Context, send func(saaswire.Reply)) {
	wait := time.NewTimer(metricsSettle)
	defer wait.Stop()
	var sent string
	primed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
		m, ok := s.sample(ctx)
		if !ok {
			return
		}
		if !primed {
			primed = true
			wait.Reset(metricsSettle)
			continue
		}
		if s.ci != nil {
			// A closing manager returns nil, which says nothing about the jobs.
			if jobs := s.ci.Jobs(); jobs != nil {
				jobs = jobs[:min(len(jobs), saaswire.MaxMetricJobs)]
				if raw, err := json.Marshal(jobs); err == nil && string(raw) != sent {
					m.Jobs, sent = jobs, string(raw)
				}
			}
		}
		if raw, err := json.Marshal(m); err == nil && ctx.Err() == nil && m.Valid() && len(raw) <= saaswire.MaxMessage-256 {
			send(saaswire.Reply{ID: saaswire.MetricsEvent, Result: raw})
		}
		wait.Reset(metricsEvery)
	}
}
