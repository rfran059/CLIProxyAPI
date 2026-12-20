//go:build cgo

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// dashboard_models_test.go covers the by-model aggregation added in
// v0.2.7: rates derived from summed columns, cost from a $0.00 base
// plus model_prices rows flagged configured (never invented rates),
// and an empty (never null) models list when the period has no usage.

func testModelDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "usage.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE usage_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL,
		latency_ms INTEGER NOT NULL DEFAULT 0, ttft_ms INTEGER,
		failed INTEGER NOT NULL DEFAULT 0, canceled INTEGER NOT NULL DEFAULT 0,
		generate INTEGER NOT NULL DEFAULT 1,
		provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', auth_index TEXT NOT NULL DEFAULT '',
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		reasoning_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE model_prices (
		model TEXT PRIMARY KEY NOT NULL, prompt_per_1m REAL NOT NULL DEFAULT 0,
		completion_per_1m REAL NOT NULL DEFAULT 0, cache_per_1m REAL NOT NULL DEFAULT 0,
		cache_read_per_1m REAL NOT NULL DEFAULT 0, cache_creation_per_1m REAL NOT NULL DEFAULT 0,
		prompt_configured INTEGER NOT NULL DEFAULT 0, completion_configured INTEGER NOT NULL DEFAULT 0,
		cache_read_configured INTEGER NOT NULL DEFAULT 0, cache_creation_configured INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func insertEvent(t *testing.T, db *sql.DB, ts int64, model, provider string, latency, ttft *int64, input, output, cacheRead, cacheCreation, reasoning int64, failed, canceled int) {
	t.Helper()
	var ttftArg any
	if ttft != nil {
		ttftArg = *ttft
	}
	if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, latency_ms, ttft_ms, failed, canceled, provider, model, input_tokens, output_tokens, reasoning_tokens, cache_read_tokens, cache_creation_tokens, total_tokens) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ts, latency, ttftArg, failed, canceled, provider, model, input, output, reasoning, cacheRead, cacheCreation, input+output); err != nil {
		t.Fatal(err)
	}
}

func insertEventWithAccount(t *testing.T, db *sql.DB, ts int64, model, provider, authIndex string, input, output, cacheRead, cacheCreation int64) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, canceled, provider, model, auth_index, input_tokens, output_tokens, reasoning_tokens, cache_read_tokens, cache_creation_tokens, total_tokens) VALUES (?,0,0,0,?,?,?,?,?,0,?,?,?)`,
		ts, provider, model, authIndex, input, output, cacheRead, cacheCreation, input+output); err != nil {
		t.Fatal(err)
	}
}

func TestDashboardReadAccountCosts(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	// acct-1 (example-provider): model-a priced ($2 prompt / $4 completion per 1M)
	// plus a free model ($0 configured). Cost sums both slices.
	insertEventWithAccount(t, db, now-1000, "model-a", "example-provider", "acct-1", 2000, 500, 1000, 0)
	insertEventWithAccount(t, db, now-1000, "vendor/free-model:free", "example-provider", "acct-1", 2000, 100, 1500, 0)
	// acct-2 (example-provider): one priced slice, one unpriced model. $0.00 base:
	// the unpriced slice adds $0, so only the model-a slice prices.
	// model-a: uncached 1000/1e6*2 + output 100/1e6*4 = 0.0024.
	insertEventWithAccount(t, db, now-1000, "model-a", "example-provider", "acct-2", 1000, 100, 0, 0)
	insertEventWithAccount(t, db, now-1000, "model-b", "example-provider", "acct-2", 500, 100, 0, 0)
	// acct-3 (openai-compatible): priced via suffix fallback only.
	insertEventWithAccount(t, db, now-1000, "vendor/free-model:free", "openai-compatible-x", "acct-3", 1000, 50, 500, 0)
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-a', 2, 4, 0, 0, 1, 1, 1, 1), ('vendor/free-model', 0, 0, 0, 0, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	acctName := func(id string) string { return dashboardAccountLabel(id) }
	d := &dashboardData{Accounts: []dashboardAccount{
		{Provider: "example-provider", Account: acctName("acct-1")},
		{Provider: "example-provider", Account: acctName("acct-2")},
		{Provider: "openai-compatible-x", Account: acctName("acct-3")},
		{Provider: "example-provider", Account: "Unattributed"},
	}}
	if err := dashboardReadAccountCosts(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	// acct-1: model-a slice: uncached 1000/1e6*2 + 500/1e6*4 + 1000/1e6*0 = 0.004; free slice $0.
	if d.Accounts[0].Cost == nil || !d.Accounts[0].CostKnown || !d.Accounts[0].CostDefined || math.Abs(*d.Accounts[0].Cost-0.004) > 1e-9 {
		t.Fatalf("acct-1 cost = %v known=%v defined=%v, want 0.004 true true", d.Accounts[0].Cost, d.Accounts[0].CostKnown, d.Accounts[0].CostDefined)
	}
	// acct-2: unpriced model-b slice adds $0 -> known 0.0024, but the
	// account is underdefined (model-b has no row and no :free suffix).
	if d.Accounts[1].Cost == nil || !d.Accounts[1].CostKnown || d.Accounts[1].CostDefined || math.Abs(*d.Accounts[1].Cost-0.0024) > 1e-9 {
		t.Fatalf("acct-2 cost = %v known=%v defined=%v, want 0.0024 true false", d.Accounts[1].Cost, d.Accounts[1].CostKnown, d.Accounts[1].CostDefined)
	}
	// acct-3: suffix fallback to configured $0 -> known zero, defined.
	if d.Accounts[2].Cost == nil || *d.Accounts[2].Cost != 0 || !d.Accounts[2].CostKnown || !d.Accounts[2].CostDefined {
		t.Fatalf("acct-3 cost = %v known=%v defined=%v, want 0 true true", d.Accounts[2].Cost, d.Accounts[2].CostKnown, d.Accounts[2].CostDefined)
	}
	// No usage rows for this digest -> untouched unknown.
	if d.Accounts[3].Cost != nil || d.Accounts[3].CostKnown {
		t.Fatalf("unseen account cost must stay unknown, got %v %v", d.Accounts[3].Cost, d.Accounts[3].CostKnown)
	}
}

func TestDashboardReadAccountCostsMissingPricesTable(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat, ttft := int64(1000), int64(200)
	// Two accounts, one per shape: suffixed (:free) vs unsuffixed,
	// both via insertEventWithAccount (auth_index) so the account
	// reader AND (below) the model reader see the same usage with
	// NO model_prices table at all.
	insertEventWithAccount(t, db, now-1000, "vendor/free-thing:free", "openai-compatible-x", "acct-free", 1000, 100, 0, 0)
	insertEventWithAccount(t, db, now-1000, "model-a", "example-provider", "acct-1", 1000, 100, 0, 0)
	// Model-reader rows (auth_index empty) for the same two ids, so
	// dashboardReadModels can be exercised against the missing table.
	insertEvent(t, db, now-1000, "vendor/free-thing:free", "openai-compatible-x", &lat, &ttft, 1000, 100, 0, 0, 0, 0, 0)
	insertEvent(t, db, now-1000, "model-a", "example-provider", &lat, &ttft, 1000, 100, 0, 0, 0, 0, 0)
	if _, err := db.Exec(`DROP TABLE model_prices`); err != nil {
		t.Fatal(err)
	}
	acctName := func(id string) string { return dashboardAccountLabel(id) }
	d := &dashboardData{Accounts: []dashboardAccount{
		{Provider: "openai-compatible-x", Account: acctName("acct-free")},
		{Provider: "example-provider", Account: acctName("acct-1")},
	}}
	if err := dashboardReadAccountCosts(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	// No table: everything prices at known $0. Only the :free-suffixed
	// account is defined; the unsuffixed one stays underdefined.
	if d.Accounts[0].Cost == nil || *d.Accounts[0].Cost != 0 || !d.Accounts[0].CostKnown || !d.Accounts[0].CostDefined {
		t.Fatalf("missing table :free account = cost %v known=%v defined=%v, want 0 true true", d.Accounts[0].Cost, d.Accounts[0].CostKnown, d.Accounts[0].CostDefined)
	}
	if d.Accounts[1].Cost == nil || *d.Accounts[1].Cost != 0 || !d.Accounts[1].CostKnown || d.Accounts[1].CostDefined {
		t.Fatalf("missing table unsuffixed account = cost %v known=%v defined=%v, want 0 true false", d.Accounts[1].Cost, d.Accounts[1].CostKnown, d.Accounts[1].CostDefined)
	}
	// Same distinction through the model reader (both readers handle
	// the missing table; neither errors).
	md := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, md); err != nil {
		t.Fatal(err)
	}
	if len(md.Models) != 2 {
		t.Fatalf("missing-table models = %d, want 2: %+v", len(md.Models), md.Models)
	}
	byModel := map[string]dashboardModel{}
	for _, m := range md.Models {
		byModel[m.Model] = m
	}
	if fm := byModel["vendor/free-thing:free"]; fm.Cost == nil || *fm.Cost != 0 || !fm.CostKnown || !fm.CostDefined {
		t.Fatalf("missing table :free model = cost %v known=%v defined=%v, want 0 true true", fm.Cost, fm.CostKnown, fm.CostDefined)
	}
	if um := byModel["model-a"]; um.Cost == nil || *um.Cost != 0 || !um.CostKnown || um.CostDefined {
		t.Fatalf("missing table unsuffixed model = cost %v known=%v defined=%v, want 0 true false", um.Cost, um.CostKnown, um.CostDefined)
	}
}

func TestDashboardReadModelsRatesAndCost(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat1, ttft1 := int64(2000), int64(500)
	lat2, ttft2 := int64(6000), int64(1500)
	// model-a: 2 requests, 1 failed. input 3000 (1000 cached), output 800.
	// Rates use only eligible generation rows (succeeded, not canceled,
	// generating, with output and positive latency), matching the
	// core's usage_rollups_30m tps_* definitions: the failed row below
	// carries 10 s of latency that must not dilute tok/s or averages.
	insertEvent(t, db, now-1000, "model-a", "example-provider", &lat1, &ttft1, 2000, 500, 800, 0, 100, 0, 0)
	insertEvent(t, db, now-500, "model-a", "example-provider", &lat2, &ttft2, 1000, 300, 200, 50, 0, 1, 0)
	// model-b: no price row at all -> $0.00 base, known zero (never dash).
	insertEvent(t, db, now-1000, "model-b", "openai-compatible-ccf1", &lat1, &ttft1, 500, 100, 0, 0, 0, 0, 0)
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-a', 2, 4, 0, 0.5, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}

	d := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	if len(d.Models) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(d.Models), d.Models)
	}
	a := d.Models[0] // ordered by total tokens desc
	if a.Model != "model-a" {
		t.Fatalf("first model = %q, want model-a (largest total tokens)", a.Model)
	}
	if a.Requests != 2 || a.Failed != 1 || a.Tokens != 3800 || a.Input != 3000 || a.Output != 800 || a.CacheRead != 1000 || a.CacheCreation != 50 {
		t.Fatalf("model-a sums wrong: %+v", a)
	}
	if a.Success == nil || *a.Success != 50 {
		t.Fatalf("success = %v, want 50", a.Success)
	}
	if a.CacheShare == nil || *a.CacheShare != 100*1000.0/3000 {
		t.Fatalf("cache share = %v, want 33.33", a.CacheShare)
	}
	if a.AvgTTFTMS == nil || *a.AvgTTFTMS != 1000 {
		t.Fatalf("avg ttft = %v, want 1000", a.AvgTTFTMS)
	}
	// Rates cover only the eligible (successful) row: 500 output tokens
	// over 2000 ms = 250 tok/s. The gen_* sums are the exact inputs the
	// dashboard needs to re-aggregate when combining providers.
	if a.OutputTPS == nil || *a.OutputTPS != 250 {
		t.Fatalf("output tok/s = %v, want 250", a.OutputTPS)
	}
	if a.GenOutput != 500 || a.GenLatencyMS != 2000 {
		t.Fatalf("gen sums = out %d latency %d, want 500/2000", a.GenOutput, a.GenLatencyMS)
	}
	if a.TTFTMSUM != 2000 || a.TTFTRows != 2 {
		t.Fatalf("ttft sum/rows = %d/%d, want 2000/2 (both rows reported, incl. the failed one)", a.TTFTMSUM, a.TTFTRows)
	}
	if a.GenLatencyMS != 2000 {
		t.Fatalf("gen latency = %d, want 2000 (eligible rows only)", a.GenLatencyMS)
	}
	// Cost: uncached input (3000-1000=2000) @ $2/1M = 0.004
	//     + output 800 @ $4/1M = 0.0032
	//     + cache read 1000 @ $0 = 0
	//     + cache creation 50 @ $0.5/1M = 0.000025
	wantCost := 2000.0/1e6*2 + 800.0/1e6*4 + 50.0/1e6*0.5
	if a.Cost == nil || *a.Cost != wantCost || !a.CostKnown || !a.CostDefined {
		t.Fatalf("cost = %v known=%v defined=%v, want %v true true", a.Cost, a.CostKnown, a.CostDefined, wantCost)
	}
	b := d.Models[1]
	// model-b: no row, no :free suffix -> known $0 but underdefined.
	if b.Model != "model-b" || b.Cost == nil || *b.Cost != 0 || !b.CostKnown || b.CostDefined {
		t.Fatalf("model-b cost must be known underdefined $0, got cost=%v known=%v defined=%v (%+v)", b.Cost, b.CostKnown, b.CostDefined, b)
	}
	if b.GenOutput != 100 || b.GenLatencyMS != 2000 {
		t.Fatalf("model-b gen sums = out %d latency %d, want 100/2000", b.GenOutput, b.GenLatencyMS)
	}
}

func TestDashboardReadModelsCostGating(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat, ttft := int64(1000), int64(200)
	// model-c: price row exists with positive rates but NO component
	// flagged configured -> every component prices at $0 base.
	// model-d: prompt/completion configured ($2/$4), cache-read used
	// but unconfigured -> only the configured part prices:
	// uncached 500/1e6*2 + output 100/1e6*4 = 0.0014, cache-read $0.
	insertEvent(t, db, now-1000, "model-c", "example-provider", &lat, &ttft, 1000, 100, 500, 0, 0, 0, 0)
	insertEvent(t, db, now-1000, "model-d", "example-provider", &lat, &ttft, 1000, 100, 500, 0, 0, 0, 0)
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-c', 2, 4, 1, 1, 0, 0, 0, 0), ('model-d', 2, 4, 0, 0, 1, 1, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	d := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	if len(d.Models) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(d.Models), d.Models)
	}
	for _, m := range d.Models {
		want := 0.0
		if m.Model == "model-d" {
			want = 500.0/1e6*2 + 100.0/1e6*4
		} else if m.Model != "model-c" {
			t.Fatalf("unexpected model %q", m.Model)
		}
		// Both rows are partial (model-c: no flags; model-d: cache-read
		// unconfigured) and neither id is :free -> underdefined.
		if m.Cost == nil || *m.Cost != want || !m.CostKnown || m.CostDefined {
			t.Fatalf("%s cost = %v known=%v defined=%v, want %v true false ($0.00 base, underdefined)", m.Model, m.Cost, m.CostKnown, m.CostDefined, want)
		}
	}
}

func TestDashboardReadModelsCostSuffixAndFreeTier(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat, ttft := int64(1000), int64(200)
	// Catalogs key free variants by base id; usage carries :free.
	// A configured $0 rate is a real price, not "unknown".
	insertEvent(t, db, now-1000, "vendor/free-model:free", "openai-compatible-ccf1", &lat, &ttft, 2000, 100, 1500, 0, 0, 0, 0)
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('vendor/free-model', 0, 0, 0, 0, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	d := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	if len(d.Models) != 1 {
		t.Fatalf("models = %d, want 1: %+v", len(d.Models), d.Models)
	}
	m := d.Models[0]
	if m.Cost == nil || *m.Cost != 0 || !m.CostKnown || !m.CostDefined {
		t.Fatalf("suffix+free cost = %v known=%v defined=%v, want 0 true true", m.Cost, m.CostKnown, m.CostDefined)
	}
}

func TestDashboardCostDefinedFreeSuffixWithoutRow(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat, ttft := int64(1000), int64(200)
	// Option A free signal: :free-suffixed ids with NO price row at
	// all are defined-free at $0.00 (no * marker). A non-suffixed
	// unpriced model stays underdefined. No seed rows are inserted.
	insertEvent(t, db, now-1000, "stealth/crux-alpha:free", "openai-compatible-ccf1", &lat, &ttft, 2000, 100, 1500, 0, 0, 0, 0)
	insertEvent(t, db, now-1000, "vendor/paid-looking", "openai-compatible-ccf1", &lat, &ttft, 2000, 100, 1500, 0, 0, 0, 0)
	d := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	if len(d.Models) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(d.Models), d.Models)
	}
	byModel := map[string]dashboardModel{}
	for _, m := range d.Models {
		byModel[m.Model] = m
	}
	free := byModel["stealth/crux-alpha:free"]
	if free.Cost == nil || *free.Cost != 0 || !free.CostKnown || !free.CostDefined {
		t.Fatalf(":free no-row cost = %v known=%v defined=%v, want 0 true true", free.Cost, free.CostKnown, free.CostDefined)
	}
	paid := byModel["vendor/paid-looking"]
	if paid.Cost == nil || *paid.Cost != 0 || !paid.CostKnown || paid.CostDefined {
		t.Fatalf("unpriced non-free cost = %v known=%v defined=%v, want 0 true false", paid.Cost, paid.CostKnown, paid.CostDefined)
	}
}

func TestDashboardCostDefinedPartialFreeRowIsUnderdefined(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat, ttft := int64(1000), int64(200)
	// Judge regression (v0.2.33 fix): a FOUND row is authoritative
	// even for :free ids. Partial row (prompt/output/cache-read
	// configured, cache-creation NOT) with creation+cache usage =>
	// configured subtotal prices, but model AND account stay
	// underdefined (no exact-looking total, no * suppression).
	insertEvent(t, db, now-1000, "vendor/partial:free", "openai-compatible-x", &lat, &ttft, 2000, 100, 1000, 500, 0, 0, 0)
	insertEventWithAccount(t, db, now-1000, "vendor/partial:free", "openai-compatible-x", "acct-partial", 2000, 100, 1000, 500)
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('vendor/partial:free', 2, 4, 1, 10, 1, 1, 1, 0)`); err != nil {
		t.Fatal(err)
	}
	// Configured subtotal only: uncached (2000-1000)=1000/1e6*2 +
	// output 100/1e6*4 + cacheRead 1000/1e6*1 = 0.0034 per event row.
	// TWO rows (model-reader + account-reader inserts) aggregate into
	// the SAME (model, provider) group for dashboardReadModels, so
	// the model total doubles: 0.0068. The account slice sees only
	// its own row: 0.0034. Creation 500/row @ $10 NOT counted
	// (unconfigured).
	const wantModel = 2 * (1000.0/1e6*2 + 100.0/1e6*4 + 1000.0/1e6*1)
	const wantAccount = 1000.0/1e6*2 + 100.0/1e6*4 + 1000.0/1e6*1
	md := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, md); err != nil {
		t.Fatal(err)
	}
	if len(md.Models) != 1 {
		t.Fatalf("models = %d, want 1: %+v", len(md.Models), md.Models)
	}
	m := md.Models[0]
	if m.Cost == nil || math.Abs(*m.Cost-wantModel) > 1e-9 || !m.CostKnown || m.CostDefined {
		t.Fatalf("partial :free model = cost %v (%.10g) known=%v defined=%v, want %v true false", m.Cost, func() float64 {
			if m.Cost == nil {
				return -1
			}
			return *m.Cost
		}(), m.CostKnown, m.CostDefined, wantModel)
	}
	d := &dashboardData{Accounts: []dashboardAccount{{Provider: "openai-compatible-x", Account: dashboardAccountLabel("acct-partial")}}}
	if err := dashboardReadAccountCosts(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	if d.Accounts[0].Cost == nil || math.Abs(*d.Accounts[0].Cost-wantAccount) > 1e-9 || !d.Accounts[0].CostKnown || d.Accounts[0].CostDefined {
		t.Fatalf("partial :free account = cost %v known=%v defined=%v, want %v true false", d.Accounts[0].Cost, d.Accounts[0].CostKnown, d.Accounts[0].CostDefined, wantAccount)
	}
}

func TestDashboardReadModelsEmptyPeriod(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	d := &dashboardData{Models: []dashboardModel{}}
	if err := dashboardReadModels(context.Background(), db, now-60_000, now, d); err != nil {
		t.Fatal(err)
	}
	if len(d.Models) != 0 {
		t.Fatalf("models = %+v, want empty", d.Models)
	}
	// The JSON contract is "models":[] — never null — even with no rows.
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"models":[]`) {
		t.Fatalf("models must marshal as [], got %s", raw)
	}
}
