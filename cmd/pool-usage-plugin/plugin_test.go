//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Synthetic-only tests for the native adapter. Fake config / collector are
// injected through pluginState; no production config is read.

func pluginTestValidKey() string { return "synthetic-client-key-1" }

func pluginTestLoopbackConfig(t *testing.T) quotaConfig {
	t.Helper()
	cfg := quotaConfig{loopback: true, clientKeys: make(map[[32]byte]struct{})}
	cfg.clientKeys[quotaKeyDigest(pluginTestValidKey())] = struct{}{}
	return cfg
}

func pluginTestReset(t *testing.T, cfg quotaConfig, readErr error, collect func(context.Context, quotaConfig) []poolUsageWindow) {
	t.Helper()
	absPath, err := filepath.Abs(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	pluginState.Lock()
	pluginState.configPath = absPath
	pluginState.configured = true
	pluginState.cache = nil
	pluginState.cacheAt = time.Time{}
	pluginState.now = func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	pluginState.readConfig = func(path string) (quotaConfig, error) {
		if path != absPath || path == "" {
			return quotaConfig{}, errors.New("unexpected path")
		}
		if readErr != nil {
			return quotaConfig{}, readErr
		}
		return cfg, nil
	}
	pluginState.collect = collect
	pluginState.Unlock()
	t.Cleanup(func() {
		pluginState.Lock()
		pluginState.configPath = ""
		pluginState.configured = false
		pluginState.cache = nil
		pluginState.cacheAt = time.Time{}
		pluginState.now = time.Now
		pluginState.collect = collectPluginQuota
		pluginState.readConfig = readQuotaConfig
		pluginState.Unlock()
	})
}

func pluginTestRequest(headers http.Header) pluginapi.ManagementRequest {
	return pluginapi.ManagementRequest{
		Method:  http.MethodGet,
		Path:    pluginQuotaFullResource,
		Headers: headers,
	}
}

func pluginTestAuthHeader() http.Header {
	return http.Header{"Authorization": []string{"Bearer " + pluginTestValidKey()}}
}

func pluginTestCollect(windows []poolUsageWindow, calls *atomic.Int32) func(context.Context, quotaConfig) []poolUsageWindow {
	return func(ctx context.Context, cfg quotaConfig) []poolUsageWindow {
		calls.Add(1)
		out := make([]poolUsageWindow, len(windows))
		copy(out, windows)
		return out
	}
}

func TestPluginQuotaValidKeyAndFieldsContract(t *testing.T) {
	var calls atomic.Int32
	pluginTestReset(t, pluginTestLoopbackConfig(t), nil, pluginTestCollect([]poolUsageWindow{
		{Vendor: "Codex", Window: "5h", Used: 10, Capacity: 100, Reported: 1, Accounts: 1, TightestRemaining: 90},
		{Vendor: "Evil", Window: "5h", Used: 1, Capacity: 1, Reported: 1, Accounts: 1, TightestRemaining: 0},
		{Vendor: "CommandCode", Window: "bogus", Used: 1, Capacity: 1, Reported: 1, Accounts: 1, TightestRemaining: 0},
	}, &calls))

	resp := servePluginQuota(context.Background(), pluginTestRequest(pluginTestAuthHeader()))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, resp.Body)
	}
	var body quotaResponseBody
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Windows) != 1 || body.Windows[0].Vendor != "Codex" || body.Windows[0].TightestRemaining != 90 {
		t.Fatalf("windows = %+v", body.Windows)
	}
	for _, want := range []string{`"vendor"`, `"window"`, `"used"`, `"capacity"`, `"reported"`, `"accounts"`, `"tightest_remaining"`, `"cooldown_accounts"`} {
		if !strings.Contains(string(resp.Body), want) {
			t.Fatalf("body missing %s: %s", want, resp.Body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("collector calls = %d, want 1", calls.Load())
	}
	// Second authorized request must hit cache, not the collector.
	resp = servePluginQuota(context.Background(), pluginTestRequest(pluginTestAuthHeader()))
	if resp.StatusCode != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("cache miss: status=%d calls=%d", resp.StatusCode, calls.Load())
	}
}

func TestPluginQuotaAuthBeforeCacheHit(t *testing.T) {
	var calls atomic.Int32
	pluginTestReset(t, pluginTestLoopbackConfig(t), nil, pluginTestCollect([]poolUsageWindow{
		{Vendor: "Codex", Window: "weekly", Used: 1, Capacity: 10, Reported: 1, Accounts: 1, TightestRemaining: 9},
	}, &calls))
	if resp := servePluginQuota(context.Background(), pluginTestRequest(pluginTestAuthHeader())); resp.StatusCode != 200 {
		t.Fatalf("warm status = %d", resp.StatusCode)
	}
	// Cache is warm: missing/wrong key and forwarding headers must still fail.
	cases := []struct {
		name    string
		headers http.Header
		want    int
	}{
		{"no auth", http.Header{}, 401},
		{"wrong key", http.Header{"Authorization": []string{"Bearer wrong-key"}}, 401},
		{"basic scheme", http.Header{"Authorization": []string{"Basic " + pluginTestValidKey()}}, 401},
		{"multiple auth values", http.Header{"Authorization": []string{"Bearer " + pluginTestValidKey(), "Bearer " + pluginTestValidKey()}}, 401},
		{"forwarded for", func() http.Header { h := pluginTestAuthHeader(); h.Set("X-Forwarded-For", "203.0.113.7"); return h }(), 403},
		{"forwarded header", func() http.Header { h := pluginTestAuthHeader(); h.Set("Forwarded", "for=203.0.113.7"); return h }(), 403},
		{"via", func() http.Header { h := pluginTestAuthHeader(); h.Set("Via", "1.1 proxy"); return h }(), 403},
	}
	for _, tc := range cases {
		resp := servePluginQuota(context.Background(), pluginTestRequest(tc.headers))
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status = %d, want %d (body %s)", tc.name, resp.StatusCode, tc.want, resp.Body)
		}
		if strings.Contains(string(resp.Body), "Codex") {
			t.Errorf("%s: unauthorized response leaked cached data: %s", tc.name, resp.Body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("collector calls = %d, want 1 (no recollect on auth failure)", calls.Load())
	}
}

func TestPluginQuotaFailClosedStates(t *testing.T) {
	var calls atomic.Int32
	collect := pluginTestCollect(nil, &calls)

	// Non-loopback bind.
	cfg := pluginTestLoopbackConfig(t)
	cfg.loopback = false
	pluginTestReset(t, cfg, nil, collect)
	if resp := servePluginQuota(context.Background(), pluginTestRequest(pluginTestAuthHeader())); resp.StatusCode != 403 {
		t.Fatalf("non-loopback status = %d, want 403", resp.StatusCode)
	}

	// Config read failure: body must not echo the error or the path.
	pluginTestReset(t, pluginTestLoopbackConfig(t), errors.New("open C:\\secret\\config.yaml synthetic"), collect)
	path, _ := filepath.Abs("config.yaml")
	resp := servePluginQuota(context.Background(), pluginTestRequest(pluginTestAuthHeader()))
	if resp.StatusCode != 403 {
		t.Fatalf("read-fail status = %d, want 403", resp.StatusCode)
	}
	if strings.Contains(string(resp.Body), "secret") || strings.Contains(string(resp.Body), path) {
		t.Fatalf("read-fail body leaks details: %s", resp.Body)
	}

	// Disabled / unconfigured.
	pluginState.Lock()
	pluginState.configured = false
	pluginState.Unlock()
	if resp := servePluginQuota(context.Background(), pluginTestRequest(pluginTestAuthHeader())); resp.StatusCode != 403 {
		t.Fatalf("unconfigured status = %d, want 403", resp.StatusCode)
	}
	if calls.Load() != 0 {
		t.Fatalf("collector ran on fail-closed path: %d calls", calls.Load())
	}
}

func TestPluginQuotaMethodPathBodyGuards(t *testing.T) {
	var calls atomic.Int32
	pluginTestReset(t, pluginTestLoopbackConfig(t), nil, pluginTestCollect(nil, &calls))

	req := pluginTestRequest(pluginTestAuthHeader())
	req.Method = http.MethodPost
	if resp := servePluginQuota(context.Background(), req); resp.StatusCode != 405 {
		t.Fatalf("POST status = %d, want 405", resp.StatusCode)
	}
	req = pluginTestRequest(pluginTestAuthHeader())
	req.Path = "/v0/resource/plugins/pooled-usage/other"
	if resp := servePluginQuota(context.Background(), req); resp.StatusCode != 404 {
		t.Fatalf("wrong path status = %d, want 404", resp.StatusCode)
	}
	req = pluginTestRequest(pluginTestAuthHeader())
	req.Body = []byte(`{"x":1}`)
	if resp := servePluginQuota(context.Background(), req); resp.StatusCode != 400 {
		t.Fatalf("GET-with-body status = %d, want 400", resp.StatusCode)
	}
	if calls.Load() != 0 {
		t.Fatalf("collector ran on malformed request: %d", calls.Load())
	}
}

func TestPluginResolveExplicitConfigPath(t *testing.T) {
	abs, _ := filepath.Abs(filepath.Join("some", "config.yaml"))
	if got, ok := resolveExplicitConfigPath(abs); !ok || got != abs {
		t.Fatalf("absolute: got %q ok=%v", got, ok)
	}
	for _, bad := range []string{"", "  ", "relative/config.yaml", "./config.yaml", "config.yaml"} {
		if got, ok := resolveExplicitConfigPath(bad); ok {
			t.Fatalf("%q accepted as %q, want reject", bad, got)
		}
	}
}

func lifecyclePayload(t *testing.T, yamlBody string) []byte {
	t.Helper()
	raw, err := json.Marshal(lifecycleRequest{ConfigYAML: []byte(yamlBody)})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPluginLifecycleSettingsAndRegistration(t *testing.T) {
	t.Cleanup(func() {
		pluginState.Lock()
		pluginState.configPath = ""
		pluginState.configured = false
		pluginState.cache = nil
		pluginState.cacheAt = time.Time{}
		pluginState.now = time.Now
		pluginState.collect = collectPluginQuota
		pluginState.readConfig = readQuotaConfig
		pluginState.Unlock()
	})

	// Relative path: unconfigured (fail closed), registration still offered.
	applyPluginSettings(lifecyclePayload(t, "enabled: true\nconfig_path: relative/config.yaml\n"))
	pluginState.Lock()
	configured := pluginState.configured
	pluginState.Unlock()
	if configured {
		t.Fatal("relative config_path must not configure the plugin")
	}

	// Absolute path: configured, value retained only in state.
	abs, _ := filepath.Abs(filepath.Join(t.TempDir(), "config.yaml"))
	applyPluginSettings(lifecyclePayload(t, "enabled: true\nconfig_path: "+abs+"\n"))
	pluginState.Lock()
	configured = pluginState.configured
	storedPath := pluginState.configPath
	pluginState.Unlock()
	if !configured || storedPath != abs {
		t.Fatalf("configured=%v stored=%q want %q", configured, storedPath, abs)
	}

	// Oversized / malformed payloads fail closed without echoing args.
	applyPluginSettings([]byte(`{"config_yaml":123}`))
	pluginState.Lock()
	configured = pluginState.configured
	pluginState.Unlock()
	if configured {
		t.Fatal("malformed lifecycle payload must fail closed")
	}

	// Registration advertises only management_api + config_path field.
	raw, err := handlePluginMethod(pluginabi.MethodPluginRegister, lifecyclePayload(t, "enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("register envelope err=%v ok=%v", err, env.OK)
	}
	var reg registration
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatal(err)
	}
	if !reg.Capabilities.ManagementAPI {
		t.Fatalf("management_api capability missing: %+v", reg.Capabilities)
	}
	if reg.SchemaVersion != pluginabi.SchemaVersion {
		t.Fatalf("schema version = %d", reg.SchemaVersion)
	}
	foundField := false
	for _, f := range reg.Metadata.ConfigFields {
		if f.Name == "config_path" {
			foundField = true
		}
	}
	if !foundField {
		t.Fatalf("config_path ConfigField missing: %+v", reg.Metadata.ConfigFields)
	}
	if strings.Contains(string(raw), abs) {
		t.Fatal("register response must not echo config path")
	}

	// Management registration exposes exactly the /view (menu) and /quota
	// (no menu) resources.
	raw, err = handlePluginMethod(pluginabi.MethodManagementRegister, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var mgmtEnv envelope
	if err := json.Unmarshal(raw, &mgmtEnv); err != nil || !mgmtEnv.OK {
		t.Fatalf("management.register err=%v", err)
	}
	var mgmtResp managementRegistrationResponse
	if err := json.Unmarshal(mgmtEnv.Result, &mgmtResp); err != nil {
		t.Fatal(err)
	}
	if len(mgmtResp.Resources) != 2 {
		t.Fatalf("resources = %+v, want exactly /view and /quota", mgmtResp.Resources)
	}
	byPath := map[string]pluginapi.ResourceRoute{}
	for _, r := range mgmtResp.Resources {
		byPath[r.Path] = r
	}
	if _, ok := byPath[pluginQuotaResourcePath]; !ok {
		t.Fatalf("missing quota resource: %+v", mgmtResp.Resources)
	}
	if _, ok := byPath[pluginQuotaViewPath]; !ok {
		t.Fatalf("missing view resource: %+v", mgmtResp.Resources)
	}
	if byPath[pluginQuotaViewPath].Menu == "" {
		t.Fatal("view resource must carry the menu label")
	}
	if byPath[pluginQuotaResourcePath].Menu != "" {
		t.Fatalf("quota resource must have no menu, got %q", byPath[pluginQuotaResourcePath].Menu)
	}

	// Unknown method: error envelope with no raw-arg echo.
	raw, _ = handlePluginMethod("nope.method", []byte(`{"secret":"synthetic"}`))
	if strings.Contains(string(raw), "synthetic") {
		t.Fatalf("error envelope echoed raw args: %s", raw)
	}
	if v := byPath[pluginQuotaResourcePath].Path; !strings.Contains(v, "quota") {
		t.Fatal("resource path contract broken")
	}
}

func TestPluginManagementHandleWireRoundTrip(t *testing.T) {
	var calls atomic.Int32
	pluginTestReset(t, pluginTestLoopbackConfig(t), nil, pluginTestCollect([]poolUsageWindow{
		{Vendor: "Codex", Window: "monthly", Used: 2, Capacity: 20, Reported: 1, Accounts: 1, TightestRemaining: 18},
	}, &calls))

	reqRaw, err := json.Marshal(pluginapi.ManagementRequest{
		Method:  http.MethodGet,
		Path:    pluginQuotaFullResource,
		Headers: pluginTestAuthHeader(),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := handlePluginMethod(pluginabi.MethodManagementHandle, reqRaw)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("envelope err=%v ok=%v raw=%s", err, env.OK, raw)
	}
	var resp pluginapi.ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.Contains(string(resp.Body), `"tightest_remaining":18`) {
		t.Fatalf("resp status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if resp.Headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control = %q", resp.Headers.Get("Cache-Control"))
	}
	// Malformed management.handle payloads are a clean 400, not a crash/echo.
	raw, _ = handlePluginMethod(pluginabi.MethodManagementHandle, []byte(`{bad json`))
	var badEnv envelope
	if err := json.Unmarshal(raw, &badEnv); err != nil || !badEnv.OK {
		t.Fatalf("malformed envelope err=%v raw=%s", err, raw)
	}
	var badResp pluginapi.ManagementResponse
	if err := json.Unmarshal(badEnv.Result, &badResp); err != nil {
		t.Fatal(err)
	}
	if badResp.StatusCode != 400 {
		t.Fatalf("malformed status = %d, want 400", badResp.StatusCode)
	}
}

func TestPluginBearerClientKeyParsing(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		wantOK bool
	}{
		{"single bearer", []string{"Bearer abc"}, true},
		{"lowercase scheme", []string{"bearer abc"}, true},
		{"extra spaces", []string{"  Bearer   abc  "}, true},
		{"two values", []string{"Bearer abc", "Bearer abc"}, false},
		{"basic", []string{"Basic abc"}, false},
		{"no scheme", []string{"abc"}, false},
		{"empty token", []string{"Bearer "}, false},
		{"token with space", []string{"Bearer a b"}, false},
		{"missing", nil, false},
	}
	for _, tc := range cases {
		h := http.Header{}
		if tc.values != nil {
			h["Authorization"] = tc.values
		}
		_, ok := bearerClientKey(h)
		if ok != tc.wantOK {
			t.Errorf("%s: ok=%v want %v", tc.name, ok, tc.wantOK)
		}
	}
}

func TestPluginSanitizeDropsNonFinite(t *testing.T) {
	in := []poolUsageWindow{
		{Vendor: "Codex", Window: "5h", Used: -1, Capacity: 10, Reported: 1, Accounts: 1, TightestRemaining: 5},
		{Vendor: "Codex", Window: "weekly", Used: 1, Capacity: 10, Reported: -3, Accounts: -2, TightestRemaining: 9, CooldownAccounts: 99},
	}
	out := sanitizePluginQuotaWindows(in)
	if len(out) != 1 || out[0].Reported != 0 || out[0].Accounts != 0 || out[0].CooldownAccounts != 0 {
		t.Fatalf("sanitized = %+v", out)
	}
}
