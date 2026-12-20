//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestDashboardEndpointManyBlankAttributionPricingFallback exercises many
// selected blank/ASCII-whitespace-attribution providers (far beyond the
// previous two-key fixture) under the unchanged production 3s history budget.
// It proves the fallback query scans the selected timestamp range once, keeps
// exact blank vs nonblank attribution and NULL/empty/ASCII-whitespace merging,
// preserves pricing/cost_known/cost_defined semantics, and keeps keyed wire
// identities and bounded materialization/truncation behavior.
func TestDashboardEndpointManyBlankAttributionPricingFallback(t *testing.T) {
	const configuredKeys = 16
	const blankProviders = 128
	const fillerProviders = 8
	const fillerAuthsPerProvider = 500
	const fillerGroups = fillerProviders * fillerAuthsPerProvider
	const selectedHistory = quotaMaxEndpointEntries - configuredKeys // 240
	const fillerEventsPerGroup = 8
	const selectedFiller = selectedHistory - (blankProviders + 2) // blank providers + attrib-blank + empty/NULL provider
	const totalEvents = blankProviders*10 + 12 + 9 + 6 + 5 + 4 + fillerGroups*fillerEventsPerGroup
	const totalBlankSelected = blankProviders + 2
	costUnit := func(input, output int64) float64 {
		return (float64(input)/1e6)*2 + (float64(output)/1e6)*4
	}
	blankCost := costUnit(100, 50)
	fillerCost := costUnit(10, 5)

	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, configuredKeys))
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != configuredKeys {
		t.Fatalf("configured groups/indices = %+v, want one group with %d key indices", cfg.openaiGroups, configuredKeys)
	}
	configuredProvider := cfg.openaiGroups[0].Provider
	configuredAuths := append([]string(nil), cfg.openaiGroups[0].keyIndices...)
	sort.Strings(configuredAuths)

	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`DROP TABLE usage_events; CREATE TABLE usage_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL,
		latency_ms INTEGER NOT NULL DEFAULT 0, ttft_ms INTEGER,
		failed INTEGER NOT NULL DEFAULT 0, canceled INTEGER NOT NULL DEFAULT 0,
		generate INTEGER NOT NULL DEFAULT 1, failure_status INTEGER NOT NULL DEFAULT 0,
		provider TEXT, model TEXT NOT NULL DEFAULT '', auth_index TEXT,
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		reasoning_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	dashboardCreateProductionUsageIndexes(t, db)
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-priced', 2, 4, 0.5, 1, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-time.Hour).UnixMilli()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, canceled, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,0,0,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	var inserted, totalTokens int64
	insert := func(eventProvider, auth any, model string, input, output int64) {
		if _, errExec := stmt.Exec(ts, eventProvider, model, auth, input, output, input+output); errExec != nil {
			t.Fatal(errExec)
		}
		inserted++
		totalTokens += input + output
	}
	blankAuths := []any{nil, "", " ", "\t", "\n", "\v", "\f", "\r", " \t", "\n\r "}
	blankCosts := make([]float64, blankProviders)
	blankDefined := make([]bool, blankProviders)
	for i := 0; i < blankProviders; i++ {
		eventProvider := fmt.Sprintf("blank-provider-%03d", i)
		kind := i % 4
		priced, free, unpriced := 10, 0, 0
		switch kind {
		case 1:
			priced, free, unpriced = 8, 0, 2
		case 2:
			priced, free, unpriced = 5, 5, 0
		case 3:
			priced, free, unpriced = 6, 2, 2
		}
		blankCosts[i] = float64(priced) * blankCost
		blankDefined[i] = unpriced == 0
		authAt := func(j int) any { return blankAuths[(i+j)%len(blankAuths)] }
		for j := 0; j < priced; j++ {
			insert(eventProvider, authAt(j), "model-priced", 100, 50)
		}
		for j := 0; j < free; j++ {
			insert(eventProvider, authAt(priced+j), "model-free:free", 100, 50)
		}
		for j := 0; j < unpriced; j++ {
			insert(eventProvider, authAt(priced+free+j), "model-unpriced", 100, 50)
		}
	}
	// Mixed blank attribution: 12 events split across NULL/empty/ASCII
	// whitespace merge into one Unattributed row (6 priced, 4 unpriced, 2 free).
	mixedProvider := "attrib-blank"
	for j := 0; j < 6; j++ {
		insert(mixedProvider, blankAuths[j%len(blankAuths)], "model-priced", 100, 50)
	}
	for j := 0; j < 4; j++ {
		insert(mixedProvider, blankAuths[(6+j)%len(blankAuths)], "model-unpriced", 100, 50)
	}
	for j := 0; j < 2; j++ {
		insert(mixedProvider, blankAuths[(10+j)%len(blankAuths)], "model-free:free", 100, 50)
	}
	// NULL and empty provider collapse to the same coalesced "" provider with
	// blank attribution; 5 priced + 4 free keeps this provider selected.
	for j := 0; j < 5; j++ {
		insert(nil, nil, "model-priced", 100, 50)
	}
	for j := 0; j < 4; j++ {
		insert("", "", "model-free:free", 100, 50)
	}
	// Nonblank attribution variants on the mixed provider must stay separate
	// and must not leak into the blank fallback aggregate.
	acctAuth := "acct-1"
	trailingAuth := "acct-1 "
	unicodeSpaceAuth := "\u00a0"
	for j := 0; j < 6; j++ {
		insert(mixedProvider, acctAuth, "model-priced", 100, 50)
	}
	for j := 0; j < 5; j++ {
		insert(mixedProvider, trailingAuth, "model-priced", 100, 50)
	}
	for j := 0; j < 4; j++ {
		insert(mixedProvider, unicodeSpaceAuth, "model-unpriced", 100, 50)
	}
	// 4,000 filler history groups x 8 events = 32,000 events; the top 110
	// filler groups fill the remaining selected history slots.
	for p := 0; p < fillerProviders; p++ {
		fillProvider := fmt.Sprintf("external-fill-%03d", p)
		for a := 0; a < fillerAuthsPerProvider; a++ {
			fillAuth := fmt.Sprintf("fill-auth-%03d-%03d", p, a)
			for j := 0; j < fillerEventsPerGroup; j++ {
				insert(fillProvider, fillAuth, "model-priced", 10, 5)
			}
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if inserted != totalEvents {
		t.Fatalf("inserted events = %d, want %d", inserted, totalEvents)
	}

	blankKeys := make([]dashboardEndpointKey, 0, totalBlankSelected)
	blankKeys = append(blankKeys, dashboardEndpointKey{Provider: mixedProvider})
	for i := 0; i < blankProviders; i++ {
		blankKeys = append(blankKeys, dashboardEndpointKey{Provider: fmt.Sprintf("blank-provider-%03d", i)})
	}
	blankKeys = append(blankKeys, dashboardEndpointKey{Provider: ""})
	planSince := time.Now().Add(-time.Hour).UnixMilli()
	planUntil := time.Now().UnixMilli()
	countQueries := dashboardEndpointCountQueries(blankKeys, planSince, planUntil)
	priceQueries := dashboardEndpointPricingQueries(blankKeys, planSince, planUntil)
	if len(countQueries) != 1 || len(priceQueries) != 1 {
		t.Fatalf("blank fallback query counts = count:%d pricing:%d, want one each with %d blank providers", len(countQueries), len(priceQueries), len(blankKeys))
	}
	countPlan := dashboardLogEndpointQueryPlan(t, db, fmt.Sprintf("blank_count_selected_providers=%d", len(blankKeys)), countQueries[0])
	pricePlan := dashboardLogEndpointQueryPlan(t, db, fmt.Sprintf("blank_pricing_selected_providers=%d", len(blankKeys)), priceQueries[0])
	for label, plan := range map[string]string{"count": countPlan, "pricing": pricePlan} {
		if strings.Count(plan, "SEARCH e USING INDEX idx_usage_events_timestamp") != 1 {
			t.Fatalf("blank %s fallback plan did not scan the period exactly once: %q", label, plan)
		}
		if strings.Contains(plan, "SCAN w") || strings.Contains(plan, "wanted") || strings.Contains(plan, "CONSTANT ROWS") {
			t.Fatalf("blank %s fallback plan still repeats a per-provider range scan: %q", label, plan)
		}
	}

	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	start := time.Now()
	resp := serveManagementRequest(dashboardRequest("all"))
	elapsed := time.Since(start)
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard status = %d, want 200", resp.StatusCode)
	}
	var d dashboardData
	if err := json.Unmarshal(resp.Body, &d); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if elapsed > dashboardHistoryTimeout {
		t.Fatalf("many-blank-provider history read elapsed %s exceeded unchanged production budget %s", elapsed, dashboardHistoryTimeout)
	}
	if d.Summary == nil || d.Summary.Requests != totalEvents || d.Summary.Tokens != totalTokens {
		t.Fatalf("summary = %+v, want %d requests / %d tokens", d.Summary, totalEvents, totalTokens)
	}
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "unavailable") {
			t.Fatalf("many-blank-provider dashboard unexpectedly degraded: %+v", d.Issues)
		}
	}
	const expectedHistoryGroups = totalBlankSelected + 3 + fillerGroups
	const expectedTruncated = expectedHistoryGroups - selectedHistory
	if len(d.EndpointActivity) != quotaMaxEndpointEntries || d.EndpointActivityTruncated != expectedTruncated {
		t.Fatalf("endpoint rows/truncated = %d/%d, want %d/%d", len(d.EndpointActivity), d.EndpointActivityTruncated, quotaMaxEndpointEntries, expectedTruncated)
	}
	checkBlank := func(eventProvider string, wantReq, wantTokens int64, wantCost float64, wantDefined bool) *dashboardEndpoint {
		t.Helper()
		row := findEndpointRow(d.EndpointActivity, eventProvider, "")
		if row == nil {
			t.Fatalf("blank-attribution row %q missing", eventProvider)
		}
		if row.Requests != wantReq || row.TotalTokens != wantTokens || row.Cost == nil || !closeFloat(*row.Cost, wantCost) || !row.CostKnown || row.CostDefined != wantDefined || row.Status != "Usage only · no config" || row.HasQuota || row.QuotaVendor != "" {
			t.Fatalf("blank-attribution row %q = %+v, want req=%d tok=%d cost=%.9f known=true defined=%v usage-only", eventProvider, row, wantReq, wantTokens, wantCost, wantDefined)
		}
		if row.Account != "Unattributed" || row.CredentialID != "" || row.Provider != eventProvider || row.AuthIndex != "" || row.EndpointID == "" || row.Endpoint == "" {
			t.Fatalf("blank-attribution row %q identity = %+v", eventProvider, row)
		}
		return row
	}
	mixedBlankRow := checkBlank(mixedProvider, 12, 1800, 6*blankCost, false)
	nilProviderRow := checkBlank("", 9, 1350, 5*blankCost, true)
	for i := 0; i < blankProviders; i++ {
		row := checkBlank(fmt.Sprintf("blank-provider-%03d", i), 10, 1500, blankCosts[i], blankDefined[i])
		if row.Name != dashboardDisplayName(fmt.Sprintf("blank-provider-%03d", i)) {
			t.Fatalf("blank provider %d lost display name: %+v", i, row)
		}
	}
	if mixedBlankRow.CredentialID != "" || nilProviderRow.CredentialID != "" {
		t.Fatalf("blank rows leaked keyed credential IDs: mixed=%+v nil=%+v", mixedBlankRow, nilProviderRow)
	}
	if findEndpointRow(d.EndpointActivity, mixedProvider, acctAuth) != nil || findEndpointRow(d.EndpointActivity, mixedProvider, trailingAuth) != nil || findEndpointRow(d.EndpointActivity, mixedProvider, unicodeSpaceAuth) != nil {
		t.Fatalf("nonblank attribution spun out of cap; fixture must keep nonblank groups below selected filler requests")
	}
	for i := 0; i < selectedFiller; i++ {
		fillAuth := fmt.Sprintf("fill-auth-000-%03d", i)
		row := findEndpointRow(d.EndpointActivity, "external-fill-000", fillAuth)
		if row == nil {
			t.Fatalf("selected filler row %d missing", i)
		}
		if row.Requests != fillerEventsPerGroup || row.TotalTokens != int64(fillerEventsPerGroup)*15 || row.Cost == nil || !closeFloat(*row.Cost, float64(fillerEventsPerGroup)*fillerCost) || !row.CostKnown || !row.CostDefined {
			t.Fatalf("selected filler row %d = %+v, want req=%d tok=%d cost=%.9f known=true defined=true", i, row, fillerEventsPerGroup, fillerEventsPerGroup*15, float64(fillerEventsPerGroup)*fillerCost)
		}
		if row.CredentialID != dashboardCredentialWireID(fillAuth) || row.Account != dashboardAccountLabel(fillAuth) {
			t.Fatalf("selected filler row %d lost keyed identity: %+v", i, row)
		}
	}
	if findEndpointRow(d.EndpointActivity, "external-fill-000", fmt.Sprintf("fill-auth-000-%03d", selectedFiller)) != nil {
		t.Fatalf("unselected filler row %d unexpectedly present", selectedFiller)
	}
	configuredCount := 0
	for _, auth := range configuredAuths {
		if findEndpointRow(d.EndpointActivity, configuredProvider, auth) != nil {
			configuredCount++
		}
	}
	if configuredCount != configuredKeys {
		t.Fatalf("configured rows kept = %d, want %d", configuredCount, configuredKeys)
	}
	wire, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`"auth_index"`, "fill-auth-000-000", acctAuth, trailingAuth, unicodeSpaceAuth} {
		if strings.Contains(string(wire), raw) {
			t.Fatalf("dashboard JSON leaked raw auth/provider key %q", raw)
		}
	}
	t.Logf("BLANK_FALLBACK_PROOF selected_blank_providers=%d blank_events=%d total_events=%d endpoint_rows=%d endpoint_truncated=%d selected_filler=%d configured=%d elapsed=%s history_budget=%s count_plan_once=%v pricing_plan_once=%v blank_cost_unit=%.9f",
		len(blankKeys), blankProviders*10+12+9, totalEvents, len(d.EndpointActivity), d.EndpointActivityTruncated, selectedFiller, configuredKeys, elapsed, dashboardHistoryTimeout,
		strings.Count(countPlan, "SEARCH e USING INDEX idx_usage_events_timestamp") == 1,
		strings.Count(pricePlan, "SEARCH e USING INDEX idx_usage_events_timestamp") == 1, blankCost)
}
