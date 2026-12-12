//go:build windows && cgo

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// GetExtendedTcpTable and the owner-PID table classes are not in
// golang.org/x/sys/windows (verified against v0.49.0), so resolve them
// directly from iphlpapi.dll. This is the documented Win32 API for
// enumerating TCP connections by owning process.

const (
	afInet     = 2
	afInet6    = 23
	tcpTableOwnerPIDAll = 5 // TCP_TABLE_OWNER_PID_ALL
)

var (
	iphlpapi = syscall.NewLazyDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
)

// selfAddressWin returns this process's loopback listener address
// ("127.0.0.1:<port>") or "" when none is found.
//
// Ambiguity fails closed ACROSS families too: eligible candidates are
// collected from both AF_INET and AF_INET6 tables; unless exactly one
// distinct concrete-loopback endpoint exists in total, "" is returned
// and no credential-bearing request is ever made. Enumeration must
// SUCCEED for BOTH families (bounded retries on buffer growth);
// any unresolved enumeration error fails closed with "" — a partial
// scan can never prove single-candidate unambiguity.
func init() { enumerateTcpTablesFn = enumerateTcpTables }

func selfAddressWin(pid uint32) string {
	tables, ok := enumerateTcpTablesFn()
	if !ok {
		debugLog("selfaddr: enumeration incomplete (fail closed)", nil)
		return ""
	}
	return selectSingleCandidate(pid, tables)
}

// selfAddressWithTables is the production aggregation path with an
// injected enumeration result, exported for tests: it must never
// invoke a credential-bearing callback on incomplete enumeration.
func selfAddressWithTables(pid uint32, tables map[uint32][]byte, ok bool) string {
	if !ok {
		return ""
	}
	return selectSingleCandidate(pid, tables)
}

// enumerateTcpTables fetches both family tables with bounded retries
// (the table can grow between sizing and fill). ok=false when either
// family cannot be enumerated completely.
func enumerateTcpTables() (map[uint32][]byte, bool) {
	out := make(map[uint32][]byte, 2)
	for _, fam := range []uint32{afInet, afInet6} {
		buf, ok := enumerateOneFamily(fam)
		if !ok {
			return nil, false
		}
		out[fam] = buf
	}
	return out, true
}

func enumerateOneFamily(fam uint32) ([]byte, bool) {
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
		debugLog(fmt.Sprintf("selfaddr: fam=%d size-call r=%d size=%d attempt=%d", fam, r, size, attempt), nil)
		// Size call must report insufficient-buffer (122) or success
		// with a usable size; anything else is an enumeration failure.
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
		debugLog(fmt.Sprintf("selfaddr: fam=%d fill-call r=%d size=%d attempt=%d", fam, r, size, attempt), nil)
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

// selectSingleCandidate lives in plugin_intercept.go (shared cgo file)
// so its regressions compile and run on non-Windows cgo builds too.
