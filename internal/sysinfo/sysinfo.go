// Package sysinfo samples the resources of the machine an Agent runs on.
package sysinfo

import (
	"cmp"
	"context"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Collector keeps the previous counters, so that rates and CPU shares cover the
// time between two samples. It is not safe for concurrent use.
type Collector struct {
	at     time.Time
	rx, tx uint64
	cpu    []cpu.TimesStat
	procs  map[int32]procTime
	host   saaswire.MetricHost
}

type procTime struct {
	created int64
	seconds float64
}

// Sample reads what the operating system allows. A source that fails leaves
// its fields empty instead of failing the whole report.
func (c *Collector) Sample(ctx context.Context) saaswire.Metrics {
	now := time.Now()
	elapsed := now.Sub(c.at).Seconds()
	first := c.at.IsZero()
	c.at = now
	m := saaswire.Metrics{Host: c.hostInfo(ctx)}
	m.CPU = c.cpuPercent(ctx)
	if runtime.GOOS != "windows" {
		if l, err := load.AvgWithContext(ctx); err == nil {
			m.Load = []float64{round(l.Load1), round(l.Load5), round(l.Load15)}
		}
	}
	if v, err := mem.VirtualMemoryWithContext(ctx); err == nil && v.Total > 0 {
		m.MemTotal, m.MemUsed = v.Total, v.Total-min(v.Total, v.Available)
	}
	if s, err := mem.SwapMemoryWithContext(ctx); err == nil {
		m.SwapTotal, m.SwapUsed = s.Total, min(s.Total, s.Used)
	}
	m.Disks = disks(ctx)
	if rx, tx, ok := traffic(ctx); ok {
		if !first && elapsed > 0 && rx >= c.rx && tx >= c.tx {
			m.NetRx, m.NetTx = uint64(float64(rx-c.rx)/elapsed), uint64(float64(tx-c.tx)/elapsed)
		}
		c.rx, c.tx = rx, tx
	}
	if up, err := host.UptimeWithContext(ctx); err == nil {
		m.Uptime = up
	}
	m.Procs = c.topProcs(ctx, elapsed, first)
	return m
}

func (c *Collector) hostInfo(ctx context.Context) saaswire.MetricHost {
	if c.host.OS != "" {
		return c.host
	}
	h := saaswire.MetricHost{Arch: runtime.GOARCH}
	if info, err := host.InfoWithContext(ctx); err == nil {
		h.OS = clip(osName(info.Platform, info.PlatformVersion))
		h.Kernel = clip(info.KernelVersion)
	}
	if info, err := cpu.InfoWithContext(ctx); err == nil && len(info) > 0 {
		h.Chip = clip(strings.TrimSpace(info[0].ModelName))
	}
	if n, err := cpu.CountsWithContext(ctx, true); err == nil {
		h.Cores = n
	}
	if h.Cores == 0 {
		h.Cores = runtime.NumCPU()
	}
	c.host = h
	return h
}

func osName(platform, version string) string {
	switch platform {
	case "darwin":
		platform = "macOS"
	case "ubuntu":
		platform = "Ubuntu"
	case "debian":
		platform = "Debian"
	case "centos":
		platform = "CentOS"
	case "fedora":
		platform = "Fedora"
	case "arch":
		platform = "Arch Linux"
	}
	// Windows reports its product name, which already carries the edition.
	if strings.HasPrefix(platform, "Microsoft ") {
		return strings.TrimPrefix(platform, "Microsoft ")
	}
	return strings.TrimSpace(platform + " " + version)
}

func (c *Collector) cpuPercent(ctx context.Context) float64 {
	now, err := cpu.TimesWithContext(ctx, false)
	if err != nil || len(now) == 0 {
		return 0
	}
	prev := c.cpu
	c.cpu = now
	if len(prev) == 0 {
		return 0
	}
	busy := func(t cpu.TimesStat) (float64, float64) {
		idle := t.Idle + t.Iowait
		// Linux already counts guest time inside user time.
		used := t.User + t.System + t.Nice + t.Irq + t.Softirq + t.Steal
		return used, used + idle
	}
	u0, t0 := busy(prev[0])
	u1, t1 := busy(now[0])
	if t1 <= t0 {
		return 0
	}
	return round(min(100, max(0, (u1-u0)/(t1-t0)*100)))
}

// Pseudo file systems and read only package images say nothing about the
// space the owner can run out of.
var skippedFS = []string{"autofs", "devfs", "devtmpfs", "iso9660", "nsfs", "overlay", "proc", "squashfs", "sysfs", "tmpfs", "udf", "cdfs", "fuse.snapfuse",
	"nfs", "nfs4", "cifs", "smb3", "smbfs", "afpfs", "webdav", "fuse.sshfs", "9p"}
var skippedMounts = []string{"/snap/", "/var/snap/", "/var/lib/docker/", "/var/lib/containers/", "/boot", "/System/Volumes/", "/private/var/vm", "/Library/Developer/"}

// skipped reports a file system whose usage says nothing about space running
// out. The root always counts, even where the system keeps it read only.
func skipped(p disk.PartitionStat) bool {
	return p.Mountpoint != "/" && (slices.Contains(p.Opts, "ro") || slices.Contains(skippedFS, strings.ToLower(p.Fstype)) ||
		slices.ContainsFunc(skippedMounts, func(prefix string) bool { return strings.HasPrefix(p.Mountpoint, prefix) }))
}

func disks(ctx context.Context) []saaswire.MetricDisk {
	parts, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		return nil
	}
	out := []saaswire.MetricDisk{}
	seen := map[string]bool{}
	for _, p := range parts {
		mount := p.Mountpoint
		if skipped(p) || remoteDrive(mount) {
			continue
		}
		// Bind mounts and subvolumes repeat the device they live on.
		if p.Device != "" && seen[p.Device] {
			continue
		}
		path := mount
		// The macOS root is a sealed system snapshot. The data volume shares
		// its container and holds the usage the owner cares about.
		if runtime.GOOS == "darwin" && mount == "/" {
			if u, err := disk.UsageWithContext(ctx, "/System/Volumes/Data"); err == nil && u.Total > 0 {
				path = "/System/Volumes/Data"
			}
		}
		u, err := disk.UsageWithContext(ctx, path)
		if err != nil || u.Used+u.Free == 0 {
			continue
		}
		seen[p.Device] = true
		// Used plus free matches df: blocks reserved for root are left out.
		out = append(out, saaswire.MetricDisk{Mount: clip(mount), Total: u.Used + u.Free, Used: u.Used})
	}
	slices.SortFunc(out, func(a, b saaswire.MetricDisk) int { return cmp.Compare(a.Mount, b.Mount) })
	return out[:min(len(out), saaswire.MaxMetricDisks)]
}

// Loopback, container and tunnel interfaces would count the same bytes twice.
var virtualNICs = []string{"lo", "docker", "veth", "br-", "virbr", "utun", "tun", "tap", "awdl", "llw", "bridge", "gif", "stf", "anpi", "ap1", "wg", "zt", "vethernet", "loopback", "isatap", "teredo", "npcap", "cni", "flannel", "cali"}

func physical(name string) bool {
	name = strings.ToLower(name)
	return name != "" && !slices.ContainsFunc(virtualNICs, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// hardware names the interfaces that have a hardware address. Userspace
// tunnels and VPN adapters carry none, whatever they are called. It returns nil
// where the system does not list interfaces, leaving only the names to go by.
func hardware(ctx context.Context) map[string]bool {
	list, err := net.InterfacesWithContext(ctx)
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for _, n := range list {
		if n.HardwareAddr != "" {
			out[n.Name] = true
		}
	}
	return out
}

func traffic(ctx context.Context) (rx, tx uint64, ok bool) {
	all, err := net.IOCountersWithContext(ctx, true)
	if err != nil {
		return 0, 0, false
	}
	addressed := hardware(ctx)
	for _, n := range all {
		if physical(n.Name) && (addressed == nil || addressed[n.Name]) {
			rx, tx, ok = rx+n.BytesRecv, tx+n.BytesSent, true
		}
	}
	return rx, tx, ok
}

// topProcs returns the busiest processes, then the largest ones. Only names
// leave the machine: command lines often carry tokens and file paths.
func (c *Collector) topProcs(ctx context.Context, elapsed float64, first bool) []saaswire.MetricProc {
	list, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return nil
	}
	cores := float64(max(1, c.host.Cores))
	next := make(map[int32]procTime, len(list))
	type row struct {
		p   *process.Process
		cpu float64
		mem uint64
	}
	rows := make([]row, 0, len(list))
	for _, p := range list {
		if ctx.Err() != nil {
			return nil
		}
		// PID 0 is the idle task on Windows and would always lead.
		if p.Pid == 0 {
			continue
		}
		r := row{p: p}
		if info, err := p.MemoryInfoWithContext(ctx); err == nil && info != nil {
			r.mem = info.RSS
		}
		if t, err := p.TimesWithContext(ctx); err == nil && t != nil {
			created, _ := p.CreateTimeWithContext(ctx)
			now := procTime{created, t.User + t.System}
			next[p.Pid] = now
			if old, ok := c.procs[p.Pid]; ok && !first && elapsed > 0 && old.created == created {
				r.cpu = min(100, max(0, (now.seconds-old.seconds)/elapsed/cores*100))
			}
		}
		rows = append(rows, r)
	}
	c.procs = next
	slices.SortFunc(rows, func(a, b row) int { return cmp.Or(cmp.Compare(round(b.cpu), round(a.cpu)), cmp.Compare(b.mem, a.mem)) })
	out := []saaswire.MetricProc{}
	for _, r := range rows {
		if len(out) == 5 {
			break
		}
		name, err := r.p.NameWithContext(ctx)
		if err != nil || name == "" {
			continue
		}
		out = append(out, saaswire.MetricProc{Name: clip(name), CPU: round(r.cpu), Mem: r.mem})
	}
	return out
}

func round(v float64) float64 { return math.Round(v*10) / 10 }

// clip keeps a value within the wire limit without splitting a character.
func clip(s string) string {
	s = strings.ToValidUTF8(s, "")
	for len(s) > 120 {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}
