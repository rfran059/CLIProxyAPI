//go:build cgo

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// dashboard_refresh_test.go covers the period=all range and the
// refresh=1 cache-bypass (Refresh button), plus the advisory-query
// timeout regression for the history response.

func dashboardTestState(t *testing.T, cfgPath string, cfg quotaConfig, collect func(context.Context, quotaConfig) []poolUsageWindow) {
	t.Helper()
	pluginState.Lock()
	pluginState.configPath = cfgPath
	pluginState.configured = true
	pluginState.cache = nil
	pluginState.cacheAt = time.Time{}
	pluginState.now = func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	pluginState.readConfig = func(path string) (quotaConfig, error) {
		if path != cfgPath || path == "" {
			return quotaConfig{}, errors.New("unexpected path")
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

// dashboardTestDB creates the config + usage-records layout serveDashboard
// expects: root/cpa-core/config.yaml and root/usage-records/usage.db.
func dashboardTestDB(t *testing.T) (cfgPath string, dbPath string) {
	t.Helper()
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cpa-core")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath = filepath.Join(cfgDir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("config-version: 8\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recDir := filepath.Join(root, "usage-records")
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath = filepath.Join(recDir, "usage.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE usage_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL,
		latency_ms INTEGER NOT NULL DEFAULT 0, ttft_ms INTEGER,
		failed INTEGER NOT NULL DEFAULT 0, canceled INTEGER NOT NULL DEFAULT 0,
		generate INTEGER NOT NULL DEFAULT 1, failure_status INTEGER NOT NULL DEFAULT 0,
		provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', auth_index TEXT NOT NULL DEFAULT '',
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		reasoning_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE model_prices (
		model TEXT PRIMARY KEY NOT NULL, prompt_per_1m REAL NOT NULL DEFAULT 0,
		completion_per_1m REAL NOT NULL DEFAULT 0, cache_read_per_1m REAL NOT NULL DEFAULT 0,
		cache_creation_per_1m REAL NOT NULL DEFAULT 0, prompt_configured INTEGER NOT NULL DEFAULT 0,
		completion_configured INTEGER NOT NULL DEFAULT 0, cache_read_configured INTEGER NOT NULL DEFAULT 0,
		cache_creation_configured INTEGER NOT NULL DEFAULT 0);`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	// model-priced: $2 per 1M prompt tokens; every component configured.
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-priced', 2, 4, 0, 0, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	// Three saved rows for the same model/account:
	// - 45 days ago: 200 input tokens, failed HTTP 503
	// - 60s ago:     100 input tokens, success
	// - 1h ahead:     50 input tokens, failed HTTP 504
	// period=all must include all three (entire saved history); rolling
	// periods include only the recent success.
	insert := func(ts, input int64, failed, status int) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, total_tokens, failed, failure_status) VALUES (?, 'example-provider', 'model-priced', 'acct-1', ?, ?, ?, ?)`, ts, input, input, failed, status); err != nil {
			t.Fatal(err)
		}
	}
	insert(now-45*24*3600*1000, 200, 1, 503)
	insert(now-60_000, 100, 0, 0)
	insert(now+3600*1000, 50, 1, 504)
	return cfgPath, dbPath
}

func dashboardRequest(period string, refresh ...string) pluginapi.ManagementRequest {
	q := url.Values{}
	if period != "" {
		q["period"] = []string{period}
	}
	if refresh != nil {
		q["refresh"] = refresh
	}
	return pluginapi.ManagementRequest{Method: http.MethodGet, Path: dashboardRoute, Query: q}
}

func decodeDashboard(t *testing.T, resp pluginapi.ManagementResponse) dashboardData {
	t.Helper()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, resp.Body)
	}
	var d dashboardData
	if err := json.Unmarshal(resp.Body, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// testAccountName matches the dashboard's keyed opaque account presentation;
// the process-local HMAC key is established by the test state/plugin init.
func testAccountName(id string) string {
	return dashboardAccountLabel(id)
}

func findRefreshModel(models []dashboardModel, name string) *dashboardModel {
	for i := range models {
		if models[i].Model == name {
			return &models[i]
		}
	}
	return nil
}

func findRefreshAccount(accounts []dashboardAccount, name string) *dashboardAccount {
	for i := range accounts {
		if accounts[i].Account == name {
			return &accounts[i]
		}
	}
	return nil
}

func hasFailureIssue(issues []dashboardIssue, code, n int) bool {
	needle := fmt.Sprintf("HTTP %d: %d failed requests in this range", code, n)
	for _, issue := range issues {
		if strings.Contains(issue.Message, needle) {
			return true
		}
	}
	return false
}

func hasAnyFailureIssue(issues []dashboardIssue) bool {
	for _, issue := range issues {
		if strings.Contains(issue.Message, "failed requests in this range") {
			return true
		}
	}
	return false
}

func TestDashboardAllSerializesExtremeHistoryBounds(t *testing.T) {
	cfgPath, dbPath := dashboardTestDB(t)
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, total_tokens, cache_creation_tokens) VALUES (-1000, 'example-provider', 'model-priced', 'acct-1', 4, 4, 0), (0, 'example-provider', 'model-priced', 'acct-1', 7, 7, 5), (?, 'example-provider', 'model-priced', 'acct-1', 11, 11, 0)`, int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	// period=all includes the epoch-zero and MaxInt64 rows in aggregates,
	// excludes the pre-epoch (-1000ms) row from totals and bounds, and must
	// still serialize successfully: the epoch-zero bound is a wire string,
	// the MaxInt64 bound is an explicit null.
	resp := serveManagementRequest(dashboardRequest("all"))
	if resp.StatusCode != 200 {
		t.Fatalf("all with extreme bounds status = %d, body %s", resp.StatusCode, resp.Body)
	}
	body := string(resp.Body)
	for _, want := range []string{`"history_start":"1970-01-01T00:00:00Z"`, `"history_latest":null`} {
		if !strings.Contains(body, want) {
			t.Fatalf("extreme-bounds response missing %s: %s", want, body)
		}
	}
	var d dashboardData
	if err := json.Unmarshal(resp.Body, &d); err != nil {
		t.Fatalf("extreme-bounds response is not valid JSON: %v body=%s", err, body)
	}
	if d.Summary == nil || d.Summary.Requests != 5 || d.Summary.Tokens != 368 || d.Summary.Failed != 2 || d.Summary.CacheCreation != 5 {
		t.Fatalf("all summary = %+v, want 5 requests / 368 tokens / 2 failed / 5 cache_creation (both extreme rows counted)", d.Summary)
	}
	if d.First == nil || !d.First.Equal(time.UnixMilli(0)) {
		t.Fatalf("history_start = %v, want 1970-01-01T00:00:00Z", d.First)
	}
	if d.Last != nil {
		t.Fatalf("history_latest = %v, want nil (MaxInt64 unrepresentable on the wire)", d.Last)
	}
	// Both out-of-RFC3339 bounds are null; representable bounds are UTC strings.
	if dashboardHistoryTime(math.MinInt64) != nil || dashboardHistoryTime(math.MaxInt64) != nil {
		t.Fatal("unrepresentable history bounds must map to nil")
	}
	if got := dashboardHistoryTime(0); got == nil || got.Format(time.RFC3339) != "1970-01-01T00:00:00Z" {
		t.Fatalf("dashboardHistoryTime(0) = %v, want 1970-01-01T00:00:00Z", got)
	}
}

func TestDashboardResponseEmitsHistoryFields(t *testing.T) {
	cfgPath, _ := dashboardTestDB(t)
	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	// Populated history: both fields are RFC3339 strings.
	resp := serveManagementRequest(dashboardRequest("all"))
	if resp.StatusCode != 200 {
		t.Fatalf("populated status = %d, body %s", resp.StatusCode, resp.Body)
	}
	body := string(resp.Body)
	for _, want := range []string{`"history_start":"`, `"history_latest":"`, `"cache_creation_tokens":`} {
		if !strings.Contains(body, want) {
			t.Fatalf("populated response missing %s: %s", want, body)
		}
	}
	var populated dashboardData
	if err := json.Unmarshal(resp.Body, &populated); err != nil {
		t.Fatal(err)
	}
	if populated.Summary == nil {
		t.Fatalf("populated response lost summary: %s", body)
	}

	// Degraded history (no usage.db): both fields must still be emitted
	// as explicit nulls, never omitted, so the view's contract guard accepts
	// the documented degraded shape.
	bare := t.TempDir()
	bareCore := filepath.Join(bare, "cpa-core")
	if err := os.MkdirAll(bareCore, 0o755); err != nil {
		t.Fatal(err)
	}
	bareCfg := filepath.Join(bareCore, "config.yaml")
	if err := os.WriteFile(bareCfg, []byte("config-version: 8\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dashboardTestState(t, bareCfg, pluginTestLoopbackConfig(t), collect)
	degraded := serveManagementRequest(dashboardRequest("1d"))
	if degraded.StatusCode != 200 {
		t.Fatalf("degraded status = %d, body %s", degraded.StatusCode, degraded.Body)
	}
	body = string(degraded.Body)
	for _, want := range []string{`"history_start":null`, `"history_latest":null`, "EasyCPA request history is unavailable"} {
		if !strings.Contains(body, want) {
			t.Fatalf("degraded response missing %s: %s", want, body)
		}
	}
	if !strings.Contains(body, `"summary":null`) {
		t.Fatalf("degraded response should emit null summary: %s", body)
	}
}

func TestDashboardPeriodAllCoversEntireHistory(t *testing.T) {
	cfgPath, _ := dashboardTestDB(t)
	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{{Vendor: "Codex", Window: "5h", Used: 1, Capacity: 10, Reported: 1, Accounts: 1, TightestRemaining: 9}}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	// period=all includes the 45-day-old event (would be excluded by a
	// 30-day cutoff) and the future-dated row (would be excluded by a
	// now upper bound); 1mo and 1d see only the recent success.
	all := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	if all.Period != "all" {
		t.Fatalf("period = %q, want all", all.Period)
	}
	if all.Summary == nil || all.Summary.Requests != 3 || all.Summary.Tokens != 350 || all.Summary.Failed != 2 {
		t.Fatalf("all summary = %+v, want 3 requests / 350 tokens / 2 failed (old + recent + future)", all.Summary)
	}
	for _, issue := range all.Issues {
		if strings.Contains(issue.Message, "Saved history does not cover") {
			t.Fatalf("period=all must not warn about partial coverage: %q", issue.Message)
		}
	}
	if !hasFailureIssue(all.Issues, 503, 1) || !hasFailureIssue(all.Issues, 504, 1) {
		t.Fatalf("all failure issues = %+v, want HTTP 503 x1 and HTTP 504 x1 (both out-of-window failures included)", all.Issues)
	}
	// Model totals, account costs and failure counts all use the same bounds.
	allModel := findRefreshModel(all.Models, "model-priced")
	if allModel == nil || allModel.Requests != 3 || allModel.Failed != 2 || allModel.Tokens != 350 ||
		allModel.Cost == nil || math.Abs(*allModel.Cost-0.0007) > 1e-9 || !allModel.CostKnown || !allModel.CostDefined {
		t.Fatalf("all model row = %+v, want 3 req / 2 failed / 350 tok / $0.0007 known+defined", allModel)
	}
	allAcct := findRefreshAccount(all.Accounts, testAccountName("acct-1"))
	if allAcct == nil || allAcct.Requests != 3 || allAcct.Failed != 2 || allAcct.Tokens != 350 ||
		allAcct.Cost == nil || math.Abs(*allAcct.Cost-0.0007) > 1e-9 || !allAcct.CostKnown || !allAcct.CostDefined {
		t.Fatalf("all account row = %+v, want 3 req / 2 failed / 350 tok / $0.0007 known+defined", allAcct)
	}
	month := decodeDashboard(t, serveManagementRequest(dashboardRequest("1mo")))
	day := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	for _, tc := range []struct {
		name string
		d    dashboardData
	}{
		{"1mo", month},
		{"1d", day},
	} {
		if tc.d.Summary == nil || tc.d.Summary.Requests != 1 || tc.d.Summary.Tokens != 100 || tc.d.Summary.Failed != 0 {
			t.Fatalf("%s summary = %+v, want 1 request / 100 tokens / 0 failed (45-day and future rows excluded)", tc.name, tc.d.Summary)
		}
		if hasAnyFailureIssue(tc.d.Issues) {
			t.Fatalf("%s must not include out-of-range failure counts: %+v", tc.name, tc.d.Issues)
		}
		m := findRefreshModel(tc.d.Models, "model-priced")
		if m == nil || m.Requests != 1 || m.Failed != 0 || m.Tokens != 100 ||
			m.Cost == nil || math.Abs(*m.Cost-0.0002) > 1e-9 || !m.CostKnown || !m.CostDefined {
			t.Fatalf("%s model row = %+v, want 1 req / 0 failed / 100 tok / $0.0002 known+defined", tc.name, m)
		}
		a := findRefreshAccount(tc.d.Accounts, testAccountName("acct-1"))
		if a == nil || a.Requests != 1 || a.Failed != 0 || a.Tokens != 100 ||
			a.Cost == nil || math.Abs(*a.Cost-0.0002) > 1e-9 || !a.CostKnown || !a.CostDefined {
			t.Fatalf("%s account row = %+v, want 1 req / 0 failed / 100 tok / $0.0002 known+defined", tc.name, a)
		}
	}
	// 1d still warns when history starts before the cutoff is not the
	// case here (old event exists before cutoff), so no warning either.
	// Unknown periods stay rejected.
	bad := serveManagementRequest(dashboardRequest("2w"))
	if bad.StatusCode != 400 || !strings.Contains(string(bad.Body), "invalid_period") {
		t.Fatalf("invalid period status=%d body=%s, want 400 invalid_period", bad.StatusCode, bad.Body)
	}
}

func TestDashboardRefreshBypassesQuotaCache(t *testing.T) {
	cfgPath, _ := dashboardTestDB(t)
	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{{Vendor: "Codex", Window: "5h", Used: 1, Capacity: 10, Reported: 1, Accounts: 1, TightestRemaining: 9}}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	if calls.Load() != 1 {
		t.Fatalf("first load collector calls = %d, want 1", calls.Load())
	}
	// Second plain request reuses the fresh snapshot.
	decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	if calls.Load() != 1 {
		t.Fatalf("cached load collector calls = %d, want 1", calls.Load())
	}
	// refresh=1 bypasses the snapshot cache and re-collects.
	refreshed := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d", "1")))
	if calls.Load() != 2 {
		t.Fatalf("refresh=1 collector calls = %d, want 2", calls.Load())
	}
	if len(refreshed.Windows) != 1 {
		t.Fatalf("refreshed windows = %+v, want 1 window", refreshed.Windows)
	}
	// Only refresh=1 is accepted.
	for _, tc := range []struct {
		name    string
		refresh []string
	}{
		{"empty value", []string{""}},
		{"wrong value", []string{"0"}},
		{"repeated", []string{"1", "1"}},
	} {
		resp := serveManagementRequest(dashboardRequest("1d", tc.refresh...))
		if resp.StatusCode != 400 || !strings.Contains(string(resp.Body), "bad_request") {
			t.Fatalf("%s: status = %d, body %s; want 400 bad_request", tc.name, resp.StatusCode, resp.Body)
		}
	}
	// Refresh validation precedes period validation: an invalid refresh
	// combined with an invalid period reports bad_request.
	combo := serveManagementRequest(pluginapi.ManagementRequest{Method: http.MethodGet, Path: dashboardRoute, Query: url.Values{"period": {"2w"}, "refresh": {"0"}}})
	if combo.StatusCode != 400 || !strings.Contains(string(combo.Body), "bad_request") {
		t.Fatalf("invalid period + invalid refresh: status = %d body %s; want 400 bad_request", combo.StatusCode, combo.Body)
	}
	if calls.Load() != 2 {
		t.Fatalf("rejected refresh params must not collect: calls = %d", calls.Load())
	}
}

// TestDashboardReadHistorySingleSnapshot commits an event from a second
// connection between the bounds statement and the aggregate statements.
// Every section of the response (summary, model row, account row, failure
// counts, history bounds) must reflect the same transaction snapshot taken
// at the bounds read, and must exclude the concurrent row.
func TestDashboardReadHistorySingleSnapshot(t *testing.T) {
	cfgPath, dbPath := dashboardTestDB(t)
	setup, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setup.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	insertedMs := time.Now().Add(2 * time.Hour).UnixMilli()
	hookRan := false
	var hookErr error
	dashboardBoundsSnapshotHook = func() {
		hookRan = true
		writer, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			hookErr = err
			return
		}
		defer writer.Close()
		_, hookErr = writer.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, total_tokens, failed, failure_status) VALUES (?, 'example-provider', 'model-priced', 'acct-1', 999, 999, 1, 500)`, insertedMs)
	}
	t.Cleanup(func() { dashboardBoundsSnapshotHook = nil })

	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	dashboardBoundsSnapshotHook = nil
	if !hookRan {
		t.Fatal("bounds snapshot hook did not run")
	}
	if hookErr != nil {
		t.Fatalf("concurrent insert failed: %v", hookErr)
	}
	// The concurrently committed event exists in the store after the
	// response, but must be absent from every section of this response.
	verify, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer verify.Close()
	var total, matching int
	if err = verify.QueryRow(`SELECT count(*) FROM usage_events`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err = verify.QueryRow(`SELECT count(*) FROM usage_events WHERE timestamp_ms = ?`, insertedMs).Scan(&matching); err != nil {
		t.Fatal(err)
	}
	if total != 4 || matching != 1 {
		t.Fatalf("concurrent row not committed: total=%d matching=%d, want 4 and 1", total, matching)
	}

	if d.Summary == nil || d.Summary.Requests != 3 || d.Summary.Failed != 2 || d.Summary.Tokens != 350 {
		t.Fatalf("summary = %+v, want 3 requests / 2 failed / 350 tokens (concurrent 999-token row excluded)", d.Summary)
	}
	if d.First == nil || d.Last == nil {
		t.Fatalf("history bounds = %v..%v, want both non-nil", d.First, d.Last)
	}
	if d.Last.UnixMilli() == insertedMs || d.Last.UnixMilli() > insertedMs {
		t.Fatalf("history_latest = %v (ms %d), must be pre-insert bound not %d", d.Last, d.Last.UnixMilli(), insertedMs)
	}
	m := findRefreshModel(d.Models, "model-priced")
	if m == nil || m.Requests != 3 || m.Failed != 2 || m.Tokens != 350 ||
		m.Cost == nil || math.Abs(*m.Cost-0.0007) > 1e-9 || !m.CostKnown || !m.CostDefined {
		t.Fatalf("model row = %+v, want 3 req / 2 failed / 350 tok / $0.0007 from the same snapshot", m)
	}
	a := findRefreshAccount(d.Accounts, testAccountName("acct-1"))
	if a == nil || a.Requests != 3 || a.Failed != 2 || a.Tokens != 350 ||
		a.Cost == nil || math.Abs(*a.Cost-0.0007) > 1e-9 || !a.CostKnown || !a.CostDefined {
		t.Fatalf("account row = %+v, want 3 req / 2 failed / 350 tok / $0.0007 from the same snapshot", a)
	}
	if !hasFailureIssue(d.Issues, 503, 1) || !hasFailureIssue(d.Issues, 504, 1) || hasFailureIssue(d.Issues, 500, 1) {
		t.Fatalf("failure issues = %+v, want only the snapshot's 503 x1 and 504 x1, not the concurrent 500", d.Issues)
	}
}

func TestDashboardAdvisoryBreakdownTimeoutPreservesHistory(t *testing.T) {
	cfgPath, _ := dashboardTestDB(t)
	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	origFactory, origBefore, origAfter := dashboardHistoryContextFactory, dashboardBeforeFailureBreakdownHook, dashboardAfterFailureBreakdownHook
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardBeforeFailureBreakdownHook = origBefore
		dashboardAfterFailureBreakdownHook = origAfter
	})
	var cancel context.CancelFunc
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		return ctx, cancel
	}
	dashboardBeforeFailureBreakdownHook = func() {
		if cancel != nil {
			cancel()
		}
	}

	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("5h")))
	if d.Summary == nil || d.Summary.Requests != 1 || d.Summary.Tokens != 100 {
		t.Fatalf("summary = %+v, want the already-read 5h summary (1 request / 100 tokens) preserved", d.Summary)
	}
	if len(d.Accounts) != 1 || findRefreshAccount(d.Accounts, testAccountName("acct-1")) == nil {
		t.Fatalf("accounts = %+v, want the already-read account row preserved", d.Accounts)
	}
	if len(d.Models) != 1 || findRefreshModel(d.Models, "model-priced") == nil {
		t.Fatalf("models = %+v, want the already-read model row preserved", d.Models)
	}
	wantIssues := []string{
		"Failure status breakdown is unavailable for this range. Usage totals are unaffected.",
		"Endpoint activity is unavailable for this range. Quota data is unaffected.",
		"No upstream quota windows reported; quota cards and the windows table are empty.",
	}
	if len(d.Issues) != len(wantIssues) {
		t.Fatalf("issues = %+v, want exact set %q", d.Issues, wantIssues)
	}
	if !d.EndpointActivityUnavailable {
		t.Fatal("canceled overlay must set endpoint_activity_unavailable=true")
	}
	for i, want := range wantIssues {
		if d.Issues[i].Message != want {
			t.Fatalf("issue[%d] = %q, want %q", i, d.Issues[i].Message, want)
		}
	}
	if d.EndpointActivity == nil {
		t.Fatal("endpoint_activity should be an initialized empty slice, not silently absent")
	}
}

// TestDashboardBreakdownFailureContinuesEndpointOverlay forces only the
// advisory failure-status query to fail (the schema lacks failure_status) while
// the history transaction remains usable. The endpoint overlay must still run
// and produce the real configured usage row; the breakdown warning is retained
// and no endpoint-activity-unavailable warning is fabricated.
func TestDashboardBreakdownFailureContinuesEndpointOverlay(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
api-keys:
  openai-compatibility:
    - name: "Breakdown"
      base-url: "https://breakdown.example/v1"
      keys:
        - api-key: "breakdown-key"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != 1 {
		t.Fatalf("groups = %+v", cfg.openaiGroups)
	}
	recDir := filepath.Join(root, "usage-records")
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(recDir, "usage.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately no failure_status column: summary and endpoint-overlay SQL
	// remain valid, while only the advisory breakdown query fails.
	if _, err := db.Exec(`CREATE TABLE usage_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL,
		latency_ms INTEGER NOT NULL DEFAULT 0, ttft_ms INTEGER,
		failed INTEGER NOT NULL DEFAULT 0, canceled INTEGER NOT NULL DEFAULT 0,
		generate INTEGER NOT NULL DEFAULT 1,
		provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', auth_index TEXT NOT NULL DEFAULT '',
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		reasoning_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE model_prices (
		model TEXT PRIMARY KEY NOT NULL, prompt_per_1m REAL NOT NULL DEFAULT 0,
		completion_per_1m REAL NOT NULL DEFAULT 0, cache_read_per_1m REAL NOT NULL DEFAULT 0,
		cache_creation_per_1m REAL NOT NULL DEFAULT 0, prompt_configured INTEGER NOT NULL DEFAULT 0,
		completion_configured INTEGER NOT NULL DEFAULT 0, cache_read_configured INTEGER NOT NULL DEFAULT 0,
		cache_creation_configured INTEGER NOT NULL DEFAULT 0);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,?,?,?,?,?,?)`,
		nowMinus60s(), cfg.openaiGroups[0].Provider, "model-priced", cfg.openaiGroups[0].keyIndices[0], 100, 20, 120); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	if d.Summary == nil || d.Summary.Requests != 1 || d.Summary.Tokens != 120 {
		t.Fatalf("summary = %+v, want 1 request / 120 tokens", d.Summary)
	}
	row := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0])
	if row == nil || row.Requests != 1 || row.TotalTokens != 120 || row.Status != "Enabled · usage only" {
		t.Fatalf("endpoint overlay did not run after breakdown failure: %+v", d.EndpointActivity)
	}
	if d.EndpointActivityUnavailable {
		t.Fatalf("healthy endpoint overlay marked unavailable: %+v", d.Issues)
	}
	foundBreakdown, foundEndpointUnavailable := false, false
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "Failure status breakdown is unavailable") {
			foundBreakdown = true
		}
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") {
			foundEndpointUnavailable = true
		}
	}
	if !foundBreakdown || foundEndpointUnavailable {
		t.Fatalf("issues = %+v, want breakdown warning and usable overlay", d.Issues)
	}
}

func TestDashboardFinalizationCancelPreservesHistory(t *testing.T) {
	cfgPath, _ := dashboardTestDB(t)
	var calls atomic.Int32
	collect := pluginTestCollect([]poolUsageWindow{}, &calls)
	dashboardTestState(t, cfgPath, pluginTestLoopbackConfig(t), collect)

	origFactory, origBefore, origAfter := dashboardHistoryContextFactory, dashboardBeforeFailureBreakdownHook, dashboardAfterFailureBreakdownHook
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardBeforeFailureBreakdownHook = origBefore
		dashboardAfterFailureBreakdownHook = origAfter
	})
	var cancel context.CancelFunc
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		return ctx, cancel
	}
	dashboardBeforeFailureBreakdownHook = nil
	dashboardAfterFailureBreakdownHook = func() {
		if cancel != nil {
			cancel()
		}
	}

	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("5h")))
	if d.Summary == nil || d.Summary.Requests != 1 || d.Summary.Tokens != 100 {
		t.Fatalf("summary = %+v, want the complete 5h summary preserved when final commit is canceled", d.Summary)
	}
	if len(d.Accounts) != 1 || findRefreshAccount(d.Accounts, testAccountName("acct-1")) == nil {
		t.Fatalf("accounts = %+v, want the complete account row preserved", d.Accounts)
	}
	if len(d.Models) != 1 || findRefreshModel(d.Models, "model-priced") == nil {
		t.Fatalf("models = %+v, want the complete model row preserved", d.Models)
	}
	if len(d.Issues) != 1 || d.Issues[0].Message != "No upstream quota windows reported; quota cards and the windows table are empty." {
		t.Fatalf("issues = %+v, want only the no-window warning (no generic history-unavailable warning, no advisory warning)", d.Issues)
	}
}
