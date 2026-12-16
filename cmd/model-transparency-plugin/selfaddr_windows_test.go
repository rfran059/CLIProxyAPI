//go:build windows && cgo

package main

import (
	"context"
	"encoding/binary"
	"net/http"
	"sync"
	"testing"
)

// Real-table integration: the test process owns the httptest listener and the
// server-side loopback connection, so the production Windows table checks
// accept it without stubs.
func TestMTTwinRealTableVerification(t *testing.T) {
	interceptResetCache()
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer real-table-key" {
			wdet(w, 401, `{"error":"bad key"}`)
			return
		}
		wb(w, `{"data":[{"id":"m-real","reasoning_efforts":[{"value":"high"}]}]}`)
	})
	ep := mtHostPort(t, srv.URL)
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	defer func() {
		interceptState.resolveAddr = prevAddr
		interceptResetCache()
	}()
	levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer real-table-key"}})
	if err != nil || len(levels["m-real"]) != 1 || levels["m-real"][0] != "high" {
		t.Fatalf("real table verification failed: levels=%v err=%v", levels, err)
	}
}

func mtEst4Row(local [4]byte, lport uint16, remote [4]byte, rport uint16, pid uint32) []byte {
	// MIB_TCPROW_OWNER_PID: State(4) LocalAddr(4) LocalPort(4)
	// RemoteAddr(4) RemotePort(4) PID(4) = 24B.
	row := make([]byte, 24)
	row[0] = 5 // MIB_TCP_STATE_ESTAB
	copy(row[4:8], local[:])
	row[8] = byte(lport >> 8)
	row[9] = byte(lport)
	copy(row[12:16], remote[:])
	row[16] = byte(rport >> 8)
	row[17] = byte(rport)
	row[20] = byte(pid)
	row[21] = byte(pid >> 8)
	row[22] = byte(pid >> 16)
	row[23] = byte(pid >> 24)
	return row
}

func mtEst6Row(local []byte, lport uint16, remote []byte, rport uint16, pid uint32) []byte {
	// MIB_TCP6ROW_OWNER_PID: LocalAddr(16) Scope(4) LocalPort(4)
	// RemoteAddr(16) Scope(4) RemotePort(4) State(4) Pid(4) = 56B.
	row := make([]byte, 56)
	copy(row[0:16], local)
	row[20] = byte(lport >> 8)
	row[21] = byte(lport)
	copy(row[24:40], remote)
	row[44] = byte(rport >> 8)
	row[45] = byte(rport)
	row[48] = 5 // MIB_TCP_STATE_ESTAB
	row[52] = byte(pid)
	row[53] = byte(pid >> 8)
	row[54] = byte(pid >> 16)
	row[55] = byte(pid >> 24)
	return row
}

// Direction regression (IPv4 + IPv6): a CPA-owned CLIENT row (local=ephemeral,
// remote=endpoint) with a FOREIGN-owned server row must be rejected.
func TestMTEstablishedServerDirectionIPv4AndIPv6(t *testing.T) {
	const pid uint32 = 4242
	const other uint32 = 9999
	lo := [4]byte{127, 0, 0, 1}
	clientRowOwned := mtEst4Row(lo, 50000, lo, 8888, pid)
	serverRowForeign := mtEst4Row(lo, 8888, lo, 50000, other)
	serverRowOwned := mtEst4Row(lo, 8888, lo, 50000, pid)

	// Client-owned row only: must NOT prove server ownership.
	tabClientOnly := mtV4Table(clientRowOwned)
	if establishedServerOwnedInTable(tabClientOnly, pid, 2, "127.0.0.1:50000", "127.0.0.1:8888") {
		t.Fatal("CPA-owned client row alone must not prove server-side ownership")
	}
	// CPA client row + foreign-owned server row: rejected.
	tabForeign := mtV4Table(clientRowOwned, serverRowForeign)
	if establishedServerOwnedInTable(tabForeign, pid, 2, "127.0.0.1:50000", "127.0.0.1:8888") {
		t.Fatal("foreign-owned server row must be rejected")
	}
	// CPA-owned server row present: accepted.
	tabOwned := mtV4Table(clientRowOwned, serverRowOwned)
	if !establishedServerOwnedInTable(tabOwned, pid, 2, "127.0.0.1:50000", "127.0.0.1:8888") {
		t.Fatal("CPA-owned server row must be accepted")
	}

	// IPv6 native ::1 equivalents.
	loop6 := make([]byte, 16)
	loop6[15] = 1
	c6Owned := mtEst6Row(loop6, 50001, loop6, 8889, pid)
	s6Foreign := mtEst6Row(loop6, 8889, loop6, 50001, other)
	s6Owned := mtEst6Row(loop6, 8889, loop6, 50001, pid)
	if establishedServerOwnedInTable(mtV6Table(c6Owned), pid, 23, "[::1]:50001", "[::1]:8889") {
		t.Fatal("IPv6 client row alone must not prove server-side ownership")
	}
	if establishedServerOwnedInTable(mtV6Table(c6Owned, s6Foreign), pid, 23, "[::1]:50001", "[::1]:8889") {
		t.Fatal("IPv6 foreign-owned server row must be rejected")
	}
	if !establishedServerOwnedInTable(mtV6Table(c6Owned, s6Owned), pid, 23, "[::1]:50001", "[::1]:8889") {
		t.Fatal("IPv6 CPA-owned server row must be accepted")
	}
}

func TestMTIphlpapiLoaderIgnoresSystemRootEnv(t *testing.T) {
	iphlpapiOnce = sync.Once{}
	iphlpapiOK = false
	procGetExtendedTcpTable = nil
	t.Setenv("SystemRoot", t.TempDir())
	if !loadIphlpapi() || procGetExtendedTcpTable == nil {
		t.Fatal("system-only loader must resolve iphlpapi.dll from the OS system directory regardless of SystemRoot env")
	}
}

func mtDeclaredTable(count uint32, rows ...[]byte) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, count)
	for _, r := range rows {
		out = append(out, r...)
	}
	return out
}

// B4: a matching row must never be accepted when the table declares more rows
// than it actually contains (missing or truncated trailing rows).
func TestMTEstablishedRejectsTruncatedTables(t *testing.T) {
	const pid uint32 = 4242
	lo := [4]byte{127, 0, 0, 1}
	row4 := mtEst4Row(lo, 8888, lo, 50000, pid)
	for _, tc := range []struct {
		name string
		tab  []byte
	}{
		{"v4 missing second row", mtDeclaredTable(2, row4)},
		{"v4 truncated second row", mtDeclaredTable(2, row4, make([]byte, 10))},
		{"v4 bad family", mtV4Table(row4)},
	} {
		fam := uint32(2)
		if tc.name == "v4 bad family" {
			fam = 99
		}
		if establishedServerOwnedInTable(tc.tab, pid, fam, "127.0.0.1:50000", "127.0.0.1:8888") {
			t.Fatalf("%s: truncated/invalid table must fail closed", tc.name)
		}
	}
	loop6 := make([]byte, 16)
	loop6[15] = 1
	row6 := mtEst6Row(loop6, 8889, loop6, 50001, pid)
	for _, tc := range []struct {
		name string
		tab  []byte
	}{
		{"v6 missing second row", mtDeclaredTable(2, row6)},
		{"v6 truncated second row", mtDeclaredTable(2, row6, make([]byte, 10))},
	} {
		if establishedServerOwnedInTable(tc.tab, pid, 23, "[::1]:50001", "[::1]:8889") {
			t.Fatalf("%s: truncated table must fail closed", tc.name)
		}
	}
}
