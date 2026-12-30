package sysinfo

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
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

func TestOnlyFillableDisksAreReported(t *testing.T) {
	for _, c := range []struct {
		mount, fs, opts string
		skip            bool
	}{
		{"/", "ext4", "rw", false}, {"/", "apfs", "ro", false}, {"/data", "xfs", "rw", false}, {"C:", "NTFS", "rw", false},
		{"/opt/image", "ext4", "ro", true}, {"/snap/core/1", "squashfs", "ro", true}, {"/run", "tmpfs", "rw", true}, {"/boot/efi", "vfat", "rw", true},
		{"/mnt/share", "cifs", "rw", true}, {"/Volumes/nas", "smbfs", "rw", true}, {"/", "nfs4", "rw", false},
	} {
		if got := skipped(disk.PartitionStat{Mountpoint: c.mount, Fstype: c.fs, Opts: []string{c.opts}}); got != c.skip {
			t.Errorf("skipped(%s %s %s) = %v", c.mount, c.fs, c.opts, got)
		}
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
