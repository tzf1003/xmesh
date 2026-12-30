package sysinfo

import (
	"context"
	"runtime"
	"testing"
	"time"
)

func TestSampleReportsThisMachine(t *testing.T) {
	c := &Collector{}
	c.Sample(context.Background())
	for stop := time.Now().Add(200 * time.Millisecond); time.Now().Before(stop); {
	}
	m := c.Sample(context.Background())
	if !m.Valid() {
		t.Fatalf("invalid report: %+v", m)
	}
	if m.MemTotal == 0 || m.Host.Cores == 0 || m.Uptime == 0 || len(m.Disks) == 0 || len(m.Procs) == 0 {
		t.Fatalf("missing fields on %s: %+v", runtime.GOOS, m)
	}
}

func TestVirtualInterfacesAreNotCounted(t *testing.T) {
	for name, want := range map[string]bool{"eth0": true, "en0": true, "Ethernet": true, "wlp2s0": true,
		"lo": false, "docker0": false, "veth12ab": false, "utun3": false, "vEthernet (WSL)": false, "Loopback Pseudo-Interface 1": false} {
		if physical(name) != want {
			t.Errorf("physical(%q) = %v", name, !want)
		}
	}
}
