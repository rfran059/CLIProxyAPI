//go:build windows && cgo

package main

import (
	"net"
	"strconv"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GetExtendedTcpTable and the owner-PID table classes are not in
// golang.org/x/sys/windows, so resolve them directly from iphlpapi.dll.

const (
	afInet              = 2
	afInet6             = 23
	tcpTableOwnerPIDAll = 5 // TCP_TABLE_OWNER_PID_ALL
)

var (
	iphlpapiOnce            sync.Once
	procGetExtendedTcpTable *windows.LazyProc
	iphlpapiOK              bool
)

// loadIphlpapi resolves iphlpapi.dll ONLY through the Windows
// system-directory-only loader (LOAD_LIBRARY_SEARCH_SYSTEM32 via
// windows.NewLazySystemDLL); it does NOT consult SystemRoot or any environment
// path. Fails closed if the DLL or procedure cannot be resolved. This loader
// gates whether the caller's Authorization header may be forwarded.
func loadIphlpapi() bool {
	iphlpapiOnce.Do(func() {
		dll := windows.NewLazySystemDLL("iphlpapi.dll")
		if err := dll.Load(); err != nil {
			return
		}
		proc := dll.NewProc("GetExtendedTcpTable")
		if err := proc.Find(); err != nil {
			return
		}
		procGetExtendedTcpTable = proc
		iphlpapiOK = true
	})
	return iphlpapiOK
}

// ownedLoopbackEndpoints returns every concrete-loopback LISTEN endpoint
// ("127.x.y.z:port" or "[::1]:port") owned by pid, from both address
// families. ok=false when either family cannot be enumerated completely
// (callers then fail closed).
func ownedLoopbackEndpoints(pid uint32) ([]string, bool) {
	if pid == 0 {
		return nil, false
	}
	var out []string
	for _, fam := range []uint32{afInet, afInet6} {
		buf, ok := enumerateOneFamily(fam)
		if !ok {
			return nil, false
		}
		cands, okCands := collectListenersChecked(buf, pid, fam)
		if !okCands {
			return nil, false
		}
		out = append(out, cands...)
	}
	return out, true
}

// establishedServerOwned reports whether the OS connection table contains an
// ESTABLISHED row whose LOCAL endpoint is the dialed server endpoint
// (serverEndpoint) and whose REMOTE endpoint is our dialer's local endpoint
// (clientLocal), owned by pid. That row is the SERVER-side socket of this
// connection: it proves the accepted socket receiving Authorization belongs
// to this CPA process, not merely that our own client socket does.
func establishedServerOwned(clientLocal, serverEndpoint string, pid uint32) bool {
	if pid == 0 || clientLocal == "" || serverEndpoint == "" {
		return false
	}
	for _, fam := range []uint32{afInet, afInet6} {
		buf, ok := enumerateOneFamily(fam)
		if !ok {
			return false
		}
		if establishedServerOwnedInTable(buf, pid, fam, clientLocal, serverEndpoint) {
			return true
		}
	}
	return false
}

func establishedServerOwnedInTable(table []byte, pid uint32, family uint32, clientLocal, serverEndpoint string) bool {
	// Server-side row: local == serverEndpoint, remote == clientLocal, pid == pid.
	wantLocal := serverEndpoint
	wantRemote := clientLocal
	if pid == 0 || len(table) < 4 {
		return false
	}
	if family != afInet && family != afInet6 {
		return false
	}
	rowSize := 24
	if family == afInet6 {
		rowSize = 56
	}
	count := *(*uint32)(unsafe.Pointer(&table[0]))
	// Validate the FULL declared table up front: a matching row must never be
	// accepted when later rows declared by count are missing or truncated.
	if count > uint32((len(table)-4)/rowSize) {
		return false
	}
	if family == afInet {
		// MIB_TCPROW_OWNER_PID: State(4) LocalAddr(4) LocalPort(4)
		// RemoteAddr(4) RemotePort(4) PID(4) = 24 bytes.
		const rowSize4 = 24
		offset := 4
		for i := uint32(0); i < count; i++ {
			row := offset + int(i)*rowSize4
			if row+rowSize4 > len(table) {
				return false
			}
			state := *(*uint32)(unsafe.Pointer(&table[row]))
			if state != 5 { // MIB_TCP_STATE_ESTAB
				continue
			}
			rowPID := *(*uint32)(unsafe.Pointer(&table[row+20]))
			if rowPID != pid {
				continue
			}
			laddr := *(*uint32)(unsafe.Pointer(&table[row+4]))
			lport := decodePort(table[row+8 : row+12])
			raddr := *(*uint32)(unsafe.Pointer(&table[row+12]))
			rport := decodePort(table[row+16 : row+20])
			lip := net.IPv4(byte(laddr), byte(laddr>>8), byte(laddr>>16), byte(laddr>>24))
			rip := net.IPv4(byte(raddr), byte(raddr>>8), byte(raddr>>16), byte(raddr>>24))
			if net.JoinHostPort(lip.String(), strconv.Itoa(lport)) == wantLocal &&
				net.JoinHostPort(rip.String(), strconv.Itoa(rport)) == wantRemote {
				return true
			}
		}
		return false
	}
	// AF_INET6 MIB_TCP6ROW_OWNER_PID: LocalAddr(16) LocalScopeId(4)
	// LocalPort(4) RemoteAddr(16) RemoteScopeId(4) RemotePort(4) State(4)
	// OwningPid(4) = 56 bytes.
	const rowSize6 = 56
	offset := 4
	for i := uint32(0); i < count; i++ {
		row := offset + int(i)*rowSize6
		if row+rowSize6 > len(table) {
			return false
		}
		state := *(*uint32)(unsafe.Pointer(&table[row+48]))
		if state != 5 {
			continue
		}
		rowPID := *(*uint32)(unsafe.Pointer(&table[row+52]))
		if rowPID != pid {
			continue
		}
		lipBytes := table[row : row+16]
		lport := decodePort(table[row+20 : row+24])
		ripBytes := table[row+24 : row+40]
		rport := decodePort(table[row+44 : row+48])
		lip := net.IP(append([]byte(nil), lipBytes...))
		rip := net.IP(append([]byte(nil), ripBytes...))
		if net.JoinHostPort(lip.String(), strconv.Itoa(lport)) == wantLocal &&
			net.JoinHostPort(rip.String(), strconv.Itoa(rport)) == wantRemote {
			return true
		}
	}
	return false
}

func enumerateOneFamily(fam uint32) ([]byte, bool) {
	if !loadIphlpapi() {
		return nil, false
	}
	for attempt := 0; attempt < 4; attempt++ {
		var size uint32
		r, _, _ := procGetExtendedTcpTable.Call(
			0,
			uintptr(unsafe.Pointer(&size)),
			1, // bOrder = TRUE
			uintptr(fam),
			uintptr(tcpTableOwnerPIDAll),
			0,
		)
		if r != 0 && r != 122 {
			return nil, false
		}
		if size == 0 {
			return nil, false
		}
		buf := make([]byte, size)
		r, _, _ = procGetExtendedTcpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			1,
			uintptr(fam),
			uintptr(tcpTableOwnerPIDAll),
			0,
		)
		if r == 122 { // grew: retry with fresh size
			continue
		}
		if r != 0 {
			return nil, false
		}
		if uint32(len(buf)) < size {
			return nil, false
		}
		return buf[:size], true
	}
	return nil, false
}
