//go:build windows

package delegateguard

import (
	"encoding/binary"
	"net/netip"
	"testing"
	"unsafe"
)

func Test_MatchTCPTableRows(t *testing.T) {
	if unsafe.Sizeof(mibTCPRowOwnerPID{}) != 24 {
		t.Fatalf("unexpected mibTCPRowOwnerPID size: %d", unsafe.Sizeof(mibTCPRowOwnerPID{}))
	}
	if unsafe.Sizeof(mibTCP6RowOwnerPID{}) != 56 {
		t.Fatalf("unexpected mibTCP6RowOwnerPID size: %d", unsafe.Sizeof(mibTCP6RowOwnerPID{}))
	}

	// Empty and truncated buffers must fail safely.
	if matchTCPTableRows(nil, func(*mibTCPRowOwnerPID) bool { return true }) {
		t.Fatal("nil buffer must not match")
	}
	if matchTCPTableRows([]byte{1, 0, 0, 0, 1, 2}, func(*mibTCPRowOwnerPID) bool { return true }) {
		t.Fatal("truncated IPv4 table must not match")
	}

	// Build a valid IPv4 table with one entry: 127.0.0.1:51234 -> 127.0.0.1:8080, pid 4242.
	buf4 := make([]byte, 4+24)
	binary.LittleEndian.PutUint32(buf4[:4], 1)
	row4 := (*mibTCPRowOwnerPID)(unsafe.Pointer(&buf4[4]))
	row4.state = 5
	row4.localAddr = [4]byte{127, 0, 0, 1}
	binary.BigEndian.PutUint16(row4.localPort[:2], 51234)
	row4.remoteAddr = [4]byte{127, 0, 0, 1}
	binary.BigEndian.PutUint16(row4.remotePort[:2], 8080)
	row4.pid = 4242

	wantClient4 := netip.MustParseAddrPort("127.0.0.1:51234")
	wantServer4 := netip.MustParseAddrPort("127.0.0.1:8080")
	var gotPID4 uint32
	if !matchTCPTableRows(buf4, func(row *mibTCPRowOwnerPID) bool {
		l, r := tcpRowEndpoints4(row)
		if l == wantClient4 && r == wantServer4 {
			gotPID4 = row.pid
			return true
		}
		return false
	}) || gotPID4 != 4242 {
		t.Fatalf("IPv4 match failed, got pid=%d", gotPID4)
	}

	// Build a valid IPv6 table with an IPv4-mapped loopback entry: ::ffff:127.0.0.1:51235 -> ::1:8443, pid 7331.
	buf6 := make([]byte, 4+56)
	binary.LittleEndian.PutUint32(buf6[:4], 1)
	row6 := (*mibTCP6RowOwnerPID)(unsafe.Pointer(&buf6[4]))
	row6.localAddr = netip.MustParseAddr("::ffff:127.0.0.1").As16()
	binary.BigEndian.PutUint16(row6.localPort[:2], 51235)
	row6.remoteAddr = netip.MustParseAddr("::1").As16()
	binary.BigEndian.PutUint16(row6.remotePort[:2], 8443)
	row6.state = 5
	row6.pid = 7331

	wantClient6 := netip.MustParseAddrPort("127.0.0.1:51235")
	wantServer6 := netip.MustParseAddrPort("[::1]:8443")
	var gotPID6 uint32
	if !matchTCPTableRows(buf6, func(row *mibTCP6RowOwnerPID) bool {
		l, r := tcpRowEndpoints6(row)
		if l == wantClient6 && r == wantServer6 {
			gotPID6 = row.pid
			return true
		}
		return false
	}) || gotPID6 != 7331 {
		t.Fatalf("IPv6 match failed, got pid=%d", gotPID6)
	}
}
