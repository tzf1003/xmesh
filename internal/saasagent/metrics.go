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
	// Rates and CPU shares need two readings. The first report follows quickly
	// so a freshly connected device does not look empty.
	metricsSettle = 2 * time.Second
)

// metricsSource keeps the previous counters across reconnects. A connection
// that is closing can overlap with its successor, hence the lock.
type metricsSource struct {
	sync.Mutex
	collector sysinfo.Collector
}

func (s *Service) sample(ctx context.Context) saaswire.Metrics {
	s.metrics.Lock()
	defer s.metrics.Unlock()
	return s.metrics.collector.Sample(ctx)
}

// reportMetrics sends the resource report until the connection ends. Job
// records travel only when they changed, and always on a new connection.
func (s *Service) reportMetrics(ctx context.Context, send func(saaswire.Reply)) {
	s.sample(ctx)
	wait := time.NewTimer(metricsSettle)
	defer wait.Stop()
	var sent string
	for {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
		m := s.sample(ctx)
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
