package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

// Model Transparency response interceptor (ported from model-efforts 0.1.0):
// broadcast each model's already-resolved thinking levels onto plain
// /v1/models responses as reasoning_efforts. Levels are fetched live from CPA
// itself (the grok-shell twin of /v1/models, which CPA already emits with
// levels) using the caller's own Authorization. No model IDs, level lists,
// provider names, ports or ladders are hardcoded: if CPA declares nothing for
// a model, nothing is injected for it. Every failure fails open: the original
// response is returned untouched.
//
// Security posture:
//   - The only credential-bearing destination is this CPA process's own
//     concrete loopback listener, derived from the CPA config's server.host /
//     server.port (normalized to loopback) and verified to be a LISTEN socket
//     owned by this PID. Config absent/unparsable, a non-loopback bind, or a
//     socket not owned by this process all mean pass-through.
//   - The twin request is made directly in-process with a dedicated client:
//     no proxy, no keep-alives, redirects are never followed
//     (http.ErrUseLastResponse), bounded by a 5s timeout and the caller context.
//   - The levels cache is keyed by a hash of the caller's Authorization; a
//     request without Authorization never reads the cache, and a request with
//     a different Authorization never sees another caller's entry. The cache
//     is cleared on reconfigure/shutdown.
//   - The request Host header is never used for addressing.

const (
	levelsCacheTTL = 30 * time.Second

	maxTwinBodyBytes     = 4 << 20
	maxRespHeaderBytes   = 64 << 10
	maxTwinWireBytes     = 16 << 20 // separate chunked/framing wire allowance
	maxInterceptBodySize = 8 << 20

	// Aggregate budget for expanding reasoning_efforts during a single merge
	// (checked before any allocation) and hard output-size bound.
	maxMergeWorkBytes = 8 << 20

	// Structural bounds enforced BEFORE decoding into maps/slices/interface
	// values: entry count, per-object member count, nesting depth, and total
	// token work. They bound allocation amplification from compact bodies.
	maxModelEntries  = 4096
	maxObjectMembers = 1024
	maxArrayElements = 4096
	maxJSONDepth     = 64
	maxJSONTokens    = 1 << 20
)

// twinHTTPTimeout is the single total budget for discovery + dial +
// verification + HTTP I/O of one twin fetch. A variable so tests can shorten it.
var twinHTTPTimeout = 5 * time.Second

// Non-cancelable OS work (config read + TCP-table enumeration, and the
// post-dial ownership check) is limited to one outstanding worker each: if a
// worker is still stalled, new fetches fail open immediately instead of
// accumulating goroutines.
var (
	discoverySlots = make(chan struct{}, 1)
	verifySlots    = make(chan struct{}, 1)
)

type interceptEnvelope struct {
	OK     bool                    `json:"ok"`
	Result json.RawMessage         `json:"result,omitempty"`
	Error  *interceptEnvelopeError `json:"error,omitempty"`
}

type interceptEnvelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func interceptOKEnv(v any) ([]byte, error) {
	raw, errM := json.Marshal(v)
	if errM != nil {
		return nil, errM
	}
	return json.Marshal(interceptEnvelope{OK: true, Result: raw})
}

var (
	errNoHost             = &simpleError{"no host for twin fetch"}
	errNoAuth             = &simpleError{"no authorization for twin fetch"}
	errTwinBadStatus      = &simpleError{"twin fetch returned non-200"}
	errTwinBadBody        = &simpleError{"twin fetch body rejected"}
	errTwinHeaderLarge    = &simpleError{"twin response headers exceed limit"}
	errTwinCatalogueLarge = &simpleError{"twin catalogue exceeds entry or structural limits"}
	errTwinRequest        = &simpleError{"twin fetch request failed"}
	errTwinUnverified     = &simpleError{"twin connection not verified as own CPA listener"}
	errHostUnavailable    = &simpleError{"host callback unavailable"}
)

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

type levelsCache struct {
	authKey   string
	byModel   map[string][]string
	fetchedAt time.Time
}

// interceptState holds the auth-scoped levels cache plus indirection points so
// tests can stub the twin fetch and the address resolver.
var interceptState = struct {
	sync.Mutex
	cache       levelsCache
	now         func() time.Time
	fetchLevels func(ctx context.Context, p *pluginState, headers http.Header) (map[string][]string, error)
	resolveAddr func(p *pluginState) string
}{
	now:         time.Now,
	resolveAddr: resolveSelfAddress,
}

func init() {
	interceptState.fetchLevels = fetchLevelsLive
}

func interceptResetCache() {
	interceptState.Lock()
	interceptState.cache = levelsCache{}
	interceptState.Unlock()
}

// interceptsResponses reports whether this generation advertises and
// dispatches the response interceptor (config key intercept_responses).
func (p *pluginState) interceptsResponses() bool {
	if p == nil {
		return false
	}
	// Immutable-per-generation enable flag read without the settings mutex.
	return p.interceptOn.Load()
}

type rpcResponseInterceptRequest struct {
	pluginapi.ResponseInterceptRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func handleResponseIntercept(ctx context.Context, p *pluginState, request []byte) ([]byte, error) {
	// Fail-open everywhere: any problem means "return the response untouched".
	pass := func() ([]byte, error) { return interceptOKEnv(pluginapi.ResponseInterceptResponse{}) }

	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		// Already-canceled invocation starts no fetch at all.
		debugLog("intercept: context canceled")
		return pass()
	}
	if len(request) == 0 {
		debugLog("intercept: empty request")
		return pass()
	}
	var req rpcResponseInterceptRequest
	if err := json.Unmarshal(request, &req); err != nil {
		debugLog("intercept: request decode failed")
		return pass()
	}
	// Only plain model-list responses are rewritten, and only an explicit
	// 200. Every other kind/status is passed through without a twin call.
	if req.Kind != pluginapi.ResponseInterceptKindModelList {
		debugLog("intercept: kind rejected")
		return pass()
	}
	if req.StatusCode != http.StatusOK {
		debugLog("intercept: status rejected")
		return pass()
	}
	if len(req.Body) == 0 || len(req.Body) > maxInterceptBodySize {
		debugLog("intercept: body rejected")
		return pass()
	}
	// Recursion guard: grok-shell requests already receive levels from CPA.
	// Never fetch-and-rewrite our own twin response.
	if isGrokShellUA(req.RequestHeaders.Get("User-Agent")) {
		debugLog("intercept: twin user agent rejected")
		return pass()
	}
	// Body must be ONE complete JSON object with exactly one top-level data
	// array and nothing after it, validated BEFORE any credential-bearing
	// request is attempted.
	if !validateModelListBody(req.Body) {
		debugLog("intercept: shape rejected")
		return pass()
	}
	fetch := interceptState.fetchLevels
	if fetch == nil {
		return pass()
	}
	levels, errFetch := fetch(ctx, p, cloneHeader(req.RequestHeaders))
	if errFetch != nil || len(levels) == 0 {
		debugLog("intercept: fetch failed")
		return pass()
	}
	rewritten, changed := mergeReasoningEfforts(req.Body, levels)
	if !changed || len(rewritten) == 0 {
		debugLog("intercept: merge no-change")
		return pass()
	}
	debugLog("intercept: rewritten")
	return interceptOKEnv(pluginapi.ResponseInterceptResponse{Body: rewritten})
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

// validateModelListBody reports whether body is exactly one JSON object with
// at least one top-level model-list member ("data" and/or "models") whose
// value is an array, and no trailing content. The whole object is validated
// with a TOKEN-STREAMING scan (no body-chain allocations) BEFORE any fetch.
// Duplicate member names anywhere in the body (top level, unrelated siblings,
// or inside list entries) are rejected so a later map round-trip can never
// collapse ambiguous members. Entry count, members per object, nesting depth
// and total token work are all bounded.
func validateModelListBody(body []byte) bool {
	_, ok := scanModelListBody(body)
	return ok
}

type jsonBodyScanner struct {
	dec    *json.Decoder
	tokens int
}

func (s *jsonBodyScanner) token() (json.Token, bool) {
	if s.tokens >= maxJSONTokens {
		return nil, false
	}
	s.tokens++
	tok, err := s.dec.Token()
	if err != nil {
		return nil, false
	}
	return tok, true
}

// skipValue walks one JSON value token by token. It rejects duplicate member
// names in any object, bounds members per object and nesting depth, and never
// materializes arrays/objects into maps or slices.
func (s *jsonBodyScanner) skipValue(depth int) bool {
	if depth > maxJSONDepth {
		return false
	}
	tok, ok := s.token()
	if !ok {
		return false
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return true
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{}, 8)
		members := 0
		for s.dec.More() {
			keyTok, ok := s.token()
			if !ok {
				return false
			}
			key, ok := keyTok.(string)
			if !ok {
				return false
			}
			members++
			if members > maxObjectMembers {
				return false
			}
			if _, dup := seen[key]; dup {
				return false
			}
			seen[key] = struct{}{}
			if !s.skipValue(depth + 1) {
				return false
			}
		}
		end, ok := s.token()
		return ok && end == json.Delim('}')
	case '[':
		elements := 0
		for s.dec.More() {
			elements++
			if elements > maxArrayElements {
				return false
			}
			if !s.skipValue(depth + 1) {
				return false
			}
		}
		end, ok := s.token()
		return ok && end == json.Delim(']')
	default:
		return false
	}
}

func scanModelListBody(body []byte) (int, bool) {
	if !utf8.Valid(body) {
		return 0, false // JSON strings must be valid UTF-8; pass through
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	s := &jsonBodyScanner{dec: dec}
	first, ok := s.token()
	if !ok || first != json.Delim('{') {
		return 0, false
	}
	seen := make(map[string]struct{}, 8)
	members := 0
	entries := 0
	listSeen := false
	for s.dec.More() {
		keyTok, ok := s.token()
		if !ok {
			return 0, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return 0, false
		}
		members++
		if members > maxObjectMembers {
			return 0, false
		}
		if _, dup := seen[key]; dup {
			return 0, false
		}
		seen[key] = struct{}{}
		if key == "data" || key == "models" {
			listSeen = true
			valTok, ok := s.token()
			if !ok || valTok != json.Delim('[') {
				return 0, false
			}
			for s.dec.More() {
				entries++
				if entries > maxModelEntries {
					return 0, false
				}
				if !s.skipValue(1) {
					return 0, false
				}
			}
			endTok, ok := s.token()
			if !ok || endTok != json.Delim(']') {
				return 0, false
			}
			continue
		}
		if !s.skipValue(1) {
			return 0, false
		}
	}
	closing, ok := s.token()
	if !ok || closing != json.Delim('}') {
		return 0, false
	}
	if _, err := s.dec.Token(); err != io.EOF {
		return 0, false
	}
	if !listSeen {
		return 0, false
	}
	return entries, true
}

// --- address resolution: verified own loopback listener ---

// configuredLoopbackEndpoint derives the CPA server's concrete loopback
// endpoint from its config YAML: v8 `server.host`/`server.port`, else legacy
// root `host`/`port`. Wildcard/empty binds normalize to 127.0.0.1. A concrete
// non-loopback bind returns "" (the credential must never leave loopback).
func configuredLoopbackEndpoint(cfgPath string) string {
	cfgPath = strings.TrimSpace(cfgPath)
	if cfgPath == "" {
		return ""
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return ""
	}
	var doc struct {
		Server struct {
			Host string `yaml:"host"`
			Port int    `yaml:"port"`
		} `yaml:"server"`
		Host string `yaml:"host"`
		Port int    `yaml:"port"`
	}
	if yaml.Unmarshal(data, &doc) != nil {
		return ""
	}
	host := strings.TrimSpace(doc.Server.Host)
	port := doc.Server.Port
	if port == 0 {
		host = strings.TrimSpace(doc.Host)
		port = doc.Port
	}
	if port <= 0 || port > 65535 {
		return ""
	}
	switch strings.ToLower(host) {
	case "", "0.0.0.0", "::", "[::]", "localhost":
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return ""
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port))
}

// resolveSelfAddress returns the verified loopback endpoint of this CPA
// process's HTTP listener, or "" (callers fail open).
func resolveSelfAddress(p *pluginState) string {
	cfgPath := ""
	if p != nil {
		p.mu.Lock()
		cfgPath = p.cfg.ConfigPath
		p.mu.Unlock()
	}
	ep := configuredLoopbackEndpoint(cfgPath)
	if ep == "" {
		debugLog("selfaddr: no loopback endpoint in config")
		return ""
	}
	owned, ok := ownedLoopbackEndpointsFn(uint32(os.Getpid()))
	if !ok {
		debugLog("selfaddr: enumeration incomplete")
		return ""
	}
	for _, cand := range owned {
		if cand == ep {
			return ep
		}
	}
	debugLog("selfaddr: config endpoint not owned by this process")
	return ""
}

// parseListener scans a GetExtendedTcpTable buffer for LISTEN-state rows owned
// by pid bound to concrete loopback addresses. Truncated/inconsistent tables
// fail closed.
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
		return nil, false
	}
	return collectListeners(table, pid, family), true
}

func decodePort(b []byte) int {
	if len(b) < 2 {
		return 0
	}
	return int(b[0])<<8 | int(b[1])
}

func collectListeners(table []byte, pid uint32, family uint32) []string {
	if len(table) < 4 {
		return nil
	}
	count := *(*uint32)(unsafe.Pointer(&table[0]))
	const afInet = 2
	if family == afInet {
		// MIB_TCPROW_OWNER_PID: State(4) LocalAddr(4) LocalPort(4)
		// RemoteAddr(4) RemotePort(4) PID(4) = 24 bytes.
		const rowSize = 24
		offset := 4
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
			if rowPID != pid {
				continue
			}
			port := decodePort(table[row+8 : row+12])
			if port == 0 {
				continue
			}
			addr := *(*uint32)(unsafe.Pointer(&table[row+4]))
			ip := net.IPv4(byte(addr), byte(addr>>8), byte(addr>>16), byte(addr>>24))
			if ip.IsLoopback() {
				out = append(out, net.JoinHostPort(ip.String(), strconv.Itoa(port)))
			}
		}
		return out
	}
	// AF_INET6 MIB_TCP6ROW_OWNER_PID: LocalAddr(16) LocalScopeId(4)
	// LocalPort(4) RemoteAddr(16) RemoteScopeId(4) RemotePort(4) State(4)
	// OwningPid(4) = 56 bytes.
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
			out = append(out, net.JoinHostPort(ip.String(), strconv.Itoa(port)))
		}
	}
	return out
}

// --- twin fetch (direct in-process HTTP, no redirects) ---

func authCacheKey(auth string) string {
	sum := sha256.Sum256([]byte(auth))
	return hex.EncodeToString(sum[:])
}

func fetchLevelsLive(ctx context.Context, p *pluginState, headers http.Header) (map[string][]string, error) {
	auth := strings.TrimSpace(headers.Get("Authorization"))
	if auth == "" {
		// A request with no Authorization never reads or writes the cache.
		return nil, errNoAuth
	}
	key := authCacheKey(auth)
	interceptState.Lock()
	cached := interceptState.cache
	now := interceptState.now
	interceptState.Unlock()
	if now != nil && cached.authKey == key && len(cached.byModel) > 0 && now().Sub(cached.fetchedAt) < levelsCacheTTL {
		return cached.byModel, nil
	}

	levels, errFetch := fetchLevelsFromTwin(ctx, p, headers)
	if errFetch != nil {
		// Fresh-only: an expired/foreign cache entry is never served.
		return nil, errFetch
	}

	interceptState.Lock()
	stamp := time.Now()
	if interceptState.now != nil {
		stamp = interceptState.now()
	}
	interceptState.cache = levelsCache{authKey: key, byModel: levels, fetchedAt: stamp}
	interceptState.Unlock()
	return levels, nil
}

// Connection helpers, injectable for tests.
var (
	ownedLoopbackEndpointsFn = ownedLoopbackEndpoints
	establishedServerOwnerFn = establishedServerOwned
	dialTwinFn               = defaultDialTwin
)

func defaultDialTwin(ctx context.Context, endpoint string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: twinHTTPTimeout}
	return dialer.DialContext(ctx, "tcp", endpoint)
}

// verifyTwinConnection proves the ACTUAL established connection terminates at
// this CPA process's intended concrete-loopback listener, checked BEFORE any
// Authorization bytes are written:
//   - the connected peer equals the endpoint derived from the CPA config;
//   - the OS TCP table lists a LISTEN socket at that endpoint owned by this PID;
//   - the OS TCP table lists the SERVER-SIDE row of THIS connection
//     (local == endpoint, remote == our dialer local endpoint) owned by this
//     PID, proving the accepted socket that will receive Authorization belongs
//     to this process (a CPA-owned client-side row alone is not enough).
//
// Any mismatch returns false and the caller closes the connection without
// sending the request.
func verifyTwinConnection(ctx context.Context, conn net.Conn, endpoint string) bool {
	if conn == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	remote := conn.RemoteAddr()
	if remote == nil || remote.String() != endpoint {
		return false
	}
	local := conn.LocalAddr()
	if local == nil {
		return false
	}
	pid := uint32(os.Getpid())
	owned, ok := ownedLoopbackEndpointsFn(pid)
	if !ok {
		return false
	}
	found := false
	for _, cand := range owned {
		if cand == endpoint {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	return establishedServerOwnerFn(local.String(), endpoint, pid)
}

// verifyTwinConnectionBounded waits for verifyTwinConnection but abandons the
// wait as soon as ctx is done or the absolute deadline passes, so a stalled
// verification cannot delay cancellation/retirement or outlive the fetch
// budget. The caller must close the connection on false so no bytes can be
// written.
func verifyTwinConnectionBounded(ctx context.Context, conn net.Conn, endpoint string, deadline time.Time) bool {
	select {
	case verifySlots <- struct{}{}:
	default:
		// A previous non-cancelable verification is still stalled: fail closed
		// rather than accumulating worker goroutines.
		return false
	}
	resCh := make(chan bool, 1)
	go func() {
		defer func() { <-verifySlots }()
		resCh <- verifyTwinConnection(ctx, conn, endpoint)
	}()
	wait := time.Until(deadline)
	if wait <= 0 {
		return false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case ok := <-resCh:
		return ok
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	}
}

// resolveSelfAddressBounded runs the (non-cancelable: config read + TCP-table
// enumeration) resolver inside the same total deadline and treats a stalled
// resolver like any other discovery failure. At most one resolver worker is
// outstanding at a time.
func resolveSelfAddressBounded(ctx context.Context, resolver func(*pluginState) string, p *pluginState, deadline time.Time) (string, bool) {
	select {
	case discoverySlots <- struct{}{}:
	default:
		return "", false
	}
	ch := make(chan string, 1)
	go func() {
		defer func() { <-discoverySlots }()
		ch <- resolver(p)
	}()
	wait := time.Until(deadline)
	if wait <= 0 {
		return "", false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case host := <-ch:
		return host, true
	case <-ctx.Done():
		return "", false
	case <-timer.C:
		return "", false
	}
}

func fetchLevelsFromTwin(ctx context.Context, p *pluginState, headers http.Header) (map[string][]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, errTwinRequest
	}
	auth := strings.TrimSpace(headers.Get("Authorization"))
	if auth == "" {
		debugLog("twin: no authorization")
		return nil, errNoAuth
	}
	resolver := interceptState.resolveAddr
	if resolver == nil {
		return nil, errNoHost
	}
	// The ONLY destination ever dialed is this process's verified loopback
	// endpoint for the CPA config's server address. One timeout budget covers
	// discovery + connection setup + verification + HTTP I/O.
	start := time.Now()
	deadline := start.Add(twinHTTPTimeout)
	host, okHost := resolveSelfAddressBounded(ctx, resolver, p, deadline)
	if !okHost {
		debugLog("twin: discovery canceled or timed out")
		return nil, errNoHost
	}
	if host == "" {
		debugLog("twin: no self address")
		return nil, errNoHost
	}
	dialCtx, cancelDial := context.WithDeadline(ctx, deadline)
	conn, errDial := dialTwinFn(dialCtx, host)
	cancelDial()
	if errDial != nil {
		debugLog("twin: request failed")
		return nil, errTwinRequest
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		debugLog("twin: request failed")
		return nil, errTwinRequest
	}
	// Install cancellation BEFORE verification so retirement/cancel aborts the
	// verification wait and any later I/O within the single 5s budget.
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stopCancel()
	if !verifyTwinConnectionBounded(ctx, conn, host, deadline) {
		_ = conn.Close()
		debugLog("twin: connection not verified")
		return nil, errTwinUnverified
	}
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil, errTwinRequest
	}
	if time.Now().After(deadline) {
		_ = conn.Close()
		return nil, errTwinRequest
	}
	defer conn.Close()

	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/v1/models", nil)
	if errReq != nil {
		return nil, errNoHost
	}
	req.Header.Set("Authorization", auth)
	ua := strings.TrimSpace(headers.Get("User-Agent"))
	req.Header.Set("User-Agent", strings.TrimSpace(ua+" grok-shell-compatible"))
	req.Close = true
	if errWrite := req.Write(conn); errWrite != nil {
		debugLog("twin: request failed")
		return nil, errTwinRequest
	}
	resp, errResp := readTwinHTTPResponse(conn, req)
	if errResp != nil {
		debugLog("twin: request failed")
		return nil, errTwinRequest
	}
	if resp.StatusCode != http.StatusOK {
		// Close the dedicated socket BEFORE body cleanup so a response that
		// withholds its remaining bytes cannot stall Body.Close draining.
		_ = conn.Close()
		_ = resp.Body.Close()
		debugLog("twin: bad status")
		return nil, errTwinBadStatus
	}
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, maxTwinBodyBytes+1))
	if errRead != nil || len(body) == 0 || len(body) > maxTwinBodyBytes {
		_ = conn.Close()
		_ = resp.Body.Close()
		debugLog("twin: bad body")
		return nil, errTwinBadBody
	}
	_ = resp.Body.Close()
	return parseLevels(body)
}

// readTwinHTTPResponse enforces a separate, exact 64 KiB limit on the status
// line + header block while reading it, then applies the 4 MiB body limit
// independently. Headers beyond maxRespHeaderBytes are rejected before
// http.ReadResponse parses them; a valid response exactly at the limit is
// accepted.
func readTwinHTTPResponse(conn net.Conn, req *http.Request) (*http.Response, error) {
	br := bufio.NewReaderSize(conn, 4096)
	var header bytes.Buffer
	lineStart := 0
	for {
		frag, err := br.ReadSlice('\n')
		if len(frag) > 0 {
			if header.Len()+len(frag) > maxRespHeaderBytes {
				return nil, errTwinHeaderLarge
			}
			header.Write(frag)
		}
		if err == bufio.ErrBufferFull {
			// Long header line: keep accumulating fragments under the limit.
			continue
		}
		if err != nil {
			return nil, err
		}
		line := header.Bytes()[lineStart:header.Len()]
		if (len(line) == 1 && line[0] == '\n') || (len(line) == 2 && line[0] == '\r' && line[1] == '\n') {
			break
		}
		lineStart = header.Len()
	}
	// Header bytes come from the bounded buffer; body bytes are capped on the
	// WIRE independently at maxTwinWireBytes, while the DECODED body limit
	// (maxTwinBodyBytes) is enforced by the caller's io.LimitReader(resp.Body)
	// after HTTP transfer decoding (so chunk framing never eats the 4 MiB JSON
	// allowance).
	combined := io.MultiReader(
		bytes.NewReader(header.Bytes()),
		io.LimitReader(br, maxTwinWireBytes+1),
	)
	return http.ReadResponse(bufio.NewReaderSize(combined, 4096), req)
}

type twinEntry struct {
	ID               string          `json:"id"`
	ReasoningEfforts json.RawMessage `json:"reasoning_efforts"`
}

func parseLevels(body []byte) (map[string][]string, error) {
	// Argument-free structural pre-scan BEFORE decoding: enforces entry count,
	// nested object member limit, duplicate member names, array element bound,
	// nesting depth and total token work across the whole catalogue.
	if _, ok := scanModelListBody(body); !ok {
		return nil, errTwinCatalogueLarge
	}
	// Bounded streaming parse: reject duplicate top-level members BEFORE any map
	// sized by entry count is allocated. Per-entry raw slices are retained only
	// up to maxModelEntries.
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errTwinBadBody
	}
	seen := make(map[string]struct{}, 8)
	members := 0
	sawData := false
	rawEntries := make([]json.RawMessage, 0, 16)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, errTwinBadBody
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errTwinBadBody
		}
		members++
		if members > maxObjectMembers {
			return nil, errTwinCatalogueLarge
		}
		if _, dup := seen[key]; dup {
			return nil, errTwinBadBody
		}
		seen[key] = struct{}{}
		if key == "data" {
			if sawData {
				return nil, errTwinBadBody
			}
			sawData = true
			valTok, err := dec.Token()
			if err != nil || valTok != json.Delim('[') {
				return nil, errTwinBadBody
			}
			count := 0
			for dec.More() {
				count++
				if count > maxModelEntries {
					return nil, errTwinCatalogueLarge
				}
				var el json.RawMessage
				if err := dec.Decode(&el); err != nil {
					return nil, errTwinBadBody
				}
				rawEntries = append(rawEntries, el)
			}
			endTok, err := dec.Token()
			if err != nil || endTok != json.Delim(']') {
				return nil, errTwinBadBody
			}
			continue
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, errTwinBadBody
		}
	}
	closing, err := dec.Token()
	if err != nil || closing != json.Delim('}') {
		return nil, errTwinBadBody
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errTwinBadBody
	}
	if !sawData {
		return nil, errTwinBadBody
	}
	out := make(map[string][]string, len(rawEntries))
	for _, rawEntry := range rawEntries {
		var entry twinEntry
		if err := json.Unmarshal(rawEntry, &entry); err != nil {
			continue // non-object entry: skip this model only
		}
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			continue
		}
		rawValues, shapeOK := valuesOf(entry)
		if !shapeOK {
			continue // malformed shape for THIS model only
		}
		levels, ok := normalizeLevelsStrict(rawValues)
		if !ok {
			continue
		}
		if len(levels) > 0 {
			out[id] = levels
		}
	}
	return out, nil
}

// valuesOf validates element shape wholesale: every element must be an object
// with a string "value", or a bare string (legacy) — homogeneous only.
func valuesOf(entry twinEntry) ([]string, bool) {
	if len(entry.ReasoningEfforts) == 0 {
		return nil, true
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(entry.ReasoningEfforts, &raw); err != nil {
		return nil, false
	}
	if len(raw) > maxArrayElements {
		return nil, false
	}
	values := make([]string, 0, len(raw))
	sawObj, sawStr := false, false
	for _, el := range raw {
		var obj struct {
			Value *string `json:"value"`
		}
		if err := json.Unmarshal(el, &obj); err == nil && obj.Value != nil {
			sawObj = true
			values = append(values, *obj.Value)
			continue
		}
		var s string
		if err := json.Unmarshal(el, &s); err == nil {
			sawStr = true
			values = append(values, s)
			continue
		}
		return nil, false
	}
	if sawObj && sawStr {
		return nil, false
	}
	return values, true
}

func normalizeLevelsStrict(values []string) ([]string, bool) {
	var out []string
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		level := strings.ToLower(strings.TrimSpace(value))
		if level == "" {
			return nil, false
		}
		if _, exists := seen[level]; exists {
			continue
		}
		seen[level] = struct{}{}
		out = append(out, level)
	}
	return out, true
}

// mergeRetainedBound returns a conservative upper bound on the bytes needed to
// re-encode the retained document through json.Marshal: every raw byte plus
// 5 extra bytes for each character '<', '>' or '&' (Go escapes each to 6-byte
// \u00XX form), doubled for structural/key quoting overhead, plus fixed slack.
func mergeRetainedBound(body []byte) int {
	bound := len(body) * 2
	for _, b := range body {
		if b == '<' || b == '>' || b == '&' {
			bound += 5
		}
	}
	return bound + 1024
}

// entryModelID extracts the model identifier used to match a twin-catalog
// entry. Plain data arrays use id. Catalog-shaped models arrays also carry
// slug (Codex) or name (Gemini, usually "models/<id>"); those identifiers are
// normalized so real host model-list responses can be injected too.
func entryModelID(entry map[string]any, catalogModels bool) string {
	if id, ok := entry["id"].(string); ok {
		if id = strings.TrimSpace(id); id != "" {
			return id
		}
	}
	if !catalogModels {
		return ""
	}
	if slug, ok := entry["slug"].(string); ok {
		if slug = strings.TrimSpace(slug); slug != "" {
			return slug
		}
	}
	if name, ok := entry["name"].(string); ok {
		name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "models/"))
		if name != "" {
			return name
		}
	}
	return ""
}

// mergeReasoningEfforts injects reasoning_efforts into each top-level data
// and/or models list entry whose id has declared levels. Decoding uses
// json.Number so unrelated numeric fields (including integers above 2^53)
// round-trip exactly. An explicit aggregate work/output budget is enforced
// BEFORE any entry is expanded; over-budget merges fail open with the original
// body. Returns (nil,false) on any shape it does not fully understand.
func mergeReasoningEfforts(body []byte, levels map[string][]string) ([]byte, bool) {
	if len(body) == 0 || len(levels) == 0 {
		return nil, false
	}
	// Enforce structural bounds (entry count, duplicates, depth, tokens)
	// BEFORE decoding the body into maps/slices/interface values, and reject
	// clearly over-budget retained documents (including worst-case re-encoding
	// expansion such as '<' -> \u003c) BEFORE any decode/allocation.
	if _, ok := scanModelListBody(body); !ok {
		return nil, false
	}
	work := mergeRetainedBound(body)
	if work > maxMergeWorkBytes || work > maxInterceptBodySize {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, false
	}
	lists := make([]struct {
		catalogModels bool
		entries       []any
	}, 0, 2)
	for _, key := range []string{"data", "models"} {
		raw, exists := doc[key]
		if !exists {
			continue
		}
		entries, ok := raw.([]any)
		if !ok {
			return nil, false
		}
		lists = append(lists, struct {
			catalogModels bool
			entries       []any
		}{catalogModels: key == "models", entries: entries})
	}
	if len(lists) == 0 {
		return nil, false
	}
	// Phase 1: aggregate work budget (before allocating any effort lists).
	// Retained document bytes and their conservative re-encoding overhead were
	// charged up front; generated efforts are added before expanding each
	// entry, so an over-budget merge fails open WITHOUT allocating effort lists
	// or the marshaled output.
	matched := 0
	bodyLen := len(body)
	for _, list := range lists {
		for _, rawEntry := range list.entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				continue
			}
			id := entryModelID(entry, list.catalogModels)
			if id == "" {
				continue
			}
			modelLevels, exists := levels[id]
			if !exists || len(modelLevels) == 0 {
				continue
			}
			work += len(id) + 32
			for _, level := range modelLevels {
				// Account for worst-case JSON escaping (e.g. \uXXXX = 6 bytes
				// per input byte) plus the per-effort object overhead BEFORE
				// allocating anything.
				work += len(level)*6 + 48
			}
			if work > maxMergeWorkBytes || work > maxInterceptBodySize || bodyLen+work > maxMergeWorkBytes {
				return nil, false
			}
			matched++
		}
	}
	if matched == 0 {
		return nil, false
	}
	changed := false
	for _, list := range lists {
		for _, rawEntry := range list.entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				continue
			}
			id := entryModelID(entry, list.catalogModels)
			if id == "" {
				continue
			}
			modelLevels, exists := levels[id]
			if !exists || len(modelLevels) == 0 {
				continue
			}
			efforts := make([]any, 0, len(modelLevels))
			for _, level := range modelLevels {
				efforts = append(efforts, map[string]any{"value": level})
			}
			entry["reasoning_efforts"] = efforts
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	rewritten, errMarshal := json.Marshal(doc)
	if errMarshal != nil || len(rewritten) > maxInterceptBodySize {
		return nil, false
	}
	return rewritten, true
}

// debugLog prints fixed stage names only (never headers, bodies, ids, ports,
// URLs, status codes, counts or raw errors) and is enabled only by the exact
// documented value MODEL_TRANSPARENCY_DEBUG=1.
func debugLog(stage string) {
	if os.Getenv("MODEL_TRANSPARENCY_DEBUG") != "1" {
		return
	}
	fmt.Fprintf(os.Stderr, "model-transparency: %s\n", stage)
}
