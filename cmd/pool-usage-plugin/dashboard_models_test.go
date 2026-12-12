//go:build cgo

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// dashboard_models_test.go covers the by-model aggregation added in
// v0.2.7: rates derived from summed columns, cost only from
// model_prices rows flagged configured (never invented), and an empty
// (never null) models list when the period has no usage.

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
		provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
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
	insertEvent(t, db, now-1000, "model-a", "codex", &lat1, &ttft1, 2000, 500, 800, 0, 100, 0, 0)
	insertEvent(t, db, now-500, "model-a", "codex", &lat2, &ttft2, 1000, 300, 200, 50, 0, 1, 0)
	// model-b: no configured price -> cost must stay null.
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
	if a.GenOutput != 500 || a.GenRows != 1 || a.GenLatencyMS != 2000 {
		t.Fatalf("gen sums = out %d rows %d latency %d, want 500/1/2000", a.GenOutput, a.GenRows, a.GenLatencyMS)
	}
	if a.TTFTMSUM != 2000 || a.TTFTRows != 2 {
		t.Fatalf("ttft sum/rows = %d/%d, want 2000/2 (both rows reported, incl. the failed one)", a.TTFTMSUM, a.TTFTRows)
	}
	if a.AvgLatencyMS == nil || *a.AvgLatencyMS != 2000 {
		t.Fatalf("avg latency = %v, want 2000 (eligible rows only)", a.AvgLatencyMS)
	}
	if a.GenLatencyMS != 2000 {
		t.Fatalf("gen latency = %d, want 2000 (eligible rows only)", a.GenLatencyMS)
	}
	// Cost: uncached input (3000-1000=2000) @ $2/1M = 0.004
	//     + output 800 @ $4/1M = 0.0032
	//     + cache read 1000 @ $0 = 0
	//     + cache creation 50 @ $0.5/1M = 0.000025
	wantCost := 2000.0/1e6*2 + 800.0/1e6*4 + 50.0/1e6*0.5
	if a.Cost == nil || *a.Cost != wantCost || !a.CostKnown {
		t.Fatalf("cost = %v known=%v, want %v true", a.Cost, a.CostKnown, wantCost)
	}
	b := d.Models[1]
	if b.Model != "model-b" || b.Cost != nil || b.CostKnown {
		t.Fatalf("model-b cost must be null/unknown, got %+v", b)
	}
	if b.GenOutput != 100 || b.GenRows != 1 || b.GenLatencyMS != 2000 {
		t.Fatalf("model-b gen sums = out %d rows %d latency %d, want 100/1/2000", b.GenOutput, b.GenRows, b.GenLatencyMS)
	}
}

func TestDashboardReadModelsCostGating(t *testing.T) {
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	lat, ttft := int64(1000), int64(200)
	// model-c: price row exists but nothing flagged configured, even
	// though rates are positive — cost must stay null, never billed.
	insertEvent(t, db, now-1000, "model-c", "codex", &lat, &ttft, 1000, 100, 500, 0, 0, 0, 0)
	// model-d: prompt/completion configured, cache-read used but not
	// configured — partial pricing must also stay null.
	insertEvent(t, db, now-1000, "model-d", "codex", &lat, &ttft, 1000, 100, 500, 0, 0, 0, 0)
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
		if m.Cost != nil || m.CostKnown {
			t.Fatalf("%s cost must be null/unknown, got cost=%v known=%v", m.Model, m.Cost, m.CostKnown)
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
	if m.Cost == nil || *m.Cost != 0 || !m.CostKnown {
		t.Fatalf("suffix+free cost = %v known=%v, want 0 true", m.Cost, m.CostKnown)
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
