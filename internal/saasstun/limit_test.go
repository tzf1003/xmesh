package saasstun

import (
	"net/netip"
	"testing"
	"time"
)

func TestSourceBudgets(t *testing.T) {
	now := time.Now()
	for _, pair := range [][2]string{
		{"192.0.2.1:4000", "[::ffff:192.0.2.1]:5000"},
		{"[2001:db8:77::1]:4000", "[2001:db8:77::ffff]:5000"},
	} {
		l := newLimits()
		a, b := netip.MustParseAddrPort(pair[0]), netip.MustParseAddrPort(pair[1])
		for range sourceBurst {
			if !l.allow(now, a) {
				t.Fatal("burst refused")
			}
		}
		if l.allow(now, b) || len(l.sources) != 1 {
			t.Fatalf("expected %s and %s to share a bucket", a, b)
		}
		if !l.allow(now, netip.MustParseAddrPort("[2001:db8:88::1]:4000")) {
			t.Fatal("unrelated network refused")
		}
		refill := now.Add(time.Second / sourceRate)
		if !l.allow(refill, b) || l.allow(refill, a) {
			t.Fatal("expected one new token")
		}
	}
}

func sourceFor(i int) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 18, byte(i >> 8), byte(i)}), 4000)
}

func TestGlobalBudget(t *testing.T) {
	now := time.Now()
	l := newLimits()
	for i := range totalBurst {
		if !l.allow(now, sourceFor(i)) {
			t.Fatal("initial global burst refused")
		}
	}
	if l.allow(now, sourceFor(totalBurst)) || len(l.sources) != totalBurst {
		t.Fatal("exhausted global budget admitted new source")
	}
	if !l.allow(now.Add(time.Second/totalRate), sourceFor(totalBurst)) {
		t.Fatal("global budget failed to recover")
	}
}

func TestSourceTableBound(t *testing.T) {
	l := newLimits()
	now := time.Now()
	for _, peer := range []string{"0.0.0.0:3456", "[::]:3456", "[ff02::1]:3456", "224.0.0.1:3456", "255.255.255.255:3456", "192.0.2.1:0"} {
		if l.allow(now, netip.MustParseAddrPort(peer)) {
			t.Fatalf("unexpected source %s", peer)
		}
	}
	if len(l.sources) != 0 {
		t.Fatal("invalid sources consumed slots")
	}
	for i := range maxSources {
		if !l.allow(now, sourceFor(i)) {
			t.Fatalf("source %d refused", i)
		}
		now = now.Add(time.Second / totalRate)
	}
	if l.allow(now, sourceFor(maxSources)) || len(l.sources) != maxSources || !l.allow(now, sourceFor(0)) {
		t.Fatal("a full table must preserve existing source limits")
	}
	if !l.allow(now.Add(sourceTTL), sourceFor(maxSources)) || len(l.sources) != 1 {
		t.Fatal("expired sources were not reclaimed")
	}
}
