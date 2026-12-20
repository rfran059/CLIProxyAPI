//go:build cgo

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Failing-first contract for the approved sidebar view (plan
// 2026-12-10-pool-usage-view.md): a public HTML shell at /view with the
// menu, the unchanged bearer-only JSON at /quota without a menu.

func TestPluginViewRegistration(t *testing.T) {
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
	if reg.Metadata.Version != pluginVersion {
		t.Fatalf("version = %q, want %q", reg.Metadata.Version, pluginVersion)
	}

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
	view, ok := byPath["/view"]
	if !ok {
		t.Fatalf("missing /view resource: %+v", mgmtResp.Resources)
	}
	if strings.TrimSpace(view.Menu) == "" {
		t.Fatal("/view must carry the sidebar menu label")
	}
	quota, ok := byPath["/quota"]
	if !ok {
		t.Fatalf("missing /quota resource: %+v", mgmtResp.Resources)
	}
	if quota.Menu != "" {
		t.Fatalf("/quota must have no menu, got %q", quota.Menu)
	}
}

func pluginViewWire(t *testing.T, req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	t.Helper()
	reqRaw, err := json.Marshal(req)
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
	return resp
}

func TestPluginViewShellPublicNoCollect(t *testing.T) {
	var calls atomic.Int32
	pluginTestReset(t, pluginTestLoopbackConfig(t), nil, pluginTestCollect([]poolUsageWindow{
		{Vendor: "Codex", Window: "5h", Used: 10, Capacity: 100, Reported: 1, Accounts: 1, TightestRemaining: 90},
	}, &calls))

	// No Authorization header: the shell itself is public and must never
	// carry quota data or run the collector.
	resp := pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodGet, Path: pluginQuotaViewFullResource})
	if resp.StatusCode != 200 {
		t.Fatalf("view status = %d, want 200 (body %s)", resp.StatusCode, resp.Body)
	}
	if calls.Load() != 0 {
		t.Fatalf("collector ran for shell: %d calls", calls.Load())
	}
	body := string(resp.Body)
	if !strings.HasPrefix(resp.Headers.Get("Content-Type"), "text/html") {
		t.Fatalf("content-type = %q", resp.Headers.Get("Content-Type"))
	}
	if resp.Headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control = %q", resp.Headers.Get("Cache-Control"))
	}
	csp := resp.Headers.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "connect-src 'self'", "base-uri 'none'", "form-action 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP missing %q: %q", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "*") {
		t.Fatalf("CSP too permissive: %q", csp)
	}
	// Static vendor labels are allowed; actual quota data, keys and config
	// details must not be embedded in the unauthenticated shell.
	for _, banned := range []string{`"vendor":"Codex"`, `"tightest_remaining":90`, pluginTestValidKey(), "synthetic"} {
		if strings.Contains(body, banned) {
			t.Fatalf("shell leaks %q", banned)
		}
	}

	if strings.Count(body, `id="quotaTiles"`) != 1 || strings.Count(body, `class="stat weekly"`) != 0 || strings.Count(body, `quota used" hidden></meter>`) != 0 {
		t.Fatal("expected one empty generic quota tile container with no static provider tiles before unlock")
	}
	for _, want := range []string{`id="accountsGroup"`, `aria-pressed="false"`, `id="modelsGroup"`, "One row per model for the selected period, busiest first."} {
		if !strings.Contains(body, want) {
			t.Fatalf("shell missing grouping control %q", want)
		}
	}
	if strings.Contains(body, `id="quotaGroup"`) || strings.Index(body, `id="accountsGroup"`) > strings.Index(body, `id="accountsWrap"`) {
		t.Fatal("only the account table should have a grouping control, placed before it")
	}
	if strings.Index(body, `id="modelsGroup"`) > strings.Index(body, `id="modelsWrap"`) {
		t.Fatal("model grouping control must be placed before the model table")
	}
	// Removed columns must not linger in any form.
	for _, banned := range []string{"Tok/s total", "Gen time", "total_tok_s", "gen_latency_ms)", "'Cache hit'", "'Avg latency'", "avg_latency_ms", "gen_rows", "genRows", "AvgLatency", "GenRows"} {
		if strings.Contains(body, banned) {
			t.Fatalf("shell still contains removed model column %q", banned)
		}
	}

	// Short relative path form also serves the shell.
	resp = pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodGet, Path: "/view"})
	if resp.StatusCode != 200 {
		t.Fatalf("short /view status = %d", resp.StatusCode)
	}

	// Non-GET is rejected.
	resp = pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodPost, Path: pluginQuotaViewFullResource})
	if resp.StatusCode != 405 {
		t.Fatalf("POST /view status = %d, want 405", resp.StatusCode)
	}
	if calls.Load() != 0 {
		t.Fatalf("collector ran after guards: %d calls", calls.Load())
	}
}

func TestPluginViewShellSecurityContract(t *testing.T) {
	resp := pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodGet, Path: pluginQuotaViewFullResource})
	if resp.StatusCode != 200 {
		t.Fatalf("view status = %d", resp.StatusCode)
	}
	body := string(resp.Body)

	// Password field and opt-in, origin-local storage only.
	for _, want := range []string{`type="password"`, "autocomplete=\"off\"", "textContent"} {
		if !strings.Contains(body, want) {
			t.Fatalf("shell missing %q", want)
		}
	}
	for _, banned := range []string{
		"sessionStorage", "document.cookie", "indexedDB",
		"innerHTML", "outerHTML", "document.write", "eval(",
		"URLSearchParams", "location.search", "location.hash",
		"<form", "http://", "https://",
		"credentials: 'include'", `credentials: "include"`,
	} {
		// "Bearer " + "" guards against a hardcoded token literal shape;
		// checked separately below for the interpolated header form.
		if banned == "Bearer " {
			continue
		}
		if strings.Contains(body, banned) {
			t.Fatalf("shell contains banned %q", banned)
		}
	}
	// Same-origin quota fetch with an Authorization Bearer header built
	// from the in-memory key, and no browser credentials.
	if !strings.Contains(body, "/v0/management"+dashboardRoute) {
		t.Fatal("shell does not use the same-origin management route")
	}
	if !strings.Contains(body, "if (rememberCb.checked) localStorage.setItem(STORAGE_KEY,key)") || !strings.Contains(body, "localStorage.removeItem(STORAGE_KEY)") {
		t.Fatal("missing opt-in remember/forget contract")
	}
	if !strings.Contains(body, "'Authorization'") && !strings.Contains(body, `"Authorization"`) {
		t.Fatal("shell does not set an Authorization header")
	}
	if !strings.Contains(body, "'Bearer '") && !strings.Contains(body, `"Bearer "`) {
		t.Fatal("shell does not build a Bearer header")
	}
	if !strings.Contains(body, "credentials: 'omit'") && !strings.Contains(body, `credentials: "omit"`) {
		t.Fatal("shell fetch must use credentials: 'omit'")
	}
	// Exactly one fetch call site: no other network besides /quota.
	if n := strings.Count(body, "fetch("); n != 1 {
		t.Fatalf("fetch( count = %d, want 1", n)
	}
	// Key input is cleared after submission; 401/lock clears the
	// in-memory key.
	if !strings.Contains(body, "input.value = ''") && !strings.Contains(body, `input.value = ""`) {
		t.Fatal("shell must clear the key input after submission")
	}
	if !strings.Contains(body, "key = ''") && !strings.Contains(body, `key = ""`) {
		t.Fatal("shell must clear the in-memory key on lock/401")
	}
	// Renders the quota matrix by textContent only.
	for _, want := range []string{"used", "capacity", "cooldown_accounts", "reported", "accounts", "quota-table", "q-remain", "q-meter", "Not reported", "Combined % left per pool window", "pool-reporting", "metrics sticky", "title-status", "position:sticky", "q-seg", "function tok(", "'Cache','Cost'", "cost_known", "cost_defined", "costCell(", "Cost starts at $0.00 and adds configured model prices where available. A * means pricing is underdefined", "A * on Cost means pricing is underdefined", `id="quotaTiles"`, `class="quota-tiles"`, `function selectSummaryWindows`, `function renderUsageTiles`, `quota-tile-`, `vendorOrder`, `windowOrder`, ".weekly .value-row{display:flex;align-items:baseline;justify-content:space-between", ".weekly .window-suffix{font-size:clamp(10px,6cqi,12px)", ".metrics{--tile:72px;display:flex;flex-wrap:wrap", ".quota-tiles{display:contents}", ".metrics .stat{flex:1 1 0", ".metrics .stat:not(.weekly){order:3;flex:1 1 calc((100% - var(--tile)*3 - 32px)/2)", ".metrics .weekly .label{font-size:11px}", "calc(50% - 4px)", "renderUsageTiles(data, nextTiles)", "replaceChildrenWith(quotaTiles", "function dashUTC(v)", "function restorePeriod()", "data.period !== reqPeriod", "function summaryValues(data)", "function replaceChildrenWith(node, children)", "var nativeReplaceChildren = Element.prototype.replaceChildren", "--fill-gradient:linear-gradient(90deg,var(--success) 0%,var(--warn) 60%,var(--danger) 100%)", "meterFillPercent(", "setProperty('--fill-size'", "background-size:var(--fill-size,100% 100%)", "background-repeat:no-repeat", `id="refresh"`, `aria-label="Refresh"`, `>Refresh</span>`, "<option value=\"all\">All</option>", "function quotaTilePercent(used)", "if (used > 999.9) return '999.9%+';", "var displayed = quotaTilePercent(used);", "function load(force)", "function setBusy(busy)", "function validDashboard(data)", "(force ? '&refresh=1' : '')", "refreshBtn.addEventListener('click', function () { load(true); })", "if (periodControl.disabled) return", ".metrics .weekly{display:flex;flex-direction:column;height:var(--tile);min-height:0", ".weekly .label{line-height:1.15;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}", ".weekly meter{display:block;width:100%;height:5px;margin-top:6px"} {
		if !strings.Contains(body, want) {
			t.Fatalf("shell missing render field %q", want)
		}
	}
	for _, banned := range []string{"Refresh data", "height:auto;min-height:var(--tile)", ".metrics .weekly{display:flex;flex-direction:column;height:auto", ".metrics .weekly .label span{display:block}", "margin-top:auto;flex-shrink:0", "id=\"codex-weekly\"", "id=\"commandcode-monthly\"", "Codex Usage", "Command Code Usage", "var vendors = ['Codex', 'CommandCode']", "'Codex', 'weekly'", "'CommandCode', 'monthly'", "<div class=\"label\">Codex Usage <span>", "<div class=\"label\">Command Code Usage <span>", "'Vendor','Window','Used','Capacity'", "tightest_remaining", "remaining on tightest", "q-title", "bestReported", "subParts.join(' · ')", "subParts.join(' | ')", "status-inline", "statusInlineEl", "grid-template-columns:1fr 1fr 1fr", "justify-content:flex-end;min-width:0", "border-radius:0 0 12px 12px", "circle at 0 0,var(--bg)", "<span>· Weekly</span>", "id=\"commandcode-weekly\"", "renderWeekly", "data-level", "--fill:#ef4444", "dataset.level"} {
		if strings.Contains(body, banned) {
			t.Fatalf("shell still contains removed quota detail %q", banned)
		}
	}
}

func TestPluginViewKeyedIdentifierConsumerContract(t *testing.T) {
	resp := pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodGet, Path: pluginQuotaViewFullResource})
	if resp.StatusCode != 200 {
		t.Fatalf("view status = %d", resp.StatusCode)
	}
	body := string(resp.Body)
	// The bundled view is the only dashboard consumer. Its only browser
	// storage writes are the opt-in management key and local display
	// preferences; account/endpoint/credential IDs are never persisted or
	// mapped across the process-local key rotation.
	if got := strings.Count(body, "localStorage.setItem("); got != 3 {
		t.Fatalf("localStorage.setItem count = %d, want 3 (opt-in key and grouping prefs only)", got)
	}
	for _, want := range []string{
		"if (rememberCb.checked) localStorage.setItem(STORAGE_KEY,key)",
		"localStorage.setItem(GROUP_KEY, grouping)",
		"localStorage.setItem(MODEL_GROUP_KEY, modelGrouping)",
		"function dashWireEndpointID(v) { return typeof v === 'string' && /^ep-[0-9a-f]{32}$/.test(v); }",
		"function dashWireCredentialID(v) { return typeof v === 'string' && /^cred-[0-9a-f]{32}$/.test(v); }",
		"function dashWireAccount(v) { return v === 'Unattributed' || (typeof v === 'string' && /^[0-9a-f]{32}$/.test(v)); }",
		"typeof e.endpoint === 'string' && dashWireEndpointID(e.endpoint_id)",
		"typeof e.endpoint_discriminator === 'string' && (e.endpoint_discriminator === '' || dashWireEndpointID(e.endpoint_discriminator))",
		"var unattributed = e && e.account === 'Unattributed';",
		"typeof e.host === 'string' &&",
		"(dashWireCredentialID(e.credential_id) || (unattributed && e.credential_id === '')) &&",
		"dashWireAccount(e.account)",
		"typeof a.provider === 'string' && dashWireAccount(a.account)",
		"!Object.prototype.hasOwnProperty.call(e, 'auth_index')",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("shell missing keyed-consumer contract %q", want)
		}
	}
	for _, banned := range []string{
		"localStorage.setItem(credential", "localStorage.setItem(endpoint", "localStorage.setItem(account",
		"account_digest", "crypto.subtle", "sessionStorage",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("shell contains banned keyed-consumer persistence/alias %q", banned)
		}
	}
}

func TestPluginViewShellUnconfiguredStillPublic(t *testing.T) {
	pluginState.Lock()
	pluginState.configured = false
	pluginState.configPath = ""
	pluginState.Unlock()
	t.Cleanup(func() {
		pluginState.Lock()
		pluginState.configured = false
		pluginState.configPath = ""
		pluginState.Unlock()
	})

	resp := pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodGet, Path: pluginQuotaViewFullResource})
	if resp.StatusCode != 200 {
		t.Fatalf("unconfigured view status = %d, want 200 (public shell)", resp.StatusCode)
	}
	// The JSON route stays fail-closed while unconfigured.
	resp = pluginViewWire(t, pluginapi.ManagementRequest{Method: http.MethodGet, Path: pluginQuotaFullResource, Headers: pluginTestAuthHeader()})
	if resp.StatusCode != 403 {
		t.Fatalf("unconfigured quota status = %d, want 403", resp.StatusCode)
	}
}
