//go:build cgo

package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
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
	if a.AvgLatencyMS == nil || *a.AvgLatencyMS != 4000 {
		t.Fatalf("avg latency = %v, want 4000", a.AvgLatencyMS)
	}
	// 800 output tokens over 8000 ms = 100 tok/s.
	if a.OutputTPS == nil || *a.OutputTPS != 100 {
		t.Fatalf("output tok/s = %v, want 100", a.OutputTPS)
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
	if _, err := os.Stat(filepath.Join(t.TempDir(), "noop")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
