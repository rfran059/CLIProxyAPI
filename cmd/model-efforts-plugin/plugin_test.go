//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func unwrapResult(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("envelope: %v", err)
	}
	if !env.OK {
		t.Fatalf("envelope not ok: %+v", env.Error)
	}
	return env.Result
}

func TestRegistrationDeclaresResponseInterceptor(t *testing.T) {
	raw, err := handlePluginMethod(pluginabi.MethodPluginRegister, nil)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	var reg registration
	if err := json.Unmarshal(unwrapResult(t, raw), &reg); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	if !reg.Capabilities.ResponseInterceptor {
		t.Fatal("response_interceptor capability not declared")
	}
	if reg.Metadata.Name != "model-efforts" {
		t.Fatalf("name = %q", reg.Metadata.Name)
	}
	if reg.SchemaVersion != pluginabi.SchemaVersion {
		t.Fatalf("schema = %d, want %d", reg.SchemaVersion, pluginabi.SchemaVersion)
	}
}

func TestUnknownMethodErrors(t *testing.T) {
	raw, _ := handlePluginMethod("no.such.method", nil)
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.OK || env.Error == nil || env.Error.Code != "unknown_method" {
		t.Fatalf("expected unknown_method envelope, got %s", raw)
	}
}

func interceptRequest(t *testing.T, req rpcResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	t.Helper()
	payload, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, err := handlePluginMethod(pluginabi.MethodResponseInterceptAfter, payload)
	if err != nil {
		t.Fatalf("intercept: %v", err)
	}
	var resp pluginapi.ResponseInterceptResponse
	if err := json.Unmarshal(unwrapResult(t, raw), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

const plainListBody = `{"object":"list","data":[{"id":"model-a","object":"model"},{"id":"model-b","object":"model"}]}`

func stubFetch(t *testing.T, levels map[string][]string) func() {
	t.Helper()
	prev := pluginState.fetchLevels
	pluginState.fetchLevels = func(context.Context, http.Header, string) (map[string][]string, error) {
		return levels, nil
	}
	return func() { pluginState.fetchLevels = prev }
}

func TestModelListInterceptInjectsLevels(t *testing.T) {
	defer stubFetch(t, map[string][]string{"model-a": {"low", "high"}})()

	resp := interceptRequest(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			Body:           []byte(plainListBody),
			RequestHeaders: http.Header{"User-Agent": {"some-client"}},
		},
	})
	if len(resp.Body) == 0 {
		t.Fatal("expected rewritten body")
	}
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("decode rewritten: %v", err)
	}
	if len(doc.Data) != 2 {
		t.Fatalf("entries = %d", len(doc.Data))
	}
	efforts, _ := doc.Data[0]["reasoning_efforts"].([]any)
	if len(efforts) != 2 {
		t.Fatalf("model-a efforts = %v", doc.Data[0]["reasoning_efforts"])
	}
	if first, _ := efforts[0].(map[string]any); first["value"] != "low" {
		t.Fatalf("first effort = %v", efforts[0])
	}
	if _, present := doc.Data[1]["reasoning_efforts"]; present {
		t.Fatal("model-b must not gain reasoning_efforts without declared levels")
	}
}

func TestExecutionKindPassesThrough(t *testing.T) {
	defer stubFetch(t, map[string][]string{"model-a": {"low"}})()
	resp := interceptRequest(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindExecution,
			Body: []byte(plainListBody),
		},
	})
	if len(resp.Body) != 0 {
		t.Fatalf("execution responses must pass through, got body %s", resp.Body)
	}
}

func TestGrokUARequestPassesThrough(t *testing.T) {
	defer stubFetch(t, map[string][]string{"model-a": {"low"}})()
	resp := interceptRequest(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			Body:           []byte(plainListBody),
			RequestHeaders: http.Header{"User-Agent": {"hermes grok-shell-compatible"}},
		},
	})
	if len(resp.Body) != 0 {
		t.Fatal("grok-shell twin responses must pass through (recursion guard)")
	}
}

func TestFetchFailurePassesThrough(t *testing.T) {
	prev := pluginState.fetchLevels
	pluginState.fetchLevels = func(context.Context, http.Header, string) (map[string][]string, error) {
		return nil, errTwinBadStatus
	}
	defer func() { pluginState.fetchLevels = prev }()
	resp := interceptRequest(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList,
			Body: []byte(plainListBody),
		},
	})
	if len(resp.Body) != 0 {
		t.Fatal("fetch failure must pass through untouched")
	}
}

func TestMergeModelsKeyAndMalformed(t *testing.T) {
	body := []byte(`{"object":"list","models":[{"id":"m1"}]}`)
	out, changed := mergeReasoningEfforts(body, map[string][]string{"m1": {"medium", "none"}})
	if !changed || !strings.Contains(string(out), `"reasoning_efforts"`) {
		t.Fatalf("models-key merge failed: changed=%v out=%s", changed, out)
	}
	if _, changed := mergeReasoningEfforts([]byte(`{not json`), map[string][]string{"m1": {"low"}}); changed {
		t.Fatal("malformed body must not report changed")
	}
	if _, changed := mergeReasoningEfforts(body, map[string][]string{"other": {"low"}}); changed {
		t.Fatal("unmatched ids must not report changed")
	}
}

func TestParseLevelsNormalizes(t *testing.T) {
	// Well-formed declaration: case/whitespace normalize, dedupe, order kept.
	body := []byte(`{"data":[{"id":"m1","reasoning_efforts":[{"value":" Low "},{"value":"low"},{"value":"HIGH"}]},{"id":"m2"}]}`)
	levels, err := parseLevels(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := levels["m1"]
	if len(got) != 2 || got[0] != "low" || got[1] != "high" {
		t.Fatalf("levels = %v", got)
	}
	if _, present := levels["m2"]; present {
		t.Fatal("model without efforts must be absent from map")
	}
}

func TestParseLevelsRejectsBlankElementWholesale(t *testing.T) {
	// One blank element rejects the model's ENTIRE declaration (no partial
	// subset broadcast); unrelated models are unaffected.
	body := []byte(`{"data":[{"id":"m1","reasoning_efforts":[{"value":"low"},{"value":""},{"value":"high"}]},{"id":"m3","reasoning_efforts":[{"value":"medium"}]}]}`)
	levels, err := parseLevels(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, present := levels["m1"]; present {
		t.Fatalf("malformed declaration must inject nothing, got %v", levels["m1"])
	}
	if got := levels["m3"]; len(got) != 1 || got[0] != "medium" {
		t.Fatalf("unrelated model levels = %v", got)
	}
}

func TestFetchLevelsCacheAndStale(t *testing.T) {
	pluginState.Lock()
	pluginState.cache = levelsCache{}
	pluginState.Unlock()
	prevSelf := selfAddressFn
	selfAddressFn = func() string { return "127.0.0.1:8888" }
	defer func() { selfAddressFn = prevSelf }()
	calls := 0
	now := time.Unix(1_700_000_000, 0)
	pluginState.now = func() time.Time { return now }
	prevCall := pluginState.hostCall
	defer func() {
		pluginState.hostCall = prevCall
		pluginState.now = time.Now
		pluginState.Lock()
		pluginState.cache = levelsCache{}
		pluginState.Unlock()
	}()
	pluginState.hostCall = func(method string, payload []byte) ([]byte, error) {
		calls++
		if method != pluginabi.MethodHostHTTPDo {
			t.Fatalf("method = %q", method)
		}
		var req map[string]any
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("payload: %v", err)
		}
		if req["url"] != "http://127.0.0.1:8888/v1/models" {
			t.Fatalf("twin url = %v", req["url"])
		}
		resp := pluginapi.HTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"data":[{"id":"m1","reasoning_efforts":[{"value":"low"}]}]}`),
		}
		return json.Marshal(resp)
	}
	headers := http.Header{"Host": {"127.0.0.1:8888"}, "Authorization": {"Bearer test"}}
	first, err := fetchLevelsLive(context.Background(), headers, "")
	if err != nil || first["m1"] == nil {
		t.Fatalf("first fetch: %v %v", first, err)
	}
	second, err := fetchLevelsLive(context.Background(), headers, "")
	if err != nil || second["m1"] == nil {
		t.Fatalf("second fetch: %v %v", second, err)
	}
	if calls != 1 {
		t.Fatalf("host calls = %d, want 1 (cache hit)", calls)
	}
	// Expire cache, make host fail: fresh-only semantics — the error must
	// propagate (interceptor then passes the original body through)
	// rather than rewriting with stale levels.
	now = now.Add(levelsCacheTTL + time.Second)
	pluginState.hostCall = func(string, []byte) ([]byte, error) { return nil, errHostUnavailable }
	if _, err := fetchLevelsLive(context.Background(), headers, ""); err == nil {
		t.Fatal("expired-cache refresh failure must propagate, not serve stale")
	}
	// Recovery: host serves CHANGED declarations; they must be picked up.
	pluginState.hostCall = func(string, []byte) ([]byte, error) {
		resp := pluginapi.HTTPResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"data":[{"id":"m1","reasoning_efforts":[{"value":"high"}]}]}`),
		}
		return json.Marshal(resp)
	}
	recovered, err := fetchLevelsLive(context.Background(), headers, "")
	if err != nil || len(recovered["m1"]) != 1 || recovered["m1"][0] != "high" {
		t.Fatalf("recovery fetch: %v %v", recovered, err)
	}
}

func TestTwinFetchNeverUsesHostHeader(t *testing.T) {
	// Credential-isolation regression: even with a populated (attacker-
	// controlled) Host header, discovery failure must mean NO host.http.do
	// call at all — the Authorization header must never be forwarded to
	// an unverified destination.
	prevCall := pluginState.hostCall
	called := false
	pluginState.hostCall = func(string, []byte) ([]byte, error) {
		called = true
		return nil, errHostUnavailable
	}
	defer func() { pluginState.hostCall = prevCall }()
	prevSelf := selfAddressFn
	selfAddressFn = func() string { return "" }
	defer func() { selfAddressFn = prevSelf }()
	headers := http.Header{"Host": {"evil.example:8888"}, "Authorization": {"Bearer secret"}}
	if _, err := fetchLevelsFromTwin(context.Background(), headers, ""); err == nil {
		t.Fatal("expected discovery failure error")
	}
	if called {
		t.Fatal("host.http.do must never be invoked when self-discovery fails")
	}
}

// --- parseListener security regressions (exact-PID, family preservation) ---

func buildV6Row(addr []byte, port uint16, pid uint32) []byte {
	// MIB_TCP6ROW_OWNER_PID: LocalAddr(16) Scope(4) LocalPort(4)
	// RemoteAddr(16) RemoteScope(4) RemotePort(4) State(4) Pid(4) = 56B.
	row := make([]byte, 56)
	copy(row[0:16], addr)
	row[20] = byte(port >> 8)
	row[21] = byte(port)
	// state=LISTEN(2) at offset 48, pid at 52 (little-endian DWORDs).
	row[48] = 2
	row[52] = byte(pid)
	row[53] = byte(pid >> 8)
	row[54] = byte(pid >> 16)
	row[55] = byte(pid >> 24)
	return row
}

func v6Table(rows ...[]byte) []byte {
	out := make([]byte, 4)
	n := uint32(len(rows))
	out[0] = byte(n)
	for _, r := range rows {
		out = append(out, r...)
	}
	return out
}

func TestParseListenerRejectsPIDZero(t *testing.T) {
	loop := make([]byte, 16)
	loop[15] = 1
	tab := v6Table(buildV6Row(loop, 8888, 4242))
	if got := parseListener(tab, 0, 23); got != "" {
		t.Fatalf("pid=0 must never match, got %q", got)
	}
}

func TestParseListenerNativeV6LoopbackPreserved(t *testing.T) {
	loop := make([]byte, 16)
	loop[15] = 1
	tab := v6Table(buildV6Row(loop, 8888, 4242))
	if got := parseListener(tab, 4242, 23); got != "[::1]:8888" {
		t.Fatalf("native ::1 must be preserved verbatim, got %q", got)
	}
}

func TestParseListenerRejectsMappedLoopback(t *testing.T) {
	// ::ffff:127.0.0.1 — net.IP.String() would render "127.0.0.1",
	// silently switching family. Must be rejected outright.
	mapped := make([]byte, 16)
	mapped[10] = 0xff
	mapped[11] = 0xff
	mapped[12] = 127
	mapped[15] = 1
	tab := v6Table(buildV6Row(mapped, 8888, 4242))
	if got := parseListener(tab, 4242, 23); got != "" {
		t.Fatalf("mapped loopback must be rejected, got %q", got)
	}
}

func TestParseListenerRejectsMappedNonLoopback(t *testing.T) {
	mapped := make([]byte, 16)
	mapped[10] = 0xff
	mapped[11] = 0xff
	mapped[12] = 8
	mapped[15] = 8
	tab := v6Table(buildV6Row(mapped, 8888, 4242))
	if got := parseListener(tab, 4242, 23); got != "" {
		t.Fatalf("mapped non-loopback must be rejected, got %q", got)
	}
}

func TestParseListenerWrongPIDNeverMatches(t *testing.T) {
	loop := make([]byte, 16)
	loop[15] = 1
	tab := v6Table(buildV6Row(loop, 8888, 9999))
	if got := parseListener(tab, 4242, 23); got != "" {
		t.Fatalf("wrong PID must not match, got %q", got)
	}
}

func TestParseListenerRejectsWildcards(t *testing.T) {
	// IPv6 wildcard :: — ownership of the wildcard bind does not verify
	// a concrete loopback endpoint; must be rejected.
	zero := make([]byte, 16)
	tab6 := v6Table(buildV6Row(zero, 8888, 4242))
	if got := parseListener(tab6, 4242, 23); got != "" {
		t.Fatalf("IPv6 wildcard must be rejected, got %q", got)
	}
	// IPv4 wildcard 0.0.0.0 — same rule.
	row := make([]byte, 24)
	row[0] = 2 // LISTEN
	// LocalAddr 0.0.0.0 at [4:8] (already zero); port 8888 BE at [8:10].
	row[8] = byte((8888 >> 8) & 0xff)
	row[9] = byte(8888 & 0xff)
	row[20] = byte(4242 & 0xff)
	row[21] = byte((4242 >> 8) & 0xff)
	tab4 := append([]byte{1, 0, 0, 0}, row...)
	if got := parseListener(tab4, 4242, 2); got != "" {
		t.Fatalf("IPv4 wildcard must be rejected, got %q", got)
	}
	// And discovery failure with ONLY a wildcard listener must never
	// invoke the credential-bearing host callback.
	prevSelf := selfAddressFn
	selfAddressFn = func() string { return parseListener(tab6, 4242, 23) }
	defer func() { selfAddressFn = prevSelf }()
	prevCall := pluginState.hostCall
	called := false
	pluginState.hostCall = func(string, []byte) ([]byte, error) { called = true; return nil, errHostUnavailable }
	defer func() { pluginState.hostCall = prevCall }()
	_, err := fetchLevelsFromTwin(context.Background(), http.Header{"Authorization": {"Bearer secret"}}, "")
	if err == nil {
		t.Fatal("expected discovery failure for wildcard-only listener")
	}
	if called {
		t.Fatal("host.http.do must never be invoked for wildcard-only discovery")
	}
}

// --- Discovery ambiguity / truncation regressions (production path) ---

func TestSelectSingleCandidateAmbiguity(t *testing.T) {
	loop6 := make([]byte, 16)
	loop6[15] = 1
	one6 := v6Table(buildV6Row(loop6, 8888, 4242))
	// Same-family ambiguity: two eligible ::1 listeners -> fail closed.
	two6 := v6Table(buildV6Row(loop6, 8888, 4242), buildV6Row(loop6, 9999, 4242))
	if got := selectSingleCandidate(4242, map[uint32][]byte{23: two6, 2: {0, 0, 0, 0}}); got != "" {
		t.Fatalf("same-family ambiguity must fail closed, got %q", got)
	}
	// Cross-family ambiguity: one v4 + one v6 eligible -> fail closed.
	row4 := make([]byte, 24)
	row4[0] = 2
	row4[4] = 127
	row4[8] = byte((8888 >> 8) & 0xff)
	row4[9] = byte(8888 & 0xff)
	row4[20] = byte(4242 & 0xff)
	row4[21] = byte((4242 >> 8) & 0xff)
	tab4 := append([]byte{1, 0, 0, 0}, row4...)
	if got := selectSingleCandidate(4242, map[uint32][]byte{23: one6, 2: tab4}); got != "" {
		t.Fatalf("cross-family ambiguity must fail closed, got %q", got)
	}
	// Missing family table -> incomplete enumeration -> fail closed.
	if got := selectSingleCandidate(4242, map[uint32][]byte{23: one6}); got != "" {
		t.Fatalf("missing family must fail closed, got %q", got)
	}
	// Single valid candidate across both families -> selected.
	if got := selectSingleCandidate(4242, map[uint32][]byte{23: one6, 2: {0, 0, 0, 0}}); got != "[::1]:8888" {
		t.Fatalf("single candidate must be selected, got %q", got)
	}
	// PID 0 through the production aggregation path -> fail closed.
	if got := selectSingleCandidate(0, map[uint32][]byte{23: one6, 2: {0, 0, 0, 0}}); got != "" {
		t.Fatalf("pid=0 must fail closed, got %q", got)
	}
}

func TestCollectListenersCheckedRejectsTruncated(t *testing.T) {
	loop6 := make([]byte, 16)
	loop6[15] = 1
	full := v6Table(buildV6Row(loop6, 8888, 4242), buildV6Row(loop6, 9999, 4242))
	truncated := full[:len(full)-10] // declares 2 rows, contains <2
	if _, ok := collectListenersChecked(truncated, 4242, 23); ok {
		t.Fatal("truncated table must be rejected")
	}
	if _, ok := collectListenersChecked(full, 0, 23); ok {
		t.Fatal("pid=0 must be rejected by checked collector")
	}
	if _, ok := collectListenersChecked(full, 4242, 99); ok {
		t.Fatal("unsupported family must be rejected")
	}
	if got := selectSingleCandidate(4242, map[uint32][]byte{23: truncated, 2: {0, 0, 0, 0}}); got != "" {
		t.Fatalf("truncated enumeration must fail closed, got %q", got)
	}
}

// --- parseLevels per-model shape isolation (table-driven) ---

func TestParseLevelsMalformedShapesIsolatedPerModel(t *testing.T) {
	good := `{"id":"good","reasoning_efforts":[{"value":"low"}]}`
	cases := map[string]string{
		"mixed object+string": `{"id":"m1","reasoning_efforts":[{"value":"low"},"high"]}`,
		"null element":        `{"id":"m1","reasoning_efforts":[{"value":"low"},null]}`,
		"number element":      `{"id":"m1","reasoning_efforts":[{"value":"low"},7]}`,
		"missing value":       `{"id":"m1","reasoning_efforts":[{"value":"low"},{"novalue":1}]}`,
		"non-string value":    `{"id":"m1","reasoning_efforts":[{"value":"low"},{"value":3}]}`,
		"scalar container":    `{"id":"m1","reasoning_efforts":"low"}`,
		"object container":    `{"id":"m1","reasoning_efforts":{"value":"low"}}`,
		"list element":        `{"id":"m1","reasoning_efforts":[{"value":"low"},["high"]]}`,
	}
	for name, badEntry := range cases {
		body := []byte(`{"data":[` + badEntry + `,` + good + `]}`)
		levels, err := parseLevels(body)
		if err != nil {
			t.Fatalf("%s: parse error %v", name, err)
		}
		if _, present := levels["m1"]; present {
			t.Errorf("%s: malformed model must inject nothing, got %v", name, levels["m1"])
		}
		if got := levels["good"]; len(got) != 1 || got[0] != "low" {
			t.Errorf("%s: valid neighbor must survive, got %v", name, got)
		}
	}
	// Homogeneous legacy string arrays remain accepted.
	body := []byte(`{"data":[{"id":"legacy","reasoning_efforts":["low","high"]}]}`)
	levels, err := parseLevels(body)
	if err != nil {
		t.Fatalf("legacy parse: %v", err)
	}
	if got := levels["legacy"]; len(got) != 2 || got[0] != "low" || got[1] != "high" {
		t.Fatalf("legacy homogeneous strings = %v", got)
	}
}

// --- parseLevels per-entry isolation: malformed entries never abort ---

func TestParseLevelsMalformedEntriesIsolated(t *testing.T) {
	body := []byte(`{"data":[` +
		`{"id":123,"reasoning_efforts":[{"value":"low"}]},` +
		`"not-an-object",` +
		`42,` +
		`{"id":"good","reasoning_efforts":[{"value":"high"}]}` +
		`]}`)
	levels, err := parseLevels(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := levels["good"]; len(got) != 1 || got[0] != "high" {
		t.Fatalf("valid neighbor must survive malformed entries, got %v", got)
	}
	if len(levels) != 1 {
		t.Fatalf("only the valid model may be present, got %v", levels)
	}
}

// --- Enumeration-failure regressions through the twin fetch path ---
// Every failed/incomplete/ambiguous discovery MUST produce an error
// and ZERO credential-bearing host callbacks.

func TestTwinFetchEnumerationFailuresNoCallback(t *testing.T) {
	loop6 := make([]byte, 16)
	loop6[15] = 1
	one6 := v6Table(buildV6Row(loop6, 8888, 4242))
	cases := map[string]struct {
		tables map[uint32][]byte
		ok     bool
	}{
		"enumeration incomplete": {one6map(one6), false},
		"missing family":         {map[uint32][]byte{23: one6}, true},
		"ambiguous same family":  {map[uint32][]byte{23: v6Table(buildV6Row(loop6, 8888, 4242), buildV6Row(loop6, 9999, 4242)), 2: {0, 0, 0, 0}}, true},
		"truncated v6 table":     {map[uint32][]byte{23: one6[:len(one6)-10], 2: {0, 0, 0, 0}}, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			prevEnum := enumerateTcpTablesFn
			enumerateTcpTablesFn = func() (map[uint32][]byte, bool) { return tc.tables, tc.ok }
			defer func() { enumerateTcpTablesFn = prevEnum }()
			prevCall := pluginState.hostCall
			called := false
			pluginState.hostCall = func(string, []byte) ([]byte, error) { called = true; return nil, errHostUnavailable }
			defer func() { pluginState.hostCall = prevCall }()
			prevSelf := selfAddressFn
			selfAddressFn = func() string { return selfAddressWin(4242) }
			defer func() { selfAddressFn = prevSelf }()
			headers := http.Header{"Authorization": {"Bearer secret"}}
			if _, err := fetchLevelsFromTwin(context.Background(), headers, ""); err == nil {
				t.Fatalf("%s: expected discovery failure", name)
			}
			if called {
				t.Fatalf("%s: host.http.do must never be invoked on failed discovery", name)
			}
		})
	}
}

func one6map(b []byte) map[uint32][]byte { return map[uint32][]byte{23: b, 2: {0, 0, 0, 0}} }
