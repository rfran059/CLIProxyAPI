//go:build cgo

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func mtUnwrap(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	var env interceptEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("envelope: %v", err)
	}
	if !env.OK {
		t.Fatalf("envelope not ok: %+v", env.Error)
	}
	return env.Result
}

func mtRegisterPlugin(t *testing.T) {
	t.Helper()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean"))) })
	path, _ := writeProbeCfg(t, "config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		"        - name: RegProv\n          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"kreg\"\n          models:\n            - name: auto/model-a\n")
	req, errM := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("config_path: " + path + "\nsync_on_start: false\nintercept_responses: true\n"),
		SchemaVersion: 12,
	})
	mustNoErr(t, errM)
	raw, errReg := handleReg(req)
	mustNoErr(t, errReg)
	var reg abiRegistration
	if err := json.Unmarshal(mtUnwrap(t, raw), &reg); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	if !reg.Capabilities.ResponseInterceptor || !reg.Capabilities.ManagementAPI {
		t.Fatalf("capabilities = %+v", reg.Capabilities)
	}
	if reg.Metadata.Name != "Model Transparency" {
		t.Fatalf("name = %q", reg.Metadata.Name)
	}
}

func mtDirectIntercept(t *testing.T, req rpcResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	t.Helper()
	payload, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, errH := handleResponseIntercept(context.Background(), nil, payload)
	if errH != nil {
		t.Fatalf("intercept: %v", errH)
	}
	var resp pluginapi.ResponseInterceptResponse
	if err := json.Unmarshal(mtUnwrap(t, raw), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

const mtPlainListBody = `{"object":"list","data":[{"id":"model-a","object":"model"},{"id":"model-b","object":"model"}]}`

func mtStubFetch(t *testing.T, levels map[string][]string, calls *int) func() {
	t.Helper()
	prev := interceptState.fetchLevels
	interceptState.fetchLevels = func(context.Context, *pluginState, http.Header) (map[string][]string, error) {
		if calls != nil {
			*calls++
		}
		return levels, nil
	}
	return func() { interceptState.fetchLevels = prev }
}

func mtHostPort(t *testing.T, rawURL string) string {
	t.Helper()
	h := strings.TrimPrefix(rawURL, "http://")
	if h == rawURL {
		t.Fatalf("unexpected server URL %q", rawURL)
	}
	return h
}

// mtVerifyStub forces the OS connection-table verification outcome.
func mtVerifyStub(t *testing.T, endpoint string, ownedOK, establishedOK bool) func() {
	t.Helper()
	prevOwned := ownedLoopbackEndpointsFn
	prevEst := establishedServerOwnerFn
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) {
		if ownedOK {
			return []string{endpoint}, true
		}
		return nil, true
	}
	establishedServerOwnerFn = func(string, string, uint32) bool { return establishedOK }
	return func() {
		ownedLoopbackEndpointsFn = prevOwned
		establishedServerOwnerFn = prevEst
	}
}

func TestMTRegistrationDeclaresResponseInterceptor(t *testing.T) {
	mtRegisterPlugin(t)
}

func TestMTAbiInterceptDispatchWithRegistration(t *testing.T) {
	mtRegisterPlugin(t)
	var calls int
	defer mtStubFetch(t, map[string][]string{"model-a": {"low", "high"}}, &calls)()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(mtPlainListBody),
			RequestHeaders: http.Header{"User-Agent": {"some-client"}},
		},
	})
	mustNoErr(t, err)
	raw, errM := handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	mustNoErr(t, errM)
	var resp pluginapi.ResponseInterceptResponse
	if err := json.Unmarshal(mtUnwrap(t, raw), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Body) == 0 || !strings.Contains(string(resp.Body), `"reasoning_efforts"`) {
		t.Fatalf("expected rewritten body, got %q", resp.Body)
	}
	if calls != 1 {
		t.Fatalf("fetch calls = %d", calls)
	}
}

func TestMTInterceptInjectsLevels(t *testing.T) {
	var calls int
	defer mtStubFetch(t, map[string][]string{"model-a": {"low", "high"}}, &calls)()
	resp := mtDirectIntercept(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(mtPlainListBody),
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

// models-only model-list responses are injected too (Codex/Gemini shape).
func TestMTInterceptInjectsModelsKey(t *testing.T) {
	var calls int
	defer mtStubFetch(t, map[string][]string{"model-a": {"low", "high"}}, &calls)()
	resp := mtDirectIntercept(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(`{"models":[{"id":"model-a","object":"model"},{"id":"model-b","object":"model"}]}`),
			RequestHeaders: http.Header{"User-Agent": {"codex-client"}},
		},
	})
	if len(resp.Body) == 0 {
		t.Fatal("expected rewritten models-key body")
	}
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("decode rewritten: %v", err)
	}
	if len(doc.Models) != 2 {
		t.Fatalf("models entries = %d", len(doc.Models))
	}
	efforts, _ := doc.Models[0]["reasoning_efforts"].([]any)
	if len(efforts) != 2 {
		t.Fatalf("model-a efforts = %v", doc.Models[0]["reasoning_efforts"])
	}
	if first, _ := efforts[0].(map[string]any); first["value"] != "low" {
		t.Fatalf("first effort = %v", efforts[0])
	}
	if _, present := doc.Models[1]["reasoning_efforts"]; present {
		t.Fatal("model-b must not gain reasoning_efforts without declared levels")
	}
}

// Ineligible responses must be rejected BEFORE any credential-bearing fetch.
func TestMTInterceptIneligibleZeroFetches(t *testing.T) {
	bigBody := make([]byte, maxInterceptBodySize+1)
	cases := []struct {
		name string
		req  rpcResponseInterceptRequest
	}{
		{"execution kind", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindExecution, StatusCode: 200, Body: []byte(mtPlainListBody)}}},
		{"count_tokens kind", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindCountTokens, StatusCode: 200, Body: []byte(mtPlainListBody)}}},
		{"empty kind (no legacy contract)", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: "", StatusCode: 200, Body: []byte(mtPlainListBody)}}},
		{"status zero", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 0, Body: []byte(mtPlainListBody)}}},
		{"status 500", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 500, Body: []byte(mtPlainListBody)}}},
		{"grok-shell recursion guard", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(mtPlainListBody),
			RequestHeaders: http.Header{"User-Agent": {"hermes grok-shell-compatible"}}}}},
		{"empty body", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200}}},
		{"oversized body", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: bigBody}}},
		{"data not an array", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":"oops"}`)}}},
		{"models not an array", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"models":"oops"}`)}}},
		{"valid data with non-array models", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":[{"id":"model-a"}],"models":"oops"}`)}}},
		{"non-array models before valid data", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"models":"oops","data":[{"id":"model-a"}]}`)}}},
		{"valid models with non-array data", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"models":[{"id":"model-a"}],"data":"oops"}`)}}},
		{"non-array data before valid models", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":"oops","models":[{"id":"model-a"}]}`)}}},
		{"no data or models array", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"object":"list"}`)}}},
		{"malformed json", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{not json`)}}},
		{"data is null not array", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":null}`)}}},
		{"truncated after data opener", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":[`)}}},
		{"trailing content after object", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":[]} trailing`)}}},
		{"conflicting duplicate data keys", rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(`{"data":[],"data":[{"id":"model-a"}]}`)}}},
	}
	for _, tc := range cases {
		calls := 0
		restore := mtStubFetch(t, map[string][]string{"model-a": {"low"}}, &calls)
		resp := mtDirectIntercept(t, tc.req)
		restore()
		if len(resp.Body) != 0 {
			t.Fatalf("%s: must pass through untouched, got body %s", tc.name, resp.Body)
		}
		if calls != 0 {
			t.Fatalf("%s: ineligible response must not trigger a twin fetch (calls=%d)", tc.name, calls)
		}
	}
}

func TestMTInterceptFetchFailurePassesThrough(t *testing.T) {
	prev := interceptState.fetchLevels
	interceptState.fetchLevels = func(context.Context, *pluginState, http.Header) (map[string][]string, error) {
		return nil, errTwinBadStatus
	}
	defer func() { interceptState.fetchLevels = prev }()
	resp := mtDirectIntercept(t, rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:       pluginapi.ResponseInterceptKindModelList,
			StatusCode: 200,
			Body:       []byte(mtPlainListBody),
		},
	})
	if len(resp.Body) != 0 {
		t.Fatal("fetch failure must pass through untouched")
	}
}

// --- levels cache is scoped to the caller's Authorization ---

func TestMTLevelsCacheScopedToAuthorization(t *testing.T) {
	interceptResetCache()
	var calls int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		calls++
		switch r.Header.Get("Authorization") {
		case "Bearer key-A":
			wb(w, `{"data":[{"id":"same-model","reasoning_efforts":[{"value":"low"}]}]}`)
		case "Bearer key-B":
			wb(w, `{"data":[{"id":"same-model","reasoning_efforts":[{"value":"high"}]}]}`)
		default:
			wdet(w, 401, "{}")
		}
	})
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return mtHostPort(t, srv.URL) }
	defer mtVerifyStub(t, mtHostPort(t, srv.URL), true, true)()
	prevNow := interceptState.now
	now := time.Unix(1_700_000_000, 0)
	interceptState.now = func() time.Time { return now }
	defer func() {
		interceptState.resolveAddr = prevAddr
		interceptState.now = prevNow
		interceptResetCache()
	}()

	hdrA := http.Header{"Authorization": {"Bearer key-A"}}
	hdrB := http.Header{"Authorization": {"Bearer key-B"}}
	a1, err := fetchLevelsLive(context.Background(), nil, hdrA)
	if err != nil || len(a1["same-model"]) != 1 || a1["same-model"][0] != "low" {
		t.Fatalf("A first: %v %v", a1, err)
	}
	a2, err := fetchLevelsLive(context.Background(), nil, hdrA)
	if err != nil || a2["same-model"][0] != "low" {
		t.Fatalf("A cached: %v %v", a2, err)
	}
	if calls != 1 {
		t.Fatalf("calls after A cached = %d, want 1", calls)
	}
	// Different credential for the SAME model id must NOT see A's levels.
	b1, err := fetchLevelsLive(context.Background(), nil, hdrB)
	if err != nil || len(b1["same-model"]) != 1 || b1["same-model"][0] != "high" {
		t.Fatalf("B must get its own levels, got %v err=%v (A leaked?)", b1, err)
	}
	if calls != 2 {
		t.Fatalf("calls after B = %d, want 2", calls)
	}
	// Missing Authorization: no fetch, no cache hit, error.
	empty, err := fetchLevelsLive(context.Background(), nil, http.Header{"User-Agent": {"x"}})
	if err == nil || len(empty) != 0 {
		t.Fatalf("missing auth must error with no levels: %v %v", empty, err)
	}
	if calls != 2 {
		t.Fatalf("missing auth must not fetch (calls=%d)", calls)
	}
	// Reconfigure/shutdown resets the cache: expired entry + reset forces refetch.
	interceptResetCache()
	a3, err := fetchLevelsLive(context.Background(), nil, hdrA)
	if err != nil || a3["same-model"][0] != "low" {
		t.Fatalf("A after reset: %v %v", a3, err)
	}
	if calls != 3 {
		t.Fatalf("calls after reset = %d, want 3", calls)
	}
	// TTL expiry: stale entry never served; refresh failure propagates.
	now = now.Add(levelsCacheTTL + time.Second)
	interceptState.resolveAddr = func(*pluginState) string { return "" }
	if _, err := fetchLevelsLive(context.Background(), nil, hdrA); err == nil {
		t.Fatal("expired cache + discovery failure must propagate, never serve stale")
	}
}

func TestMTTwinRequestShapeAndNoRedirect(t *testing.T) {
	interceptResetCache()
	var mu sync.Mutex
	var gotAuth, gotUA, gotPath string
	var redirectTargetHits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/models":
			gotAuth = r.Header.Get("Authorization")
			gotUA = r.Header.Get("User-Agent")
			gotPath = r.URL.Path
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/elsewhere":
			redirectTargetHits++
			wb(w, `{"data":[{"id":"m","reasoning_efforts":["low"]}]}`)
		}
	})
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return mtHostPort(t, srv.URL) }
	defer mtVerifyStub(t, mtHostPort(t, srv.URL), true, true)()
	defer func() {
		interceptState.resolveAddr = prevAddr
		interceptResetCache()
	}()

	headers := http.Header{
		"Authorization": {"Bearer twin-key"},
		"User-Agent":    {"my-client"},
		"Host":          {"evil.example:8888"}, // must never affect addressing
	}
	levels, err := fetchLevelsLive(context.Background(), nil, headers)
	if err == nil || len(levels) != 0 {
		t.Fatalf("redirect response must fail the twin fetch, got %v err=%v", levels, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v1/models" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer twin-key" {
		t.Fatalf("authorization not forwarded as-is: %q", gotAuth)
	}
	if !strings.Contains(strings.ToLower(gotUA), "grok-shell") || !strings.Contains(gotUA, "my-client") {
		t.Fatalf("UA = %q", gotUA)
	}
	if redirectTargetHits != 0 {
		t.Fatalf("redirect was followed: target hits = %d", redirectTargetHits)
	}
	// The 302 itself is a failure: no levels.
	if len(levels) != 0 {
		t.Fatalf("3xx must not produce levels: %v", levels)
	}
}

func TestMTTwinBadBodies(t *testing.T) {
	interceptResetCache()
	for _, body := range []string{"", strings.Repeat("x", maxTwinBodyBytes+1)} {
		body := body
		srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, body) })
		prevAddr := interceptState.resolveAddr
		interceptState.resolveAddr = func(*pluginState) string { return mtHostPort(t, srv.URL) }
		restoreVerify := mtVerifyStub(t, mtHostPort(t, srv.URL), true, true)
		levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer k"}})
		interceptState.resolveAddr = prevAddr
		restoreVerify()
		if err == nil || len(levels) != 0 {
			t.Fatalf("bad body len=%d must fail, got %v err=%v", len(body), levels, err)
		}
	}
}

func TestMTResolveSelfAddressFromConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(cfg, []byte("server:\n  host: 127.0.0.1\n  port: 18345\n"), 0o644))
	legacy := filepath.Join(dir, "legacy.yaml")
	mustNoErr(t, os.WriteFile(legacy, []byte("host: \"\"\nport: 18888\n"), 0o644))
	remote := filepath.Join(dir, "remote.yaml")
	mustNoErr(t, os.WriteFile(remote, []byte("server:\n  host: 192.168.1.9\n  port: 18888\n"), 0o644))
	prevOwned := ownedLoopbackEndpointsFn
	defer func() { ownedLoopbackEndpointsFn = prevOwned }()
	ownedLoopbackEndpointsFn = func(pid uint32) ([]string, bool) {
		return []string{"127.0.0.1:18345", "127.0.0.1:18888"}, true
	}
	if got := configuredLoopbackEndpoint(cfg); got != "127.0.0.1:18345" {
		t.Fatalf("v8 config endpoint = %q", got)
	}
	if got := configuredLoopbackEndpoint(legacy); got != "127.0.0.1:18888" {
		t.Fatalf("legacy wildcard endpoint = %q", got)
	}
	if got := configuredLoopbackEndpoint(remote); got != "" {
		t.Fatalf("non-loopback bind must be rejected, got %q", got)
	}
	mk := func(path string) *pluginState {
		return &pluginState{cfg: Config{ConfigPath: path}}
	}
	if got := resolveSelfAddress(mk(cfg)); got != "127.0.0.1:18345" {
		t.Fatalf("owned config endpoint = %q", got)
	}
	if got := resolveSelfAddress(mk(legacy)); got != "127.0.0.1:18888" {
		t.Fatalf("owned legacy wildcard endpoint = %q", got)
	}
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return []string{"127.0.0.1:9999"}, true }
	if got := resolveSelfAddress(mk(cfg)); got != "" {
		t.Fatalf("endpoint not owned by pid must fail closed, got %q", got)
	}
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return nil, false }
	if got := resolveSelfAddress(mk(cfg)); got != "" {
		t.Fatalf("incomplete enumeration must fail closed, got %q", got)
	}
	// Missing / empty config path fails closed.
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return []string{"127.0.0.1:18345"}, true }
	if got := resolveSelfAddress(nil); got != "" {
		t.Fatalf("nil plugin state must fail closed, got %q", got)
	}
	if got := resolveSelfAddress(mk(filepath.Join(dir, "missing.yaml"))); got != "" {
		t.Fatalf("missing config must fail closed, got %q", got)
	}
}

func TestMTMergePreservesLargeIntegers(t *testing.T) {
	body := []byte(`{"data":[{"id":"m1","max_tokens":9007199254740993}],"cursor":9007199254740993,"half":0.5}`)
	out, changed := mergeReasoningEfforts(body, map[string][]string{"m1": {"low"}})
	if !changed {
		t.Fatal("expected change")
	}
	s := string(out)
	if strings.Count(s, "9007199254740993") != 2 {
		t.Fatalf("large integer not preserved losslessly: %s", s)
	}
	if !strings.Contains(s, `"reasoning_efforts"`) {
		t.Fatalf("efforts missing: %s", s)
	}
}

func TestMTMergeModelsKeyAndMalformed(t *testing.T) {
	body := []byte(`{"object":"list","models":[{"id":"m1"}]}`)
	out, changed := mergeReasoningEfforts(body, map[string][]string{"m1": {"medium", "none"}})
	if !changed || out == nil {
		t.Fatalf("models-only body must be rewritten: changed=%v out=%s", changed, out)
	}
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	mustNoErr(t, json.Unmarshal(out, &doc))
	if len(doc.Models) != 1 {
		t.Fatalf("models entries = %d", len(doc.Models))
	}
	if _, ok := doc.Models[0]["reasoning_efforts"]; !ok {
		t.Fatal("models entry must gain reasoning_efforts")
	}
	if _, changed := mergeReasoningEfforts([]byte(`{not json`), map[string][]string{"m1": {"low"}}); changed {
		t.Fatal("malformed body must not report changed")
	}
	data := []byte(`{"data":[{"id":"m1"}]}`)
	if _, changed := mergeReasoningEfforts(data, map[string][]string{"other": {"low"}}); changed {
		t.Fatal("unmatched ids must not report changed")
	}
}

func TestMTParseLevelsNormalizes(t *testing.T) {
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

func TestMTParseLevelsRejectsBlankElementWholesale(t *testing.T) {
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

func TestMTParseLevelsMalformedShapesIsolated(t *testing.T) {
	body := []byte(`{"data":[42,{"id":"bare","reasoning_efforts":["Low","HIGH"]},{"id":"mixed","reasoning_efforts":[{"value":"low"},"high"]},{"id":"badnum","reasoning_efforts":[{"value":3}]},{"id":"ok","reasoning_efforts":[{"value":"medium"}]}]}`)
	levels, err := parseLevels(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := levels["bare"]; len(got) != 2 || got[0] != "low" || got[1] != "high" {
		t.Fatalf("bare string list = %v", got)
	}
	for _, bad := range []string{"mixed", "badnum"} {
		if _, present := levels[bad]; present {
			t.Fatalf("%s must be rejected wholesale, got %v", bad, levels[bad])
		}
	}
	if got := levels["ok"]; len(got) != 1 || got[0] != "medium" {
		t.Fatalf("valid neighbor levels = %v", got)
	}
}

func TestMTInterceptInFlightDrainsOnRetire(t *testing.T) {
	mtRegisterPlugin(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	prev := interceptState.fetchLevels
	interceptState.fetchLevels = func(ctx context.Context, _ *pluginState, _ http.Header) (map[string][]string, error) {
		close(entered)
		// Deliberately ignore ctx cancellation: the point is that retirement
		// waits for the in-flight callback to drain, not that the fetch
		// happens to bail out early.
		<-release
		return map[string][]string{"model-a": {"low"}}, nil
	}
	defer func() { interceptState.fetchLevels = prev }()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(mtPlainListBody),
		},
	})
	mustNoErr(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("intercept fetch never entered")
	}
	retired := make(chan struct{})
	go func() {
		retireGeneration()
		close(retired)
	}()
	select {
	case <-retired:
		t.Fatal("retireGeneration returned while intercept callback was in flight")
	case <-time.After(150 * time.Millisecond):
	}
	// Retire canceled the call context: fetch observes cancellation and the
	// call finishes; retireGeneration then returns.
	close(release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("intercept call never finished")
	}
	select {
	case <-retired:
	case <-time.After(10 * time.Second):
		t.Fatal("retireGeneration never finished after interception drained")
	}
	// Leave the ABI ready for a later registration (retire marks shutting).
	abiState.Lock()
	abiState.shutting = false
	abiState.Unlock()
}

// --- TCP table row parsing (ownership proof) ---

func mtV6Row(addr []byte, port uint16, pid uint32) []byte {
	// MIB_TCP6ROW_OWNER_PID: LocalAddr(16) Scope(4) LocalPort(4)
	// RemoteAddr(16) RemoteScope(4) RemotePort(4) State(4) Pid(4) = 56B.
	row := make([]byte, 56)
	copy(row[0:16], addr)
	row[20] = byte(port >> 8)
	row[21] = byte(port)
	row[48] = 2
	row[52] = byte(pid)
	row[53] = byte(pid >> 8)
	row[54] = byte(pid >> 16)
	row[55] = byte(pid >> 24)
	return row
}

func mtV6Table(rows ...[]byte) []byte {
	out := make([]byte, 4)
	n := uint32(len(rows))
	out[0] = byte(n)
	for _, r := range rows {
		out = append(out, r...)
	}
	return out
}

func mtV4Row(addr [4]byte, port uint16, pid uint32, state uint32) []byte {
	// MIB_TCPROW_OWNER_PID: State(4) LocalAddr(4) LocalPort(4)
	// RemoteAddr(4) RemotePort(4) Pid(4) = 24B.
	row := make([]byte, 24)
	row[0] = byte(state)
	copy(row[4:8], addr[:])
	row[8] = byte(port >> 8)
	row[9] = byte(port)
	row[20] = byte(pid)
	row[21] = byte(pid >> 8)
	row[22] = byte(pid >> 16)
	row[23] = byte(pid >> 24)
	return row
}

func mtV4Table(rows ...[]byte) []byte {
	out := make([]byte, 4)
	n := uint32(len(rows))
	out[0] = byte(n)
	for _, r := range rows {
		out = append(out, r...)
	}
	return out
}

func TestMTListenerOwnershipParsing(t *testing.T) {
	loop6 := make([]byte, 16)
	loop6[15] = 1
	got6, ok := collectListenersChecked(mtV6Table(mtV6Row(loop6, 8888, 4242)), 4242, 23)
	if !ok || len(got6) != 1 || got6[0] != "[::1]:8888" {
		t.Fatalf("native ::1 = %v ok=%v", got6, ok)
	}
	if _, ok := collectListenersChecked(mtV6Table(mtV6Row(loop6, 8888, 4242)), 0, 23); ok {
		t.Fatal("pid=0 must never be accepted")
	}
	mapped := make([]byte, 16)
	mapped[10], mapped[11], mapped[12], mapped[13] = 0xff, 0xff, 127, 0
	mapped[14], mapped[15] = 0, 1
	if got, ok := collectListenersChecked(mtV6Table(mtV6Row(mapped, 8888, 4242)), 4242, 23); !ok || len(got) != 0 {
		t.Fatalf("IPv4-mapped loopback must be rejected, got %v ok=%v", got, ok)
	}
	// IPv4: wildcard excluded, concrete loopback kept, other PID excluded,
	// non-LISTEN state excluded.
	tab4 := mtV4Table(
		mtV4Row([4]byte{0, 0, 0, 0}, 8888, 4242, 2),
		mtV4Row([4]byte{127, 0, 0, 1}, 8888, 4242, 2),
		mtV4Row([4]byte{127, 0, 0, 1}, 9999, 9999, 2),
		mtV4Row([4]byte{127, 0, 0, 1}, 7777, 4242, 1),
	)
	got4, ok := collectListenersChecked(tab4, 4242, 2)
	if !ok || len(got4) != 1 || got4[0] != "127.0.0.1:8888" {
		t.Fatalf("v4 listeners = %v ok=%v", got4, ok)
	}
	if _, ok := collectListenersChecked(tab4[:len(tab4)-4], 4242, 2); ok {
		t.Fatal("truncated table must fail closed")
	}
}

// --- connection-verification regressions: unverified destinations must
// receive ZERO Authorization bytes ---

func TestMTTwinListenerReplacedSendsNoHeader(t *testing.T) {
	interceptResetCache()
	var hits int32
	decoy := nsrvT(t, func(w hw, r *http.Request) { atomicAdd(&hits); wb(w, `{"data":[]}`) })
	ep := mtHostPort(t, decoy.URL)
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	prevDial := dialTwinFn
	dialTwinFn = func(ctx context.Context, endpoint string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", ep)
	}
	prevOwned := ownedLoopbackEndpointsFn
	prevEst := establishedServerOwnerFn
	// Listener at endpoint is no longer owned by this PID (replaced).
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return nil, true }
	establishedServerOwnerFn = func(string, string, uint32) bool { return true }
	defer func() {
		interceptState.resolveAddr = prevAddr
		dialTwinFn = prevDial
		ownedLoopbackEndpointsFn = prevOwned
		establishedServerOwnerFn = prevEst
		interceptResetCache()
	}()
	levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer secret-A"}})
	if err == nil || len(levels) != 0 {
		t.Fatalf("replaced listener must fail verification: %v %v", levels, err)
	}
	time.Sleep(100 * time.Millisecond)
	if atomicLoad(&hits) != 0 {
		t.Fatalf("replaced listener received an HTTP request: hits=%d", hits)
	}
}

func TestMTTwinDifferentListenerNoHeader(t *testing.T) {
	interceptResetCache()
	var hits int32
	decoy := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"m","reasoning_efforts":["low"]}]}`)
	})
	decoyEP := mtHostPort(t, decoy.URL)
	configuredEP := "127.0.0.1:1" // the addressed endpoint is NOT the decoy
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return configuredEP }
	prevDial := dialTwinFn
	// Dial is steered to a different listener in the same process.
	dialTwinFn = func(ctx context.Context, endpoint string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", decoyEP)
	}
	prevOwned := ownedLoopbackEndpointsFn
	prevEst := establishedServerOwnerFn
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return []string{configuredEP}, true }
	establishedServerOwnerFn = func(string, string, uint32) bool { return true }
	defer func() {
		interceptState.resolveAddr = prevAddr
		dialTwinFn = prevDial
		ownedLoopbackEndpointsFn = prevOwned
		establishedServerOwnerFn = prevEst
		interceptResetCache()
	}()
	levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer secret-B"}})
	if err == nil || len(levels) != 0 {
		t.Fatalf("redirected dial must fail verification: %v %v", levels, err)
	}
	time.Sleep(100 * time.Millisecond)
	if atomicLoad(&hits) != 0 {
		t.Fatalf("different same-process listener received an HTTP request: hits=%d", hits)
	}
}

func TestMTTwinConnectionNotOwnedNoHeader(t *testing.T) {
	interceptResetCache()
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"m","reasoning_efforts":["low"]}]}`)
	})
	ep := mtHostPort(t, srv.URL)
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	restoreVerify := mtVerifyStub(t, ep, true, false)
	defer func() {
		interceptState.resolveAddr = prevAddr
		restoreVerify()
		interceptResetCache()
	}()
	levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer secret-C"}})
	if err == nil || len(levels) != 0 {
		t.Fatalf("unowned established connection must fail verification: %v %v", levels, err)
	}
	time.Sleep(100 * time.Millisecond)
	if atomicLoad(&hits) != 0 {
		t.Fatalf("unverified connection received an HTTP request: hits=%d", hits)
	}
}

func TestMTMergeModelsCatalogIdentifiers(t *testing.T) {
	body := []byte(`{"models":[{"id":"m-id"},{"slug":"m-slug"},{"name":"models/m-name"},{"slug":"m-other"}]}`)
	levels := map[string][]string{"m-id": {"low"}, "m-slug": {"medium"}, "m-name": {"high"}}
	out, changed := mergeReasoningEfforts(body, levels)
	if !changed || out == nil {
		t.Fatalf("models catalog identifiers must be rewritten: changed=%v", changed)
	}
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	mustNoErr(t, json.Unmarshal(out, &doc))
	if len(doc.Models) != 4 {
		t.Fatalf("models entries = %d", len(doc.Models))
	}
	for i, want := range []string{"low", "medium", "high"} {
		efforts, ok := doc.Models[i]["reasoning_efforts"].([]any)
		if !ok || len(efforts) != 1 {
			t.Fatalf("entry %d efforts = %v", i, doc.Models[i]["reasoning_efforts"])
		}
		first, _ := efforts[0].(map[string]any)
		if first["value"] != want {
			t.Fatalf("entry %d level = %v, want %s", i, first["value"], want)
		}
	}
	if _, ok := doc.Models[3]["reasoning_efforts"]; ok {
		t.Fatal("unmatched catalog entry must not gain reasoning_efforts")
	}
}

func TestMTMergeDataAndModelsBothInjected(t *testing.T) {
	body := []byte(`{"data":[{"id":"m1"}],"models":[{"id":"m1"}]}`)
	out, changed := mergeReasoningEfforts(body, map[string][]string{"m1": {"low"}})
	if !changed {
		t.Fatal("expected data and models merge")
	}
	var doc struct {
		Data   []map[string]any `json:"data"`
		Models []map[string]any `json:"models"`
	}
	mustNoErr(t, json.Unmarshal(out, &doc))
	if _, ok := doc.Data[0]["reasoning_efforts"]; !ok {
		t.Fatal("data entry must gain reasoning_efforts")
	}
	if _, ok := doc.Models[0]["reasoning_efforts"]; !ok {
		t.Fatal("models entry must gain reasoning_efforts")
	}
}

// Each list fits within the 8 MiB merge budget alone, but both matching lists
// together exceed the shared budget; the original response must survive.
func TestMTMergeSharedBudgetAcrossLists(t *testing.T) {
	levels := map[string][]string{"m1": {strings.Repeat("a", 800000)}}
	single := []byte(`{"data":[{"id":"m1"}]}`)
	out, changed := mergeReasoningEfforts(single, levels)
	if !changed || out == nil {
		t.Fatal("single list alone must fit the shared budget")
	}
	both := []byte(`{"data":[{"id":"m1"}],"models":[{"id":"m1"}]}`)
	out, changed = mergeReasoningEfforts(both, levels)
	if changed || out != nil {
		t.Fatalf("combined lists over shared budget must fail open: changed=%v len=%d", changed, len(out))
	}
}

func TestMTMergeWorkBudgetFailOpen(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"data":[`)
	const n = 40000
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"m1"}`)
	}
	b.WriteString(`]}`)
	levels := map[string][]string{"m1": {"none", "minimal", "low", "medium", "high", "xhigh", "max"}}
	out, changed := mergeReasoningEfforts([]byte(b.String()), levels)
	if changed || out != nil {
		t.Fatalf("over-budget merge must fail open without output: changed=%v len=%d", changed, len(out))
	}
}

func TestMTMergeEscapeHeavyBudgetFailOpen(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"data":[`)
	const n = 200
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"m1"}`)
	}
	b.WriteString(`]}`)
	// Escape-heavy long value repeated across every matching entry: the
	// escaped-byte accounting must reject BEFORE expanding any entry.
	levels := map[string][]string{"m1": {strings.Repeat(`"`, 10000)}}
	out, changed := mergeReasoningEfforts([]byte(b.String()), levels)
	if changed || out != nil {
		t.Fatalf("escape-heavy over-budget merge must fail open: changed=%v len=%d", changed, len(out))
	}
}

func TestMTInterceptDisabledSuppressesCapabilityAndDispatch(t *testing.T) {
	interceptResetCache()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean"))) })
	path, _ := writeProbeCfg(t, "config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		"        - name: DisProv\n          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"kdis\"\n          models:\n            - name: auto/model-a\n")
	req, errM := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("config_path: " + path + "\nsync_on_start: false\nintercept_responses: false\n"),
		SchemaVersion: 12,
	})
	mustNoErr(t, errM)
	raw, errReg := handleReg(req)
	mustNoErr(t, errReg)
	var reg abiRegistration
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &reg))
	if reg.Capabilities.ResponseInterceptor {
		t.Fatal("intercept_responses:false must suppress the response_interceptor capability")
	}
	if !reg.Capabilities.ManagementAPI {
		t.Fatal("management_api must remain advertised")
	}
	var calls int
	restore := mtStubFetch(t, map[string][]string{"model-a": {"low"}}, &calls)
	defer restore()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(mtPlainListBody),
		},
	})
	mustNoErr(t, err)
	raw2, errI := handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	mustNoErr(t, errI)
	var resp pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw2), &resp))
	if len(resp.Body) != 0 || calls != 0 {
		t.Fatalf("disabled interceptor must pass through with zero fetch: body=%d calls=%d", len(resp.Body), calls)
	}
}

func TestMTInterceptOmittedKeepsSyncOnly(t *testing.T) {
	interceptResetCache()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean"))) })
	path, _ := writeProbeCfg(t, "config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		"        - name: OmitProv\n          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"komit\"\n          models:\n            - name: auto/model-a\n")
	req, errM := json.Marshal(abiLCReq{
		// intercept_responses omitted entirely: existing configs upgrading must
		// stay sync-only (no interceptor capability, no dispatch).
		ConfigYAML:    []byte("config_path: " + path + "\nsync_on_start: false\n"),
		SchemaVersion: 12,
	})
	mustNoErr(t, errM)
	raw, errReg := handleReg(req)
	mustNoErr(t, errReg)
	var reg abiRegistration
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &reg))
	if reg.Capabilities.ResponseInterceptor {
		t.Fatal("omitted intercept_responses must not advertise the response_interceptor capability")
	}
	if !reg.Capabilities.ManagementAPI {
		t.Fatal("management_api must remain advertised")
	}
	var calls int
	restore := mtStubFetch(t, map[string][]string{"model-a": {"low"}}, &calls)
	defer restore()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(mtPlainListBody),
		},
	})
	mustNoErr(t, err)
	raw2, errI := handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	mustNoErr(t, errI)
	var resp pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw2), &resp))
	if len(resp.Body) != 0 || calls != 0 {
		t.Fatalf("omitted setting must pass through with zero fetch: body=%d calls=%d", len(resp.Body), calls)
	}
}

func TestMTInterceptCanceledInvocationStartsNoFetch(t *testing.T) {
	mtRegisterPlugin(t)
	var calls int
	restore := mtStubFetch(t, map[string][]string{"model-a": {"low"}}, &calls)
	defer restore()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200, Body: []byte(mtPlainListBody),
		},
	})
	mustNoErr(t, err)
	// Direct handler with a canceled ctx.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, errH := handleResponseIntercept(ctx, nil, payload)
	mustNoErr(t, errH)
	var resp pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &resp))
	if len(resp.Body) != 0 || calls != 0 {
		t.Fatalf("canceled ctx must pass through without fetch: body=%d calls=%d", len(resp.Body), calls)
	}
	// ABI dispatch with a canceled invocation ctx.
	raw2, errM := handleABIMethod(ctx, pluginabi.MethodResponseInterceptAfter, payload)
	mustNoErr(t, errM)
	var resp2 pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw2), &resp2))
	if len(resp2.Body) != 0 || calls != 0 {
		t.Fatalf("canceled ABI invocation must pass through without fetch: calls=%d", calls)
	}
	abiState.Lock()
	abiState.shutting = false
	abiState.Unlock()
}

func TestMTInterceptCancellationReachesBlockedTwinFetch(t *testing.T) {
	mtRegisterPlugin(t)
	entered := make(chan struct{})
	var once sync.Once
	srv := nsrvT(t, func(w hw, r *http.Request) {
		once.Do(func() { close(entered) })
		<-r.Context().Done()
	})
	ep := mtHostPort(t, srv.URL)
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	restoreVerify := mtVerifyStub(t, ep, true, true)
	defer func() {
		interceptState.resolveAddr = prevAddr
		restoreVerify()
		interceptResetCache()
	}()
	interceptResetCache()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200,
			Body:           []byte(mtPlainListBody),
			RequestHeaders: http.Header{"Authorization": {"Bearer cancel-key"}},
		},
	})
	mustNoErr(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = handleABIMethod(ctx, pluginabi.MethodResponseInterceptAfter, payload)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("twin request never reached the server")
	}
	// Invocation cancellation must reach the blocked twin request WELL
	// BEFORE the 5s ordinary I/O deadline would end it.
	cancel()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("canceled invocation did not abort the blocked twin fetch promptly")
	}
	retired := make(chan struct{})
	go func() {
		retireGeneration()
		close(retired)
	}()
	select {
	case <-retired:
	case <-time.After(1 * time.Second):
		t.Fatal("retirement blocked after canceled fetch")
	}
	abiState.Lock()
	abiState.shutting = false
	abiState.Unlock()
}

// Generation retirement alone (invocation ctx still live) must abort a
// blocked twin request promptly through the generation context.
func TestMTInterceptRetirementAbortsBlockedTwinFetch(t *testing.T) {
	mtRegisterPlugin(t)
	entered := make(chan struct{})
	var once sync.Once
	srv := nsrvT(t, func(w hw, r *http.Request) {
		once.Do(func() { close(entered) })
		<-r.Context().Done()
	})
	ep := mtHostPort(t, srv.URL)
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	restoreVerify := mtVerifyStub(t, ep, true, true)
	defer func() {
		interceptState.resolveAddr = prevAddr
		restoreVerify()
		interceptResetCache()
	}()
	interceptResetCache()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind: pluginapi.ResponseInterceptKindModelList, StatusCode: 200,
			Body:           []byte(mtPlainListBody),
			RequestHeaders: http.Header{"Authorization": {"Bearer retire-key"}},
		},
	})
	mustNoErr(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("twin request never reached the server")
	}
	retired := make(chan struct{})
	go func() {
		retireGeneration()
		close(retired)
	}()
	select {
	case <-retired:
	case <-time.After(1 * time.Second):
		t.Fatal("generation retirement did not abort the blocked twin fetch promptly")
	}
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("intercept call did not finish after retirement")
	}
	abiState.Lock()
	abiState.shutting = false
	abiState.Unlock()
}

func mtRawAccept(t *testing.T, handle func(c net.Conn) []byte) (string, <-chan []byte, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustNoErr(t, err)
	ch := make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- nil
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		ch <- handle(c)
	}()
	return ln.Addr().String(), ch, func() { _ = ln.Close() }
}

func mtHeaderSizedResponse(body string, totalHeaderBytes int) string {
	prefix := "HTTP/1.1 200 OK\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n"
	suffix := "X-Pad: "
	tail := "\r\n\r\n"
	k := totalHeaderBytes - len(prefix) - len(suffix) - len(tail)
	if k < 0 {
		panic("header budget too small for response")
	}
	return prefix + suffix + strings.Repeat("a", k) + tail + body
}

// B2: the header block has its own exact 64 KiB limit, independent of the
// body allowance. A valid response at the limit is accepted; one byte over is
// rejected even with a small valid body.
func TestMTTwinHeaderSizeLimit(t *testing.T) {
	body := `{"data":[{"id":"m-at","reasoning_efforts":[{"value":"high"}]}]}`
	for _, tc := range []struct {
		name   string
		total  int
		wantOK bool
	}{
		{"exactly at limit", maxRespHeaderBytes, true},
		{"one byte over", maxRespHeaderBytes + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interceptResetCache()
			resp := mtHeaderSizedResponse(body, tc.total)
			ep, got, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				_, _ = c.Write([]byte(resp))
				return nil
			})
			defer closeLn()
			prevAddr := interceptState.resolveAddr
			interceptState.resolveAddr = func(*pluginState) string { return ep }
			restore := mtVerifyStub(t, ep, true, true)
			defer func() {
				interceptState.resolveAddr = prevAddr
				restore()
				interceptResetCache()
			}()
			levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer hdr-key"}})
			<-got
			if tc.wantOK {
				if err != nil || len(levels["m-at"]) != 1 || levels["m-at"][0] != "high" {
					t.Fatalf("at-limit headers must be accepted: levels=%v err=%v", levels, err)
				}
			} else {
				if err == nil || len(levels) != 0 {
					t.Fatalf("over-limit headers must be rejected: levels=%v err=%v", levels, err)
				}
			}
		})
	}
}

// B3 (invocation cancel): a stalled ownership verification must be abandoned
// promptly on cancellation with ZERO request bytes written.
func TestMTVerificationStallCancellationNoBytes(t *testing.T) {
	interceptResetCache()
	ep, gotBytes, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
		var got []byte
		buf := make([]byte, 1024)
		for {
			n, err := c.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				break
			}
		}
		return got
	})
	defer closeLn()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	prevOwned := ownedLoopbackEndpointsFn
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return []string{ep}, true }
	prevEst := establishedServerOwnerFn
	establishedServerOwnerFn = func(string, string, uint32) bool {
		once.Do(func() { close(entered) })
		<-release
		return true
	}
	defer func() {
		interceptState.resolveAddr = prevAddr
		ownedLoopbackEndpointsFn = prevOwned
		establishedServerOwnerFn = prevEst
		releaseOnce.Do(func() { close(release) })
		interceptResetCache()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := fetchLevelsFromTwin(ctx, nil, http.Header{"Authorization": {"Bearer stall-key"}})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("verification never started")
	}
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled verification must fail the fetch")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("cancellation did not promptly abandon stalled verification")
	}
	if time.Since(start) > 1*time.Second {
		t.Fatal("stalled verification exceeded cancellation bound")
	}
	var got []byte
	select {
	case got = <-gotBytes:
	case <-time.After(2 * time.Second):
		t.Fatal("raw listener did not observe connection close")
	}
	if len(got) != 0 {
		t.Fatalf("stalled verification must write zero request bytes, got %d", len(got))
	}
	releaseOnce.Do(func() { close(release) })
	waitChDrained(t, verifySlots, "verification worker")
}

// B3 (retirement): generation retirement must promptly abandon a stalled
// verification too, with zero request bytes written.
func TestMTVerificationStallRetirementNoBytes(t *testing.T) {
	interceptResetCache()
	mtRegisterPlugin(t)
	ep, gotBytes, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
		var got []byte
		buf := make([]byte, 1024)
		for {
			n, err := c.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				break
			}
		}
		return got
	})
	defer closeLn()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string { return ep }
	prevOwned := ownedLoopbackEndpointsFn
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return []string{ep}, true }
	prevEst := establishedServerOwnerFn
	establishedServerOwnerFn = func(string, string, uint32) bool {
		once.Do(func() { close(entered) })
		<-release
		return true
	}
	defer func() {
		interceptState.resolveAddr = prevAddr
		ownedLoopbackEndpointsFn = prevOwned
		establishedServerOwnerFn = prevEst
		releaseOnce.Do(func() { close(release) })
		interceptResetCache()
	}()

	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(mtPlainListBody),
			RequestHeaders: http.Header{"Authorization": {"Bearer retire-stall-key"}},
		},
	})
	mustNoErr(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("verification never started")
	}
	retired := make(chan struct{})
	go func() {
		retireGeneration()
		close(retired)
	}()
	select {
	case <-retired:
	case <-time.After(1 * time.Second):
		t.Fatal("generation retirement did not abandon stalled verification promptly")
	}
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("intercept call did not finish after retirement")
	}
	var got []byte
	select {
	case got = <-gotBytes:
	case <-time.After(2 * time.Second):
		t.Fatal("raw listener did not observe connection close")
	}
	if len(got) != 0 {
		t.Fatalf("retirement during verification must write zero request bytes, got %d", len(got))
	}
	releaseOnce.Do(func() { close(release) })
	waitChDrained(t, verifySlots, "verification worker")
	abiState.Lock()
	abiState.shutting = false
	abiState.Unlock()
}

func waitChDrained(t *testing.T, ch chan struct{}, name string) {
	t.Helper()
	deadline := time.Now().Add(1 * time.Second)
	for len(ch) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(ch) != 0 {
		t.Fatalf("%s did not exit after release", name)
	}
}

// B3 (discovery): stalled discovery is bounded by the SAME total budget,
// cancellation abandons it promptly, and repeated calls while the single
// non-cancelable worker is stalled fail open immediately without spawning
// workers, dialing, or writing request bytes.
func TestMTDiscoveryStallTimeoutAccumulationAndCancel(t *testing.T) {
	interceptResetCache()
	prevTimeout := twinHTTPTimeout
	twinHTTPTimeout = 150 * time.Millisecond
	prevDial := dialTwinFn
	var dials int32
	dialTwinFn = func(ctx context.Context, endpoint string) (net.Conn, error) {
		atomic.AddInt32(&dials, 1)
		return nil, errTwinRequest
	}
	defer func() {
		twinHTTPTimeout = prevTimeout
		dialTwinFn = prevDial
		interceptResetCache()
	}()

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var calls int32
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string {
		atomic.AddInt32(&calls, 1)
		once.Do(func() { close(entered) })
		<-release
		return "127.0.0.1:1"
	}
	defer func() { interceptState.resolveAddr = prevAddr }()

	start := time.Now()
	errCh := make(chan error, 1)
	go func() {
		_, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer disc"}})
		errCh <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("discovery never started")
	}
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("stalled discovery must fail the fetch")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("discovery stall was not bounded by the shared timeout budget")
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("timeout fired before the configured budget")
	}

	// The single discovery worker is still stalled: repeated calls must fail
	// open immediately, without spawning workers or dialing.
	for i := 0; i < 10; i++ {
		beg := time.Now()
		_, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer disc"}})
		if err == nil {
			t.Fatalf("call %d must fail closed while discovery worker is stalled", i)
		}
		if time.Since(beg) > 100*time.Millisecond {
			t.Fatalf("call %d blocked on the stalled discovery worker", i)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("stalled discovery spawned extra workers: resolver calls=%d", got)
	}
	if got := atomic.LoadInt32(&dials); got != 0 {
		t.Fatalf("stalled discovery must not dial: dials=%d", got)
	}
	close(release)
	waitChDrained(t, discoverySlots, "discovery worker")

	// Invocation cancellation must abandon a stalled discovery promptly,
	// well before the (longer) fetch timeout.
	twinHTTPTimeout = 2 * time.Second
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	var once2 sync.Once
	interceptState.resolveAddr = func(*pluginState) string {
		once2.Do(func() { close(entered2) })
		<-release2
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() {
		_, err := fetchLevelsFromTwin(ctx, nil, http.Header{"Authorization": {"Bearer disc"}})
		done2 <- err
	}()
	select {
	case <-entered2:
	case <-time.After(2 * time.Second):
		t.Fatal("second discovery never started")
	}
	cancelStart := time.Now()
	cancel()
	select {
	case err := <-done2:
		if err == nil {
			t.Fatal("canceled discovery must fail the fetch")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("invocation cancellation did not abandon stalled discovery promptly")
	}
	if elapsed := time.Since(cancelStart); elapsed > 400*time.Millisecond {
		t.Fatalf("invocation cancellation took %v with a 2s timeout (must not wait for timeout)", elapsed)
	}
	close(release2)
	waitChDrained(t, discoverySlots, "discovery worker")
	if got := atomic.LoadInt32(&dials); got != 0 {
		t.Fatalf("stalled discovery must never dial: dials=%d", got)
	}
}

// B3 (shared budget across phases): time spent in successful discovery is not
// reset — a downstream stalled phase only gets the REMAINING budget.
func TestMTDiscoveryTimeConsumedFromSharedBudget(t *testing.T) {
	interceptResetCache()
	prevTimeout := twinHTTPTimeout
	twinHTTPTimeout = 600 * time.Millisecond
	prevDial := dialTwinFn
	dialTwinFn = defaultDialTwin
	prevAddr := interceptState.resolveAddr
	prevEst := establishedServerOwnerFn
	prevOwned := ownedLoopbackEndpointsFn
	defer func() {
		twinHTTPTimeout = prevTimeout
		dialTwinFn = prevDial
		interceptState.resolveAddr = prevAddr
		establishedServerOwnerFn = prevEst
		ownedLoopbackEndpointsFn = prevOwned
		interceptResetCache()
	}()
	// Raw listener that accepts but never reads/writes; verification stalls
	// before any request bytes would be written.
	ep, gotBytes, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
		var got []byte
		buf := make([]byte, 1024)
		for {
			n, err := c.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				break
			}
		}
		return got
	})
	defer closeLn()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	interceptState.resolveAddr = func(*pluginState) string {
		time.Sleep(300 * time.Millisecond) // spends half the budget successfully
		return ep
	}
	ownedLoopbackEndpointsFn = func(uint32) ([]string, bool) { return []string{ep}, true }
	establishedServerOwnerFn = func(string, string, uint32) bool {
		once.Do(func() { close(entered) })
		<-release
		return true
	}
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer budget-key"}})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("downstream verification never started after discovery")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled downstream phase must fail the fetch")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("shared deadline did not bound the downstream phase")
	}
	elapsed := time.Since(start)
	if elapsed < 450*time.Millisecond {
		t.Fatalf("fetch returned too early (%v); expected remaining budget near 300ms plus 300ms discovery", elapsed)
	}
	if elapsed > 850*time.Millisecond {
		t.Fatalf("deadline appears reset after discovery: elapsed=%v (budget 600ms, discovery 300ms)", elapsed)
	}
	close(release)
	select {
	case got := <-gotBytes:
		if len(got) != 0 {
			t.Fatalf("stalled verification must write zero request bytes, got %d", len(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("raw listener did not observe close")
	}
	waitChDrained(t, verifySlots, "verification worker")
}

// B2/B3: rejected responses (non-200 or decoded body over 4 MiB) close the
// dedicated socket BEFORE Body.Close cleanup, so a peer that withholds the
// remainder of a framed body cannot stall fail-open until the socket deadline.
func TestMTTwinRejectionClosesSocketWithoutDraining(t *testing.T) {
	interceptResetCache()
	cases := []struct {
		name       string
		head       string
		bodyPrefix []byte
	}{
		{
			"non-200 withheld body",
			"HTTP/1.1 500 Oops\r\nContent-Length: 1048576\r\nConnection: keep-alive\r\n\r\n",
			[]byte("partial"),
		},
		{
			"oversized decoded body withheld remainder",
			"HTTP/1.1 200 OK\r\nContent-Length: 9999999\r\nConnection: keep-alive\r\n\r\n",
			bytes.Repeat([]byte("a"), maxTwinBodyBytes+1),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			interceptResetCache()
			ep, got, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				_, _ = c.Write([]byte(tc.head))
				_, _ = c.Write(tc.bodyPrefix)
				// Withhold the remainder and observe when the client closes.
				var rest []byte
				buf := make([]byte, 1024)
				for {
					n, err := c.Read(buf)
					rest = append(rest, buf[:n]...)
					if err != nil {
						break
					}
				}
				return rest
			})
			defer closeLn()
			prevAddr := interceptState.resolveAddr
			interceptState.resolveAddr = func(*pluginState) string { return ep }
			restore := mtVerifyStub(t, ep, true, true)
			defer func() {
				interceptState.resolveAddr = prevAddr
				restore()
				interceptResetCache()
			}()
			start := time.Now()
			levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer reject-key"}})
			elapsed := time.Since(start)
			if err == nil || len(levels) != 0 {
				t.Fatalf("rejected response must fail open: err=%v levels=%d", err, len(levels))
			}
			if elapsed > 1*time.Second {
				t.Fatalf("rejection blocked %v (must close promptly, not wait for 5s deadline)", elapsed)
			}
			select {
			case <-got:
			case <-time.After(1 * time.Second):
				t.Fatal("peer did not observe prompt socket closure after rejection")
			}
		})
	}
}

// B3 (discovery retirement): generation retirement abandons a stalled
// discovery promptly with zero dials and zero request bytes.
func TestMTDiscoveryStallRetirement(t *testing.T) {
	interceptResetCache()
	mtRegisterPlugin(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = func(*pluginState) string {
		once.Do(func() { close(entered) })
		<-release
		return ""
	}
	prevDial := dialTwinFn
	var dials int32
	dialTwinFn = func(context.Context, string) (net.Conn, error) {
		atomic.AddInt32(&dials, 1)
		return nil, errTwinRequest
	}
	defer func() {
		interceptState.resolveAddr = prevAddr
		dialTwinFn = prevDial
		interceptResetCache()
	}()
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(mtPlainListBody),
			RequestHeaders: http.Header{"Authorization": {"Bearer disc-retire"}},
		},
	})
	mustNoErr(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = handleABIMethod(context.Background(), pluginabi.MethodResponseInterceptAfter, payload)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery never started")
	}
	retired := make(chan struct{})
	go func() {
		retireGeneration()
		close(retired)
	}()
	select {
	case <-retired:
	case <-time.After(1 * time.Second):
		t.Fatal("generation retirement did not abandon stalled discovery promptly")
	}
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("intercept call did not finish after retirement")
	}
	if got := atomic.LoadInt32(&dials); got != 0 {
		t.Fatalf("retirement during discovery must not dial: dials=%d", got)
	}
	close(release)
	waitChDrained(t, discoverySlots, "discovery worker")
	abiState.Lock()
	abiState.shutting = false
	abiState.Unlock()
}

// B2: the 4 MiB limit applies to the DECODED body, independently from chunk
// framing, for both Content-Length and chunked responses. At-limit valid JSON
// is accepted; one byte over is rejected.
func TestMTTwinDecodedBodyLimitContentLengthAndChunked(t *testing.T) {
	const prefix = `{"data":[{"id":"m-big","reasoning_efforts":[{"value":"high"}],"pad":"`
	const suffix = `"}]}`
	mkBody := func(total int) string {
		n := total - len(prefix) - len(suffix)
		if n < 0 {
			t.Fatal("body budget too small")
		}
		return prefix + strings.Repeat("a", n) + suffix
	}
	for _, encoding := range []string{"content-length", "chunked"} {
		for _, tc := range []struct {
			name   string
			total  int
			wantOK bool
		}{
			{"at decoded limit", maxTwinBodyBytes, true},
			{"one over decoded limit", maxTwinBodyBytes + 1, false},
		} {
			t.Run(encoding+"/"+tc.name, func(t *testing.T) {
				interceptResetCache()
				body := mkBody(tc.total)
				ep, got, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
					br := bufio.NewReader(c)
					for {
						line, err := br.ReadString('\n')
						if err != nil || line == "\r\n" {
							break
						}
					}
					if encoding == "content-length" {
						hdr := "HTTP/1.1 200 OK\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n"
						_, _ = c.Write([]byte(hdr))
						_, _ = c.Write([]byte(body))
					} else {
						_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n"))
						const chunk = 64 * 1024
						for off := 0; off < len(body); off += chunk {
							end := off + chunk
							if end > len(body) {
								end = len(body)
							}
							part := body[off:end]
							_, _ = fmt.Fprintf(c, "%x\r\n", len(part))
							_, _ = c.Write([]byte(part))
							_, _ = c.Write([]byte("\r\n"))
						}
						_, _ = c.Write([]byte("0\r\n\r\n"))
					}
					return nil
				})
				defer closeLn()
				prevAddr := interceptState.resolveAddr
				interceptState.resolveAddr = func(*pluginState) string { return ep }
				restore := mtVerifyStub(t, ep, true, true)
				defer func() {
					interceptState.resolveAddr = prevAddr
					restore()
					interceptResetCache()
				}()
				levels, err := fetchLevelsFromTwin(context.Background(), nil, http.Header{"Authorization": {"Bearer body-key"}})
				<-got
				if tc.wantOK {
					if err != nil || len(levels["m-big"]) != 1 || levels["m-big"][0] != "high" {
						t.Fatalf("at-limit decoded body must be accepted: err=%v levels=%d", err, len(levels))
					}
				} else {
					if err == nil || len(levels) != 0 {
						t.Fatalf("over-limit decoded body must be rejected: err=%v levels=%d", err, len(levels))
					}
				}
			})
		}
	}
}

func mtInterceptReq(t *testing.T, body string, headers http.Header) []byte {
	raw, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(body),
			RequestHeaders: headers,
		},
	})
	mustNoErr(t, err)
	return raw
}

// Finding B: invalid UTF-8 bodies pass through with ZERO fetch; valid JSON
// numbers outside float64 range survive lossless injection (UseNumber).
func TestMTInvalidUTF8ZeroFetchAndBigNumbers(t *testing.T) {
	interceptResetCache()
	var calls int
	restore := mtStubFetch(t, map[string][]string{"model-a": {"high"}}, &calls)
	defer restore()
	badBody := string([]byte(`{"data":[{"id":"model-a","x":"`))
	badBody += string([]byte{0xff})
	badBody += `"}]}`
	raw, errH := handleResponseIntercept(context.Background(), nil, mtInterceptReq(t, badBody, http.Header{"Authorization": {"Bearer k"}}))
	mustNoErr(t, errH)
	var resp pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &resp))
	if calls != 0 || len(resp.Body) != 0 {
		t.Fatalf("invalid UTF-8 must pass through with zero fetch: calls=%d body=%d", calls, len(resp.Body))
	}
	big := `{"data":[{"id":"model-a","n":123456789012345678901234567890}]}`
	raw2, errH := handleResponseIntercept(context.Background(), nil, mtInterceptReq(t, big, http.Header{"Authorization": {"Bearer k"}}))
	mustNoErr(t, errH)
	var resp2 pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw2), &resp2))
	if calls != 1 || !strings.Contains(string(resp2.Body), "123456789012345678901234567890") || !strings.Contains(string(resp2.Body), "reasoning_efforts") {
		t.Fatalf("big number must survive lossless injection: calls=%d body=%s", calls, string(resp2.Body))
	}
	// Out of float64 magnitude range: scanner must not reject it; injection
	// must occur and 1e400 must be preserved verbatim.
	huge := `{"data":[{"id":"model-a","huge":1e400}]}`
	raw3, errH := handleResponseIntercept(context.Background(), nil, mtInterceptReq(t, huge, http.Header{"Authorization": {"Bearer k"}}))
	mustNoErr(t, errH)
	var resp3 pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw3), &resp3))
	if calls != 2 || !strings.Contains(string(resp3.Body), "1e400") || !strings.Contains(string(resp3.Body), "reasoning_efforts") {
		t.Fatalf("1e400 must be eligible and preserved: calls=%d body=%s", calls, string(resp3.Body))
	}
}

// Finding 3/4: entry-count bounds and duplicate members are enforced on the// token stream BEFORE decoding into maps/slices; over-limit or duplicate
// bodies pass through with ZERO fetch calls.
func TestMTPlainStructuralLimitsAndDuplicates(t *testing.T) {
	mkBody := func(n int) string {
		entries := make([]string, 0, n)
		entries = append(entries, `{"id":"model-a"}`)
		for i := 1; i < n; i++ {
			entries = append(entries, fmt.Sprintf(`{"id":"m%d"}`, i))
		}
		return `{"object":"list","data":[` + strings.Join(entries, ",") + `]}`
	}
	mkSplitBody := func(dataN, modelsN int) string {
		dataEntries := make([]string, 0, dataN)
		dataEntries = append(dataEntries, `{"id":"model-a"}`)
		for i := 1; i < dataN; i++ {
			dataEntries = append(dataEntries, fmt.Sprintf(`{"id":"d%d"}`, i))
		}
		modelEntries := make([]string, 0, modelsN)
		for i := 0; i < modelsN; i++ {
			if i == 0 {
				modelEntries = append(modelEntries, `{"slug":"other"}`)
			} else {
				modelEntries = append(modelEntries, fmt.Sprintf(`{"id":"m%d"}`, i))
			}
		}
		return `{"object":"list","data":[` + strings.Join(dataEntries, ",") + `],"models":[` + strings.Join(modelEntries, ",") + `]}`
	}
	cases := []struct {
		name   string
		body   string
		wantOK bool
	}{
		{"at entry limit", mkBody(maxModelEntries), true},
		{"one over entry limit", mkBody(maxModelEntries + 1), false},
		{"combined entry limit across data and models", mkSplitBody(maxModelEntries/2, maxModelEntries/2), true},
		{"one over combined entry limit", mkSplitBody(maxModelEntries/2, maxModelEntries/2+1), false},
		{"duplicate unrelated sibling", `{"object":"list","object":"list","data":[{"id":"model-a"}]}`, false},
		{"duplicate in matched entry", `{"data":[{"id":"model-a","id":"model-a"}]}`, false},
		{"duplicate in models entry", `{"data":[{"id":"model-a"}],"models":[{"id":"x","id":"x"}]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			interceptResetCache()
			var calls int
			restore := mtStubFetch(t, map[string][]string{"model-a": {"high"}}, &calls)
			defer restore()
			raw, errH := handleResponseIntercept(context.Background(), nil, mtInterceptReq(t, tc.body, http.Header{"Authorization": {"Bearer k"}}))
			mustNoErr(t, errH)
			var resp pluginapi.ResponseInterceptResponse
			mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &resp))
			if tc.wantOK {
				if calls != 1 || len(resp.Body) == 0 || !strings.Contains(string(resp.Body), "reasoning_efforts") {
					t.Fatalf("at-limit body must be rewritten: calls=%d body=%d", calls, len(resp.Body))
				}
			} else {
				if calls != 0 || len(resp.Body) != 0 {
					t.Fatalf("over-limit/duplicate body must pass through with zero fetch: calls=%d body=%d", calls, len(resp.Body))
				}
			}
		})
	}
}

func TestMTTwinCatalogueLimitsFailOpen(t *testing.T) {
	mkCatalogue := func(n int) string {
		entries := make([]string, 0, n)
		entries = append(entries, `{"id":"model-a","reasoning_efforts":[{"value":"high"}]}`)
		for i := 1; i < n; i++ {
			entries = append(entries, fmt.Sprintf(`{"id":"m%d","reasoning_efforts":[{"value":"high"}]}`, i))
		}
		return `{"data":[` + strings.Join(entries, ",") + `]}`
	}
	// Nested structural bounds on the twin catalogue: per-object members,
	// array elements, nesting depth. At-limit parses; one over is rejected.
	efforts := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf(`{"value":"v%d"}`, i)
		}
		return strings.Join(parts, ",")
	}
	entryWithMembers := func(extra int) string {
		parts := []string{`"id":"model-a"`, `"reasoning_efforts":[{"value":"high"}]`}
		for i := 0; i < extra; i++ {
			parts = append(parts, fmt.Sprintf(`"p%d":0`, i))
		}
		return `{"data":[{` + strings.Join(parts, ",") + `}]}`
	}
	if _, err := parseLevels([]byte(entryWithMembers(maxObjectMembers - 2))); err != nil {
		t.Fatalf("at object-member limit must parse: %v", err)
	}
	if lv, err := parseLevels([]byte(entryWithMembers(maxObjectMembers - 1))); err == nil || len(lv) != 0 {
		t.Fatalf("over object-member limit must fail closed: err=%v len=%d", err, len(lv))
	}
	if _, err := parseLevels([]byte(`{"data":[{"id":"model-a","reasoning_efforts":[` + efforts(maxArrayElements) + `]}]}`)); err != nil {
		t.Fatalf("at array-element limit must parse: %v", err)
	}
	if lv, err := parseLevels([]byte(`{"data":[{"id":"model-a","reasoning_efforts":[` + efforts(maxArrayElements+1) + `]}]}`)); err == nil || len(lv) != 0 {
		t.Fatalf("over array-element limit must fail closed: err=%v len=%d", err, len(lv))
	}
	nested := func(n int) string {
		return `{"data":[],"deep":` + strings.Repeat("[", n) + strings.Repeat("]", n) + `}`
	}
	if _, ok := scanModelListBody([]byte(nested(maxJSONDepth))); !ok {
		t.Fatal("at nesting-depth limit must be accepted")
	}
	if _, ok := scanModelListBody([]byte(nested(maxJSONDepth + 1))); ok {
		t.Fatal("over nesting-depth limit must be rejected")
	}
	levels, err := parseLevels([]byte(mkCatalogue(maxModelEntries)))
	if err != nil || len(levels) != maxModelEntries || len(levels["model-a"]) != 1 {
		t.Fatalf("at-limit twin catalogue must parse: err=%v len=%d", err, len(levels))
	}
	if lv, err := parseLevels([]byte(mkCatalogue(maxModelEntries + 1))); err == nil || len(lv) != 0 {
		t.Fatalf("over-limit twin catalogue must be rejected: err=%v len=%d", err, len(lv))
	}
	for _, tc := range []struct {
		name     string
		body     string
		injected bool
	}{
		{"at limit injects", mkCatalogue(maxModelEntries), true},
		{"over limit fails open", mkCatalogue(maxModelEntries + 1), false},
		{"over nested member bound fails open", entryWithMembers(maxObjectMembers - 1), false},
		{"over array bound fails open", `{"data":[{"id":"model-a","reasoning_efforts":[` + efforts(maxArrayElements+1) + `]}]}`, false},
		{"over depth bound fails open", nested(maxJSONDepth + 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interceptResetCache()
			body := tc.body
			ep, got, closeLn := mtRawAccept(t, func(c net.Conn) []byte {
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				hdr := "HTTP/1.1 200 OK\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n"
				_, _ = c.Write([]byte(hdr))
				_, _ = c.Write([]byte(body))
				return nil
			})
			defer closeLn()
			prevAddr := interceptState.resolveAddr
			interceptState.resolveAddr = func(*pluginState) string { return ep }
			restore := mtVerifyStub(t, ep, true, true)
			defer func() {
				interceptState.resolveAddr = prevAddr
				restore()
				interceptResetCache()
			}()
			plain := `{"data":[{"id":"model-a"}]}`
			raw, errH := handleResponseIntercept(context.Background(), nil, mtInterceptReq(t, plain, http.Header{"Authorization": {"Bearer cat-key"}}))
			mustNoErr(t, errH)
			<-got
			var resp pluginapi.ResponseInterceptResponse
			mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &resp))
			gotInjected := len(resp.Body) > 0 && strings.Contains(string(resp.Body), "reasoning_efforts")
			if gotInjected != tc.injected {
				t.Fatalf("injected=%v want %v (body=%d)", gotInjected, tc.injected, len(resp.Body))
			}
		})
	}
}

// Finding 5: the pre-expansion merge budget charges retained document bytes and
// conservative re-encoding overhead BEFORE any effort list or marshaled output
// is allocated, including HTML-escaped retained characters.
func TestMTMergeBudgetIncludesRetainedBody(t *testing.T) {
	// Body accepted by size limits and entry bounds, but retained bound alone
	// exceeds maxMergeWorkBytes: must fail closed before decode/rewrite.
	big := fmt.Sprintf(`{"data":[{"id":"model-a","pad":%q}]}`, strings.Repeat("a", maxMergeWorkBytes/2+1024))
	if len(big) >= maxInterceptBodySize {
		t.Fatalf("test body must stay below intercept body cap: %d", len(big))
	}
	if out, changed := mergeReasoningEfforts([]byte(big), map[string][]string{"model-a": {"high"}}); changed || out != nil {
		t.Fatalf("over-budget retained body must fail closed: changed=%v out=%d", changed, len(out))
	}
	// Retained field with expansion characters ('<' -> \u003c 6 bytes each):
	// ~1.4 MiB of '<' would expand past 8 MiB; must be rejected BEFORE decode.
	escaping := fmt.Sprintf(`{"data":[{"id":"model-a","pad":%q}]}`, strings.Repeat("<", 1400*1024))
	if len(escaping) >= maxInterceptBodySize {
		t.Fatalf("escaping test body too large: %d", len(escaping))
	}
	if out, changed := mergeReasoningEfforts([]byte(escaping), map[string][]string{"model-a": {"high"}}); changed || out != nil {
		t.Fatalf("escaping over-budget retained field must fail closed: changed=%v out=%d", changed, len(out))
	}
	// Within budget: retained body + injections fit; rewrite succeeds.
	okBody := fmt.Sprintf(`{"data":[{"id":"model-a","pad":%q}]}`, strings.Repeat("a", 512<<10))
	if out, changed := mergeReasoningEfforts([]byte(okBody), map[string][]string{"model-a": {"high"}}); !changed || len(out) == 0 {
		t.Fatal("within-budget body must still be rewritten")
	}
}
