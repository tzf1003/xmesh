package saasquic

import (
	"net/netip"
	"testing"
)

func TestSettingsSTUNPolicy(t *testing.T) {
	if ManagedSTUN("off") != "" || ManagedSTUN("") != "" {
		t.Fatal("disabled discovery")
	}
	loop := &Endpoint{loop: true}
	lan := &Endpoint{nets: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")}}
	for _, tc := range []struct {
		ep     *Endpoint
		server string
	}{{loop, "127.0.0.1:3478"}, {loop, "[::1]:3478"}, {lan, "10.20.0.1:3478"}} {
		if _, err := tc.ep.stunRefresh(tc.server); err != nil {
			t.Fatal(tc.server, err)
		}
		if _, err := tc.ep.stunRefresh(ManagedSTUN(tc.server)); err == nil {
			t.Fatal(tc.server)
		}
	}
	for _, v := range []string{"192.0.2.2:3478", "[2001:db8::1]:3478", "[fe80::1]:3478", "100.64.1.10:3478"} {
		if _, err := lan.stunRefresh(ManagedSTUN(v)); err == nil {
			t.Fatal(v)
		}
	}
	// Parsing only. No DNS lookup or packets are needed to validate the policy.
	for _, v := range []string{"stun.example.org:3478", "1.1.1.1:3478", "[2606:4700:4700::1111]:3478"} {
		if _, err := lan.stunRefresh(ManagedSTUN(v)); err != nil {
			t.Fatal(v, err)
		}
	}
}
