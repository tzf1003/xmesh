//go:build windows

package delegateguard

import (
	"encoding/binary"
	"net"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tcpTableOwnerPIDAll = 5
	maxTCPTableSize     = 10 << 20
)

var (
	modKernel32         = windows.NewLazySystemDLL("kernel32.dll")
	isProcessInJob      = modKernel32.NewProc("IsProcessInJob")
	modIphlpapi         = windows.NewLazySystemDLL("iphlpapi.dll")
	getExtendedTCPTable = modIphlpapi.NewProc("GetExtendedTcpTable")
)

func supportsTreeSampling() bool { return false }

func selfProcessGroupAndSession(int) (int, uintptr) { return 0, 0 }

// refreshLocked is a no-op on Windows because Job Objects enforce tree membership in the kernel.
func (g *Guard) refreshLocked() []struct{} { return nil }

func connPeerPID(c net.Conn) (int, bool) {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, false
	}
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(windows.Handle(f.Fd()), &pid); err != nil || pid == 0 {
		return 0, false
	}
	return int(pid), true
}

func (g *Guard) isDelegatedPID(pid int) bool {
	if pid <= 0 || pid == g.selfPID {
		return false
	}
	g.mu.RLock()
	if _, ok := g.roots[pid]; ok {
		g.mu.RUnlock()
		return true
	}
	handles := make([]uintptr, 0, len(g.handles))
	for h := range g.handles {
		handles = append(handles, h)
	}
	if len(handles) == 0 && len(g.roots) == 0 {
		g.mu.RUnlock()
		return false
	}
	// Check job membership while holding RLock so Finish cannot close any job handle concurrently.
	if len(handles) > 0 {
		proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err == nil {
			defer windows.CloseHandle(proc)
			for _, h := range handles {
				var member int32
				if ok, _, _ := isProcessInJob.Call(uintptr(proc), h, uintptr(unsafe.Pointer(&member))); ok != 0 && member != 0 {
					g.mu.RUnlock()
					return true
				}
			}
		}
	}
	roots := make(map[int]bool, len(g.roots))
	for r := range g.roots {
		roots[r] = true
	}
	g.mu.RUnlock()

	if len(roots) > 0 {
		return isDescendantSnapshotWindows(pid, g.selfPID, roots)
	}
	return false
}

func isDescendantSnapshotWindows(pid, selfPID int, roots map[int]bool) bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snap)
	parents := map[int]int{}
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		parents[int(entry.ProcessID)] = int(entry.ParentProcessID)
	}
	cur := pid
	for steps := 0; steps < len(parents)+1 && cur > 0 && cur != selfPID; steps++ {
		if roots[cur] {
			return true
		}
		parent, ok := parents[cur]
		if !ok || parent == cur {
			break
		}
		cur = parent
	}
	return false
}

type mibTCPRowOwnerPID struct {
	state      uint32
	localAddr  [4]byte
	localPort  [4]byte
	remoteAddr [4]byte
	remotePort [4]byte
	pid        uint32
}

type mibTCP6RowOwnerPID struct {
	localAddr   [16]byte
	localScope  uint32
	localPort   [4]byte
	remoteAddr  [16]byte
	remoteScope uint32
	remotePort  [4]byte
	state       uint32
	pid         uint32
}

func getExtendedTCPTableBuf(family uint32) ([]byte, error) {
	var size uint32
	var buf []byte
	for {
		var ptr unsafe.Pointer
		if len(buf) > 0 {
			ptr = unsafe.Pointer(&buf[0])
		}
		ret, _, _ := getExtendedTCPTable.Call(
			uintptr(ptr),
			uintptr(unsafe.Pointer(&size)),
			0,
			uintptr(family),
			tcpTableOwnerPIDAll,
			0,
		)
		if ret == 0 {
			if int(size) > len(buf) || size < 4 {
				return nil, windows.ERROR_INSUFFICIENT_BUFFER
			}
			return buf[:size], nil
		}
		if ret != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, windows.Errno(ret)
		}
		if size > maxTCPTableSize || size < 4 {
			return nil, windows.ERROR_INSUFFICIENT_BUFFER
		}
		buf = make([]byte, size)
	}
}

func matchTCPTableRows[T any](buf []byte, match func(*T) bool) bool {
	if len(buf) < 4 {
		return false
	}
	numEntries := binary.LittleEndian.Uint32(buf[:4])
	if numEntries == 0 {
		return false
	}
	var zero T
	rowSize := unsafe.Sizeof(zero)
	avail := (len(buf) - 4) / int(rowSize)
	if int(numEntries) > avail {
		return false
	}
	rows := unsafe.Slice((*T)(unsafe.Pointer(&buf[4])), int(numEntries))
	for i := range rows {
		if match(&rows[i]) {
			return true
		}
	}
	return false
}

func tcpRowEndpoints4(row *mibTCPRowOwnerPID) (local, remote netip.AddrPort) {
	return netip.AddrPortFrom(netip.AddrFrom4(row.localAddr), binary.BigEndian.Uint16(row.localPort[:2])),
		netip.AddrPortFrom(netip.AddrFrom4(row.remoteAddr), binary.BigEndian.Uint16(row.remotePort[:2]))
}

func tcpRowEndpoints6(row *mibTCP6RowOwnerPID) (local, remote netip.AddrPort) {
	return netip.AddrPortFrom(netip.AddrFrom16(row.localAddr).Unmap(), binary.BigEndian.Uint16(row.localPort[:2])),
		netip.AddrPortFrom(netip.AddrFrom16(row.remoteAddr).Unmap(), binary.BigEndian.Uint16(row.remotePort[:2]))
}

func (g *Guard) isDelegatedTCP(localAddr, remoteAddr string) bool {
	server, client, ok := parseTCPPair(localAddr, remoteAddr)
	if !ok {
		return false
	}
	if buf, err := getExtendedTCPTableBuf(windows.AF_INET); err == nil {
		if matchTCPTableRows(buf, func(row *mibTCPRowOwnerPID) bool {
			l, r := tcpRowEndpoints4(row)
			return l == client && r == server && g.isDelegatedPID(int(row.pid))
		}) {
			return true
		}
	}
	if buf, err := getExtendedTCPTableBuf(windows.AF_INET6); err == nil {
		if matchTCPTableRows(buf, func(row *mibTCP6RowOwnerPID) bool {
			l, r := tcpRowEndpoints6(row)
			return l == client && r == server && g.isDelegatedPID(int(row.pid))
		}) {
			return true
		}
	}
	return false
}
