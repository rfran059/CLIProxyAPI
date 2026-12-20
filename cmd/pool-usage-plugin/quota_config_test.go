package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// --- synthetic transport (adapted from internal/api pool usage tests) ---

type quotaFakeTransport struct {
	mu     sync.Mutex
	routes map[string]func(req *http.Request) *http.Response
	calls  []string
	cur    atomic.Int32
	delay  time.Duration
}

func (f *quotaFakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.cur.Add(1)
	defer f.cur.Add(-1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.calls = append(f.calls, token+"|"+req.Method+"|"+req.URL.String())
	handler := f.routes[token]
	f.mu.Unlock()
	if handler == nil {
		return quotaTestResponse(http.StatusNotFound, `{"error":"no route"}`), nil
	}
	return handler(req), nil
}

func (f *quotaFakeTransport) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *quotaFakeTransport) callsFor(token string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, call := range f.calls {
		if strings.HasPrefix(call, token+"|") {
			out = append(out, call)
		}
	}
	return out
}

func quotaTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func quotaTestInstall(t *testing.T, transport *quotaFakeTransport) {
	t.Helper()
	previous := poolUsageRoundTripperFor
	poolUsageRoundTripperFor = func(auth *coreauth.Auth) http.RoundTripper { return transport }
	t.Cleanup(func() { poolUsageRoundTripperFor = previous })
}

func quotaTestJSONValue(value any) string {
	if value == nil {
		return "null"
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func quotaTestCodexBody(primaryUsed, weeklyUsed any) string {
	return `{"rate_limit":{"primary_window":{"used_percent":` + quotaTestJSONValue(primaryUsed) +
		`,"limit_window_seconds":18000},"secondary_window":{"used_percent":` + quotaTestJSONValue(weeklyUsed) +
		`,"limit_window_seconds":604800}}}`
}

func quotaTestGoatWhoami(email string) string {
	return `{"success":true,"user":{"email":` + quotaTestJSONValue(email) + `},"org":{"login":"acme"}}`
}

const quotaTestGoatSubscription = `{"success":true,"data":{"planId":"individual-goat"}}`

func quotaTestGoatCredits(fiveUsed, fiveCap, weeklyUsed, weeklyCap, monthlyRemaining any) string {
	return `{"windowLimits":{"limited":true,` +
		`"fiveHour":{"used":` + quotaTestJSONValue(fiveUsed) + `,"cap":` + quotaTestJSONValue(fiveCap) + `},` +
		`"weekly":{"used":` + quotaTestJSONValue(weeklyUsed) + `,"cap":` + quotaTestJSONValue(weeklyCap) + `}},` +
		`"credits":{"monthlyCredits":` + quotaTestJSONValue(monthlyRemaining) + `}}`
}

func quotaTestFind(t *testing.T, windows []poolUsageWindow, vendor, window string) poolUsageWindow {
	t.Helper()
	for _, row := range windows {
		if row.Vendor == vendor && row.Window == window {
			return row
		}
	}
	t.Fatalf("missing window %s/%s in %+v", vendor, window, windows)
	return poolUsageWindow{}
}

// --- config fixtures (synthetic only; never real keys) ---

func quotaWriteConfig(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	if errWrite := os.WriteFile(path, []byte(body), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	return path
}

func quotaWriteAuthFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if errWrite := os.WriteFile(path, []byte(body), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	return path
}

const quotaTestConfigTemplate = `
host: "127.0.0.1"
port: 8317
auth-dir: "%s"
access:
  api-keys:
    - "synthetic-client-key-1"
    - "synthetic-client-key-2"
openai-compatibility:
  - name: "commandcode"
    base-url: "https://api.commandcode.ai/provider/v1"
    api-key-entries:
      - api-key: "synthetic-goat-key-a"
      - api-key: "synthetic-goat-key-a-dup"
      - api-key: "synthetic-goat-key-b"
  - name: "disabledcc"
    disabled: true
    base-url: "https://api.commandcode.ai/provider/v1"
    api-key-entries:
      - api-key: "synthetic-goat-disabled"
  - name: "othercc"
    base-url: "https://api.commandcode.ai.evil.invalid/provider/v1"
    api-key-entries:
      - api-key: "synthetic-goat-wrongbase"
`

func quotaTestSetup(t *testing.T) (quotaConfig, string) {
	t.Helper()
	root := t.TempDir()
	authDir := filepath.Join(root, "auths")
	if errMkdir := os.MkdirAll(authDir, 0o700); errMkdir != nil {
		t.Fatal(errMkdir)
	}
	absAuthDir, errAbs := filepath.Abs(authDir)
	if errAbs != nil {
		t.Fatal(errAbs)
	}
	// YAML on Windows: use forward slashes so no escaping surprises.
	yamlAuthDir := strings.ReplaceAll(absAuthDir, "\\", "/")
	configPath := quotaWriteConfig(t, root, strings.Replace(quotaTestConfigTemplate, "%s", yamlAuthDir, 1))

	quotaWriteAuthFile(t, authDir, "codex-a.json", `{"type":"codex","access_token":"synthetic-codex-token-a","account_id":"acct-alpha"}`)
	quotaWriteAuthFile(t, authDir, "codex-b.json", `{"type":"codex","access_token":"synthetic-codex-token-b","account_id":"acct-beta"}`)
	quotaWriteAuthFile(t, authDir, "codex-off.json", `{"type":"codex","access_token":"synthetic-codex-token-off","account_id":"acct-off","disabled":true}`)
	quotaWriteAuthFile(t, authDir, "codex-siwc.json", `{"type":"codex","access_token":"synthetic-outer-token","account_id":"acct-siwc","use_siwc":true,"siwc":{"access_token":"synthetic-siwc-token"}}`)
	quotaWriteAuthFile(t, authDir, "claude.json", `{"type":"claude","access_token":"synthetic-claude-token"}`)
	quotaWriteAuthFile(t, authDir, "broken.json", `not-json`)
	quotaWriteAuthFile(t, authDir, "notes.txt", `{"type":"codex","access_token":"synthetic-txt-token","account_id":"acct-txt"}`)

	cfg, errRead := readQuotaConfig(configPath)
	if errRead != nil {
		t.Fatalf("readQuotaConfig: %v", errRead)
	}
	return cfg, root
}

func TestQuotaConfigLoopbackAndClientKeys(t *testing.T) {
	cfg, _ := quotaTestSetup(t)
	if !cfg.loopback {
		t.Fatalf("loopback = false, want true for 127.0.0.1")
	}
	if !cfg.allowsClientKey("synthetic-client-key-1") {
		t.Fatal("client key 1 rejected")
	}
	if !cfg.allowsClientKey("synthetic-client-key-2") {
		t.Fatal("client key 2 rejected")
	}
	for _, rejected := range []string{"", "synthetic-client-key-3", "synthetic-goat-key-a", " synthetic-client-key-1 ", "SYNTHETIC-CLIENT-KEY-1"} {
		if cfg.allowsClientKey(rejected) {
			t.Fatalf("key %q unexpectedly allowed", rejected)
		}
	}
	// Plaintext client keys must not be retained in the snapshot median.
	encoded, _ := json.Marshal(map[string]any{"keys": cfg.clientKeys})
	for _, secret := range []string{"synthetic-client-key-1", "synthetic-client-key-2"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("serialized client key digests leak plaintext %q", secret)
		}
	}
	// Generated digests only: count equals configured keys.
	if len(cfg.clientKeys) != 2 {
		t.Fatalf("clientKeys = %d, want 2", len(cfg.clientKeys))
	}
}

func TestQuotaLoopbackHostVariants(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.2", true},
		{"::1", true},
		{"localhost", true},
		{"LOCALHOST", true},
		{"", false},
		{"0.0.0.0", false},
		{"::", false},
		{"192.168.1.10", false},
		{"example.com", false},
	} {
		if got := quotaLoopbackHost(tc.host); got != tc.want {
			t.Fatalf("quotaLoopbackHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestQuotaEndpointHostnameIDNARootDotNormalization(t *testing.T) {
	tooLongLabel := strings.Repeat("a", 64) + ".example"
	tooLongHost := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 65)
	for _, host := range []string{
		"example.com",
		"Example.COM.",
		"localhost",
		"127.0.0.1",
		"xn--bcher-kva.example",
		"xn--bcher-kva.example.",
		"bücher.example",
		"bücher.example。",
		"example.com.",
		"example.com。",
	} {
		if !quotaEndpointHostnameUsable(host) {
			t.Errorf("quotaEndpointHostnameUsable(%q) = false, want true", host)
		}
	}
	for _, host := range []string{
		"",
		".",
		"..",
		"example.com..",
		"example.com...",
		"example.com。.",
		"example.com.。",
		"bücher.example。。",
		"bücher.example。..",
		".example.com",
		"。example.com",
		"example..com",
		"example。。com",
		"-bad.example",
		"bad-.example",
		tooLongLabel,
		tooLongHost,
		"exa_mple.example",
	} {
		if quotaEndpointHostnameUsable(host) {
			t.Errorf("quotaEndpointHostnameUsable(%q) = true, want false", host)
		}
	}
}

func TestQuotaConfigSkipsDisabledAndWrongBase(t *testing.T) {
	cfg, _ := quotaTestSetup(t)
	if len(cfg.goat) != 3 {
		t.Fatalf("goat credentials = %d, want 3 (enabled exact-base only): %+v", len(cfg.goat), cfg.goat)
	}
	for _, cred := range cfg.goat {
		if cred.apiKey == "synthetic-goat-disabled" || cred.apiKey == "synthetic-goat-wrongbase" {
			t.Fatalf("ineligible goat credential selected: %q", cred.apiKey)
		}
		if cred.index == "" {
			t.Fatal("goat credential missing index")
		}
	}
	// Codex: a, b, siwc (3). Disabled, claude, broken, .txt excluded.
	if len(cfg.codex) != 3 {
		t.Fatalf("codex credentials = %d, want 3: %+v", len(cfg.codex), cfg.codex)
	}
}

func TestQuotaConfigNonLoopbackBind(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "auths")
	if errMkdir := os.MkdirAll(authDir, 0o700); errMkdir != nil {
		t.Fatal(errMkdir)
	}
	absAuthDir, _ := filepath.Abs(authDir)
	yamlAuthDir := strings.ReplaceAll(absAuthDir, "\\", "/")
	body := strings.Replace(quotaTestConfigTemplate, "%s", yamlAuthDir, 1)
	body = strings.ReplaceAll(body, `host: "127.0.0.1"`, `host: ""`)
	configPath := quotaWriteConfig(t, root, body)
	cfg, errRead := readQuotaConfig(configPath)
	if errRead != nil {
		t.Fatalf("readQuotaConfig: %v", errRead)
	}
	if cfg.loopback {
		t.Fatal("empty host (all interfaces) must not count as loopback")
	}
}

func TestQuotaConfigOversizeAndMissing(t *testing.T) {
	if _, err := readQuotaConfig(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("missing config unexpectedly accepted")
	}
	root := t.TempDir()
	big := filepath.Join(root, "big.yaml")
	// quotaMaxConfigBytes + 1 of padding comment.
	pad := strings.Repeat("#x\n", quotaMaxConfigBytes/3+10)
	if errWrite := os.WriteFile(big, []byte(pad), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	if _, err := readQuotaConfig(big); err == nil {
		t.Fatal("oversize config unexpectedly accepted")
	}
}

func TestQuotaAuthDirSymlinkSkipped(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "auths")
	if errMkdir := os.MkdirAll(authDir, 0o700); errMkdir != nil {
		t.Fatal(errMkdir)
	}
	quotaWriteAuthFile(t, authDir, "codex-real.json", `{"type":"codex","access_token":"synthetic-codex-token-real","account_id":"acct-real"}`)
	linkPath := filepath.Join(authDir, "codex-link.json")
	if errLink := os.Symlink(filepath.Join(authDir, "codex-real.json"), linkPath); errLink != nil {
		t.Skipf("symlink unavailable: %v", errLink)
	}
	creds, errRead := quotaReadCodexAuthDir(authDir)
	if errRead != nil {
		t.Fatalf("quotaReadCodexAuthDir: %v", errRead)
	}
	if len(creds) != 1 {
		t.Fatalf("codex credentials with symlink present = %d, want 1 (link skipped)", len(creds))
	}
}

func TestQuotaCollectCodexPoolingDedupPartial(t *testing.T) {
	cfg, _ := quotaTestSetup(t)
	transport := &quotaFakeTransport{routes: map[string]func(req *http.Request) *http.Response{
		"synthetic-codex-token-a": func(req *http.Request) *http.Response {
			if req.URL.String() != "https://chatgpt.com/backend-api/wham/usage" {
				t.Errorf("codex url = %s", req.URL.String())
			}
			if got := req.Header.Get("Chatgpt-Account-Id"); got != "acct-alpha" {
				t.Errorf("chatgpt account header = %q, want acct-alpha", got)
			}
			return quotaTestResponse(http.StatusOK, quotaTestCodexBody(10, 20))
		},
		"synthetic-codex-token-b": func(req *http.Request) *http.Response {
			return quotaTestResponse(http.StatusOK, quotaTestCodexBody(100, 5))
		},
		"synthetic-siwc-token": func(req *http.Request) *http.Response {
			return quotaTestResponse(http.StatusInternalServerError, `{"error":"synthetic upstream detail"}`)
		},
	}}
	quotaTestInstall(t, transport)

	windows := collectPluginQuota(context.Background(), cfg)
	fiveHour := quotaTestFind(t, windows, "Codex", "5h")
	// a(10) + b(100, cooldown) reported; siwc account counts as missing (500).
	if fiveHour.Used != 110 || fiveHour.Capacity != 200 || fiveHour.Reported != 2 || fiveHour.Accounts != 3 || fiveHour.TightestRemaining != 0 || fiveHour.CooldownAccounts != 1 {
		t.Fatalf("codex 5h = %+v, want used 110 cap 200 reported 2 accounts 3 tightest 0 cooldown 1", fiveHour)
	}
	weekly := quotaTestFind(t, windows, "Codex", "weekly")
	if weekly.Used != 25 || weekly.Capacity != 200 || weekly.Reported != 2 || weekly.TightestRemaining != 80 {
		t.Fatalf("codex weekly = %+v", weekly)
	}
	// SIWC record must use nested token, never the outer one.
	if calls := transport.callsFor("synthetic-outer-token"); len(calls) != 0 {
		t.Fatalf("outer token probed for SIWC record: %v", calls)
	}
	if calls := transport.callsFor("synthetic-siwc-token"); len(calls) != 1 {
		t.Fatalf("siwc token calls = %v, want exactly one probe", calls)
	}
	// Disabled/unrelated records never probed.
	for _, token := range []string{"synthetic-codex-token-off", "synthetic-claude-token", "synthetic-txt-token"} {
		if calls := transport.callsFor(token); len(calls) != 0 {
			t.Fatalf("ineligible token %q probed: %v", token, calls)
		}
	}
	encoded, _ := json.Marshal(windows)
	for _, secret := range []string{
		"synthetic-codex-token-a", "synthetic-codex-token-b", "synthetic-siwc-token",
		"synthetic-outer-token", "acct-alpha", "acct-beta", "acct-siwc",
		"synthetic upstream detail",
	} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("serialized windows leak %q: %s", secret, encoded)
		}
	}
}

func TestQuotaCollectGoatPoolingDedupPartial(t *testing.T) {
	cfg, _ := quotaTestSetup(t)
	transport := &quotaFakeTransport{routes: map[string]func(req *http.Request) *http.Response{}}
	addGoat := func(token, email, credits string) {
		transport.routes[token] = func(req *http.Request) *http.Response {
			switch req.URL.Path {
			case "/alpha/whoami":
				return quotaTestResponse(http.StatusOK, quotaTestGoatWhoami(email))
			case "/alpha/billing/subscriptions":
				return quotaTestResponse(http.StatusOK, quotaTestGoatSubscription)
			case "/alpha/billing/credits":
				return quotaTestResponse(http.StatusOK, credits)
			default:
				t.Errorf("unexpected goat url %s", req.URL.String())
				return quotaTestResponse(http.StatusNotFound, `{}`)
			}
		}
	}
	addGoat("synthetic-goat-key-a", "Person@Example.com", quotaTestGoatCredits(100, 100, 20, 200, 56))
	addGoat("synthetic-goat-key-a-dup", " person@example.com ", quotaTestGoatCredits(99, 100, 99, 200, 0))
	addGoat("synthetic-goat-key-b", "second@example.com", quotaTestGoatCredits(30, 100, 60, 200, 35))
	// Codex tokens unrouted here: codex probes return 404, counts as missing.
	quotaTestInstall(t, transport)

	windows := collectPluginQuota(context.Background(), cfg)
	fiveHour := quotaTestFind(t, windows, "CommandCode", "5h")
	if fiveHour.Used != 130 || fiveHour.Capacity != 200 || fiveHour.Reported != 2 || fiveHour.Accounts != 2 || fiveHour.TightestRemaining != 0 || fiveHour.CooldownAccounts != 1 {
		t.Fatalf("goat 5h = %+v", fiveHour)
	}
	monthly := quotaTestFind(t, windows, "CommandCode", "monthly")
	if monthly.Used != 49 || monthly.Capacity != 140 || monthly.Reported != 2 || monthly.TightestRemaining != 50 {
		t.Fatalf("goat monthly = %+v", monthly)
	}
	if calls := transport.callsFor("synthetic-goat-key-a-dup"); len(calls) != 1 {
		t.Fatalf("duplicate goat account probed beyond whoami: %v", calls)
	}
	for _, token := range []string{"synthetic-goat-disabled", "synthetic-goat-wrongbase"} {
		if calls := transport.callsFor(token); len(calls) != 0 {
			t.Fatalf("ineligible goat token %q probed: %v", token, calls)
		}
	}
	encoded, _ := json.Marshal(windows)
	for _, secret := range []string{"synthetic-goat-key-a", "synthetic-goat-key-b", "example.com", "acme"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("serialized windows leak %q: %s", secret, encoded)
		}
	}
}

func TestQuotaCollectRedirectNotFollowed(t *testing.T) {
	cfg, _ := quotaTestSetup(t)
	transport := &quotaFakeTransport{routes: map[string]func(req *http.Request) *http.Response{
		"synthetic-codex-token-a": func(req *http.Request) *http.Response {
			resp := quotaTestResponse(http.StatusFound, "")
			resp.Header.Set("Location", "https://example.invalid/steal")
			return resp
		},
	}}
	quotaTestInstall(t, transport)
	windows := collectPluginQuota(context.Background(), cfg)
	for _, call := range transport.calls {
		if strings.Contains(call, "example.invalid") {
			t.Fatalf("collector followed redirect: %s", call)
		}
	}
	// Redirect counts as a missing reply: no Codex window is reported for a
	// (accounts counted, reported 0) — windows omitted entirely when nothing
	// reported, matching prototype semantics.
	for _, window := range windows {
		if window.Vendor == "Codex" && window.Reported != 0 {
			t.Fatalf("redirect fabricated a report: %+v", window)
		}
	}
}

func TestQuotaCollectSIWCEmptyNestedFailsClosed(t *testing.T) {
	auth := &coreauth.Auth{
		Provider: "codex",
		Metadata: map[string]any{
			"access_token": "synthetic-outer-must-not-leak",
			"use_siwc":     true,
			"siwc":         map[string]any{},
		},
	}
	if got := poolUsageTokenForAuth(auth); got != "" {
		t.Fatalf("SIWC-empty token resolver returned %q, want fail-closed empty", got)
	}
}

func TestQuotaCollectEmptyConfig(t *testing.T) {
	transport := &quotaFakeTransport{routes: map[string]func(req *http.Request) *http.Response{}}
	quotaTestInstall(t, transport)
	if windows := collectPluginQuota(context.Background(), quotaConfig{}); len(windows) != 0 {
		t.Fatalf("empty config windows = %+v", windows)
	}
	if calls := transport.callCount(); calls != 0 {
		t.Fatalf("empty config made %d upstream calls", calls)
	}
}
