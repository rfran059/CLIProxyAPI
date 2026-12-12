//go:build cgo

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const dashboardRoute = "/plugins/pool-usage/dashboard"

type dashboardRouteSpec struct{ Method, Path string }

type dashboardCount struct {
	Requests   int64    `json:"requests"`
	Failed     int64    `json:"failed"`
	Canceled   int64    `json:"canceled"`
	Tokens     int64    `json:"total_tokens"`
	Input      int64    `json:"input_tokens"`
	Output     int64    `json:"output_tokens"`
	Cache      int64    `json:"cache_read_tokens"`
	Success    *float64 `json:"success_rate"`
	CacheShare *float64 `json:"cache_hit_rate"`
}

func (m *dashboardCount) calculate() {
	if eligible := m.Requests - m.Canceled; eligible > 0 {
		x := 100 * float64(eligible-m.Failed) / float64(eligible)
		m.Success = &x
	}
	if m.Input > 0 {
		x := 100 * float64(m.Cache) / float64(m.Input)
		m.CacheShare = &x
	}
}

type dashboardAccount struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	dashboardCount
}

// dashboardModel aggregates usage per model for the same requested
// period. Token rates are computed server-side from summed columns so
// they stay exact regardless of row caps: output tokens/s over total
// generation latency, and average TTFT over rows that reported one.
// Cost is derived from the model_prices table (known values only);
// nil means no configured price, never an invented rate.
type dashboardModel struct {
	Model         string   `json:"model"`
	Provider      string   `json:"provider"`
	Requests      int64    `json:"requests"`
	Failed        int64    `json:"failed"`
	Canceled      int64    `json:"canceled"`
	Tokens        int64    `json:"total_tokens"`
	Input         int64    `json:"input_tokens"`
	Output        int64    `json:"output_tokens"`
	CacheRead     int64    `json:"cache_read_tokens"`
	CacheCreation int64    `json:"cache_creation_tokens"`
	Reasoning     int64    `json:"reasoning_tokens"`
	Success       *float64 `json:"success_rate"`
	CacheShare    *float64 `json:"cache_hit_rate"`
	AvgTTFTMS     *float64 `json:"avg_ttft_ms"`
	AvgLatencyMS  *float64 `json:"avg_latency_ms"`
	OutputTPS     *float64 `json:"output_tok_s"`
	GenLatencyMS  int64    `json:"gen_latency_ms"`
	GenOutput     int64    `json:"gen_output_tokens"`
	GenRows       int64    `json:"gen_rows"`
	TTFTMSUM      int64    `json:"ttft_ms_sum"`
	TTFTRows      int64    `json:"ttft_rows"`
	Cost          *float64 `json:"cost"`
	CostKnown     bool     `json:"cost_known"`
}
type dashboardEndpoint struct {
	Endpoint string `json:"endpoint"`
	Status   string `json:"status"`
}
type dashboardIssue struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
}
type dashboardData struct {
	Windows   []poolUsageWindow   `json:"windows"`
	Summary   *dashboardCount     `json:"summary"`
	Endpoints []dashboardEndpoint `json:"endpoints"`
	Accounts  []dashboardAccount  `json:"accounts"`
	Models    []dashboardModel    `json:"models"`
	Issues    []dashboardIssue    `json:"issues"`
	Period    string              `json:"period"`
	First     *time.Time          `json:"history_start"`
	Last      *time.Time          `json:"history_latest"`
}

func serveDashboard(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	// Only registered as a ManagementRoute: the core authenticates before
	// the ABI dispatch. A resource callback cannot match this route.
	if req.Method != http.MethodGet {
		return quotaErrorResponse(http.StatusMethodNotAllowed, "method_not_allowed")
	}
	if len(req.Body) > 0 {
		return quotaErrorResponse(400, "bad_request")
	}
	if hasForwardingHeaders(req.Headers) {
		return quotaErrorResponse(403, "forbidden")
	}
	period := req.Query.Get("period")
	if period == "" {
		period = "1d"
	}
	ranges := map[string]time.Duration{"5h": 5 * time.Hour, "1d": 24 * time.Hour, "1w": 7 * 24 * time.Hour, "1mo": 30 * 24 * time.Hour}
	span, ok := ranges[period]
	if !ok || len(req.Query["period"]) > 1 {
		return quotaErrorResponse(400, "invalid_period")
	}
	pluginState.Lock()
	path, configured, read := pluginState.configPath, pluginState.configured, pluginState.readConfig
	pluginState.Unlock()
	if !configured || path == "" || read == nil {
		return quotaErrorResponse(403, "forbidden")
	}
	cfg, err := read(path)
	if err != nil || !cfg.loopback {
		return quotaErrorResponse(403, "forbidden")
	}
	windows, ok := quotaSnapshot(context.Background(), path, cfg)
	if !ok {
		return quotaErrorResponse(403, "forbidden")
	}
	if windows == nil {
		windows = []poolUsageWindow{}
	}
	d := dashboardData{Windows: windows, Period: period, Endpoints: dashboardEndpoints(path), Accounts: []dashboardAccount{}, Models: []dashboardModel{}, Issues: []dashboardIssue{}}
	now := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err = dashboardReadHistory(ctx, filepath.Join(filepath.Dir(filepath.Dir(path)), "usage-records", "usage.db"), now, span, &d); err != nil {
		d.Summary = nil
		d.Accounts = []dashboardAccount{}
		d.Models = []dashboardModel{}
		d.Issues = append(d.Issues, dashboardIssue{"warn", "EasyCPA request history is unavailable. Quota data is unaffected."})
	}
	for _, w := range windows {
		if w.Reported < w.Accounts {
			d.Issues = append(d.Issues, dashboardIssue{"warn", fmt.Sprintf("%s %s quota: %d of %d accounts reporting; totals may be incomplete.", w.Vendor, w.Window, w.Reported, w.Accounts)})
		}
		if w.Capacity > 0 && w.Used >= w.Capacity {
			d.Issues = append(d.Issues, dashboardIssue{"bad", fmt.Sprintf("%s %s quota is exhausted (%g of %g used); requests on this window may fail until it resets.", w.Vendor, w.Window, w.Used, w.Capacity)})
		}
	}
	if len(windows) == 0 {
		d.Issues = append(d.Issues, dashboardIssue{"warn", "No upstream quota windows reported; quota cards and the windows table are empty."})
	}
	body, err := json.Marshal(d)
	if err != nil {
		return quotaErrorResponse(500, "internal_error")
	}
	return pluginapi.ManagementResponse{StatusCode: 200, Headers: jsonHeaders(), Body: body}
}

func dashboardEndpoints(path string) []dashboardEndpoint {
	result := []dashboardEndpoint{{"GET /v1/models", "Core catalog"}, {"POST /v1/chat/completions", "Core API"}, {"POST /v1/responses", "Core API"}, {"POST /v1/messages", "Core API"}, {"GET /v0/resource/plugins/pool-usage/quota", "Client key"}, {"GET /v0/management" + dashboardRoute, "Management key"}}
	if _, err := quotaFileSizeWithin(path, quotaMaxConfigBytes); err != nil {
		return result
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return result
	}
	var doc struct {
		APIKeys struct {
			Groups []struct {
				Name     string
				Base     string `yaml:"base-url"`
				Disabled bool
			} `yaml:"openai-compatibility"`
		} `yaml:"api-keys"`
	}
	if yaml.Unmarshal(raw, &doc) != nil {
		return result
	}
	for _, g := range doc.APIKeys.Groups {
		if g.Disabled {
			continue
		}
		u, err := url.Parse(g.Base)
		if err != nil || u.Hostname() == "" {
			continue
		}
		result = append(result, dashboardEndpoint{g.Name + " · " + u.Hostname(), "Enabled upstream"})
	}
	return result
}

func dashboardReadHistory(ctx context.Context, path string, now time.Time, span time.Duration, d *dashboardData) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("not a regular database")
	}
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	uri := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&_query_only=1&_busy_timeout=1000"}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var first, last sql.NullInt64
	if err = db.QueryRowContext(ctx, "SELECT min(timestamp_ms),max(timestamp_ms) FROM usage_events").Scan(&first, &last); err != nil {
		return err
	}
	cutoff := now.Add(-span)
	if first.Valid {
		a, b := time.UnixMilli(first.Int64), time.UnixMilli(last.Int64)
		d.First, d.Last = &a, &b
	}
	if !first.Valid || first.Int64 > cutoff.UnixMilli() {
		d.Issues = append(d.Issues, dashboardIssue{"warn", "Saved history does not cover the full selected range; older requests may be missing from the totals."})
	}
	rows, err := db.QueryContext(ctx, `SELECT coalesce(provider,''),coalesce(auth_index,''),count(*),
  sum(CASE WHEN failed<>0 AND coalesce(canceled,0)=0 THEN 1 ELSE 0 END),
  sum(CASE WHEN canceled<>0 THEN 1 ELSE 0 END),coalesce(sum(total_tokens),0),
  coalesce(sum(input_tokens),0),coalesce(sum(output_tokens),0),coalesce(sum(cache_read_tokens),0)
  FROM usage_events WHERE timestamp_ms BETWEEN ? AND ? GROUP BY 1,2 ORDER BY count(*) DESC,1,2`, cutoff.UnixMilli(), now.UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	total := dashboardCount{}
	for rows.Next() {
		var a dashboardAccount
		var id string
		m := &a.dashboardCount
		if err = rows.Scan(&a.Provider, &id, &m.Requests, &m.Failed, &m.Canceled, &m.Tokens, &m.Input, &m.Output, &m.Cache); err != nil {
			return err
		}
		a.Account = "Unattributed"
		if id != "" {
			digest := sha256.Sum256([]byte(id))
			a.Account = fmt.Sprintf("%x", digest[:4])
		}
		total.Requests += m.Requests
		total.Failed += m.Failed
		total.Canceled += m.Canceled
		total.Tokens += m.Tokens
		total.Input += m.Input
		total.Output += m.Output
		total.Cache += m.Cache
		m.calculate()
		if len(d.Accounts) < 250 {
			d.Accounts = append(d.Accounts, a)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	// The by-model table is a newer, optional view: a failure here
	// (e.g. an older usage.db without model_prices) must degrade to an
	// empty table plus a warning, never blank the account/summary data.
	if err := dashboardReadModels(ctx, db, cutoff.UnixMilli(), now.UnixMilli(), d); err != nil {
		d.Models = []dashboardModel{}
		d.Issues = append(d.Issues, dashboardIssue{"warn", "Per-model usage is unavailable for this range. Account totals are unaffected."})
	}
	total.calculate()
	d.Summary = &total
	issues, err := db.QueryContext(ctx, `SELECT failure_status,count(*) FROM usage_events WHERE timestamp_ms BETWEEN ? AND ? AND failed<>0 AND coalesce(canceled,0)=0 AND failure_status>0 GROUP BY 1 ORDER BY count(*) DESC LIMIT 8`, cutoff.UnixMilli(), now.UnixMilli())
	if err != nil {
		return err
	}
	defer issues.Close()
	for issues.Next() {
		var code, n int
		if err = issues.Scan(&code, &n); err != nil {
			return err
		}
		if code == 429 || code >= 500 || n >= 3 {
			d.Issues = append(d.Issues, dashboardIssue{"warn", fmt.Sprintf("HTTP %d: %d failed requests in this range (%s).", code, n, failureHint(code))})
		}
	}
	return issues.Err()
}

// dashboardPrice is one model_prices row: per-1M rates plus which of
// them are configured. A configured 0 (free tier) is a real price.
type dashboardPrice struct {
	prompt, completion, cacheRead, cacheCreation         float64
	promptOK, completionOK, cacheReadOK, cacheCreationOK bool
}

// dashboardPriceFor resolves a price row for a usage model id.
// Exact match first; otherwise the base id with a :free/:beta-style
// suffix stripped (catalogs key free variants by base id, while
// usage rows carry the suffixed id). Nothing else is guessed.
func dashboardPriceFor(prices map[string]dashboardPrice, model string) (dashboardPrice, bool) {
	if p, ok := prices[model]; ok {
		return p, true
	}
	if i := strings.Index(model, ":"); i > 0 {
		if p, ok := prices[model[:i]]; ok {
			return p, true
		}
	}
	return dashboardPrice{}, false
}

// dashboardReadModels aggregates usage_events by model (and provider)
// for the requested period and derives rates/cost per model. Rates
// follow the core's own usage definitions (see the usage_rollups_30m
// tps_* columns): generation rates and averages use only eligible
// rows — succeeded, not canceled, generating rows with output tokens
// and positive latency; TTFT additionally requires a reported TTFT
// below latency. Cost is charged only from model_prices rows flagged
// configured, and only when every component with nonzero usage in
// this period has a configured price; otherwise cost stays null.
func dashboardReadModels(ctx context.Context, db *sql.DB, sinceMs, untilMs int64, d *dashboardData) error {
	prices := map[string]dashboardPrice{}
	// A missing model_prices table (older EasyCPA) just means no cost
	// data; anything else is surfaced by the caller as a degraded
	// per-model table, not a failed dashboard.
	prows, err := db.QueryContext(ctx, `SELECT model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured FROM model_prices`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			prows = nil
		} else {
			return err
		}
	}
	if prows != nil {
		defer prows.Close()
		for prows.Next() {
			var model string
			var p dashboardPrice
			var promptCfg, completionCfg, cacheReadCfg, cacheCreationCfg int
			if err := prows.Scan(&model, &p.prompt, &p.completion, &p.cacheRead, &p.cacheCreation, &promptCfg, &completionCfg, &cacheReadCfg, &cacheCreationCfg); err != nil {
				return err
			}
			p.promptOK, p.completionOK, p.cacheReadOK, p.cacheCreationOK = promptCfg != 0, completionCfg != 0, cacheReadCfg != 0, cacheCreationCfg != 0
			if model != "" {
				prices[model] = p
			}
		}
		if err := prows.Err(); err != nil {
			return err
		}
		prows.Close()
	}
	rows, err := db.QueryContext(ctx, `SELECT coalesce(model,''),coalesce(provider,''),count(*),
  sum(CASE WHEN failed<>0 AND coalesce(canceled,0)=0 THEN 1 ELSE 0 END),
  sum(CASE WHEN canceled<>0 THEN 1 ELSE 0 END),coalesce(sum(total_tokens),0),
  coalesce(sum(input_tokens),0),coalesce(sum(output_tokens),0),coalesce(sum(cache_read_tokens),0),
  coalesce(sum(cache_creation_tokens),0),coalesce(sum(reasoning_tokens),0),
  coalesce(sum(CASE WHEN failed=0 AND coalesce(canceled,0)=0 AND generate<>0 AND output_tokens>0 AND latency_ms>0 THEN latency_ms END),0),
  coalesce(sum(CASE WHEN failed=0 AND coalesce(canceled,0)=0 AND generate<>0 AND output_tokens>0 AND latency_ms>0 THEN output_tokens END),0),
  sum(CASE WHEN failed=0 AND coalesce(canceled,0)=0 AND generate<>0 AND output_tokens>0 AND latency_ms>0 THEN 1 ELSE 0 END),
  coalesce(sum(CASE WHEN ttft_ms IS NOT NULL AND ttft_ms>0 AND latency_ms>ttft_ms THEN ttft_ms END),0),
  sum(CASE WHEN ttft_ms IS NOT NULL AND ttft_ms>0 AND latency_ms>ttft_ms THEN 1 ELSE 0 END)
  FROM usage_events WHERE timestamp_ms BETWEEN ? AND ? AND coalesce(model,'')<>''
  GROUP BY 1,2 ORDER BY coalesce(sum(total_tokens),0) DESC,1,2 LIMIT 250`, sinceMs, untilMs)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ttftSum float64
	for rows.Next() {
		var m dashboardModel
		var genLatency, genOutput, genRows, ttftTotal, ttftRows sql.NullInt64
		if err := rows.Scan(&m.Model, &m.Provider, &m.Requests, &m.Failed, &m.Canceled, &m.Tokens, &m.Input, &m.Output, &m.CacheRead, &m.CacheCreation, &m.Reasoning, &genLatency, &genOutput, &genRows, &ttftTotal, &ttftRows); err != nil {
			return err
		}
		// The gen_* sums and ttft_ms_sum are exposed so the dashboard can
		// re-aggregate exactly (token-weighted) when combining rows
		// client-side; per-row averaged rates cannot be averaged again.
		if genLatency.Valid {
			m.GenLatencyMS = genLatency.Int64
		}
		if genOutput.Valid {
			m.GenOutput = genOutput.Int64
		}
		if genRows.Valid {
			m.GenRows = genRows.Int64
		}
		if ttftRows.Valid {
			m.TTFTRows = ttftRows.Int64
		}
		ttftSum = 0
		if ttftTotal.Valid {
			ttftSum = float64(ttftTotal.Int64)
			m.TTFTMSUM = ttftTotal.Int64
		}
		if eligible := m.Requests - m.Canceled; eligible > 0 {
			x := 100 * float64(eligible-m.Failed) / float64(eligible)
			m.Success = &x
		}
		if m.Input > 0 {
			x := 100 * float64(m.CacheRead) / float64(m.Input)
			m.CacheShare = &x
		}
		if m.TTFTRows > 0 {
			x := ttftSum / float64(m.TTFTRows)
			m.AvgTTFTMS = &x
		}
		if genRows.Valid && genRows.Int64 > 0 && m.GenLatencyMS > 0 {
			x := float64(m.GenLatencyMS) / float64(genRows.Int64)
			m.AvgLatencyMS = &x
			if genOutput.Valid {
				out := 1000 * float64(genOutput.Int64) / float64(m.GenLatencyMS)
				m.OutputTPS = &out
			}
		}
		if p, ok := dashboardPriceFor(prices, m.Model); ok {
			// Input tokens include cache-read tokens in this schema, so
			// bill only the non-cached remainder at the prompt rate.
			// (Claude-parsed rows keep cache read out of input_tokens;
			// the clamp keeps those from pricing negative, at the cost
			// of under-billing prompt tokens on such rows.)
			uncached := float64(m.Input - m.CacheRead)
			if uncached < 0 {
				uncached = 0
			}
			// A component only needs a configured price when it was
			// actually used in this period; an unpriced used component
			// must not be silently billed at $0. A configured rate of 0
			// (free tier) still counts as priced.
			known := (uncached == 0 || p.promptOK) &&
				(m.Output == 0 || p.completionOK) &&
				(m.CacheRead == 0 || p.cacheReadOK) &&
				(m.CacheCreation == 0 || p.cacheCreationOK)
			if known {
				cost := uncached/1e6*p.prompt +
					float64(m.Output)/1e6*p.completion +
					float64(m.CacheRead)/1e6*p.cacheRead +
					float64(m.CacheCreation)/1e6*p.cacheCreation
				m.Cost = &cost
				m.CostKnown = true
			}
		}
		d.Models = append(d.Models, m)
	}
	return rows.Err()
}

func failureHint(code int) string {
	switch {
	case code == 429:
		return "upstream rate limit or quota exhausted"
	case code == 400:
		return "request rejected as invalid"
	case code == 401 || code == 403:
		return "upstream authentication rejected"
	case code == 404:
		return "upstream model or route not found"
	case code >= 500:
		return "upstream server error"
	default:
		return "upstream error"
	}
}
