package saaswire

import "time"

// MetricsEvent is the reply ID of a v2 Agent's periodic resource report.
// Platforms that do not know it ignore the reply.
const MetricsEvent = "event.metrics"

// Bounds shared by the Agent that writes a report and the platform that reads it.
const (
	MaxMetricDisks = 16
	MaxMetricProcs = 8
	MaxMetricJobs  = 64
	maxMetricText  = 128
)

// Metrics is one resource sample of a device. Network figures are rates in
// bytes per second. CPU figures are percentages of the whole machine. Process
// entries carry names only, never command lines, paths or owners.
type Metrics struct {
	CPU       float64      `json:"cpu"`
	Load      []float64    `json:"load,omitempty"`
	MemTotal  uint64       `json:"mem_total"`
	MemUsed   uint64       `json:"mem_used"`
	SwapTotal uint64       `json:"swap_total,omitempty"`
	SwapUsed  uint64       `json:"swap_used,omitempty"`
	Disks     []MetricDisk `json:"disks,omitempty"`
	NetRx     uint64       `json:"net_rx"`
	NetTx     uint64       `json:"net_tx"`
	Uptime    uint64       `json:"uptime,omitempty"`
	Procs     []MetricProc `json:"procs,omitempty"`
	Host      MetricHost   `json:"host"`
	// Jobs is absent when unchanged. An empty list means the device has no
	// job records, for instance after a restart.
	Jobs []CIJob `json:"jobs,omitzero"`
	// SampledAt is set by the platform when the report arrives.
	SampledAt time.Time `json:"sampled_at,omitzero"`
}

type MetricDisk struct {
	Mount string `json:"mount"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
}

type MetricProc struct {
	Name string  `json:"name"`
	CPU  float64 `json:"cpu"`
	Mem  uint64  `json:"mem"`
}

type MetricHost struct {
	OS     string `json:"os,omitempty"`
	Kernel string `json:"kernel,omitempty"`
	Arch   string `json:"arch,omitempty"`
	Chip   string `json:"chip,omitempty"`
	Cores  int    `json:"cores,omitempty"`
}

// Valid rejects reports that a well behaved Agent never sends, so that the
// platform stores bounded and meaningful values only.
func (m Metrics) Valid() bool {
	percent := func(v float64) bool { return v >= 0 && v <= 100 }
	text := func(s string) bool { return len(s) <= maxMetricText }
	if !percent(m.CPU) || len(m.Load) > 3 || m.MemUsed > m.MemTotal || m.SwapUsed > m.SwapTotal ||
		len(m.Disks) > MaxMetricDisks || len(m.Procs) > MaxMetricProcs || len(m.Jobs) > MaxMetricJobs ||
		!text(m.Host.OS) || !text(m.Host.Kernel) || !text(m.Host.Arch) || !text(m.Host.Chip) || m.Host.Cores < 0 || m.Host.Cores > 4096 {
		return false
	}
	for _, l := range m.Load {
		if l < 0 || l > 1e6 {
			return false
		}
	}
	for _, d := range m.Disks {
		if !text(d.Mount) || d.Used > d.Total {
			return false
		}
	}
	for _, p := range m.Procs {
		if !text(p.Name) || p.CPU < 0 || p.CPU > 100 {
			return false
		}
	}
	for _, j := range m.Jobs {
		if j.ID == "" || !text(j.ID) || !text(j.RunnerID) || !text(j.SourceID) || !text(j.SourceName) || !text(j.RunnerName) ||
			!text(j.Provider) || len(j.Target) > 256 || !text(j.Status) || !text(j.StartedAt) || !text(j.FinishedAt) || len(j.LogURL) > 512 {
			return false
		}
	}
	return true
}
