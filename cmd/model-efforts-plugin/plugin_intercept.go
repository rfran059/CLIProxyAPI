//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type rpcResponseInterceptRequest struct {
	pluginapi.ResponseInterceptRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func handleResponseIntercept(request []byte) ([]byte, error) {
	// Fail-open everywhere: any problem means "return the response untouched".
	pass := func() ([]byte, error) { return okEnvelope(pluginapi.ResponseInterceptResponse{}) }

	if len(request) == 0 {
		debugLog("intercept: empty request", nil)
		return pass()
	}
	var req rpcResponseInterceptRequest
	if err := json.Unmarshal(request, &req); err != nil {
		debugLog("intercept: unmarshal request", err)
		return pass()
	}
	debugLog("intercept: kind="+req.Kind, nil)
	if req.Kind != pluginapi.ResponseInterceptKindModelList {
		// Empty Kind means an older host; fall back to body-shape detection
		// below instead of refusing outright.
		if req.Kind != "" {
			return pass()
		}
	}
	if req.StatusCode != 0 && req.StatusCode != http.StatusOK {
		return pass()
	}
	if len(req.Body) == 0 || len(req.Body) > maxInterceptBodySize {
		return pass()
	}
	// Recursion guard: grok-shell requests already receive levels from CPA.
	// Never fetch-and-rewrite our own twin response.
	if isGrokShellUA(req.RequestHeaders.Get("User-Agent")) {
		return pass()
	}

	ctx := context.Background()
	levels, errFetch := pluginState.fetchLevels(ctx, cloneHeader(req.RequestHeaders), req.HostCallbackID)
	if errFetch != nil || len(levels) == 0 {
		debugLog("intercept: fetch levels", errFetch)
		return pass()
	}
	debugLog("intercept: levels fetched", nil)
	rewritten, changed := mergeReasoningEfforts(req.Body, levels)
	if !changed || len(rewritten) == 0 {
		debugLog("intercept: merge no-change", nil)
		return pass()
	}
	debugLog("intercept: rewritten", nil)
	return okEnvelope(pluginapi.ResponseInterceptResponse{Body: rewritten})
}

func isGrokShellUA(ua string) bool {
	return strings.Contains(strings.ToLower(ua), "grok-shell")
}

func cloneHeader(h http.Header) http.Header {
	if h == nil {
		return http.Header{}
	}
	out := make(http.Header, len(h))
	for k, values := range h {
		copied := make([]string, len(values))
		copy(copied, values)
		out[k] = copied
	}
	return out
}

// --- levels source: live twin fetch from CPA itself ---

// selfAddress discovers this process's own loopback listener from the OS
// connection table: the twin fetch must reach CPA itself, and neither the
// interceptor request (headers carry no Host — Go strips it) nor any host
// callback exposes CPA's bind address. This reads only our own process's
// connections and matches by PID, so it works at any port on a CONCRETE
// loopback bind (127.0.0.1 or another 127.x, or native ::1), with no
// configuration and no hardcoded values. Wildcard-only binds (0.0.0.0 /
// ::) are intentionally NOT eligible — see parseListener.
// Returns "" on any failure; callers fail open.
// selfAddressFn is indirected for tests (discovery-failure regression).
// Production wiring is selfAddress.
var selfAddressFn = selfAddress

func selfAddress() string {
	pid := uint32(os.Getpid())
	debugLog(fmt.Sprintf("selfaddr: own pid=%d", pid), nil)
	return selfAddressWin(pid)
}

// parseListener scans a GetExtendedTcpTable buffer for a LISTEN-state row
// owned by pid and bound to a CONCRETE loopback address. Port bytes in
// the table are stored big-endian per documentation.
//
// Address preservation (security): the returned address is the VERIFIED
// listener's own concrete loopback address in its own family — IPv4
// loopback stays as bound (127.0.0.1 or another 127.x), IPv6 ::1 stays
// [::1]. Wildcard binds (0.0.0.0 / ::) are REJECTED: a wildcard row
// proves ownership of the wildcard bind, not of a concrete loopback
// endpoint, and substituting a loopback address could reach a
// different listener. IPv4-mapped IPv6 rows (::ffff:a.b.c.d) are
// likewise REJECTED (net.IP.String renders them as dotted IPv4,
// silently switching family). Anything else (non-loopback concrete
// binds, ambiguous rows) is rejected. pid==0 is rejected outright:
// there is no any-PID fallback.
//
// Port decoding (verified against live rows): dwLocalPort's first two
// memory bytes are the 16-bit network-order port (00 87 -> 135,
// 01 bd -> 445); the remaining bytes are zero. See decodePort.
//
// Debug aid: when MODEL_EFFORTS_DEBUG is set, the first few LISTEN rows
// (pid, decoded port) are logged so layout mismatches are visible.
// decodePort reads the 16-bit network-order port from bytes [0],[1] of a
// dwLocalPort DWORD as stored by GetExtendedTcpTable (verified live:
// 00 87 00 00 -> 135, 01 bd 00 00 -> 445). Input must be at least 2 bytes.
func decodePort(b []byte) int {
	if len(b) < 2 {
		return 0
	}
	return int(b[0])<<8 | int(b[1])
}

func parseListener(table []byte, pid uint32, family uint32) string {
	// Exact-PID invariant is enforced HERE, not only by callers: a zero
	// pid is never a wildcard match. (Earlier any-PID fallback removed.)
	if pid == 0 {
		return ""
	}
	candidates, ok := collectListenersChecked(table, pid, family)
	if !ok {
		return ""
	}
	// Ambiguity fails closed: with >1 distinct eligible endpoints we
	// cannot prove which one is CPA's model-list server, so no
	// credential-bearing request is made at all.
	if len(candidates) != 1 {
		return ""
	}
	return candidates[0]
}

// collectListenersChecked is the production collector: it rejects
// PID 0, unsupported families, and truncated/inconsistent tables
// (declared row count exceeding the buffer) BEFORE returning any
// candidates — a partial scan can never look unambiguous.
func collectListenersChecked(table []byte, pid uint32, family uint32) ([]string, bool) {
	if pid == 0 {
		return nil, false
	}
	if family != 2 && family != 23 {
		return nil, false
	}
	if len(table) < 4 {
		return nil, false
	}
	count := *(*uint32)(unsafe.Pointer(&table[0]))
	rowSize := uint32(56)
	if family == 2 {
		rowSize = 24
	}
	needed := 4 + int(count)*int(rowSize)
	if needed > len(table) {
		return nil, false // truncated/inconsistent: fail closed
	}
	return collectListeners(table, pid, family), true
}

// collectListeners returns every eligible concrete-loopback listener
// address (host:port) for pid in this table/family.
func collectListeners(table []byte, pid uint32, family uint32) []string {
	if len(table) < 4 {
		return nil
	}
	count := *(*uint32)(unsafe.Pointer(&table[0]))
	const afInet = 2
	if family == afInet {
		// MIB_TCPROW_OWNER_PID: State(4) LocalAddr(4) LocalPort(4) RemoteAddr(4) RemotePort(4) PID(4) = 24 bytes.
		const rowSize = 24
		offset := 4
		listenSeen := 0
		var out []string
		for i := uint32(0); i < count; i++ {
			row := offset + int(i)*rowSize
			if row+rowSize > len(table) {
				break
			}
			state := *(*uint32)(unsafe.Pointer(&table[row]))
			if state != 2 { // MIB_TCP_STATE_LISTEN
				continue
			}
			rowPID := *(*uint32)(unsafe.Pointer(&table[row+20]))
			if listenSeen < 8 {
				debugLog(fmt.Sprintf("selfaddr: listen row pid=%d port=%d", rowPID, decodePort(table[row+8:row+12])), nil)
				listenSeen++
			}
			if rowPID != pid {
				continue
			}
			port := decodePort(table[row+8 : row+12])
			if port == 0 {
				continue
			}
			addr := *(*uint32)(unsafe.Pointer(&table[row+4]))
			ip := net.IPv4(byte(addr), byte(addr>>8), byte(addr>>16), byte(addr>>24))
			// Concrete loopback ONLY: wildcard (0.0.0.0) rejected —
			// ownership of a wildcard bind does not verify a concrete
			// loopback endpoint.
			if ip.IsLoopback() {
				host := ip.String()
				out = append(out, net.JoinHostPort(host, fmt.Sprint(port)))
			}
		}
		return out
	}
	// AF_INET6 MIB_TCP6ROW_OWNER_PID (tcpmib.h):
	// LocalAddr(16) LocalScopeId(4) LocalPort(4) RemoteAddr(16)
	// RemoteScopeId(4) RemotePort(4) State(4) OwningPid(4) = 56 bytes.
	// Note: state is LAST, unlike the v4 row where it is first.
	const rowSize6 = 56
	offset := 4
	var out []string
	for i := uint32(0); i < count; i++ {
		row := offset + int(i)*rowSize6
		if row+rowSize6 > len(table) {
			break
		}
		state := *(*uint32)(unsafe.Pointer(&table[row+48]))
		if state != 2 {
			continue
		}
		rowPID := *(*uint32)(unsafe.Pointer(&table[row+52]))
		if rowPID != pid {
			continue
		}
		port := decodePort(table[row+20 : row+24])
		if port == 0 {
			continue
		}
		// LocalAddr bytes: native loopback ::1 ONLY.
		// IPv4-mapped rows (::ffff:a.b.c.d) are REJECTED: net.IP.String()
		// renders them as dotted IPv4, silently switching family.
		addrBytes := table[row : row+16]
		isLoopback := len(addrBytes) == 16 && addrBytes[15] == 1
		for j := 0; j < 15; j++ {
			if addrBytes[j] != 0 {
				isLoopback = false
				break
			}
		}
		if isLoopback {
			ip := net.IP(append([]byte(nil), addrBytes...))
			host := ip.String()
			out = append(out, net.JoinHostPort(host, fmt.Sprint(port)))
		}
	}
	return out
}


// Address families for GetExtendedTcpTable (shared with
// selfaddr_windows.go via afInet/afInet6 there; these aliases keep the
// aggregation logic platform-independent for non-Windows test builds).
const (
	afInetConst  = 2
	afInet6Const = 23
)

// enumerateTcpTablesFn is the injectable enumeration boundary for
// tests (sizing/fill failures, exhausted retries, one-family failure).
// Platform files assign the production implementation in init():
// selfaddr_windows.go (real enumeration) / selfaddr_other.go (nil).
var enumerateTcpTablesFn func() (map[uint32][]byte, bool)

// selectSingleCandidate aggregates eligible listeners across families
// and returns the sole candidate, or "" on any ambiguity/failure.
// Injectable for tests: production passes real enumerated tables.
// Lives here (shared cgo file) so its regressions compile and run on
// non-Windows cgo builds too; selfaddr_windows.go only enumerates.
func selectSingleCandidate(pid uint32, tables map[uint32][]byte) string {
	if pid == 0 {
		return ""
	}
	var candidates []string
	for _, fam := range []uint32{afInetConst, afInet6Const} {
		buf, present := tables[fam]
		if !present {
			return "" // incomplete enumeration: fail closed
		}
		cands, ok := collectListenersChecked(buf, pid, fam)
		if !ok {
			return ""
		}
		candidates = append(candidates, cands...)
	}
	if len(candidates) != 1 {
		debugLog(fmt.Sprintf("selfaddr: ambiguous candidates=%d (fail closed)", len(candidates)), nil)
		return ""
	}
	return candidates[0]
}
