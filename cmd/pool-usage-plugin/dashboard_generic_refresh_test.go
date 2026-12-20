//go:build cgo

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func closeFloat(a, b float64) bool {
	return math.Abs(a-b) <= 1e-9
}

func dashboardRealConfigState(t *testing.T, cfgPath string, collect func(context.Context, quotaConfig) []poolUsageWindow) {
	t.Helper()
	pluginState.Lock()
	pluginState.configPath = cfgPath
	pluginState.configured = true
	pluginState.cache = nil
	pluginState.cacheAt = time.Time{}
	pluginState.now = time.Now
	pluginState.readConfig = readQuotaConfig
	if collect == nil {
		collect = collectPluginQuota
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

func dashboardTestConfigPath(t *testing.T, root, body string) string {
	t.Helper()
	cfgDir := filepath.Join(root, "cpa-core")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfgDir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func dashboardTestOpenDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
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
		_ = db.Close()
		t.Fatal(err)
	}
	return db
}

func insertUsageEvent(t *testing.T, db *sql.DB, provider, authIndex string, input, output int64) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, canceled, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,0,0,?,?,?,?,?,?)`,
		time.Now().Add(-60*time.Second).UnixMilli(), provider, "model-priced", authIndex, input, output, input+output); err != nil {
		t.Fatal(err)
	}
}

func genericWorkConfigYAML(authDir, entries string) string {
	return `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "` + filepath.ToSlash(authDir) + `"
openai-compatibility:
  - name: "Work"
    base-url: "https://work.example/v1"
    api-key-entries:
` + entries
}

// TestDashboardRefreshEndpointEligibilityTracksCurrentKeys covers the
// active-endpoint slice: enabled generic group rows follow the current usable
// key set, while removed-key historical usage stays in analytics/aggregates.
// Generic OpenAI-compatible endpoints are usage-only in Release A.
func TestDashboardRefreshEndpointEligibilityTracksCurrentKeys(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, genericWorkConfigYAML(authDir,
		"      - api-key: \"work-key-1\"\n      - api-key: \"work-key-2\"\n"))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)

	cfg0, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg0.openaiGroups) != 1 || len(cfg0.openaiGroups[0].keyIndices) != 2 || len(cfg0.goat) != 0 {
		t.Fatalf("generic config metadata = %+v (goat=%d), want 1 group / 2 key indices / 0 probed goat creds", cfg0.openaiGroups, len(cfg0.goat))
	}
	cred1Index := cfg0.openaiGroups[0].keyIndices[0]
	cred2Index := cfg0.openaiGroups[0].keyIndices[1]
	provider := cfg0.openaiGroups[0].Provider
	if provider != "openai-compatible-work" {
		t.Fatalf("generic provider = %q, want CPA-compatible openai-compatible-work", provider)
	}
	if cred1Index == "" || cred2Index == "" || cred1Index == cred2Index {
		t.Fatalf("two-key config indices = %q / %q", cred1Index, cred2Index)
	}
	if !poolUsageIDPattern.MatchString(cred1Index) || !poolUsageIDPattern.MatchString(cred2Index) {
		t.Fatalf("two-key config indices = %q / %q, want real CPA auth-index shape %s", cred1Index, cred2Index, poolUsageIDPattern.String())
	}
	insertUsageEvent(t, db, provider, cred1Index, 100, 10)
	insertUsageEvent(t, db, provider, cred2Index, 200, 20)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow { return nil })

	// Warm the dashboard with both keys configured.
	warm := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	if warm.Summary == nil || warm.Summary.Requests != 2 || warm.Summary.Tokens != 330 {
		t.Fatalf("warm summary = %+v, want 2 req / 330 tok", warm.Summary)
	}
	if row1 := findEndpointRow(warm.EndpointActivity, provider, cred1Index); row1 == nil || row1.HasQuota || row1.Status != "Enabled · usage only" || row1.Requests != 1 {
		t.Fatalf("warm current key1 row = %+v", row1)
	}
	if row2 := findEndpointRow(warm.EndpointActivity, provider, cred2Index); row2 == nil || row2.HasQuota || row2.Status != "Enabled · usage only" || row2.Requests != 1 {
		t.Fatalf("warm current key2 row = %+v", row2)
	}
	if len(warm.Windows) != 0 {
		t.Fatalf("generic endpoint must not report quota windows in Release A: %+v", warm.Windows)
	}

	// Remove one key: only the remaining current auth stays active; the removed
	// auth's historical usage stays in summary/accounts/models only.
	if err := os.WriteFile(cfgPath, []byte(genericWorkConfigYAML(authDir, "      - api-key: \"work-key-1\"\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	if d.Summary == nil || d.Summary.Requests != 2 || d.Summary.Tokens != 330 {
		t.Fatalf("summary after key removal = %+v, want both historical events preserved (2 req / 330 tok)", d.Summary)
	}
	if len(d.Accounts) != 2 {
		t.Fatalf("accounts after key removal = %+v, want historical analytics for both auths", d.Accounts)
	}
	if len(d.Models) != 1 || d.Models[0].Requests != 2 || d.Models[0].Tokens != 330 {
		t.Fatalf("models after key removal = %+v, want both historical events", d.Models)
	}
	active := findEndpointRow(d.EndpointActivity, provider, cred1Index)
	if active == nil {
		t.Fatalf("current auth missing from endpoint_activity: %+v", d.EndpointActivity)
	}
	if active.Requests != 1 || active.TotalTokens != 110 || active.HasQuota || active.QuotaVendor != "" || active.Status != "Enabled · usage only" {
		t.Fatalf("current auth row = %+v, want its usage and usage-only status", active)
	}
	if findEndpointRow(d.EndpointActivity, provider, cred2Index) != nil {
		t.Fatalf("removed auth row resurrected in endpoint_activity: %+v", d.EndpointActivity)
	}
	if len(d.Windows) != 0 {
		t.Fatalf("generic endpoint reported quota windows after key removal: %+v", d.Windows)
	}

	// Rotate the remaining key: the new synthesized CPA auth index becomes
	// the only active endpoint row (zero-usage configured row). Historical
	// usage for both old indices remains in summary/accounts/models but neither
	// old auth row is resurrected or relabeled as the new key.
	if err := os.WriteFile(cfgPath, []byte(genericWorkConfigYAML(authDir, "      - api-key: \"work-key-3\"\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	rotatedCfg, errRot := readQuotaConfig(cfgPath)
	if errRot != nil {
		t.Fatal(errRot)
	}
	if len(rotatedCfg.openaiGroups) != 1 || len(rotatedCfg.openaiGroups[0].keyIndices) != 1 {
		t.Fatalf("rotated config metadata = %+v, want 1 group / 1 key index", rotatedCfg.openaiGroups)
	}
	rotatedIndex := rotatedCfg.openaiGroups[0].keyIndices[0]
	if rotatedCfg.openaiGroups[0].Provider != provider || rotatedIndex == "" || !poolUsageIDPattern.MatchString(rotatedIndex) ||
		rotatedIndex == cred1Index || rotatedIndex == cred2Index {
		t.Fatalf("rotated config provider/index = %q / %q, want new CPA-shaped index distinct from %q/%q", rotatedCfg.openaiGroups[0].Provider, rotatedIndex, cred1Index, cred2Index)
	}
	dRot := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d", "1")))
	if dRot.Summary == nil || dRot.Summary.Requests != 2 || dRot.Summary.Tokens != 330 {
		t.Fatalf("summary after key rotation = %+v, want historical 2 req / 330 tok preserved", dRot.Summary)
	}
	if len(dRot.Accounts) != 2 || len(dRot.Models) != 1 || dRot.Models[0].Requests != 2 || dRot.Models[0].Tokens != 330 {
		t.Fatalf("analytics after key rotation: accounts=%d models=%+v, want old historical records preserved", len(dRot.Accounts), dRot.Models)
	}
	if rotRow := findEndpointRow(dRot.EndpointActivity, provider, rotatedIndex); rotRow == nil || rotRow.Requests != 0 || rotRow.TotalTokens != 0 ||
		rotRow.HasQuota || rotRow.QuotaVendor != "" || rotRow.Status != "Enabled · usage only" {
		t.Fatalf("rotated current key row = %+v, want zero-usage usage-only configured row", rotRow)
	}
	if findEndpointRow(dRot.EndpointActivity, provider, cred1Index) != nil || findEndpointRow(dRot.EndpointActivity, provider, cred2Index) != nil {
		t.Fatalf("rotated old auth rows resurrected in endpoint_activity: %+v", dRot.EndpointActivity)
	}
	if len(dRot.EndpointActivity) != 1 || len(dRot.Windows) != 0 {
		t.Fatalf("rotated active endpoints/windows = %d/%d, want 1 usage-only row and no generic windows", len(dRot.EndpointActivity), len(dRot.Windows))
	}

	// Remove the last key: the group has no active endpoint while the
	// original usage records remain in analytics/aggregates.
	emptyCfg := `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "` + filepath.ToSlash(authDir) + `"
openai-compatibility:
  - name: "Work"
    base-url: "https://work.example/v1"
    api-key-entries: []
`
	if err := os.WriteFile(cfgPath, []byte(emptyCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	d2 := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d", "1")))
	if d2.Summary == nil || d2.Summary.Requests != 2 || d2.Summary.Tokens != 330 {
		t.Fatalf("summary after removing last key = %+v, want original records preserved", d2.Summary)
	}
	if len(d2.Accounts) != 2 || len(d2.Models) != 1 {
		t.Fatalf("analytics after removing last key: accounts=%d models=%d, want 2/1", len(d2.Accounts), len(d2.Models))
	}
	if findEndpointRow(d2.EndpointActivity, provider, cred1Index) != nil ||
		findEndpointRow(d2.EndpointActivity, provider, cred2Index) != nil ||
		findEndpointRow(d2.EndpointActivity, provider, rotatedIndex) != nil {
		t.Fatalf("keyless group still has active endpoint rows: %+v", d2.EndpointActivity)
	}
	if len(d2.Windows) != 0 {
		t.Fatalf("keyless group still reports quota windows: %+v", d2.Windows)
	}
}

// TestDashboardEndpointSameNameGroupsDifferentHosts covers same-name
// groups on different hosts retaining separate stable endpoint identities,
// hosts and activity rows; generic endpoints are usage-only in Release A.
func TestDashboardEndpointSameNameGroupsDifferentHosts(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "Same"
    base-url: "https://a.example/v1"
    api-key-entries:
      - api-key: "same-key-a"
  - name: "Same"
    base-url: "https://b.example/v1"
    api-key-entries:
      - api-key: "same-key-b"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.goat) != 0 {
		t.Fatalf("same-name groups = %+v (goat=%d), want 2 usage-only groups", cfg.openaiGroups, len(cfg.goat))
	}
	if cfg.openaiGroups[0].identity == cfg.openaiGroups[1].identity {
		t.Fatal("same-name groups on different hosts have the same endpoint identity")
	}
	if len(cfg.openaiGroups[0].keyIndices) != 1 || len(cfg.openaiGroups[1].keyIndices) != 1 {
		t.Fatalf("same-name key indices = %+v", cfg.openaiGroups)
	}
	credA := cfg.openaiGroups[0].keyIndices[0]
	credB := cfg.openaiGroups[1].keyIndices[0]
	if credA == "" || credB == "" || credA == credB {
		t.Fatalf("same-name key indices = %q / %q", credA, credB)
	}
	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "openai-compatible-same", authIndex: credA, model: "m-priced", input: 100, output: 10},
		{provider: "openai-compatible-same", authIndex: credB, model: "m-priced", input: 200, output: 20},
	})
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	rowA := findEndpointRow(d.EndpointActivity, "openai-compatible-same", credA)
	rowB := findEndpointRow(d.EndpointActivity, "openai-compatible-same", credB)
	if rowA == nil || rowB == nil {
		t.Fatalf("same-name rows missing: %+v", d.EndpointActivity)
	}
	if rowA.Host != "a.example" || rowA.HasQuota || rowA.Status != "Enabled · usage only" || rowA.TotalTokens != 110 || rowA.EndpointID == "" {
		t.Errorf("host-a row = %+v, want a.example / usage-only / 110 tokens / endpoint_id", rowA)
	}
	if rowB.Host != "b.example" || rowB.HasQuota || rowB.Status != "Enabled · usage only" || rowB.TotalTokens != 220 || rowB.EndpointID == "" {
		t.Errorf("host-b row = %+v, want b.example / usage-only / 220 tokens / endpoint_id", rowB)
	}
	if rowA.EndpointID == rowB.EndpointID {
		t.Errorf("same-name different-host endpoint IDs collided: %q", rowA.EndpointID)
	}
}

// TestDashboardEndpointSameHostDistinctPortAndPathIdentities covers B3:
// same display name/provider/hostname with different ports or base paths get
// distinct opaque credential-free endpoint_id values; activity rows/quota
// windows stay separate and unmerged.
func TestDashboardEndpointSameHostDistinctPortAndPathIdentities(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "Same"
    base-url: "https://same.example:8000/v1"
    api-key-entries:
      - api-key: "same-port-a"
  - name: "Same"
    base-url: "https://same.example:9000/v1"
    api-key-entries:
      - api-key: "same-port-b"
  - name: "Same"
    base-url: "https://same.example/path-a"
    api-key-entries:
      - api-key: "same-path-a"
  - name: "Same"
    base-url: "https://same.example/path-b"
    api-key-entries:
      - api-key: "same-path-b"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 4 || len(cfg.goat) != 0 {
		t.Fatalf("groups = %d (goat=%d), want 4 usage-only groups", len(cfg.openaiGroups), len(cfg.goat))
	}
	identitySeen := map[string]bool{}
	baseSeen := map[string]bool{}
	provider := cfg.openaiGroups[0].Provider
	if provider != "openai-compatible-same" {
		t.Fatalf("provider = %q, want CPA-compatible openai-compatible-same", provider)
	}
	wantDiscriminators := make([]string, len(cfg.openaiGroups))
	wantEndpoints := make([]string, len(cfg.openaiGroups))
	discSeen := map[string]bool{}
	for i, group := range cfg.openaiGroups {
		if group.Host != "same.example" || group.Provider != provider || group.Name != "Same" {
			t.Fatalf("group %d metadata = %+v", i, group)
		}
		got := dashboardEndpointDiscriminator(group.BaseURL)
		if len(got) != 35 || !strings.HasPrefix(got, "ep-") || !isLowerHex(got[3:]) {
			t.Fatalf("group %d discriminator = %q, want opaque ep-<32 hex> from base URL %q", i, got, group.BaseURL)
		}
		if strings.Contains(got, "same.example") || strings.Contains(got, "path-a") || strings.Contains(got, "path-b") || strings.Contains(got, "/") || strings.Contains(got, ":") {
			t.Fatalf("group %d discriminator leaked path/host text: %q", i, got)
		}
		if discSeen[got] {
			t.Fatalf("duplicate opaque discriminator for group %d: %q", i, got)
		}
		discSeen[got] = true
		wantDiscriminators[i] = got
		wantEndpoints[i] = "Same · same.example · " + got
		if group.BaseURL == "" || baseSeen[group.BaseURL] {
			t.Fatalf("group %d base URL not distinct: %q", i, group.BaseURL)
		}
		baseSeen[group.BaseURL] = true
		if identitySeen[group.identity] {
			t.Fatalf("duplicate endpoint identity for group %d: %q", i, group.identity)
		}
		identitySeen[group.identity] = true
		if group.identity == "" || strings.Contains(group.identity, "same-port-") || strings.Contains(group.identity, "same-path-") {
			t.Fatalf("endpoint identity leaked credential: %q", group.identity)
		}
	}
	if len(wantDiscriminators) != 4 || len(discSeen) != 4 {
		t.Fatalf("same-host discriminators not four distinct opaque IDs: %v", wantDiscriminators)
	}
	indices := make([]string, 0, 4)
	for i, group := range cfg.openaiGroups {
		if len(group.keyIndices) != 1 || group.keyIndices[0] == "" || !poolUsageIDPattern.MatchString(group.keyIndices[0]) {
			t.Fatalf("group %d key indices = %+v, want one real CPA-shaped active credential", i, group.keyIndices)
		}
		indices = append(indices, group.keyIndices[0])
	}
	rows := make([]endpointTestRow, 0, 4)
	for i, index := range indices {
		rows = append(rows, endpointTestRow{
			provider: provider, authIndex: index, model: "m-priced",
			input: int64(1000 * (i + 1)), output: int64(100 * (i + 1)),
		})
	}
	tx := endpointTestTX(t, rows)
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	tokens := map[int64]bool{}
	costs := map[string]bool{}
	for i, index := range indices {
		row := findEndpointRow(d.EndpointActivity, provider, index)
		if row == nil {
			t.Fatalf("row for %d missing: %+v", i, d.EndpointActivity)
		}
		if row.EndpointID == "" || !strings.HasPrefix(row.EndpointID, "ep-") || strings.Contains(row.EndpointID, index) || strings.Contains(row.EndpointID, "Same") {
			t.Fatalf("row endpoint_id not opaque/credential-free: %q", row.EndpointID)
		}
		if ids[row.EndpointID] {
			t.Fatalf("endpoint_id collision: %q", row.EndpointID)
		}
		ids[row.EndpointID] = true
		if row.Host != "same.example" || row.Name != "Same" || row.Provider != provider {
			t.Fatalf("row metadata = %+v", row)
		}
		if row.EndpointDiscriminator != wantDiscriminators[i] {
			t.Fatalf("row %d endpoint_discriminator = %q, want %q", i, row.EndpointDiscriminator, wantDiscriminators[i])
		}
		if row.Endpoint != wantEndpoints[i] {
			t.Fatalf("row %d endpoint label = %q, want %q (tile/table discriminator match)", i, row.Endpoint, wantEndpoints[i])
		}
		if strings.Contains(row.Endpoint+row.EndpointDiscriminator+row.EndpointID, "same-port-") || strings.Contains(row.Endpoint+row.EndpointDiscriminator+row.EndpointID, "same-path-") {
			t.Fatalf("row %d leaked credential material in display/identity: %+v", i, row)
		}
		if row.TotalTokens != int64(1100*(i+1)) || row.Requests != 1 {
			t.Fatalf("row %d activity = %+v, want separate tokens %d", i, row, 1100*(i+1))
		}
		if tokens[row.TotalTokens] {
			t.Fatalf("tokens merged across endpoints: %+v", tokens)
		}
		tokens[row.TotalTokens] = true
		if row.Cost == nil || !row.CostKnown || !row.CostDefined {
			t.Fatalf("row cost missing: %+v", row)
		}
		costKey := fmt.Sprintf("%.8f", *row.Cost)
		if costs[costKey] {
			t.Fatalf("cost merged across endpoints: %v", costKey)
		}
		costs[costKey] = true
		if row.HasQuota || row.QuotaVendor != "" || row.Status != "Enabled · usage only" {
			t.Fatalf("row %d quota = %+v, want usage-only in Release A", i, row)
		}
	}
}

// TestDashboardEndpointGenericCodexDoesNotMergeBuiltin covers B2: a generic
// group named Codex keeps its own display vendor and identity and does not
// merge with built-in Codex quota/activity.
func TestDashboardEndpointGenericCodexDoesNotMergeBuiltin(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexAuth := map[string]any{
		"type":         "codex",
		"access_token": "codex-token",
		"account_id":   "acct-codex",
		"disabled":     false,
	}
	raw, err := json.Marshal(codexAuth)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "codex-test.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "Codex"
    base-url: "https://codex-generic.example/v1"
    api-key-entries:
      - api-key: "generic-codex-key"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.goat) != 0 || len(cfg.openaiGroups[0].keyIndices) != 1 {
		t.Fatalf("generic Codex group = %+v (goat=%d), want one usage-only keyed group", cfg.openaiGroups, len(cfg.goat))
	}
	if len(cfg.codexIndices) != 1 {
		t.Fatalf("codexIndices = %v, want 1", cfg.codexIndices)
	}
	genericIndex := cfg.openaiGroups[0].keyIndices[0]
	if genericIndex == "" {
		t.Fatal("generic Codex credential index missing")
	}
	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "codex", authIndex: cfg.codexIndices[0], model: "m-priced", input: 300, output: 30},
		{provider: "openai-compatible-codex", authIndex: genericIndex, model: "m-priced", input: 500, output: 50},
	})
	calledGeneric := false
	transport := &quotaFakeTransport{routes: map[string]func(req *http.Request) *http.Response{
		"codex-token": func(req *http.Request) *http.Response {
			if req.URL.String() != poolUsageCodexURL {
				t.Errorf("codex probe url = %s", req.URL.String())
			}
			return quotaTestResponse(http.StatusOK, quotaTestCodexBody(10, 20))
		},
		"generic-codex-key": func(req *http.Request) *http.Response {
			calledGeneric = true
			return endpointTestGoatHandler(req, "generic-codex@example.com", 30, 40)
		},
	}}
	quotaTestInstall(t, transport)
	windows := collectPluginQuota(context.Background(), cfg)
	if calledGeneric {
		t.Fatal("generic Codex endpoint was probed for quota in Release A")
	}
	builtin := quotaTestFind(t, windows, "Codex", "5h")
	builtinWeekly := quotaTestFind(t, windows, "Codex", "weekly")
	if builtin.Used != 10 || builtinWeekly.Used != 20 || len(windows) != 2 {
		t.Fatalf("builtin windows = %+v, want only built-in Codex windows (5h used 10, weekly used 20)", windows)
	}
	d := &dashboardData{Windows: windows}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	builtinRow := findEndpointRow(d.EndpointActivity, "codex", cfg.codexIndices[0])
	genericRow := findEndpointRow(d.EndpointActivity, "openai-compatible-codex", genericIndex)
	if builtinRow == nil || genericRow == nil {
		t.Fatalf("builtin/generic rows missing: %+v", d.EndpointActivity)
	}
	if !builtinRow.HasQuota || builtinRow.QuotaVendor != "Codex" || builtinRow.TotalTokens != 330 {
		t.Errorf("builtin Codex row = %+v", builtinRow)
	}
	if genericRow.HasQuota || genericRow.QuotaVendor != "" || genericRow.Status != "Enabled · usage only" || genericRow.Host != "codex-generic.example" || genericRow.TotalTokens != 550 {
		t.Errorf("generic Codex row = %+v, want usage-only with its own host", genericRow)
	}
	if builtinRow.EndpointID == genericRow.EndpointID {
		t.Errorf("builtin and generic Codex endpoint IDs collided: %q", builtinRow.EndpointID)
	}
}

// TestDashboardEndpointMixedSuccessfulFailedAuths covers built-in CommandCode
// per-auth reporting membership: only the auth that actually reported quota is
// marked quota-backed; a failed auth in the same pool stays usage-only while
// pool totals stay on windows.
func TestDashboardEndpointMixedSuccessfulFailedAuths(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "CCPool"
    base-url: "`+quotaGoatConfigBaseURL+`"
    api-key-entries:
      - api-key: "good-key"
      - api-key: "bad-key"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	goodCred, okGood := endpointTestCredentialFor(cfg, "good-key")
	badCred, okBad := endpointTestCredentialFor(cfg, "bad-key")
	if !okGood || !okBad {
		t.Fatal("missing mixed-auth built-in CommandCode credentials")
	}
	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "openai-compatible-ccpool", authIndex: goodCred.index, model: "m-unpriced", input: 100, output: 10},
		{provider: "openai-compatible-ccpool", authIndex: badCred.index, model: "m-unpriced", input: 200, output: 20},
	})
	transport := &quotaFakeTransport{routes: map[string]func(req *http.Request) *http.Response{
		"good-key": func(req *http.Request) *http.Response {
			return endpointTestGoatHandler(req, "good@example.com", 10, 60)
		},
		"bad-key": func(req *http.Request) *http.Response {
			switch req.URL.Path {
			case "/alpha/whoami":
				return quotaTestResponse(http.StatusOK, quotaTestGoatWhoami("bad@example.com"))
			case "/alpha/billing/subscriptions":
				return quotaTestResponse(http.StatusUnauthorized, `{"error":"upstream detail"}`)
			}
			return quotaTestResponse(http.StatusNotFound, `{}`)
		},
	}}
	quotaTestInstall(t, transport)
	windows := collectPluginQuota(context.Background(), cfg)
	five := quotaTestFind(t, windows, "CommandCode", "5h")
	if five.Used != 10 || five.Reported != 1 || five.Accounts != 2 || five.CooldownAccounts != 0 {
		t.Fatalf("mixed pool window = %+v, want used 10, 1 of 2 reporting, no cooldown", five)
	}
	d := &dashboardData{Windows: windows}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	goodRow := findEndpointRow(d.EndpointActivity, "openai-compatible-ccpool", goodCred.index)
	badRow := findEndpointRow(d.EndpointActivity, "openai-compatible-ccpool", badCred.index)
	if goodRow == nil || badRow == nil {
		t.Fatalf("mixed rows missing: %+v", d.EndpointActivity)
	}
	if !goodRow.HasQuota || goodRow.QuotaVendor != "CommandCode" || goodRow.Requests != 1 {
		t.Errorf("good row = %+v, want quota-backed CommandCode", goodRow)
	}
	if badRow.HasQuota || badRow.QuotaVendor != "" || badRow.Status != "Enabled · usage only" || badRow.Requests != 1 {
		t.Errorf("bad row = %+v, want usage-only/no inherited quota", badRow)
	}
	if goodRow.Cost == nil || !goodRow.CostKnown || goodRow.CostDefined {
		t.Errorf("quota-backed sibling pricing = cost %v known=%v defined=%v, want $0 known underdefined", goodRow.Cost, goodRow.CostKnown, goodRow.CostDefined)
	}
	if badRow.Cost == nil || !badRow.CostKnown || badRow.CostDefined {
		t.Errorf("usage-only credential pricing = cost %v known=%v defined=%v, want $0 known underdefined", badRow.Cost, badRow.CostKnown, badRow.CostDefined)
	}
}

// TestDashboardConfiguredEndpointsSurviveMissingAndBrokenHistoryDB covers B4:
// configured enabled keyed endpoints are built from config independently of
// SQLite and survive a missing DB or an advisory history-read failure with
// zero/unknown metrics (never fabricated usage).
func TestDashboardConfiguredEndpointsSurviveMissingAndBrokenHistoryDB(t *testing.T) {
	for _, tc := range []struct {
		name     string
		writeDB  func(t *testing.T, dbPath string)
		wantWarn string
	}{
		{
			name:     "missing DB",
			writeDB:  func(t *testing.T, dbPath string) {},
			wantWarn: "EasyCPA request history is unavailable. Quota data is unaffected.",
		},
		{
			name: "advisory history read failure",
			writeDB: func(t *testing.T, dbPath string) {
				if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dbPath, []byte("this is not a sqlite database"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: "EasyCPA request history is unavailable. Quota data is unaffected.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			authDir := filepath.Join(root, "oauth")
			cfgPath := dashboardTestConfigPath(t, root, genericWorkConfigYAML(authDir,
				"      - api-key: \"cfg-key\"\n"))
			cfg, err := readQuotaConfig(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			credIndex := ""
			if len(cfg.openaiGroups) == 1 && len(cfg.openaiGroups[0].keyIndices) == 1 {
				credIndex = cfg.openaiGroups[0].keyIndices[0]
			}
			if credIndex == "" {
				t.Fatal("configured generic credential missing")
			}
			tc.writeDB(t, filepath.Join(root, "usage-records", "usage.db"))
			dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
				return []poolUsageWindow{}
			})
			resp := serveManagementRequest(dashboardRequest("1d"))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d body=%s", resp.StatusCode, resp.Body)
			}
			d := decodeDashboard(t, resp)
			if d.Summary != nil {
				t.Fatalf("degraded summary = %+v, want null", d.Summary)
			}
			foundWarn, foundEndpointWarn := false, false
			for _, issue := range d.Issues {
				if issue.Message == tc.wantWarn {
					foundWarn = true
				}
				if strings.Contains(issue.Message, "Endpoint activity is unavailable") {
					foundEndpointWarn = true
				}
			}
			if !foundWarn {
				t.Fatalf("issues = %+v, want history-unavailable warning", d.Issues)
			}
			if !d.EndpointActivityUnavailable || !foundEndpointWarn {
				t.Fatalf("degraded availability = %v issues=%+v, want endpoint_activity_unavailable=true and endpoint-activity warning", d.EndpointActivityUnavailable, d.Issues)
			}
			row := findEndpointRow(d.EndpointActivity, "openai-compatible-work", credIndex)
			if row == nil {
				t.Fatalf("configured endpoint disappeared without history DB: %+v", d.EndpointActivity)
			}
			if row.Name != "Work" || row.Host != "work.example" || row.Requests != 0 || row.TotalTokens != 0 || row.Cost != nil || row.CostKnown || row.CostDefined {
				t.Fatalf("degraded row = %+v, want configured metadata with zero activity and unknown cost", row)
			}
			if row.HasQuota || row.QuotaVendor != "" || row.Status != "Enabled · usage only" {
				t.Fatalf("degraded row quota = %+v, want usage-only without fabricated quota", row)
			}
			if len(d.Endpoints) == 0 || len(d.Routes) == 0 {
				t.Fatalf("route contract missing on degraded response: endpoints=%d routes=%d", len(d.Endpoints), len(d.Routes))
			}
		})
	}
}

// TestDashboardHealthyConfiguredZeroEndpointRemainsAvailable is the healthy
// counterpart to missing-history/overlay-timeout: a successful overlay with a
// readable DB keeps endpoint_activity_unavailable=false for a zero-use
// configured credential, so the view renders ordinary idle zeros/— rather
// than unavailable.
func TestDashboardHealthyConfiguredZeroEndpointRemainsAvailable(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, genericWorkConfigYAML(authDir,
		"      - api-key: \"cfg-key\"\n"))
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != 1 {
		t.Fatalf("configured generic group missing: %+v", cfg.openaiGroups)
	}
	credIndex := cfg.openaiGroups[0].keyIndices[0]
	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	resp := serveManagementRequest(dashboardRequest("1d"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, resp.Body)
	}
	d := decodeDashboard(t, resp)
	if d.EndpointActivityUnavailable {
		t.Fatalf("healthy idle response marked endpoint_activity_unavailable=true")
	}
	if d.Summary == nil || d.Summary.Requests != 0 || d.Summary.Tokens != 0 {
		t.Fatalf("healthy idle summary = %+v, want readable zero summary", d.Summary)
	}
	row := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[0].Provider, credIndex)
	if row == nil || row.Requests != 0 || row.TotalTokens != 0 || row.Failed != 0 || row.Canceled != 0 ||
		row.Cost != nil || row.CostKnown {
		t.Fatalf("healthy idle endpoint row = %+v, want normal zero metrics and unknown cost", row)
	}
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") || strings.Contains(issue.Message, "request history is unavailable") {
			t.Fatalf("healthy idle response fabricated unavailable warning: %+v", d.Issues)
		}
	}
}

// TestDashboardResponseContractEndpointsAndRoutes covers B4: the actual
// handler response preserves the legacy `endpoints` list HEAD emitted for the
// nested api-keys.openai-compatibility config it read (static route entries
// plus enabled-upstream entries), while `routes` remains the static
// route-access list and active rows live in `endpoint_activity`.
func TestDashboardResponseContractEndpointsAndRoutes(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
api-keys:
  openai-compatibility:
    - name: "Legacy Upstream"
      base-url: "https://legacy.example/v1"
      keys:
        - api-key: "contract-key"
    - name: "Disabled Legacy"
      disabled: true
      base-url: "https://disabled-legacy.example/v1"
      keys:
        - api-key: "disabled-contract-key"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatalf("nested legacy config parse: %v", err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.goat) != 0 {
		t.Fatalf("nested config groups=%d goat=%d, want 2/0 (generic nested group is usage-only): %+v", len(cfg.openaiGroups), len(cfg.goat), cfg.openaiGroups)
	}
	group := cfg.openaiGroups[0]
	if group.Name != "Legacy Upstream" || len(group.keyIndices) != 1 || group.keyIndices[0] == "" {
		t.Fatalf("legacy group = %+v", group)
	}
	credIndex := group.keyIndices[0]
	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	insertUsageEvent(t, db, "openai-compatible-legacy upstream", credIndex, 40, 4)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	resp := serveManagementRequest(dashboardRequest("1d"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, resp.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &raw); err != nil {
		t.Fatalf("invalid JSON: %v body=%s", err, resp.Body)
	}
	for _, key := range []string{"endpoints", "routes", "endpoint_activity", "endpoint_activity_truncated", "endpoint_activity_unavailable"} {
		if _, exists := raw[key]; !exists {
			t.Fatalf("response missing %q: %s", key, resp.Body)
		}
	}
	var endpoints, routes []dashboardRouteEntry
	if err := json.Unmarshal(raw["endpoints"], &endpoints); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw["routes"], &routes); err != nil {
		t.Fatal(err)
	}
	wantRoutes := dashboardStaticRoutes()
	if len(routes) != len(wantRoutes) {
		t.Fatalf("routes=%d want %d static route entries", len(routes), len(wantRoutes))
	}
	for i := range wantRoutes {
		if routes[i] != wantRoutes[i] {
			t.Fatalf("route entry %d = %+v want %+v", i, routes[i], wantRoutes[i])
		}
	}
	if len(endpoints) != len(wantRoutes)+1 {
		t.Fatalf("legacy endpoints=%d, want %d static + 1 enabled upstream entry: %+v", len(endpoints), len(wantRoutes), endpoints)
	}
	for i := range wantRoutes {
		if endpoints[i] != wantRoutes[i] {
			t.Fatalf("legacy endpoint static entry %d = %+v want %+v", i, endpoints[i], wantRoutes[i])
		}
	}
	legacyUpstream := endpoints[len(endpoints)-1]
	if legacyUpstream.Endpoint != "Legacy Upstream · legacy.example" || legacyUpstream.Status != "Enabled upstream" {
		t.Fatalf("legacy endpoints upstream entry = %+v, want Legacy Upstream · legacy.example / Enabled upstream", legacyUpstream)
	}
	for _, route := range endpoints {
		if strings.Contains(route.Endpoint, "Disabled Legacy") || strings.Contains(route.Endpoint, "diabled") {
			t.Fatalf("disabled legacy upstream leaked into endpoints: %+v", endpoints)
		}
		if route.Endpoint == "Legacy Upstream · legacy.example" && route.Status != "Enabled upstream" {
			t.Fatalf("upstream entry status changed: %+v", route)
		}
	}
	for _, route := range routes {
		if strings.HasPrefix(route.Endpoint, "Legacy Upstream") || route.Status == "Enabled upstream" {
			t.Fatalf("legacy upstream conflated into routes: %+v", routes)
		}
	}
	var activity []dashboardEndpoint
	if err := json.Unmarshal(raw["endpoint_activity"], &activity); err != nil {
		t.Fatal(err)
	}
	active := findEndpointRow(activity, "openai-compatible-legacy upstream", credIndex)
	if active == nil || active.Name != "Legacy Upstream" || active.Host != "legacy.example" ||
		active.EndpointID == "" || active.Requests != 1 || active.HasQuota || active.QuotaVendor != "" || active.Status != "Enabled · usage only" {
		t.Fatalf("endpoint_activity = %+v, want active usage-only Legacy Upstream row with usage+endpoint_id", activity)
	}
	if active.EndpointID == legacyUpstream.Endpoint || strings.Contains(active.EndpointID, "contract-key") {
		t.Fatalf("active endpoint_id invalid/leaked: %q", active.EndpointID)
	}
	// Ensure route-access strings were not conflated with active rows.
	for _, route := range routes {
		if strings.HasPrefix(route.Endpoint, "Legacy Upstream") {
			t.Fatalf("active endpoint conflated into route-access routes: %+v", routes)
		}
	}
	for _, row := range activity {
		if row.Provider == "" && row.CredentialID == "" {
			t.Fatalf("route-access entry leaked into endpoint_activity: %+v", row)
		}
	}
}

func dashboardBulkEndpointConfigYAML(authDir string, keys int) string {
	var b strings.Builder
	b.WriteString(`config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`)
	b.WriteString(filepath.ToSlash(authDir))
	b.WriteString(`"
openai-compatibility:
  - name: "Bulk"
    base-url: "https://bulk.example/v1"
    api-key-entries:
`)
	for i := 0; i < keys; i++ {
		fmt.Fprintf(&b, "      - api-key: \"bulk-key-%03d\"\n", i)
	}
	return b.String()
}

// TestDashboardEndpointActivityCapDegradedOversizedConfigured covers B5:
// the shared deterministic cap applies on missing/broken-history paths too,
// preserving configured rows and signalling truncation additively.
func TestDashboardEndpointActivityCapDegradedOversizedConfigured(t *testing.T) {
	const keys = quotaMaxEndpointEntries + 44
	for _, tc := range []struct {
		name   string
		broken bool
	}{
		{name: "missing db"},
		{name: "broken db", broken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			authDir := filepath.Join(root, "oauth")
			cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, keys))
			dbPath := filepath.Join(root, "usage-records", "usage.db")
			if tc.broken {
				if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dbPath, []byte("not sqlite"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
				return []poolUsageWindow{}
			})
			first := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
			if first.Summary != nil {
				t.Fatalf("degraded summary = %+v, want null", first.Summary)
			}
			if len(first.EndpointActivity) != quotaMaxEndpointEntries {
				t.Fatalf("rows = %d, want capped %d", len(first.EndpointActivity), quotaMaxEndpointEntries)
			}
			if first.EndpointActivityTruncated != keys-quotaMaxEndpointEntries {
				t.Fatalf("truncated = %d, want %d", first.EndpointActivityTruncated, keys-quotaMaxEndpointEntries)
			}
			authSeen := map[string]bool{}
			for _, row := range first.EndpointActivity {
				if row.Provider != "openai-compatible-bulk" || row.Status != "Enabled · usage only" ||
					row.Requests != 0 || row.TotalTokens != 0 || row.Cost != nil || row.CostKnown || row.CostDefined ||
					row.EndpointID == "" || !strings.HasPrefix(row.EndpointID, "ep-") {
					t.Fatalf("degraded configured row = %+v", row)
				}
				if row.CredentialID == "" || !strings.HasPrefix(row.CredentialID, "cred-") || !isLowerHex(row.CredentialID[5:]) {
					t.Fatalf("degraded configured row credential_id invalid: %+v", row)
				}
				if authSeen[row.CredentialID] {
					t.Fatalf("duplicate auth row: %q", row.CredentialID)
				}
				authSeen[row.CredentialID] = true
			}
			encoded1, err := json.Marshal(first.EndpointActivity)
			if err != nil {
				t.Fatal(err)
			}
			second := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
			encoded2, err := json.Marshal(second.EndpointActivity)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded1) != string(encoded2) {
				t.Fatal("degraded capped endpoint activity is not deterministic across requests")
			}
		})
	}
}

// TestDashboardEndpointConfiguredSelectionBoundBeforeMaterialization covers a
// large configured credential set (more than the shared cap): candidates are
// filtered/deduplicated/ordered/counted/capped before any full row or keyed
// hash is materialized. The same bounded selection is reused by the initial
// response, healthy overlay and timeout/fallback path; exact order, returned
// count, truncation count and unselected non-materialization are observable
// through the materialization test seam.
func TestDashboardEndpointConfiguredSelectionBoundBeforeMaterialization(t *testing.T) {
	const keys = quotaMaxEndpointEntries + 64
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("bounded-configured-selection-key-0123"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, keys))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != keys {
		t.Fatalf("configured keys = %d, want %d", len(cfg.openaiGroups[0].keyIndices), keys)
	}
	type expectedCandidate struct{ provider, auth string }
	expected := make([]expectedCandidate, 0, keys)
	for _, group := range cfg.openaiGroups {
		for _, index := range group.keyIndices {
			if strings.TrimSpace(index) == "" {
				continue
			}
			expected = append(expected, expectedCandidate{group.Provider, index})
		}
	}
	sort.SliceStable(expected, func(i, j int) bool {
		if expected[i].provider != expected[j].provider {
			return expected[i].provider < expected[j].provider
		}
		return expected[i].auth < expected[j].auth
	})
	if len(expected) != keys || len(cfg.codexIndices) != 0 {
		t.Fatalf("expected candidates = %d (codex=%d), want %d configured only", len(expected), len(cfg.codexIndices), keys)
	}
	selected := expected[:quotaMaxEndpointEntries]
	unselected := expected[quotaMaxEndpointEntries:]
	unselectedAuth := map[string]bool{}
	for _, c := range unselected {
		unselectedAuth[c.auth] = true
	}

	// Lightweight selection/counting/order happens before materialization.
	candidates, total := dashboardSelectConfiguredEndpointCandidates(cfg, quotaMaxEndpointEntries)
	if len(candidates) != quotaMaxEndpointEntries || total != keys {
		t.Fatalf("candidate selection = %d selected / %d total, want %d/%d", len(candidates), total, quotaMaxEndpointEntries, keys)
	}
	if candidates[0].key.Provider != selected[0].provider || candidates[0].key.AuthIndex != selected[0].auth ||
		candidates[len(candidates)-1].key.AuthIndex != selected[len(selected)-1].auth {
		t.Fatalf("candidate order not deterministic provider/auth order: first=%+v last=%+v", candidates[0].key, candidates[len(candidates)-1].key)
	}

	insertUsageEvent(t, db, selected[0].provider, selected[0].auth, 100, 10)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	origHook := dashboardEndpointMaterializeHook
	origFactory, origBefore, origAfter := dashboardHistoryContextFactory, dashboardBeforeEndpointActivityHook, dashboardAfterFailureBreakdownHook
	t.Cleanup(func() {
		dashboardEndpointMaterializeHook = origHook
		dashboardHistoryContextFactory = origFactory
		dashboardBeforeEndpointActivityHook = origBefore
		dashboardAfterFailureBreakdownHook = origAfter
	})
	var calls []string
	var sawUnselected bool
	hookSeen := map[string]bool{}
	resetCalls := func() {
		calls = nil
		sawUnselected = false
		hookSeen = map[string]bool{}
	}
	dashboardEndpointMaterializeHook = func(provider, auth string) {
		calls = append(calls, provider+"\x00"+auth)
		if unselectedAuth[auth] {
			sawUnselected = true
		}
		hookSeen[auth] = true
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow { return []poolUsageWindow{} })

	// Healthy overlay path: exactly one materialization pass of the selected
	// bounded set; the overlay reuses the same bounded selection.
	first := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	if len(first.EndpointActivity) != quotaMaxEndpointEntries || first.EndpointActivityTruncated != keys-quotaMaxEndpointEntries {
		t.Fatalf("healthy bounded configured response rows=%d truncated=%d, want %d/%d", len(first.EndpointActivity), first.EndpointActivityTruncated, quotaMaxEndpointEntries, keys-quotaMaxEndpointEntries)
	}
	if first.Summary == nil || first.Summary.Requests != 1 || first.Summary.Tokens != 110 {
		t.Fatalf("healthy configured summary = %+v, want the one configured event (1/110)", first.Summary)
	}
	if len(calls) != quotaMaxEndpointEntries || sawUnselected {
		t.Fatalf("healthy materialization calls=%d sawUnselected=%v, want exactly %d selected candidates and no unselected", len(calls), sawUnselected, quotaMaxEndpointEntries)
	}
	for i, c := range selected {
		want := c.provider + "\x00" + c.auth
		if calls[i] != want {
			t.Fatalf("materialization order[%d] = %q, want %q", i, calls[i], want)
		}
		if first.EndpointActivity[i].Provider != c.provider || first.EndpointActivity[i].CredentialID != dashboardCredentialWireID(c.auth) {
			t.Fatalf("response row[%d] = %+v, want selected candidate provider/auth credential %s", i, first.EndpointActivity[i], dashboardCredentialWireID(c.auth))
		}
		if first.EndpointActivity[i].EndpointID == "" || !strings.HasPrefix(first.EndpointActivity[i].EndpointID, "ep-") ||
			first.EndpointActivity[i].Account == "" || first.EndpointActivity[i].Account == "Unattributed" {
			t.Fatalf("response row[%d] missing keyed IDs: %+v", i, first.EndpointActivity[i])
		}
	}
	for _, c := range unselected {
		if hookSeen[c.auth] {
			t.Fatalf("unselected configured candidate %s was materialized/hashed", c.auth)
		}
	}
	row0 := findEndpointRow(first.EndpointActivity, selected[0].provider, selected[0].auth)
	if row0 == nil || row0.Requests != 1 || row0.TotalTokens != 110 || row0.Status != "Enabled · usage only" {
		t.Fatalf("selected first configured row missing healthy overlay totals: %+v", row0)
	}
	encoded1, err := json.Marshal(first.EndpointActivity)
	if err != nil {
		t.Fatal(err)
	}

	// Deterministic selection/order across requests; still one bounded pass.
	resetCalls()
	second := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	encoded2, err := json.Marshal(second.EndpointActivity)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded1) != string(encoded2) || second.EndpointActivityTruncated != keys-quotaMaxEndpointEntries {
		t.Fatalf("bounded configured selection not deterministic: first trunc=%d second trunc=%d", first.EndpointActivityTruncated, second.EndpointActivityTruncated)
	}
	if len(calls) != quotaMaxEndpointEntries || sawUnselected {
		t.Fatalf("second healthy request materialization calls=%d sawUnselected=%v, want exactly %d", len(calls), sawUnselected, quotaMaxEndpointEntries)
	}

	// Timeout/cancellation fallback path: same bounded selection/count, still
	// one materialization pass, no full configured set rebuild.
	resetCalls()
	var cancel context.CancelFunc
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		return ctx, cancel
	}
	dashboardAfterFailureBreakdownHook = nil
	dashboardBeforeEndpointActivityHook = func() {
		if cancel != nil {
			cancel()
		}
	}
	fallback := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	if len(fallback.EndpointActivity) != quotaMaxEndpointEntries || fallback.EndpointActivityTruncated != keys-quotaMaxEndpointEntries {
		t.Fatalf("timeout fallback rows=%d truncated=%d, want %d/%d", len(fallback.EndpointActivity), fallback.EndpointActivityTruncated, quotaMaxEndpointEntries, keys-quotaMaxEndpointEntries)
	}
	if len(calls) != quotaMaxEndpointEntries || sawUnselected {
		t.Fatalf("timeout fallback materialization calls=%d sawUnselected=%v, want exactly %d selected candidates", len(calls), sawUnselected, quotaMaxEndpointEntries)
	}
	for i, c := range selected {
		if fallback.EndpointActivity[i].CredentialID != dashboardCredentialWireID(c.auth) || fallback.EndpointActivity[i].Requests != 0 || fallback.EndpointActivity[i].TotalTokens != 0 {
			t.Fatalf("fallback row[%d] = %+v, want zero-use selected candidate %s", i, fallback.EndpointActivity[i], dashboardCredentialWireID(c.auth))
		}
	}
	sawWarning := false
	for _, issue := range fallback.Issues {
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") {
			sawWarning = true
		}
	}
	if !sawWarning {
		t.Fatalf("timeout fallback missing endpoint-activity warning: %+v", fallback.Issues)
	}
}

// TestDashboardEndpointActivityHealthyMixedConfiguredPriority covers B5:
// configured enabled keyed rows are prioritized over busy history-only rows;
// only history-only rows are truncated once the cap is filled.
func TestDashboardEndpointActivityHealthyMixedConfiguredPriority(t *testing.T) {
	const historyCount = 300
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, 2))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	for i := 0; i < historyCount; i++ {
		insertUsageEvent(t, db, fmt.Sprintf("external-%03d", i), fmt.Sprintf("ext-auth-%03d", i), int64(1000+i), 10)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != 2 {
		t.Fatalf("configured groups/indices = %+v", cfg.openaiGroups)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("1d")))
	if d.Summary == nil || d.Summary.Requests != historyCount {
		t.Fatalf("healthy mixed summary = %+v, want %d requests", d.Summary, historyCount)
	}
	if len(d.EndpointActivity) != quotaMaxEndpointEntries {
		t.Fatalf("rows = %d, want capped %d", len(d.EndpointActivity), quotaMaxEndpointEntries)
	}
	if wantTrunc := 2 + historyCount - quotaMaxEndpointEntries; d.EndpointActivityTruncated != wantTrunc {
		t.Fatalf("truncated = %d, want %d", d.EndpointActivityTruncated, wantTrunc)
	}
	configuredCount, historyRows := 0, 0
	for _, row := range d.EndpointActivity {
		if row.Provider == "openai-compatible-bulk" {
			configuredCount++
			if row.Requests != 0 || row.TotalTokens != 0 || row.Status != "Enabled · usage only" {
				t.Fatalf("zero-use configured row crowded/changed: %+v", row)
			}
			continue
		}
		if !strings.HasPrefix(row.Provider, "external-") {
			t.Fatalf("unexpected provider row after cap: %+v", row)
		}
		historyRows++
		if row.Requests == 0 || row.TotalTokens == 0 {
			t.Fatalf("history-only row missing activity: %+v", row)
		}
	}
	if configuredCount != 2 {
		t.Fatalf("configured rows kept = %d, want 2 despite busy history rows", configuredCount)
	}
	if historyRows != quotaMaxEndpointEntries-2 {
		t.Fatalf("history-only rows kept = %d, want %d", historyRows, quotaMaxEndpointEntries-2)
	}
}

func TestDashboardCapEndpointActivityRowsPriorityAndDeterminism(t *testing.T) {
	configured := make([]dashboardEndpoint, 0, 300)
	for i := 0; i < 300; i++ {
		configured = append(configured, dashboardEndpoint{
			EndpointID: fmt.Sprintf("ep-cfg-%03d", i),
			Provider:   "openai-compatible-bulk",
			AuthIndex:  fmt.Sprintf("cfg-auth-%03d", i),
			Status:     "Enabled · usage only",
		})
	}
	history := make([]dashboardEndpoint, 0, 300)
	for i := 0; i < 300; i++ {
		history = append(history, dashboardEndpoint{
			EndpointID:  fmt.Sprintf("ep-hist-%03d", i),
			Provider:    fmt.Sprintf("external-%03d", i),
			AuthIndex:   fmt.Sprintf("hist-auth-%03d", i),
			Status:      "Usage only · no config",
			Requests:    int64(100000 - i),
			TotalTokens: int64(100000 - i),
		})
	}
	rows, truncated := dashboardCapEndpointActivityRows(configured, history, quotaMaxEndpointEntries)
	if len(rows) != quotaMaxEndpointEntries || truncated != 600-quotaMaxEndpointEntries {
		t.Fatalf("rows=%d truncated=%d, want %d/%d", len(rows), truncated, quotaMaxEndpointEntries, 600-quotaMaxEndpointEntries)
	}
	for _, row := range rows {
		if row.Provider != "openai-compatible-bulk" || !strings.HasPrefix(row.EndpointID, "ep-cfg-") {
			t.Fatalf("history-only row crowded out configured row: %+v", row)
		}
	}
	rows2, truncated2 := dashboardCapEndpointActivityRows(configured, history, quotaMaxEndpointEntries)
	if truncated2 != truncated {
		t.Fatalf("truncated not deterministic: %d vs %d", truncated2, truncated)
	}
	a, _ := json.Marshal(rows)
	b, _ := json.Marshal(rows2)
	if string(a) != string(b) {
		t.Fatal("cap output not deterministic")
	}
}

// TestDashboardEndpointDiscriminatorHidesPathCredentialsInJSON proves the
// serialized dashboard never exposes configured base-path credentials: the
// raw secret path, normalize-similar /foo/bar vs /foo-bar paths and API keys
// are absent from endpoint_activity/endpoints JSON and every rendered label,
// while matching opaque ep-<hash> discriminators and separate totals remain.
func TestDashboardEndpointDiscriminatorHidesPathCredentialsInJSON(t *testing.T) {
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("json-regression-key-0123456789"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
api-keys:
  openai-compatibility:
    - name: "Secret"
      base-url: "https://same.example/provider/v1/sk-dum...path"
      keys:
        - api-key: "dummy-api-key-secret"
    - name: "SamePaths"
      base-url: "https://same.example/foo/bar"
      keys:
        - api-key: "dummy-api-key-slash"
    - name: "SamePaths"
      base-url: "https://same.example/foo-bar"
      keys:
        - api-key: "dummy-api-key-dash"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 3 {
		t.Fatalf("groups = %d, want 3", len(cfg.openaiGroups))
	}
	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	for i, inputOutput := range [][2]int64{{200, 100}, {500, 100}, {700, 200}} {
		group := cfg.openaiGroups[i]
		if len(group.keyIndices) != 1 {
			t.Fatalf("group %d key indices = %+v", i, group.keyIndices)
		}
		insertEventWithAccount(t, db, nowMinus60s(), "model-priced", group.Provider, group.keyIndices[0], inputOutput[0], inputOutput[1], 0, 0)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	resp := serveManagementRequest(dashboardRequest("all"))
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard status = %d body=%s", resp.StatusCode, resp.Body)
	}
	rawBody := string(resp.Body)
	if strings.Contains(rawBody, "sk-dum") || strings.Contains(rawBody, "/provider/v1") || strings.Contains(rawBody, "/foo/bar") || strings.Contains(rawBody, "/foo-bar") {
		t.Fatalf("dashboard JSON leaked raw configured path/secret text: %s", rawBody)
	}
	if strings.Contains(rawBody, "dummy-api-key") {
		t.Fatalf("dashboard JSON leaked configured API key material")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &raw); err != nil {
		t.Fatal(err)
	}
	activityJSON := string(raw["endpoint_activity"])
	legacyEndpointsJSON := string(raw["endpoints"])
	for _, part := range []string{activityJSON, legacyEndpointsJSON} {
		if strings.Contains(part, "sk-dum") || strings.Contains(part, "/provider/v1") || strings.Contains(part, "/foo/bar") || strings.Contains(part, "/foo-bar") || strings.Contains(part, "dummy-api-key") {
			t.Fatalf("endpoint_activity/endpoints JSON leaked raw path or key material: %s", part)
		}
	}
	d := decodeDashboard(t, resp)
	secretDisc := dashboardEndpointDiscriminator("https://same.example/provider/v1/sk-dum...path")
	slashDisc := dashboardEndpointDiscriminator("https://same.example/foo/bar")
	dashDisc := dashboardEndpointDiscriminator("https://same.example/foo-bar")
	want := []struct {
		provider string
		auth     string
		label    string
		disc     string
		tokens   int64
	}{
		{"openai-compatible-secret", cfg.openaiGroups[0].keyIndices[0], dashboardEndpointLabelWithDiscriminator("Secret", "same.example", secretDisc), secretDisc, 300},
		{"openai-compatible-samepaths", cfg.openaiGroups[1].keyIndices[0], dashboardEndpointLabelWithDiscriminator("SamePaths", "same.example", slashDisc), slashDisc, 600},
		{"openai-compatible-samepaths", cfg.openaiGroups[2].keyIndices[0], dashboardEndpointLabelWithDiscriminator("SamePaths", "same.example", dashDisc), dashDisc, 900},
	}
	for i, tc := range want {
		row := findEndpointRow(d.EndpointActivity, tc.provider, tc.auth)
		if row == nil {
			t.Fatalf("row %d missing for %s/%s: %+v", i, tc.provider, tc.auth, d.EndpointActivity)
		}
		if row.EndpointDiscriminator != tc.disc || !strings.HasPrefix(row.EndpointDiscriminator, "ep-") || !isLowerHex(row.EndpointDiscriminator[3:]) {
			t.Fatalf("row %d discriminator = %q, want opaque %q", i, row.EndpointDiscriminator, tc.disc)
		}
		if row.Endpoint != tc.label {
			t.Fatalf("row %d endpoint label = %q, want %q", i, row.Endpoint, tc.label)
		}
		if row.TotalTokens != tc.tokens || row.Requests != 1 || row.Status != "Enabled · usage only" || row.HasQuota {
			t.Fatalf("row %d totals = %+v, want separate requests=1 tokens=%d usage-only", i, row, tc.tokens)
		}
		for _, leak := range []string{"sk-dum", "/provider/v1", "/foo/bar", "/foo-bar", "dummy-api-key", "same.example/provider"} {
			if strings.Contains(row.Endpoint+row.EndpointDiscriminator+row.EndpointID, leak) {
				t.Fatalf("row %d leaked raw path/key material %q: %+v", i, leak, row)
			}
		}
	}
	slash := findEndpointRow(d.EndpointActivity, want[1].provider, want[1].auth)
	dash := findEndpointRow(d.EndpointActivity, want[2].provider, want[2].auth)
	if slash == nil || dash == nil || slash.Endpoint == dash.Endpoint || slash.EndpointDiscriminator == dash.EndpointDiscriminator {
		t.Fatalf("normalize-similar raw paths did not produce distinct opaque labels: slash=%+v dash=%+v", slash, dash)
	}
	legacyFound := 0
	legacyLabels := map[string]int{}
	for _, ep := range d.Endpoints {
		if ep.Status == "Enabled upstream" {
			legacyFound++
			legacyLabels[ep.Endpoint]++
		}
		if strings.Contains(ep.Endpoint, "/foo/bar") || strings.Contains(ep.Endpoint, "/foo-bar") || strings.Contains(ep.Endpoint, "sk-dum") || strings.Contains(ep.Endpoint, "dummy-api-key") {
			t.Fatalf("legacy endpoints JSON leaked raw path/key: %+v", ep)
		}
	}
	if legacyFound != 3 || legacyLabels["Secret · same.example"] != 1 || legacyLabels["SamePaths · same.example"] != 2 {
		t.Fatalf("legacy endpoints enabled-upstream labels = %+v (count %d), want Secret once and SamePaths twice with no raw path", legacyLabels, legacyFound)
	}
}

// TestDashboardAuthIndexAndSecretBaseNeverSerialize is the full-response
// regression for credential privacy: with secret-bearing configured base URLs
// and distinct API keys, BOTH an idle configured zero-usage credential and a
// used credential stay server-side joinable (used row has its usage, idle row
// is retained at zero), while the complete dashboard JSON contains no raw
// auth_index, API key, secret path segment, or raw base URL. The wire/UI row
// identifiers are keyed opaque credential_id/account values.
func TestDashboardAuthIndexAndSecretBaseNeverSerialize(t *testing.T) {
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("auth-index-privacy-key-0123456789"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
api-keys:
  openai-compatibility:
    - name: "IdleSecret"
      base-url: "https://secret.example/provider/v1/sk-dum...idle"
      keys:
        - api-key: "dummy-idle-api-key-secret"
    - name: "UsedSecret"
      base-url: "https://secret.example/provider/v1/sk-dum...used"
      keys:
        - api-key: "dummy-used-api-key-secret"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.openaiGroups[0].keyIndices) != 1 || len(cfg.openaiGroups[1].keyIndices) != 1 {
		t.Fatalf("groups = %+v, want idle+used one-key groups", cfg.openaiGroups)
	}
	idleGroup, usedGroup := cfg.openaiGroups[0], cfg.openaiGroups[1]
	if idleGroup.Name != "IdleSecret" || usedGroup.Name != "UsedSecret" {
		t.Fatalf("group names = %q / %q", idleGroup.Name, usedGroup.Name)
	}
	if idleGroup.keyIndices[0] == usedGroup.keyIndices[0] {
		t.Fatalf("idle and used auth indices collided: %q", idleGroup.keyIndices[0])
	}
	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	insertEventWithAccount(t, db, nowMinus60s(), "model-priced", usedGroup.Provider, usedGroup.keyIndices[0], 100, 50, 0, 0)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	resp := serveManagementRequest(dashboardRequest("all"))
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard status = %d body=%s", resp.StatusCode, resp.Body)
	}
	rawBody := string(resp.Body)
	for _, rawAuth := range []string{idleGroup.keyIndices[0], usedGroup.keyIndices[0]} {
		if rawAuth == "" || strings.Contains(rawBody, rawAuth) {
			t.Fatalf("dashboard JSON leaked raw auth_index %q: %s", rawAuth, rawBody)
		}
	}
	for _, leak := range []string{`"auth_index"`, "dummy-idle-api-key-secret", "dummy-used-api-key-secret", "sk-dum...idle", "sk-dum...used", "/provider/v1", "https://secret.example"} {
		if strings.Contains(rawBody, leak) {
			t.Fatalf("dashboard JSON leaked %q: %s", leak, rawBody)
		}
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &raw); err != nil {
		t.Fatal(err)
	}
	activityJSON := string(raw["endpoint_activity"])
	if !strings.Contains(activityJSON, `"credential_id":"cred-`) || strings.Contains(activityJSON, `"auth_index"`) {
		t.Fatalf("endpoint_activity wire identifiers = %s, want keyed credential_id and no auth_index", activityJSON)
	}
	d := decodeDashboard(t, resp)
	idleRow := findEndpointRow(d.EndpointActivity, idleGroup.Provider, idleGroup.keyIndices[0])
	usedRow := findEndpointRow(d.EndpointActivity, usedGroup.Provider, usedGroup.keyIndices[0])
	if idleRow == nil || usedRow == nil {
		t.Fatalf("idle/used endpoint rows missing: %+v", d.EndpointActivity)
	}
	if idleRow.Requests != 0 || idleRow.TotalTokens != 0 || idleRow.Status != "Enabled · usage only" {
		t.Fatalf("idle configured zero-usage row = %+v", idleRow)
	}
	if usedRow.Requests != 1 || usedRow.TotalTokens != 150 || usedRow.Status != "Enabled · usage only" {
		t.Fatalf("used row server-side join/aggregate = %+v, want 1 request / 150 tokens", usedRow)
	}
	for _, pair := range []struct {
		row     *dashboardEndpoint
		rawAuth string
	}{
		{idleRow, idleGroup.keyIndices[0]},
		{usedRow, usedGroup.keyIndices[0]},
	} {
		if pair.row.AuthIndex != "" {
			t.Fatalf("decoded endpoint row still carries internal raw auth index: %+v", pair.row)
		}
		if pair.row.CredentialID != dashboardCredentialWireID(pair.rawAuth) ||
			len(pair.row.CredentialID) != 37 || !strings.HasPrefix(pair.row.CredentialID, "cred-") || !isLowerHex(pair.row.CredentialID[5:]) {
			t.Fatalf("credential_id = %q, want keyed opaque ID for %q", pair.row.CredentialID, pair.rawAuth)
		}
		if pair.row.CredentialID == pair.rawAuth || strings.Contains(pair.row.CredentialID, pair.rawAuth) {
			t.Fatalf("credential_id leaked raw auth index: %+v", pair.row)
		}
		if pair.row.Account != dashboardAccountLabel(pair.rawAuth) || len(pair.row.Account) != 32 || !isLowerHex(pair.row.Account) {
			t.Fatalf("account = %q, want keyed opaque account label for %q", pair.row.Account, pair.rawAuth)
		}
		for _, leak := range []string{"sk-dum", "/provider/v1", "dummy-idle-api-key", "dummy-used-api-key", "https://secret.example"} {
			if strings.Contains(pair.row.Endpoint+pair.row.EndpointDiscriminator+pair.row.EndpointID+pair.row.CredentialID+pair.row.Account, leak) {
				t.Fatalf("row leaked raw secret/base-url text %q: %+v", leak, pair.row)
			}
		}
	}
	if idleRow.CredentialID == usedRow.CredentialID || idleRow.Account == usedRow.Account || idleRow.EndpointID == usedRow.EndpointID {
		t.Fatalf("idle/used keyed identifiers collapsed: idle=%+v used=%+v", idleRow, usedRow)
	}
	if len(d.Accounts) != 1 || d.Accounts[0].Provider != usedGroup.Provider || d.Accounts[0].Account != usedRow.Account || d.Accounts[0].Requests != 1 || d.Accounts[0].Tokens != 150 {
		t.Fatalf("accounts table = %+v, want keyed used account correlating with endpoint row %q and server-side totals", d.Accounts, usedRow.Account)
	}
}

// TestDashboardEndpointSameNameHostStandardPathLabelsCollisionSafe covers the
// backend-only disambiguation for same-name/same-host groups whose standard
// paths (/v1 vs /provider/v1) are deliberately omitted from ordinary labels.
// The final endpoint labels must differ via opaque keyed IDs, match exactly
// between the JSON row consumed by both tiles and the Active endpoints table,
// and never print raw path text.
func TestDashboardEndpointSameNameHostStandardPathLabelsCollisionSafe(t *testing.T) {
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("collision-label-key-0123456789"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
api-keys:
  openai-compatibility:
    - name: "Collide"
      base-url: "https://collide.example/v1"
      keys:
        - api-key: "collision-v1-key"
    - name: "Collide"
      base-url: "https://collide.example/provider/v1"
      keys:
        - api-key: "collision-provider-key"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.openaiGroups[0].keyIndices) != 1 || len(cfg.openaiGroups[1].keyIndices) != 1 {
		t.Fatalf("groups = %+v, want two one-key groups", cfg.openaiGroups)
	}
	if cfg.openaiGroups[0].Provider != cfg.openaiGroups[1].Provider || cfg.openaiGroups[0].keyIndices[0] == cfg.openaiGroups[1].keyIndices[0] {
		t.Fatalf("expected same provider with two distinct auth indices, got %+v", cfg.openaiGroups)
	}
	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	insertEventWithAccount(t, db, nowMinus60s(), "model-priced", cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0], 100, 10, 0, 0)
	insertEventWithAccount(t, db, nowMinus60s(), "model-priced", cfg.openaiGroups[1].Provider, cfg.openaiGroups[1].keyIndices[0], 200, 20, 0, 0)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	resp := serveManagementRequest(dashboardRequest("all"))
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard status = %d body=%s", resp.StatusCode, resp.Body)
	}
	d := decodeDashboard(t, resp)
	a := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0])
	b := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[1].Provider, cfg.openaiGroups[1].keyIndices[0])
	if a == nil || b == nil {
		t.Fatalf("same-name/host rows missing: %+v", d.EndpointActivity)
	}
	if a.EndpointID == b.EndpointID || a.Endpoint == b.Endpoint {
		t.Fatalf("same-name/host standard-path rows not disambiguated: a=%+v b=%+v", a, b)
	}
	for _, row := range []*dashboardEndpoint{a, b} {
		if !strings.HasPrefix(row.Endpoint, "Collide · collide.example · ep-") || !isLowerHex(strings.TrimPrefix(row.EndpointDiscriminator, "ep-")) {
			t.Fatalf("row label/discriminator = %q/%q, want opaque keyed suffix", row.Endpoint, row.EndpointDiscriminator)
		}
		if strings.Contains(row.Endpoint, "/v1") || strings.Contains(row.Endpoint, "/provider") || strings.Contains(row.Endpoint, "collision-") {
			t.Fatalf("row label leaked raw path/key text: %+v", row)
		}
		if !strings.HasSuffix(row.Endpoint, " · "+row.EndpointDiscriminator) {
			t.Fatalf("row endpoint label does not contain its exact discriminator: %+v", row)
		}
	}
	if a.TotalTokens != 110 || b.TotalTokens != 220 || a.Requests != 1 || b.Requests != 1 {
		t.Fatalf("same-name/host totals merged or changed: a=%+v b=%+v", a, b)
	}
	if strings.Contains(string(resp.Body), "collision-v1-key") || strings.Contains(string(resp.Body), "collision-provider-key") || strings.Contains(string(resp.Body), "/provider/v1") {
		t.Fatalf("dashboard JSON leaked raw key/path")
	}
}

// TestDashboardEndpointCombinedCodexHistoryLabelCollision covers the final
// combined-set collision pass: a configured built-in codex row and an
// explicitly retained history-only Codex row have distinct keyed identities
// but the same canonical human name "Codex". Both final labels must therefore
// receive backend keyed suffixes, remain distinct and exact-match between the
// tile/table data, and keep their separate totals.
func TestDashboardEndpointCombinedCodexHistoryLabelCollision(t *testing.T) {
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("combined-codex-label-key-0123456789"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexAuth := map[string]any{
		"type":         "codex",
		"access_token": "codex-token",
		"account_id":   "acct-codex",
		"disabled":     false,
	}
	raw, err := json.Marshal(codexAuth)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "codex-test.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.codexIndices) != 1 || cfg.codexIndices[0] == "" {
		t.Fatalf("codexIndices = %v, want configured built-in codex credential", cfg.codexIndices)
	}
	upperAuth := "acct-upper-codex-history"
	nowMs := time.Now().UnixMilli()
	db := testModelDB(t)
	insertEventWithAccount(t, db, nowMs-1000, "m-priced", "codex", cfg.codexIndices[0], 300, 30, 0, 0)
	insertEventWithAccount(t, db, nowMs-1000, "m-priced", "Codex", upperAuth, 700, 70, 0, 0)
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMs-60_000, nowMs, cfg, nil, d); err != nil {
		t.Fatal(err)
	}
	builtinRow := findEndpointRow(d.EndpointActivity, "codex", cfg.codexIndices[0])
	historyRow := findEndpointRow(d.EndpointActivity, "Codex", upperAuth)
	if builtinRow == nil || historyRow == nil || len(d.EndpointActivity) != 2 {
		t.Fatalf("combined codex/Codex rows = %+v, want both distinct identities preserved", d.EndpointActivity)
	}
	if builtinRow.EndpointID == historyRow.EndpointID {
		t.Fatalf("configured codex and retained history Codex shared identity: %+v", d.EndpointActivity)
	}
	if builtinRow.Name != "Codex" || historyRow.Name != "Codex" {
		t.Fatalf("canonical names = %q/%q, want Codex", builtinRow.Name, historyRow.Name)
	}
	seenLabels := map[string]bool{}
	for _, row := range []*dashboardEndpoint{builtinRow, historyRow} {
		if row.Endpoint == "" || row.EndpointDiscriminator == "" || !strings.HasPrefix(row.EndpointDiscriminator, "ep-") || !isLowerHex(row.EndpointDiscriminator[3:]) {
			t.Fatalf("combined collision row lacks keyed backend suffix: %+v", row)
		}
		if row.Endpoint != "Codex · "+row.EndpointDiscriminator {
			t.Fatalf("combined collision label = %q, want exact canonical label+suffix %q", row.Endpoint, "Codex · "+row.EndpointDiscriminator)
		}
		if seenLabels[row.Endpoint] {
			t.Fatalf("duplicate final label survived combined resolution: %q", row.Endpoint)
		}
		seenLabels[row.Endpoint] = true
	}
	if builtinRow.TotalTokens != 330 || builtinRow.Requests != 1 || builtinRow.Status != "Enabled · usage only" {
		t.Fatalf("configured codex totals/status = %+v", builtinRow)
	}
	if historyRow.TotalTokens != 770 || historyRow.Requests != 1 || historyRow.Status != "Usage only · no config" {
		t.Fatalf("history-only Codex totals/status = %+v", historyRow)
	}
	if builtinRow.CredentialID == "" || historyRow.CredentialID == "" || builtinRow.CredentialID == historyRow.CredentialID {
		t.Fatalf("credential IDs not distinct in combined rows: %+v", d.EndpointActivity)
	}
}

// TestDashboardEndpointSameBasePoolCaseCanonicalLabel covers rows with one
// endpoint/provider/credential-endpoint identity configured under names
// "Pool" and "pool": the final combined resolution must choose ONE canonical
// backend name/label for that identity (not first-row-dependent variants)
// while preserving separate per-credential totals and keyed identifiers.
func TestDashboardEndpointSameBasePoolCaseCanonicalLabel(t *testing.T) {
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("combined-pool-label-key-0123456789"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "Pool"
    base-url: "https://pool.example/v1"
    api-key-entries:
      - api-key: "pool-key-a"
  - name: "pool"
    base-url: "https://pool.example/v1"
    api-key-entries:
      - api-key: "pool-key-b"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.openaiGroups[0].keyIndices) != 1 || len(cfg.openaiGroups[1].keyIndices) != 1 {
		t.Fatalf("pool groups = %+v, want two one-key same-base groups", cfg.openaiGroups)
	}
	if cfg.openaiGroups[0].Provider != cfg.openaiGroups[1].Provider ||
		cfg.openaiGroups[0].identity != cfg.openaiGroups[1].identity ||
		cfg.openaiGroups[0].keyIndices[0] == cfg.openaiGroups[1].keyIndices[0] {
		t.Fatalf("Pool/pool groups do not share normalized identity with distinct creds: %+v", cfg.openaiGroups)
	}
	nowMs := time.Now().UnixMilli()
	db := testModelDB(t)
	insertEventWithAccount(t, db, nowMs-1000, "m-priced", cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0], 100, 10, 0, 0)
	insertEventWithAccount(t, db, nowMs-1000, "m-priced", cfg.openaiGroups[1].Provider, cfg.openaiGroups[1].keyIndices[0], 200, 20, 0, 0)
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMs-60_000, nowMs, cfg, nil, d); err != nil {
		t.Fatal(err)
	}
	rowA := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0])
	rowB := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[1].Provider, cfg.openaiGroups[1].keyIndices[0])
	if rowA == nil || rowB == nil || len(d.EndpointActivity) != 2 {
		t.Fatalf("Pool/pool rows = %+v, want both credential rows preserved", d.EndpointActivity)
	}
	if rowA.EndpointID != rowB.EndpointID {
		t.Fatalf("same normalized Pool/pool identity got two endpoint IDs: %q vs %q", rowA.EndpointID, rowB.EndpointID)
	}
	if rowA.Name != "Pool" || rowB.Name != "Pool" {
		t.Fatalf("Pool/pool canonical names = %q/%q, want one canonical Pool", rowA.Name, rowB.Name)
	}
	if rowA.Endpoint != "Pool · pool.example" || rowB.Endpoint != "Pool · pool.example" || rowA.EndpointDiscriminator != "" || rowB.EndpointDiscriminator != "" {
		t.Fatalf("Pool/pool final labels/discriminators = %q/%q and %q/%q, want identical canonical base label", rowA.Endpoint, rowA.EndpointDiscriminator, rowB.Endpoint, rowB.EndpointDiscriminator)
	}
	if rowA.TotalTokens != 110 || rowB.TotalTokens != 220 || rowA.Requests != 1 || rowB.Requests != 1 {
		t.Fatalf("Pool/pool per-credential totals = %+v / %+v, want separate 110 and 220", rowA, rowB)
	}
	if rowA.CredentialID == "" || rowB.CredentialID == "" || rowA.CredentialID == rowB.CredentialID || rowA.Account == rowB.Account {
		t.Fatalf("Pool/pool keyed credential/account identifiers not distinct: %+v / %+v", rowA, rowB)
	}
}

// TestDashboardEndpointPoolHostCaseCanonicalLabel covers same endpoint identity
// configured with hostname case variants (https://Pool.Example/v1 vs
// https://pool.example/v1). Hostnames are case-insensitive: both rows must
// share one endpoint_id, one lowercased canonical host, and one final label,
// while their distinct keys/credentials and totals stay separate and no raw
// path/secret/auth_index is serialized.
func TestDashboardEndpointPoolHostCaseCanonicalLabel(t *testing.T) {
	restoreKey := dashboardSetEndpointWireKeyForTest([]byte("pool-host-case-label-key-0123456789"))
	defer restoreKey()
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "Pool"
    base-url: "https://Pool.Example/v1"
    api-key-entries:
      - api-key: "pool-host-secret-key-a"
  - name: "pool"
    base-url: "https://pool.example/v1"
    api-key-entries:
      - api-key: "pool-host-secret-key-b"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.openaiGroups[0].keyIndices) != 1 || len(cfg.openaiGroups[1].keyIndices) != 1 {
		t.Fatalf("host-case pool groups = %+v, want two one-key groups", cfg.openaiGroups)
	}
	if cfg.openaiGroups[0].Provider != cfg.openaiGroups[1].Provider ||
		cfg.openaiGroups[0].identity != cfg.openaiGroups[1].identity ||
		cfg.openaiGroups[0].keyIndices[0] == cfg.openaiGroups[1].keyIndices[0] {
		t.Fatalf("Pool.Example/pool.example groups do not share normalized identity with distinct creds: %+v", cfg.openaiGroups)
	}
	if !strings.EqualFold(cfg.openaiGroups[0].Host, "Pool.Example") && !strings.EqualFold(cfg.openaiGroups[0].Host, "pool.example") {
		t.Fatalf("unexpected first configured host: %q", cfg.openaiGroups[0].Host)
	}
	nowMs := time.Now().UnixMilli()
	db := testModelDB(t)
	insertEventWithAccount(t, db, nowMs-1000, "m-priced", cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0], 110, 10, 0, 0)
	insertEventWithAccount(t, db, nowMs-1000, "m-priced", cfg.openaiGroups[1].Provider, cfg.openaiGroups[1].keyIndices[0], 220, 20, 0, 0)
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMs-60_000, nowMs, cfg, nil, d); err != nil {
		t.Fatal(err)
	}
	rowA := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[0].Provider, cfg.openaiGroups[0].keyIndices[0])
	rowB := findEndpointRow(d.EndpointActivity, cfg.openaiGroups[1].Provider, cfg.openaiGroups[1].keyIndices[0])
	if rowA == nil || rowB == nil || len(d.EndpointActivity) != 2 {
		t.Fatalf("Pool.Example/pool.example rows = %+v, want both credential rows preserved", d.EndpointActivity)
	}
	if rowA.EndpointID != rowB.EndpointID {
		t.Fatalf("host-case same identity got two endpoint IDs: %q vs %q", rowA.EndpointID, rowB.EndpointID)
	}
	if rowA.Host != "pool.example" || rowB.Host != "pool.example" || rowA.Name != "Pool" || rowB.Name != "Pool" {
		t.Fatalf("host-case canonical host/name = %q/%q and %q/%q, want pool.example/Pool", rowA.Host, rowA.Name, rowB.Host, rowB.Name)
	}
	if rowA.Endpoint != "Pool · pool.example" || rowB.Endpoint != "Pool · pool.example" || rowA.Endpoint != rowB.Endpoint {
		t.Fatalf("host-case final labels = %q/%q, want identical canonical Pool · pool.example", rowA.Endpoint, rowB.Endpoint)
	}
	if rowA.EndpointDiscriminator != "" || rowB.EndpointDiscriminator != "" {
		t.Fatalf("host-case same identity unexpectedly discriminated: %q/%q", rowA.EndpointDiscriminator, rowB.EndpointDiscriminator)
	}
	if rowA.TotalTokens != 120 || rowB.TotalTokens != 240 || rowA.Requests != 1 || rowB.Requests != 1 {
		t.Fatalf("host-case per-credential totals = %+v / %+v, want separate 120 and 240", rowA, rowB)
	}
	if rowA.CredentialID == "" || rowB.CredentialID == "" || rowA.CredentialID == rowB.CredentialID || rowA.Account == rowB.Account {
		t.Fatalf("host-case keyed credential/account identifiers not distinct: %+v / %+v", rowA, rowB)
	}
	encoded, err := json.Marshal(d.EndpointActivity)
	if err != nil {
		t.Fatal(err)
	}
	body := string(encoded)
	for _, secret := range []string{"pool-host-secret-key-a", "pool-host-secret-key-b", "Pool.Example", "https://", "/v1", `"auth_index"`} {
		if strings.Contains(body, secret) {
			t.Fatalf("host-case endpoint JSON leaked raw secret/path/auth/host-casing %q: %s", secret, body)
		}
	}
}

// TestDashboardEndpointNullableAttributionPricingAndBounds covers a history
// DB whose provider/auth_index columns may be NULL: NULL and empty-string
// attribution must coalesce into one logical group for candidate counts,
// activity totals, selected-key joins and model/account pricing, while the
// shared 256-row cap/truncation remains exact and raw auth_index stays off the
// wire.
func TestDashboardEndpointNullableAttributionPricingAndBounds(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, 2))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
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
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-priced', 2, 4, 0, 0, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != 2 {
		t.Fatalf("configured groups/indices = %+v, want one group with two keys", cfg.openaiGroups)
	}
	provider := cfg.openaiGroups[0].Provider
	activeAuth, idleAuth := cfg.openaiGroups[0].keyIndices[0], cfg.openaiGroups[0].keyIndices[1]
	ts := time.Now().Add(-time.Minute).UnixMilli()
	insert := func(provider, auth, model string, input, output int64) {
		t.Helper()
		if _, errExec := db.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,?,?,?,?,?,?)`,
			ts, provider, model, auth, input, output, input+output); errExec != nil {
			t.Fatal(errExec)
		}
	}
	insertPtr := func(provider, auth *string, model string, input, output int64) {
		t.Helper()
		var p, a any
		if provider != nil {
			p = *provider
		}
		if auth != nil {
			a = *auth
		}
		if _, errExec := db.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,?,?,?,?,?,?)`,
			ts, p, model, a, input, output, input+output); errExec != nil {
			t.Fatal(errExec)
		}
	}
	// Configured active key (priced) and an idle configured key remain active.
	insert(provider, activeAuth, "model-priced", 2000, 1000)
	insert(provider, activeAuth, "model-priced", 0, 0)
	const fillers = 258
	const singleMixedTokens = 150 // 100 input + 50 output per mixed-provider row
	totalRequests := int64(2) + 3 + 6 + 1 + fillers
	totalTokens := int64(3000) + (1500 + 3000 + 500) + 3*singleMixedTokens + 3*singleMixedTokens + 1500 + int64(fillers*15)
	pricedInput, pricedOutput := int64(2000+3000+6*100+1000)+int64(fillers*10), int64(1000+1500+6*50+500)+int64(fillers*5)
	empty := ""
	// Same provider: NULL/empty/ASCII-blank merge to Unattributed; U+00A0 and
	// each nonempty exact auth variant stay exact and keyed.
	mixedProvider := "blank-attrib-provider"
	blankAuth := " 	 "
	unicodeAuth := "\u00a0"
	rawAuth := "raw-null-auth"
	exactAuth1, exactAuth2 := "acct-1", "acct-1 "
	// Same logical empty attribution group: NULL/NULL, ''/'', NULL/'' plus an
	// unpriced model event; pricing must include both priced rows and mark the
	// aggregate underdefined because the unpriced model has no price row.
	insertPtr(nil, nil, "model-priced", 1000, 500)
	insertPtr(&empty, &empty, "model-priced", 2000, 1000)
	insertPtr(nil, &empty, "model-unpriced", 300, 200)
	// Same-provider mixed attribution fixture.
	insertMixed := func(auth *string) {
		t.Helper()
		insertPtr(&mixedProvider, auth, "model-priced", 100, 50)
	}
	insertMixed(nil)
	insertMixed(&empty)
	insertMixed(&blankAuth)
	insertMixed(&unicodeAuth)
	insertMixed(&exactAuth1)
	insertMixed(&exactAuth2)
	// A second NULL-provider/raw-auth history group with a priced model stays
	// fully defined; its raw auth index must not leak onto the wire.
	insertPtr(nil, &rawAuth, "model-priced", 1000, 500)
	for i := 0; i < fillers; i++ {
		// Two auth groups per provider keep the model table under its separate
		// 250-row cap while still exceeding the shared 256 endpoint cap.
		insert(fmt.Sprintf("external-fill-%03d", i/2), fmt.Sprintf("fill-auth-%03d-%d", i/2, i%2), "model-priced", 10, 5)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	if d.Summary == nil || d.Summary.Requests != totalRequests || d.Summary.Tokens != totalTokens {
		t.Fatalf("summary = %+v, want requests=%d tokens=%d", d.Summary, totalRequests, totalTokens)
	}
	if len(d.EndpointActivity) != quotaMaxEndpointEntries || d.EndpointActivityTruncated != 10 || d.EndpointActivityUnavailable {
		t.Fatalf("endpoint rows/truncated/unavailable = %d/%d/%v, want %d/10/false", len(d.EndpointActivity), d.EndpointActivityTruncated, d.EndpointActivityUnavailable, quotaMaxEndpointEntries)
	}
	emptyRow := findEndpointRow(d.EndpointActivity, "", "")
	if emptyRow == nil {
		t.Fatal("coalesced NULL/'' history-only group missing from endpoint_activity")
	}
	const emptyCost = (3000.0/1e6)*2 + (1500.0/1e6)*4
	if emptyRow.Requests != 3 || emptyRow.TotalTokens != 5000 || emptyRow.Cost == nil || !closeFloat(*emptyRow.Cost, emptyCost) || !emptyRow.CostKnown || emptyRow.CostDefined || emptyRow.Account != "Unattributed" || emptyRow.CredentialID != "" {
		t.Fatalf("empty-attribution row = %+v, want req=3 tok=5000 cost=%.9f known=true defined=false account=Unattributed empty credential_id", emptyRow, emptyCost)
	}
	rawRow := findEndpointRow(d.EndpointActivity, "", rawAuth)
	if rawRow == nil {
		t.Fatal("NULL-provider/raw-auth group missing from endpoint_activity")
	}
	const rawCost = (1000.0/1e6)*2 + (500.0/1e6)*4
	if rawRow.Requests != 1 || rawRow.TotalTokens != 1500 || rawRow.Cost == nil || !closeFloat(*rawRow.Cost, rawCost) || !rawRow.CostKnown || !rawRow.CostDefined || !strings.HasPrefix(rawRow.CredentialID, "cred-") || len(rawRow.CredentialID) != 37 {
		t.Fatalf("raw-auth row = %+v, want req=1 tok=1500 cost=%.9f known=true defined=true keyed credential_id", rawRow, rawCost)
	}
	blankRow := findEndpointRow(d.EndpointActivity, mixedProvider, "")
	if got := dashboardAttributionAuthIndex(blankAuth); got != "" {
		t.Fatalf("dashboardAttributionAuthIndex(ASCII whitespace) = %q, want empty", got)
	}
	if got := dashboardAttributionAuthIndex("	\n\v\f\r "); got != "" {
		t.Fatalf("dashboardAttributionAuthIndex(ASCII whitespace set) = %q, want empty", got)
	}
	if got := dashboardAttributionAuthIndex(unicodeAuth); got != unicodeAuth {
		t.Fatalf("dashboardAttributionAuthIndex(U+00A0) = %q, want exact preservation", got)
	}
	if got := dashboardAttributionAuthIndex(exactAuth2); got != exactAuth2 {
		t.Fatalf("dashboardAttributionAuthIndex(%q) = %q, want exact preservation", exactAuth2, got)
	}
	const singleMixedCost = (100.0/1e6)*2 + (50.0/1e6)*4
	const blankCost = 3 * singleMixedCost
	if blankRow == nil || blankRow.Requests != 3 || blankRow.TotalTokens != 450 || blankRow.Cost == nil || !closeFloat(*blankRow.Cost, blankCost) || !blankRow.CostKnown || !blankRow.CostDefined || blankRow.Account != "Unattributed" || blankRow.CredentialID != "" {
		t.Fatalf("blank-auth row = %+v, want req=3 tok=450 cost=%.9f defined=true Unattributed", blankRow, blankCost)
	}
	credUnicode := dashboardCredentialWireID(unicodeAuth)
	acctUnicode := dashboardAccountLabel(unicodeAuth)
	credExact, credTrailing := dashboardCredentialWireID(exactAuth1), dashboardCredentialWireID(exactAuth2)
	acctExact, acctTrailing := dashboardAccountLabel(exactAuth1), dashboardAccountLabel(exactAuth2)
	if credUnicode == "" || credExact == "" || credTrailing == "" || acctUnicode == "Unattributed" || acctExact == "Unattributed" || acctTrailing == "Unattributed" {
		t.Fatalf("keyed identifiers empty/unattributed: cred=%q/%q/%q account=%q/%q/%q", credUnicode, credExact, credTrailing, acctUnicode, acctExact, acctTrailing)
	}
	if len(map[string]bool{credUnicode: true, credExact: true, credTrailing: true}) != 3 || len(map[string]bool{acctUnicode: true, acctExact: true, acctTrailing: true}) != 3 {
		t.Fatalf("auth variants collided: cred=%q/%q/%q account=%q/%q/%q", credUnicode, credExact, credTrailing, acctUnicode, acctExact, acctTrailing)
	}
	unicodeRow := findEndpointRow(d.EndpointActivity, mixedProvider, unicodeAuth)
	exactRow := findEndpointRow(d.EndpointActivity, mixedProvider, exactAuth1)
	exactTrailingRow := findEndpointRow(d.EndpointActivity, mixedProvider, exactAuth2)
	if unicodeRow == nil || unicodeRow.Requests != 1 || unicodeRow.TotalTokens != 150 || unicodeRow.Cost == nil || !closeFloat(*unicodeRow.Cost, singleMixedCost) || !unicodeRow.CostKnown || !unicodeRow.CostDefined || unicodeRow.CredentialID != credUnicode || unicodeRow.Account != acctUnicode {
		t.Fatalf("U+00A0 auth row = %+v, want req=1 tok=150 cost=%.9f cred=%s account=%s exact keyed U+00A0", unicodeRow, singleMixedCost, credUnicode, acctUnicode)
	}
	if exactRow == nil || exactTrailingRow == nil || exactRow == exactTrailingRow || exactRow.Requests != 1 || exactRow.TotalTokens != 150 || exactRow.Cost == nil || !closeFloat(*exactRow.Cost, singleMixedCost) || !exactRow.CostKnown || !exactRow.CostDefined || exactRow.CredentialID != credExact || exactRow.Account != acctExact {
		t.Fatalf("exact auth row = %+v, want req=1 tok=150 cost=%.9f cred=%s account=%s", exactRow, singleMixedCost, credExact, acctExact)
	}
	if exactTrailingRow.Requests != 1 || exactTrailingRow.TotalTokens != 150 || exactTrailingRow.Cost == nil || !closeFloat(*exactTrailingRow.Cost, singleMixedCost) || !exactTrailingRow.CostKnown || !exactTrailingRow.CostDefined || exactTrailingRow.CredentialID != credTrailing || exactTrailingRow.Account != acctTrailing {
		t.Fatalf("trailing-space auth row = %+v, want req=1 tok=150 cost=%.9f cred=%s account=%s", exactTrailingRow, singleMixedCost, credTrailing, acctTrailing)
	}
	activeRow := findEndpointRow(d.EndpointActivity, provider, activeAuth)
	idleRow := findEndpointRow(d.EndpointActivity, provider, idleAuth)
	if activeRow == nil || activeRow.Requests != 2 || activeRow.TotalTokens != 3000 || idleRow == nil || idleRow.Requests != 0 || idleRow.TotalTokens != 0 {
		t.Fatalf("configured rows changed: active=%+v idle=%+v", activeRow, idleRow)
	}
	totalPricedCost := (float64(pricedInput)/1e6)*2 + (float64(pricedOutput)/1e6)*4
	var modelPricedCost float64
	var modelPricedRequests int64
	var modelPricedRows int
	var modelUnpriced *dashboardModel
	for i := range d.Models {
		m := &d.Models[i]
		switch m.Model {
		case "model-priced":
			modelPricedRows++
			modelPricedRequests += m.Requests
			if m.Cost == nil || !m.CostKnown || !m.CostDefined {
				t.Fatalf("model-priced row lost known/defined pricing: %+v", m)
			}
			modelPricedCost += *m.Cost
		case "model-unpriced":
			modelUnpriced = m
		}
	}
	if modelPricedRows == 0 || modelPricedRequests != totalRequests-1 || !closeFloat(modelPricedCost, totalPricedCost) {
		t.Fatalf("model-priced rows/requests/cost = %d/%d/%.9f, want %d/%d/%.9f", modelPricedRows, modelPricedRequests, modelPricedCost, modelPricedRows, totalRequests-1, totalPricedCost)
	}
	if modelUnpriced == nil || modelUnpriced.Requests != 1 || modelUnpriced.Cost == nil || *modelUnpriced.Cost != 0 || !modelUnpriced.CostKnown || modelUnpriced.CostDefined {
		t.Fatalf("model-unpriced = %+v, want req=1 cost=0 known=true defined=false", modelUnpriced)
	}
	var unattributedCost float64
	var sawUnattributed bool
	var mixedUnattributed int
	mixedLabels := map[string]int{}
	for i := range d.Accounts {
		a := &d.Accounts[i]
		if a.Provider == "" && a.Account == "Unattributed" {
			sawUnattributed = true
			if a.Cost == nil || !a.CostKnown || a.CostDefined || a.Requests != 3 || a.Tokens != 5000 {
				t.Fatalf("unattributed account cost/completeness = %+v, want req=3 tok=5000 known=true defined=false", a)
			}
			unattributedCost = *a.Cost
		}
		if a.Provider != mixedProvider {
			continue
		}
		mixedLabels[a.Account]++
		switch a.Account {
		case "Unattributed":
			mixedUnattributed++
			if a.Cost == nil || !closeFloat(*a.Cost, blankCost) || !a.CostKnown || !a.CostDefined || a.Requests != 3 || a.Tokens != 450 {
				t.Fatalf("merged Unattributed account = %+v, want req=3 tok=450 cost=%.9f defined=true", a, blankCost)
			}
		case acctUnicode:
			if a.Cost == nil || !closeFloat(*a.Cost, *unicodeRow.Cost) || a.CostKnown != unicodeRow.CostKnown || a.CostDefined != unicodeRow.CostDefined || a.Requests != unicodeRow.Requests || a.Tokens != unicodeRow.TotalTokens {
				t.Fatalf("U+00A0 account = %+v, want endpoint match %+v", a, unicodeRow)
			}
		case acctExact:
			if a.Cost == nil || !closeFloat(*a.Cost, *exactRow.Cost) || a.CostKnown != exactRow.CostKnown || a.CostDefined != exactRow.CostDefined || a.Requests != exactRow.Requests || a.Tokens != exactRow.TotalTokens {
				t.Fatalf("exact account = %+v, want endpoint match %+v", a, exactRow)
			}
		case acctTrailing:
			if a.Cost == nil || !closeFloat(*a.Cost, *exactTrailingRow.Cost) || a.CostKnown != exactTrailingRow.CostKnown || a.CostDefined != exactTrailingRow.CostDefined || a.Requests != exactTrailingRow.Requests || a.Tokens != exactTrailingRow.TotalTokens {
				t.Fatalf("trailing-space account = %+v, want endpoint match %+v", a, exactTrailingRow)
			}
		}
	}
	if !sawUnattributed || !closeFloat(unattributedCost, emptyCost) {
		t.Fatalf("unattributed account cost = %.9f present=%v, want %.9f", unattributedCost, sawUnattributed, emptyCost)
	}
	if mixedUnattributed != 1 || mixedLabels["Unattributed"] != 1 || mixedLabels[acctUnicode] != 1 || mixedLabels[acctExact] != 1 || mixedLabels[acctTrailing] != 1 {
		t.Fatalf("same-provider account grouping = %v, want one Unattributed + distinct keyed accounts", mixedLabels)
	}
	wire, err := json.Marshal(d.EndpointActivity)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "auth_index") || strings.Contains(string(wire), rawAuth) || strings.Contains(string(wire), exactAuth1) || strings.Contains(string(wire), unicodeAuth) {
		t.Fatalf("endpoint_activity wire leaked auth_index/raw auth: %s", wire)
	}
}

func TestDashboardEndpointExactProviderIdentityAndLabelCollision(t *testing.T) {
	restore := dashboardSetEndpointWireKeyForTest([]byte("test-endpoint-wire-key-provider-exact-0123456789"))
	defer restore()
	poolID := dashboardOpaqueEndpointID("provider\x00pool")
	poolSpaceID := dashboardOpaqueEndpointID("provider\x00pool ")
	if len(poolID) != 35 || !strings.HasPrefix(poolID, "ep-") || !isLowerHex(poolID[3:]) {
		t.Fatalf("pool endpoint_id = %q, want ep-<32 hex>", poolID)
	}
	if poolID == poolSpaceID {
		t.Fatalf("provider IDs collided: %q", poolID)
	}
	if got := dashboardOpaqueEndpointID("provider\x00pool "); got != poolSpaceID {
		t.Fatalf("trailing-space provider ID changed: %q vs %q", got, poolSpaceID)
	}
	// Empty/whitespace-only sentinel keeps legacy unknown mapping.
	emptyID := dashboardOpaqueEndpointID("")
	if got := dashboardOpaqueEndpointID("   "); got != emptyID || got != dashboardOpaqueEndpointID("unknown") {
		t.Fatalf("absent sentinels = %q/%q, want unknown", got, emptyID)
	}
	db := dashboardTestOpenDB(t, filepath.Join(t.TempDir(), "usage-records", "usage.db"))
	defer db.Close()
	ts := time.Now().Add(-time.Minute).UnixMilli()
	for _, ev := range []struct {
		provider, auth string
		input, output  int64
	}{
		{"pool", "pool-auth-a", 100, 20},
		{"pool ", "pool-auth-b", 300, 40},
	} {
		if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,?,?,?,?,?,?)`,
			ts, ev.provider, "model-priced", ev.auth, ev.input, ev.output, ev.input+ev.output); err != nil {
			t.Fatal(err)
		}
	}
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), db, ts-1000, time.Now().UnixMilli(), quotaConfig{}, nil, d); err != nil {
		t.Fatal(err)
	}
	if len(d.EndpointActivity) != 2 {
		t.Fatalf("provider rows = %d (%+v), want 2", len(d.EndpointActivity), d.EndpointActivity)
	}
	rowPool := findEndpointRow(d.EndpointActivity, "pool", "pool-auth-a")
	rowPoolSpace := findEndpointRow(d.EndpointActivity, "pool ", "pool-auth-b")
	if rowPool == nil || rowPoolSpace == nil {
		t.Fatalf("exact provider rows missing: %+v/%+v", rowPool, rowPoolSpace)
	}
	if rowPool.Requests != 1 || rowPool.TotalTokens != 120 || rowPoolSpace.Requests != 1 || rowPoolSpace.TotalTokens != 340 {
		t.Fatalf("provider totals changed: %+v/%+v", rowPool, rowPoolSpace)
	}
	if rowPool.EndpointID != poolID || rowPoolSpace.EndpointID != poolSpaceID || rowPool.EndpointID == rowPoolSpace.EndpointID {
		t.Fatalf("endpoint IDs = %q/%q, want %q/%q", rowPool.EndpointID, rowPoolSpace.EndpointID, poolID, poolSpaceID)
	}
	if rowPool.CredentialID != dashboardCredentialWireID("pool-auth-a") || rowPoolSpace.CredentialID != dashboardCredentialWireID("pool-auth-b") || rowPool.CredentialID == rowPoolSpace.CredentialID {
		t.Fatalf("credential correlations = %q/%q", rowPool.CredentialID, rowPoolSpace.CredentialID)
	}
	if rowPool.Account != dashboardAccountLabel("pool-auth-a") || rowPoolSpace.Account != dashboardAccountLabel("pool-auth-b") || rowPool.Account == rowPoolSpace.Account {
		t.Fatalf("account correlations = %q/%q", rowPool.Account, rowPoolSpace.Account)
	}
	if rowPool.Endpoint == rowPoolSpace.Endpoint || rowPool.EndpointDiscriminator != rowPool.EndpointID || rowPoolSpace.EndpointDiscriminator != rowPoolSpace.EndpointID || !strings.HasSuffix(rowPool.Endpoint, rowPool.EndpointID) || !strings.HasSuffix(rowPoolSpace.Endpoint, rowPoolSpace.EndpointID) {
		t.Fatalf("labels not disambiguated: %+v/%+v", rowPool, rowPoolSpace)
	}
	wire, err := json.Marshal(d.EndpointActivity)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "auth_index") || strings.Contains(string(wire), "pool-auth-a") || strings.Contains(string(wire), "pool-auth-b") {
		t.Fatalf("endpoint_activity wire leaked auth_index/raw auth: %s", wire)
	}
}

// TestDashboardEndpointActivityLargeAllPeriodBoundedHistory is the
// representative-scale regression for the bounded endpoint overlay: a large
// all-period history with many provider/auth/model rows and high-cardinality
// groups must complete under the history context, apply the shared cap and
// truncation count exactly, suppress removed synthesized providers, preserve
// configured zero-usage rows and outside history-only providers, and keep the
// existing summary/failure-breakdown diagnostics intact.
func TestDashboardEndpointActivityLargeAllPeriodBoundedHistory(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, 3))
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 1 || len(cfg.openaiGroups[0].keyIndices) != 3 {
		t.Fatalf("configured groups/indices = %+v, want one group with one active and two zero-usage keys", cfg.openaiGroups)
	}
	provider := cfg.openaiGroups[0].Provider
	activeAuth := cfg.openaiGroups[0].keyIndices[0]
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-priced', 2, 4, 0.5, 1, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, failure_status, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-time.Hour).UnixMilli()
	inserted := 0
	insertedTokens := int64(0)
	insertRow := func(provider, auth, model string, input, output int64, failed, status int) {
		t.Helper()
		if _, errExec := stmt.Exec(ts, failed, status, provider, model, auth, input, output, input+output); errExec != nil {
			t.Fatal(errExec)
		}
		inserted++
		insertedTokens += input + output
	}
	// Configured active credential usage (priced model only) alongside two idle
	// configured credentials.
	insertRow(provider, activeAuth, "model-priced", 1000, 500, 0, 0)
	insertRow(provider, activeAuth, "model-priced", 500, 250, 0, 0)
	const configuredActiveRequests = 2
	const configuredActiveTokens = 2250
	configuredActiveCost := (1500.0/1e6)*2 + (750.0/1e6)*4
	const externalProviders = 800 // x3 auths x2 models = 4800 rows / 2400 history-only groups
	const removedProviders = 1000 // x2 auths x2 models: suppressed before grouping
	proxyPricedCost := 0.0
	for p := 0; p < externalProviders; p++ {
		provider := fmt.Sprintf("external-%03d", p)
		if p == 0 {
			provider = "openai-compatibleproxy"
		}
		for a := 0; a < 3; a++ {
			auth := fmt.Sprintf("hist-auth-%03d-%02d", p, a)
			for m := 0; m < 2; m++ {
				modelName := "model-priced"
				if m == 1 {
					modelName = "model-unpriced"
					if (p+a)%2 == 1 {
						modelName = "model-free:free"
					}
				}
				input := int64(100 + p*3 + a*7 + m*2)
				if provider == "openai-compatibleproxy" {
					input += 1_000_000
				}
				failed, status := 0, 0
				if p == 7 && a == 0 && m == 0 {
					failed, status = 1, 503
				}
				insertRow(provider, auth, modelName, input, int64(10+m), failed, status)
				if provider == "openai-compatibleproxy" && modelName == "model-priced" {
					proxyPricedCost += float64(input)/1e6*2 + float64(int64(10+m))/1e6*4
				}
			}
		}
	}
	for p := 0; p < removedProviders; p++ {
		provider := fmt.Sprintf("openai-compatible-removed-%03d", p)
		for a := 0; a < 2; a++ {
			auth := fmt.Sprintf("removed-auth-%03d-%02d", p, a)
			for m := 0; m < 2; m++ {
				// Huge tokens ensure these would dominate the top rows if the
				// synthesized-provider filter were not pushed into SQL, while
				// staying below the proxy priced/unpriced/free model rows so
				// the capped model table still exercises all three.
				insertRow(provider, auth, "model-priced", 50_000+int64(p), int64(m), 0, 0)
			}
		}
	}
	for _, provider := range []string{"openai-compatibility", "codex"} {
		for m := 0; m < 2; m++ {
			insertRow(provider, "reserved-auth-"+provider, "model-priced", 900_000+int64(m), 1, 0, 0)
		}
	}
	if err = stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	if dashboardHistoryTimeout != 3*time.Second {
		t.Fatalf("production history deadline changed: %s, want 3s", dashboardHistoryTimeout)
	}
	origFactory, origBefore, origAfter := dashboardHistoryContextFactory, dashboardBeforeEndpointActivityHook, dashboardAfterFailureBreakdownHook
	var overlayStart, overlayEnd time.Time
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardBeforeEndpointActivityHook = origBefore
		dashboardAfterFailureBreakdownHook = origAfter
	})
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		// Run under the real production history budget constant, never a
		// widened test timeout.
		return context.WithTimeout(context.Background(), dashboardHistoryTimeout)
	}
	dashboardBeforeEndpointActivityHook = func() { overlayStart = time.Now() }
	dashboardAfterFailureBreakdownHook = func() { overlayEnd = time.Now() }

	serveStart := time.Now()
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	totalElapsed := time.Since(serveStart)
	if overlayStart.IsZero() || overlayEnd.IsZero() || overlayEnd.Before(overlayStart) {
		t.Fatalf("overlay timing hooks did not run: start=%v end=%v", overlayStart, overlayEnd)
	}
	overlayElapsed := overlayEnd.Sub(overlayStart)
	if d.Summary == nil {
		t.Fatal("all-period summary unexpectedly unavailable")
	}
	if d.Summary.Requests != int64(inserted) || d.Summary.Failed != 1 || d.Summary.Tokens != insertedTokens {
		t.Fatalf("summary = %+v, want %d requests / 1 failed / %d tokens", d.Summary, inserted, insertedTokens)
	}
	if len(d.Accounts) == 0 || len(d.Accounts) > 250 {
		t.Fatalf("accounts = %d, want nonempty capped account output", len(d.Accounts))
	}
	if len(d.Models) == 0 {
		t.Fatal("models unexpectedly empty")
	}
	if !hasFailureIssue(d.Issues, 503, 1) {
		t.Fatalf("failure breakdown diagnostic lost: %+v", d.Issues)
	}
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") {
			t.Fatalf("large bounded overlay unexpectedly degraded: %+v", d.Issues)
		}
		if strings.Contains(issue.Message, "request history is unavailable") {
			t.Fatalf("history read unexpectedly failed under large overlay: %+v", d.Issues)
		}
	}
	const historyGroups = externalProviders * 3 // 3 auths per provider => 2400 history-only groups
	wantTruncated := 3 + historyGroups - quotaMaxEndpointEntries
	if len(d.EndpointActivity) != quotaMaxEndpointEntries {
		t.Fatalf("endpoint rows = %d, want capped %d", len(d.EndpointActivity), quotaMaxEndpointEntries)
	}
	t.Logf("LARGE_HISTORY_PROOF events=%d history_groups=%d suppressed_synth_groups=%d configured_active=%d configured_zero=%d endpoint_rows=%d truncated=%d models=%d overlay_elapsed=%s total_elapsed=%s history_budget=%s",
		inserted, historyGroups, removedProviders*2, configuredActiveRequests, 2, len(d.EndpointActivity), d.EndpointActivityTruncated, len(d.Models), overlayElapsed, totalElapsed, dashboardHistoryTimeout)
	if d.EndpointActivityTruncated != wantTruncated {
		t.Fatalf("endpoint_activity_truncated = %d, want %d (suppressed synthesized groups must not count)", d.EndpointActivityTruncated, wantTruncated)
	}
	proxyRowCost := (1_000_100.0/1e6)*2 + (10.0/1e6)*4
	configuredCount, activeConfiguredCount, zeroConfiguredCount := 0, 0, 0
	for _, row := range d.EndpointActivity {
		switch {
		case row.Provider == "openai-compatible-bulk":
			configuredCount++
			switch {
			case row.Requests == configuredActiveRequests:
				activeConfiguredCount++
				if row.TotalTokens != configuredActiveTokens || row.Cost == nil || !closeFloat(*row.Cost, configuredActiveCost) || !row.CostKnown || !row.CostDefined || row.Status != "Enabled · usage only" || row.EndpointDiscriminator != "" {
					t.Fatalf("configured active row changed: %+v", row)
				}
			case row.Requests == 0:
				zeroConfiguredCount++
				if row.TotalTokens != 0 || row.Cost != nil || row.CostKnown || !row.CostDefined || row.Status != "Enabled · usage only" || row.EndpointDiscriminator != "" {
					t.Fatalf("configured zero-usage row changed: %+v", row)
				}
			default:
				t.Fatalf("unexpected configured credential row: %+v", row)
			}
		case row.Provider == "openai-compatibleproxy":
			if row.TotalTokens < 1_000_000 || row.HasQuota || row.Status != "Usage only · no config" || row.Requests != 2 {
				t.Fatalf("outside history-only proxy row lost/altered: %+v", row)
			}
		default:
			if !strings.HasPrefix(row.Provider, "external-") {
				t.Fatalf("unexpected provider row after filter/cap: %+v", row)
			}
		}
	}
	if configuredCount != 3 || activeConfiguredCount != 1 || zeroConfiguredCount != 2 {
		t.Fatalf("configured rows kept/active/zero = %d/%d/%d, want 3/1/2", configuredCount, activeConfiguredCount, zeroConfiguredCount)
	}
	var sawPricedModel, sawUnpricedModel, sawFreeModel, sawProxyPricedModel bool
	var proxyModelPricedCost float64
	for i := range d.Models {
		m := &d.Models[i]
		switch m.Model {
		case "model-priced":
			sawPricedModel = true
			if m.Cost == nil || !m.CostKnown || !m.CostDefined {
				t.Fatalf("model-priced row lost known/defined pricing: %+v", m)
			}
			if m.Provider == "openai-compatibleproxy" {
				sawProxyPricedModel = true
				proxyModelPricedCost = *m.Cost
			}
		case "model-unpriced":
			sawUnpricedModel = true
			if m.Cost == nil || *m.Cost != 0 || !m.CostKnown || m.CostDefined {
				t.Fatalf("model-unpriced row lost completeness marker: %+v", m)
			}
		case "model-free:free":
			sawFreeModel = true
			if m.Cost == nil || *m.Cost != 0 || !m.CostKnown || !m.CostDefined {
				t.Fatalf("model-free:free row lost defined-free pricing: %+v", m)
			}
		}
	}
	if !sawPricedModel || !sawUnpricedModel || !sawFreeModel || !sawProxyPricedModel || !closeFloat(proxyModelPricedCost, proxyPricedCost) {
		t.Fatalf("model pricing mix/completeness = priced:%v unpriced:%v free:%v proxy:%v cost=%.9f want %.9f", sawPricedModel, sawUnpricedModel, sawFreeModel, sawProxyPricedModel, proxyModelPricedCost, proxyPricedCost)
	}
	proxyRow := findEndpointRow(d.EndpointActivity, "openai-compatibleproxy", "hist-auth-000-00")
	if proxyRow == nil || proxyRow.Requests != 2 || proxyRow.TotalTokens < 1_000_000 || proxyRow.Cost == nil || !closeFloat(*proxyRow.Cost, proxyRowCost) || !proxyRow.CostKnown || proxyRow.CostDefined {
		t.Fatalf("outside prefix-neighbour provider openai-compatibleproxy row preserved/pricing mismatch: %+v", proxyRow)
	}
	for _, tc := range []struct{ provider, auth string }{
		{"openai-compatible-removed-000", "removed-auth-000-00"},
		{"openai-compatibility", "reserved-auth-openai-compatibility"},
		{"codex", "reserved-auth-codex"},
	} {
		if findEndpointRow(d.EndpointActivity, tc.provider, tc.auth) != nil {
			t.Fatalf("suppressed history row %s/%s leaked into endpoint_activity", tc.provider, tc.auth)
		}
	}
}

// TestDashboardEndpointNearCapConfiguredWithPopulatedHistoryPricing is the
// Release A near-cap regression: a configured generic key set just under the
// shared 256-row endpoint cap (224 active/idle keys) joins populated history
// with priced/unpriced/free models, blank/ASCII-whitespace Unattributed
// attribution, exact trailing-space auth variants and many history-only groups
// under the unchanged production 3s history deadline. It uses the existing
// history DB schema plus the production timestamp/provider indexes, and checks
// exact bounded selection/materialization, configured and history-only rows,
// truncation, model/account pricing completeness and raw-auth privacy.
func TestDashboardEndpointNearCapConfiguredWithPopulatedHistoryPricing(t *testing.T) {
	const configuredKeys = quotaMaxEndpointEntries - 32 // 224 configured, 32 slots left for history
	const historyGroups = 100
	const fillerGroups = historyGroups - 3 // blank/Unattributed + acct-1 + "acct-1 "
	const selectedHistory = quotaMaxEndpointEntries - configuredKeys
	const expectedEvents = 210
	const pricedInput, pricedOutput = int64(11960), int64(5980)
	costOf := func(input, output int64) float64 {
		return (float64(input)/1e6)*2 + (float64(output)/1e6)*4
	}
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
	provider := cfg.openaiGroups[0].Provider
	sortedAuths := append([]string(nil), cfg.openaiGroups[0].keyIndices...)
	sort.Strings(sortedAuths)
	unique := map[string]bool{}
	for _, auth := range sortedAuths {
		if unique[auth] {
			t.Fatalf("duplicate configured auth index %q", auth)
		}
		unique[auth] = true
	}

	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	// These mirror the production usage.db timestamp/provider indexes used by
	// the bounded history and overlay queries.
	if _, err := db.Exec(`CREATE INDEX idx_usage_events_timestamp ON usage_events(timestamp_ms DESC, id DESC);
		CREATE INDEX idx_usage_events_provider_nocase ON usage_events(provider COLLATE NOCASE, timestamp_ms DESC, id DESC);
		CREATE INDEX idx_usage_events_upstream ON usage_events(CASE WHEN TRIM(auth_index) != '' THEN 'auth:' || TRIM(auth_index) ELSE 'provider:' || TRIM(provider) END, timestamp_ms DESC, id DESC);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-priced', 2, 4, 0.5, 1, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-time.Hour).UnixMilli()
	var totalRequests, totalTokens int64
	var pricedRequests, pricedTokens, unpricedRequests, unpricedTokens, freeRequests, freeTokens int64
	insert := func(eventProvider, auth, model string, input, output int64) {
		t.Helper()
		insertEventWithAccount(t, db, ts, model, eventProvider, auth, input, output, 0, 0)
		totalRequests++
		totalTokens += input + output
		switch model {
		case "model-priced":
			pricedRequests++
			pricedTokens += input + output
		case "model-unpriced":
			unpricedRequests++
			unpricedTokens += input + output
		case "model-free:free":
			freeRequests++
			freeTokens += input + output
		}
	}
	// Five configured active credentials (priced, unpriced, free, mixed, priced);
	// the remaining 219 configured rows are healthy idle zero-usage rows.
	insert(provider, sortedAuths[0], "model-priced", 1000, 500)
	insert(provider, sortedAuths[0], "model-priced", 500, 250)
	insert(provider, sortedAuths[1], "model-unpriced", 100, 50)
	insert(provider, sortedAuths[2], "model-free:free", 80, 20)
	insert(provider, sortedAuths[3], "model-priced", 100, 50)
	insert(provider, sortedAuths[3], "model-unpriced", 10, 5)
	insert(provider, sortedAuths[4], "model-priced", 200, 100)

	// History-only provider with same-provider mixed attribution: empty and
	// ASCII-whitespace auth merge to Unattributed; exact/trailing-space auth
	// variants stay distinct. Production auth_index is NOT NULL, so NULL
	// coalescing remains covered by TestDashboardEndpointNullableAttributionPricingAndBounds.
	mixedProvider := "attrib-provider"
	emptyAuth, blankAuth, acctAuth, trailingAuth := "", " \t ", "acct-1", "acct-1 "
	insert(mixedProvider, emptyAuth, "model-priced", 1000, 500)
	insert(mixedProvider, emptyAuth, "model-priced", 500, 250)
	insert(mixedProvider, blankAuth, "model-unpriced", 100, 50)
	insert(mixedProvider, blankAuth, "model-unpriced", 70, 30)
	insert(mixedProvider, acctAuth, "model-priced", 300, 150)
	insert(mixedProvider, acctAuth, "model-priced", 200, 100)
	insert(mixedProvider, acctAuth, "model-priced", 100, 50)
	insert(mixedProvider, trailingAuth, "model-priced", 200, 100)
	insert(mixedProvider, trailingAuth, "model-priced", 100, 50)

	// 97 external history-only groups (2 events each) fill the remaining slots:
	// 29 are selected with the three special attrib-provider groups (32), while
	// 68 are omitted by the shared cap. They all remain in model/account analytics.
	for i := 0; i < fillerGroups; i++ {
		fillProvider := fmt.Sprintf("external-fill-%03d", i)
		fillAuth := fmt.Sprintf("fill-auth-%03d", i)
		insert(fillProvider, fillAuth, "model-priced", 40, 20)
		insert(fillProvider, fillAuth, "model-priced", 40, 20)
	}
	if totalRequests != expectedEvents || totalTokens != 18455 || pricedRequests != 205 || pricedTokens != 17940 || unpricedRequests != 4 || unpricedTokens != 415 || freeRequests != 1 || freeTokens != 100 {
		t.Fatalf("fixture totals req/tok=%d/%d priced=%d/%d unpriced=%d/%d free=%d/%d, want 210/18455, 205/17940, 4/415, 1/100",
			totalRequests, totalTokens, pricedRequests, pricedTokens, unpricedRequests, unpricedTokens, freeRequests, freeTokens)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	if dashboardHistoryTimeout != 3*time.Second {
		t.Fatalf("production history deadline changed: %s, want 3s", dashboardHistoryTimeout)
	}
	origFactory, origBefore, origAfter, origMaterialize := dashboardHistoryContextFactory, dashboardBeforeEndpointActivityHook, dashboardAfterFailureBreakdownHook, dashboardEndpointMaterializeHook
	var calls []string
	var overlayStart, overlayEnd time.Time
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardBeforeEndpointActivityHook = origBefore
		dashboardAfterFailureBreakdownHook = origAfter
		dashboardEndpointMaterializeHook = origMaterialize
	})
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), dashboardHistoryTimeout)
	}
	dashboardBeforeEndpointActivityHook = func() { overlayStart = time.Now() }
	dashboardAfterFailureBreakdownHook = func() { overlayEnd = time.Now() }
	dashboardEndpointMaterializeHook = func(materializeProvider, auth string) {
		calls = append(calls, materializeProvider+"\x00"+auth)
	}

	serveStart := time.Now()
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	totalElapsed := time.Since(serveStart)
	if overlayStart.IsZero() || overlayEnd.IsZero() || overlayEnd.Before(overlayStart) {
		t.Fatalf("overlay timing hooks did not run: start=%v end=%v", overlayStart, overlayEnd)
	}
	overlayElapsed := overlayEnd.Sub(overlayStart)
	if d.Summary == nil || d.Summary.Requests != expectedEvents || d.Summary.Tokens != 18455 || d.Summary.Failed != 0 {
		t.Fatalf("summary = %+v, want %d requests / 0 failed / 18455 tokens", d.Summary, expectedEvents)
	}
	if d.EndpointActivityUnavailable {
		t.Fatalf("endpoint activity unexpectedly unavailable: issues=%+v", d.Issues)
	}
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") || strings.Contains(issue.Message, "request history is unavailable") {
			t.Fatalf("near-cap overlay unexpectedly degraded: %+v", issue)
		}
	}
	const expectedTruncated = historyGroups - selectedHistory // 68 omitted history-only groups
	if len(d.EndpointActivity) != quotaMaxEndpointEntries || d.EndpointActivityTruncated != expectedTruncated {
		t.Fatalf("endpoint rows/truncated = %d/%d, want %d/%d", len(d.EndpointActivity), d.EndpointActivityTruncated, quotaMaxEndpointEntries, expectedTruncated)
	}
	if len(calls) != configuredKeys {
		t.Fatalf("configured materialization calls = %d, want exactly %d selected candidates", len(calls), configuredKeys)
	}
	for i, auth := range sortedAuths {
		if calls[i] != provider+"\x00"+auth {
			t.Fatalf("materialization order[%d] = %q, want %s/%s", i, calls[i], provider, auth)
		}
	}

	checkEndpoint := func(auth string, wantReq, wantTokens int64, wantCost float64, wantKnown, wantDefined bool) *dashboardEndpoint {
		t.Helper()
		row := findEndpointRow(d.EndpointActivity, provider, auth)
		if row == nil {
			t.Fatalf("configured row %s missing: %+v", auth, d.EndpointActivity)
		}
		if row.Requests != wantReq || row.TotalTokens != wantTokens || row.Cost == nil || !closeFloat(*row.Cost, wantCost) || row.CostKnown != wantKnown || row.CostDefined != wantDefined || row.Status != "Enabled · usage only" || row.HasQuota || row.QuotaVendor != "" || row.EndpointDiscriminator != "" {
			t.Fatalf("configured row %s = %+v, want req=%d tok=%d cost=%.9f known=%v defined=%v usage-only", auth, row, wantReq, wantTokens, wantCost, wantKnown, wantDefined)
		}
		return row
	}
	checkEndpoint(sortedAuths[0], 2, 2250, costOf(1500, 750), true, true)
	checkEndpoint(sortedAuths[1], 1, 150, 0, true, false)
	checkEndpoint(sortedAuths[2], 1, 100, 0, true, true)
	checkEndpoint(sortedAuths[3], 2, 165, costOf(100, 50), true, false)
	checkEndpoint(sortedAuths[4], 1, 300, costOf(200, 100), true, true)
	configuredCount, activeConfiguredCount, zeroConfiguredCount := 0, 0, 0
	for _, auth := range sortedAuths {
		row := findEndpointRow(d.EndpointActivity, provider, auth)
		if row == nil {
			t.Fatalf("configured credential %s missing from capped rows", auth)
		}
		configuredCount++
		if row.Requests == 0 {
			zeroConfiguredCount++
			if row.TotalTokens != 0 || row.Cost != nil || row.CostKnown || !row.CostDefined || row.Status != "Enabled · usage only" {
				t.Fatalf("configured idle row changed: %+v", row)
			}
		} else {
			activeConfiguredCount++
		}
	}
	if configuredCount != configuredKeys || activeConfiguredCount != 5 || zeroConfiguredCount != configuredKeys-5 {
		t.Fatalf("configured rows kept/active/idle = %d/%d/%d, want %d/5/%d", configuredCount, activeConfiguredCount, zeroConfiguredCount, configuredKeys, configuredKeys-5)
	}

	checkHistory := func(auth, wantProvider string, wantReq, wantTokens int64, wantCost float64, wantDefined bool) *dashboardEndpoint {
		t.Helper()
		row := findEndpointRow(d.EndpointActivity, wantProvider, auth)
		if row == nil {
			t.Fatalf("history row %s/%s missing: %+v", wantProvider, auth, d.EndpointActivity)
		}
		if row.Requests != wantReq || row.TotalTokens != wantTokens || row.Cost == nil || !closeFloat(*row.Cost, wantCost) || !row.CostKnown || row.CostDefined != wantDefined || row.Status != "Usage only · no config" || row.HasQuota {
			t.Fatalf("history row %s/%s = %+v, want req=%d tok=%d cost=%.9f defined=%v usage-only", wantProvider, auth, row, wantReq, wantTokens, wantCost, wantDefined)
		}
		return row
	}
	unattributedRow := checkHistory("", mixedProvider, 4, 2500, costOf(1500, 750), false)
	if unattributedRow.Account != "Unattributed" || unattributedRow.CredentialID != "" {
		t.Fatalf("unattributed history row = %+v, want Unattributed with empty credential_id", unattributedRow)
	}
	acctRow := checkHistory(acctAuth, mixedProvider, 3, 900, costOf(600, 300), true)
	trailingRow := checkHistory(trailingAuth, mixedProvider, 2, 450, costOf(300, 150), true)
	if acctRow.Account == trailingRow.Account || acctRow.CredentialID == trailingRow.CredentialID || acctRow.CredentialID != dashboardCredentialWireID(acctAuth) || trailingRow.CredentialID != dashboardCredentialWireID(trailingAuth) || acctRow.Account != dashboardAccountLabel(acctAuth) || trailingRow.Account != dashboardAccountLabel(trailingAuth) {
		t.Fatalf("exact/trailing auth rows collided or lost keyed identity: acct=%+v trailing=%+v", acctRow, trailingRow)
	}
	for i := 0; i < fillerGroups; i++ {
		fillProvider := fmt.Sprintf("external-fill-%03d", i)
		fillAuth := fmt.Sprintf("fill-auth-%03d", i)
		row := findEndpointRow(d.EndpointActivity, fillProvider, fillAuth)
		if i < selectedHistory-3 { // 29 fillers selected alongside 3 special groups
			if row == nil || row.Requests != 2 || row.TotalTokens != 120 || row.Cost == nil || !closeFloat(*row.Cost, costOf(80, 40)) || !row.CostKnown || !row.CostDefined || row.Status != "Usage only · no config" || row.HasQuota || row.CredentialID != dashboardCredentialWireID(fillAuth) || row.Account != dashboardAccountLabel(fillAuth) {
				t.Fatalf("selected filler row %d = %+v, want req=2 tok=120 defined priced usage-only", i, row)
			}
		} else if row != nil {
			t.Fatalf("truncated filler row %d unexpectedly present: %+v", i, row)
		}
	}
	historyOnlyCount := 0
	for _, row := range d.EndpointActivity {
		if row.Provider != provider {
			historyOnlyCount++
		}
	}
	if historyOnlyCount != selectedHistory {
		t.Fatalf("history-only rows kept = %d, want %d", historyOnlyCount, selectedHistory)
	}

	if len(d.Models) != 102 {
		t.Fatalf("models = %d, want 99 priced + 2 unpriced + 1 free", len(d.Models))
	}
	var pricedRows, unpricedRows, freeRows int
	var pricedReq, pricedTok, unpricedReq, unpricedTok, freeReq, freeTok int64
	var pricedCost, unpricedCost, freeCost float64
	for i := range d.Models {
		m := &d.Models[i]
		if m.Cost == nil || !m.CostKnown {
			t.Fatalf("model row lost known cost: %+v", m)
		}
		switch m.Model {
		case "model-priced":
			pricedRows++
			pricedReq += m.Requests
			pricedTok += m.Tokens
			pricedCost += *m.Cost
			if !m.CostDefined {
				t.Fatalf("model-priced row underdefined: %+v", m)
			}
		case "model-unpriced":
			unpricedRows++
			unpricedReq += m.Requests
			unpricedTok += m.Tokens
			unpricedCost += *m.Cost
			if m.CostDefined || *m.Cost != 0 {
				t.Fatalf("model-unpriced row changed: %+v", m)
			}
		case "model-free:free":
			freeRows++
			freeReq += m.Requests
			freeTok += m.Tokens
			freeCost += *m.Cost
			if !m.CostDefined || *m.Cost != 0 {
				t.Fatalf("model-free:free row changed: %+v", m)
			}
		default:
			t.Fatalf("unexpected model row: %+v", m)
		}
	}
	if pricedRows != 99 || pricedReq != pricedRequests || pricedTok != pricedTokens || !closeFloat(pricedCost, costOf(pricedInput, pricedOutput)) ||
		unpricedRows != 2 || unpricedReq != unpricedRequests || unpricedTok != unpricedTokens || !closeFloat(unpricedCost, 0) ||
		freeRows != 1 || freeReq != freeRequests || freeTok != freeTokens || !closeFloat(freeCost, 0) {
		t.Fatalf("model aggregates priced=%d/%d/%d/$%.9f unpriced=%d/%d/%d/$%.9f free=%d/%d/%d/$%.9f, want priced 99/205/17940/$%.9f, unpriced 2/4/415/$0, free 1/1/100/$0",
			pricedRows, pricedReq, pricedTok, pricedCost, unpricedRows, unpricedReq, unpricedTok, unpricedCost, freeRows, freeReq, freeTok, freeCost, costOf(pricedInput, pricedOutput))
	}

	if len(d.Accounts) != 105 {
		t.Fatalf("accounts = %d, want 5 active configured + 3 mixed + 97 filler = 105", len(d.Accounts))
	}
	findAccount := func(accountProvider, account string) *dashboardAccount {
		t.Helper()
		for i := range d.Accounts {
			if d.Accounts[i].Provider == accountProvider && d.Accounts[i].Account == account {
				return &d.Accounts[i]
			}
		}
		t.Fatalf("account %s/%s missing: %+v", accountProvider, account, d.Accounts)
		return nil
	}
	checkAccount := func(accountProvider, account string, wantReq, wantTokens int64, wantCost float64, wantDefined bool) {
		t.Helper()
		a := findAccount(accountProvider, account)
		if a.Requests != wantReq || a.Tokens != wantTokens || a.Cost == nil || !closeFloat(*a.Cost, wantCost) || !a.CostKnown || a.CostDefined != wantDefined {
			t.Fatalf("account %s/%s = %+v, want req=%d tok=%d cost=%.9f defined=%v", accountProvider, account, a, wantReq, wantTokens, wantCost, wantDefined)
		}
	}
	checkAccount(provider, dashboardAccountLabel(sortedAuths[0]), 2, 2250, costOf(1500, 750), true)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[1]), 1, 150, 0, false)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[2]), 1, 100, 0, true)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[3]), 2, 165, costOf(100, 50), false)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[4]), 1, 300, costOf(200, 100), true)
	checkAccount(mixedProvider, "Unattributed", 4, 2500, costOf(1500, 750), false)
	checkAccount(mixedProvider, dashboardAccountLabel(acctAuth), 3, 900, costOf(600, 300), true)
	checkAccount(mixedProvider, dashboardAccountLabel(trailingAuth), 2, 450, costOf(300, 150), true)
	// Unselected filler 96 still prices in account analytics; cap only limits endpoints.
	checkAccount("external-fill-096", dashboardAccountLabel("fill-auth-096"), 2, 120, costOf(80, 40), true)

	wire, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{`"auth_index"`, "fill-auth-000", "acct-1", sortedAuths[0]} {
		if strings.Contains(string(wire), leak) {
			t.Fatalf("dashboard JSON leaked raw auth/key value %q: %s", leak, wire)
		}
	}
	if overlayElapsed > dashboardHistoryTimeout {
		t.Fatalf("overlay elapsed %s exceeded unchanged production history budget %s", overlayElapsed, dashboardHistoryTimeout)
	}
	t.Logf("NEAR_CAP_PROOF configured_keys=%d configured_active=%d configured_idle=%d history_groups=%d selected_history=%d truncated=%d endpoint_rows=%d models=%d accounts=%d events=%d priced_requests=%d overlay_elapsed=%s total_elapsed=%s history_budget=%s",
		configuredKeys, activeConfiguredCount, zeroConfiguredCount, historyGroups, selectedHistory, expectedTruncated, len(d.EndpointActivity), len(d.Models), len(d.Accounts), expectedEvents, pricedRequests, overlayElapsed, totalElapsed, dashboardHistoryTimeout)
}

func dashboardCreateProductionUsageIndexes(t *testing.T, db *sql.DB) {
	t.Helper()
	// Exact DDL for the production usage.db indexes used by the bounded
	// history/overlay queries (read from production sqlite_master).
	if _, err := db.Exec(`CREATE INDEX idx_usage_events_timestamp ON usage_events(timestamp_ms DESC, id DESC);
		CREATE INDEX idx_usage_events_provider_nocase ON usage_events(provider COLLATE NOCASE, timestamp_ms DESC, id DESC);
		CREATE INDEX idx_usage_events_upstream ON usage_events(CASE WHEN TRIM(auth_index) != '' THEN 'auth:' || TRIM(auth_index) ELSE 'provider:' || TRIM(provider) END, timestamp_ms DESC, id DESC);`); err != nil {
		t.Fatal(err)
	}
}

func dashboardLogEndpointQueryPlan(t *testing.T, db *sql.DB, label string, q dashboardEndpointSQL) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+q.Query, q.Args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN %s: %v", label, err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	summary := strings.Join(parts, " | ")
	t.Logf("EXPLAIN_QUERY_PLAN %s: %s", label, summary)
	return summary
}

// TestDashboardEndpointNearCapProductionIndexedQueryPlans combines the
// near-cap 224 configured generic credentials with representative all-period
// history volume (4,004 history-only groups / 32,097 events), the exact
// production usage.db index DDL, and mixed priced/unpriced/free plus
// NULL/empty/ASCII-whitespace attribution. It asserts both configured and
// selected-key pricing joins preserve exact semantics under the unchanged 3s
// dashboard history deadline, and logs the production SQLite EXPLAIN QUERY
// PLAN summaries proving nonblank joins seek idx_usage_events_upstream while
// blank attribution safely uses the timestamp-index fallback.
func TestDashboardEndpointNearCapProductionIndexedQueryPlans(t *testing.T) {
	const configuredKeys = quotaMaxEndpointEntries - 32 // 224 configured, 32 slots for history
	const historyProviders = 8
	const historyAuthsPerProvider = 500
	const historyGroups = historyProviders * historyAuthsPerProvider // 4000 filler history groups
	const selectedHistory = quotaMaxEndpointEntries - configuredKeys // 32
	const fillerPerGroup = 8
	const selectedFiller = selectedHistory - 4 // 4 special groups: mixed blank/acct/trailing + NULL provider
	const totalEvents = 32097
	const totalTokens = int64(494550)
	costOf := func(input, output int64) float64 {
		return (float64(input)/1e6)*2 + (float64(output)/1e6)*4
	}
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
	provider := cfg.openaiGroups[0].Provider
	sortedAuths := append([]string(nil), cfg.openaiGroups[0].keyIndices...)
	sort.Strings(sortedAuths)
	unique := map[string]bool{}
	for _, auth := range sortedAuths {
		if unique[auth] {
			t.Fatalf("duplicate configured auth index %q", auth)
		}
		unique[auth] = true
	}

	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	t.Cleanup(func() { _ = db.Close() })
	// Production columns are NOT NULL; this fixture intentionally keeps only
	// provider/auth_index nullable to exercise COALESCE/CASE defenses for the
	// NULL/empty/whitespace attribution requirement while using the identical
	// production index DDL below.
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
	var inserted int64
	var tokens int64
	insert := func(eventProvider, auth any, model string, input, output int64) {
		if _, errExec := stmt.Exec(ts, eventProvider, model, auth, input, output, input+output); errExec != nil {
			t.Fatal(errExec)
		}
		inserted++
		tokens += input + output
	}
	// Five active configured keys (priced, unpriced, free, mixed, priced) plus
	// 219 healthy idle configured rows.
	for i := 0; i < 13; i++ {
		insert(provider, sortedAuths[0], "model-priced", 100, 50)
	}
	for i := 0; i < 12; i++ {
		insert(provider, sortedAuths[1], "model-unpriced", 100, 50)
	}
	for i := 0; i < 11; i++ {
		insert(provider, sortedAuths[2], "model-free:free", 100, 50)
	}
	for i := 0; i < 6; i++ {
		insert(provider, sortedAuths[3], "model-priced", 100, 50)
	}
	for i := 0; i < 4; i++ {
		insert(provider, sortedAuths[3], "model-unpriced", 100, 50)
	}
	for i := 0; i < 9; i++ {
		insert(provider, sortedAuths[4], "model-priced", 100, 50)
	}
	// Same-provider mixed attribution: NULL/empty/ASCII-blank merge to one
	// Unattributed group; exact and trailing-space acct values stay distinct.
	mixedProvider := "attrib-provider"
	acctAuth, trailingAuth := "acct-1", "acct-1 "
	for i := 0; i < 4; i++ {
		insert(mixedProvider, nil, "model-priced", 100, 50)
	}
	for i := 0; i < 4; i++ {
		insert(mixedProvider, "", "model-priced", 100, 50)
	}
	for i := 0; i < 4; i++ {
		insert(mixedProvider, " \t ", "model-unpriced", 100, 50)
	}
	for i := 0; i < 11; i++ {
		insert(mixedProvider, acctAuth, "model-priced", 100, 50)
	}
	for i := 0; i < 10; i++ {
		insert(mixedProvider, trailingAuth, "model-priced", 100, 50)
	}
	// NULL provider/NULL auth is its own coalesced history-only group.
	for i := 0; i < 8; i++ {
		insert(nil, nil, "model-priced", 100, 50)
	}
	insert(nil, nil, "model-unpriced", 100, 50)
	// 4,000 filler history-only groups, each with 8 events: 32,000 events.
	for p := 0; p < historyProviders; p++ {
		fillProvider := fmt.Sprintf("external-fill-%03d", p)
		for a := 0; a < historyAuthsPerProvider; a++ {
			fillAuth := fmt.Sprintf("fill-auth-%03d-%03d", p, a)
			for i := 0; i < fillerPerGroup; i++ {
				insert(fillProvider, fillAuth, "model-priced", 10, 5)
			}
		}
	}
	if err = stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if inserted != totalEvents || tokens != totalTokens {
		t.Fatalf("fixture inserted req/tokens = %d/%d, want %d/%d", inserted, tokens, totalEvents, totalTokens)
	}

	configuredKeyList := make([]dashboardEndpointKey, 0, configuredKeys)
	for _, auth := range sortedAuths {
		configuredKeyList = append(configuredKeyList, dashboardEndpointKey{Provider: provider, AuthIndex: dashboardAttributionAuthIndex(auth)})
	}
	selectedHistoryKeys := []dashboardEndpointKey{
		{Provider: mixedProvider, AuthIndex: ""},
		{Provider: mixedProvider, AuthIndex: acctAuth},
		{Provider: mixedProvider, AuthIndex: trailingAuth},
		{Provider: "", AuthIndex: ""},
	}
	for i := 0; i < selectedFiller; i++ {
		selectedHistoryKeys = append(selectedHistoryKeys, dashboardEndpointKey{
			Provider:  "external-fill-000",
			AuthIndex: fmt.Sprintf("fill-auth-000-%03d", i),
		})
	}
	selectedKeyList := append(append([]dashboardEndpointKey(nil), configuredKeyList...), selectedHistoryKeys...)
	planSince, planUntil := ts, ts+1
	countPlans := dashboardEndpointCountQueries(configuredKeyList, planSince, planUntil)
	pricePlans := dashboardEndpointPricingQueries(selectedKeyList, planSince, planUntil)
	if len(countPlans) != 1 || len(pricePlans) != 2 {
		t.Fatalf("query plan split = count:%d price:%d, want 1 indexed count and 2 pricing (indexed + blank-attribution fallback)", len(countPlans), len(pricePlans))
	}
	countPlan := dashboardLogEndpointQueryPlan(t, db, fmt.Sprintf("configured_count_keys=%d", len(configuredKeyList)), countPlans[0])
	priceIndexedPlan := dashboardLogEndpointQueryPlan(t, db, fmt.Sprintf("selected_pricing_indexed_keys=%d", len(selectedKeyList)-2), pricePlans[0])
	priceFallbackPlan := dashboardLogEndpointQueryPlan(t, db, "selected_pricing_blank_attribution_keys=2", pricePlans[1])
	historyList, historyCount := dashboardEndpointHistoryQueries(planSince, planUntil, selectedHistory)
	historyPlan := dashboardLogEndpointQueryPlan(t, db, fmt.Sprintf("history_candidates_limit=%d", selectedHistory), historyList)
	historyCountPlan := dashboardLogEndpointQueryPlan(t, db, "history_total_count", historyCount)
	if !strings.Contains(countPlan, "idx_usage_events_upstream") || !strings.Contains(priceIndexedPlan, "idx_usage_events_upstream") {
		t.Fatalf("indexed configured/selected pricing joins did not use production upstream index: count=%q price=%q", countPlan, priceIndexedPlan)
	}
	if !strings.Contains(historyPlan, "idx_usage_events_timestamp") || !strings.Contains(priceFallbackPlan, "idx_usage_events_timestamp") {
		t.Fatalf("history/blank-attribution plans did not use timestamp index: history=%q price_fallback=%q", historyPlan, priceFallbackPlan)
	}
	t.Logf("QUERY_PLAN_SUMMARY count_upstream=%v price_indexed_upstream=%v price_fallback_timestamp=%v price_fallback_upstream=%v history_timestamp=%v history_count_timestamp=%v",
		strings.Contains(countPlan, "idx_usage_events_upstream"),
		strings.Contains(priceIndexedPlan, "idx_usage_events_upstream"),
		strings.Contains(priceFallbackPlan, "idx_usage_events_timestamp"),
		strings.Contains(priceFallbackPlan, "idx_usage_events_upstream"),
		strings.Contains(historyPlan, "idx_usage_events_timestamp"),
		strings.Contains(historyCountPlan, "idx_usage_events_timestamp"))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	if dashboardHistoryTimeout != 3*time.Second {
		t.Fatalf("production history deadline changed: %s, want 3s", dashboardHistoryTimeout)
	}
	origFactory, origBreakdown, origBefore, origAfter, origMaterialize := dashboardHistoryContextFactory, dashboardBeforeFailureBreakdownHook, dashboardBeforeEndpointActivityHook, dashboardAfterFailureBreakdownHook, dashboardEndpointMaterializeHook
	// Prove the production default context factory still binds the shared
	// history deadline to the unchanged 3s production budget, then keep that
	// exact factory for the heavy near-cap handler. The wrapper only records
	// the shared read start; deterministic cancellation tests cover fallback.
	defaultCtx, defaultCancel := origFactory()
	defaultDeadline, hasDefaultDeadline := defaultCtx.Deadline()
	remainingDefault := time.Until(defaultDeadline)
	defaultCancel()
	if !hasDefaultDeadline || remainingDefault <= dashboardHistoryTimeout/2 || remainingDefault > dashboardHistoryTimeout {
		t.Fatalf("production history context factory deadline = %v (has=%v, remaining=%s), want a bounded deadline within %s", defaultDeadline, hasDefaultDeadline, remainingDefault, dashboardHistoryTimeout)
	}
	var calls []string
	var historyStart, overlayStart, overlayEnd time.Time
	var historyCancel context.CancelFunc
	t.Cleanup(func() {
		if historyCancel != nil {
			historyCancel()
		}
		dashboardHistoryContextFactory = origFactory
		dashboardBeforeFailureBreakdownHook = origBreakdown
		dashboardBeforeEndpointActivityHook = origBefore
		dashboardAfterFailureBreakdownHook = origAfter
		dashboardEndpointMaterializeHook = origMaterialize
	})
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		historyStart = time.Now()
		ctx, cancel := origFactory()
		historyCancel = cancel
		return ctx, cancel
	}
	dashboardBeforeFailureBreakdownHook = nil
	dashboardBeforeEndpointActivityHook = func() { overlayStart = time.Now() }
	dashboardAfterFailureBreakdownHook = func() { overlayEnd = time.Now() }
	dashboardEndpointMaterializeHook = func(provider, auth string) {
		calls = append(calls, provider+"\x00"+auth)
	}
	serveStart := time.Now()
	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	totalElapsed := time.Since(serveStart)
	if historyStart.IsZero() || overlayStart.IsZero() || overlayEnd.IsZero() || overlayEnd.Before(overlayStart) {
		t.Fatalf("history/overlay timing hooks did not run: history=%v start=%v end=%v total=%s issues=%+v", historyStart, overlayStart, overlayEnd, totalElapsed, d.Issues)
	}
	historyElapsed := time.Since(historyStart)
	overlayElapsed := overlayEnd.Sub(overlayStart)
	if historyElapsed > dashboardHistoryTimeout {
		t.Fatalf("near-cap shared history read elapsed %s exceeded unchanged production budget %s (issues=%+v)", historyElapsed, dashboardHistoryTimeout, d.Issues)
	}
	if d.Summary == nil || d.Summary.Requests != totalEvents || d.Summary.Tokens != totalTokens || d.Summary.Failed != 0 {
		t.Fatalf("summary = %+v, want %d requests / 0 failed / %d tokens", d.Summary, totalEvents, totalTokens)
	}
	if d.EndpointActivityUnavailable {
		t.Fatalf("endpoint activity unexpectedly unavailable: issues=%+v", d.Issues)
	}
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") || strings.Contains(issue.Message, "request history is unavailable") {
			t.Fatalf("near-cap indexed overlay unexpectedly degraded: %+v", issue)
		}
	}
	const expectedHistoryGroups = 4 + historyGroups
	const expectedTruncated = expectedHistoryGroups - selectedHistory // 3972 omitted history-only groups
	if len(d.EndpointActivity) != quotaMaxEndpointEntries || d.EndpointActivityTruncated != expectedTruncated {
		t.Fatalf("endpoint rows/truncated = %d/%d, want %d/%d", len(d.EndpointActivity), d.EndpointActivityTruncated, quotaMaxEndpointEntries, expectedTruncated)
	}
	if len(calls) != configuredKeys {
		t.Fatalf("configured materialization calls = %d, want exactly %d selected candidates", len(calls), configuredKeys)
	}
	for i, auth := range sortedAuths {
		if calls[i] != provider+"\x00"+auth {
			t.Fatalf("materialization order[%d] = %q, want %s/%s", i, calls[i], provider, auth)
		}
	}
	checkConfigured := func(auth string, wantReq, wantTokens int64, wantCost float64, wantKnown, wantDefined bool) *dashboardEndpoint {
		t.Helper()
		row := findEndpointRow(d.EndpointActivity, provider, auth)
		if row == nil {
			t.Fatalf("configured row %s missing", auth)
		}
		if row.Requests != wantReq || row.TotalTokens != wantTokens || row.Cost == nil || !closeFloat(*row.Cost, wantCost) || row.CostKnown != wantKnown || row.CostDefined != wantDefined || row.Status != "Enabled · usage only" || row.HasQuota || row.QuotaVendor != "" || row.EndpointDiscriminator != "" || row.CredentialID != dashboardCredentialWireID(auth) {
			t.Fatalf("configured row %s = %+v, want req=%d tok=%d cost=%.9f known=%v defined=%v usage-only", auth, row, wantReq, wantTokens, wantCost, wantKnown, wantDefined)
		}
		return row
	}
	checkConfigured(sortedAuths[0], 13, 1950, costOf(1300, 650), true, true)
	checkConfigured(sortedAuths[1], 12, 1800, 0, true, false)
	checkConfigured(sortedAuths[2], 11, 1650, 0, true, true)
	checkConfigured(sortedAuths[3], 10, 1500, costOf(600, 300), true, false)
	checkConfigured(sortedAuths[4], 9, 1350, costOf(900, 450), true, true)
	configuredCount, activeConfiguredCount, zeroConfiguredCount := 0, 0, 0
	for _, auth := range sortedAuths {
		row := findEndpointRow(d.EndpointActivity, provider, auth)
		if row == nil {
			t.Fatalf("configured credential %s missing from capped rows", auth)
		}
		configuredCount++
		if row.Requests == 0 {
			zeroConfiguredCount++
			if row.TotalTokens != 0 || row.Cost != nil || row.CostKnown || !row.CostDefined || row.Status != "Enabled · usage only" {
				t.Fatalf("configured idle row changed: %+v", row)
			}
		} else {
			activeConfiguredCount++
		}
	}
	if configuredCount != configuredKeys || activeConfiguredCount != 5 || zeroConfiguredCount != configuredKeys-5 {
		t.Fatalf("configured rows kept/active/idle = %d/%d/%d, want %d/5/%d", configuredCount, activeConfiguredCount, zeroConfiguredCount, configuredKeys, configuredKeys-5)
	}

	checkHistory := func(eventProvider, auth string, wantReq, wantTokens int64, wantCost float64, wantDefined bool) *dashboardEndpoint {
		t.Helper()
		row := findEndpointRow(d.EndpointActivity, eventProvider, auth)
		if row == nil {
			t.Fatalf("history row %q/%q missing", eventProvider, auth)
		}
		if row.Requests != wantReq || row.TotalTokens != wantTokens || row.Cost == nil || !closeFloat(*row.Cost, wantCost) || !row.CostKnown || row.CostDefined != wantDefined || row.Status != "Usage only · no config" || row.HasQuota || row.QuotaVendor != "" {
			t.Fatalf("history row %q/%q = %+v, want req=%d tok=%d cost=%.9f defined=%v usage-only", eventProvider, auth, row, wantReq, wantTokens, wantCost, wantDefined)
		}
		if auth == "" {
			if row.Account != "Unattributed" || row.CredentialID != "" {
				t.Fatalf("blank-attribution history row = %+v, want Unattributed/empty credential_id", row)
			}
		} else if row.CredentialID != dashboardCredentialWireID(auth) || row.Account != dashboardAccountLabel(auth) {
			t.Fatalf("keyed history row %s lost credential/account identity: %+v", auth, row)
		}
		return row
	}
	mixedBlankRow := checkHistory(mixedProvider, "", 12, 1800, costOf(800, 400), false)
	acctRow := checkHistory(mixedProvider, acctAuth, 11, 1650, costOf(1100, 550), true)
	trailingRow := checkHistory(mixedProvider, trailingAuth, 10, 1500, costOf(1000, 500), true)
	nullProviderRow := checkHistory("", "", 9, 1350, costOf(800, 400), false)
	if mixedBlankRow.CredentialID != "" || nullProviderRow.CredentialID != "" || acctRow.Account == trailingRow.Account || acctRow.CredentialID == trailingRow.CredentialID {
		t.Fatalf("mixed attribution identities changed: blank=%+v acct=%+v trailing=%+v null=%+v", mixedBlankRow, acctRow, trailingRow, nullProviderRow)
	}
	fillerCost := costOf(80, 40)
	for i := 0; i < selectedFiller; i++ {
		fillProvider := "external-fill-000"
		fillAuth := fmt.Sprintf("fill-auth-000-%03d", i)
		row := checkHistory(fillProvider, fillAuth, 8, 120, fillerCost, true)
		if row.Name != dashboardDisplayName(fillProvider) || row.EndpointID == "" || row.Endpoint == "" {
			t.Fatalf("selected filler row %d lost presentation/identity: %+v", i, row)
		}
	}
	if omitted := findEndpointRow(d.EndpointActivity, "external-fill-000", "fill-auth-000-028"); omitted != nil {
		t.Fatalf("truncated filler endpoint unexpectedly present: %+v", omitted)
	}
	if omitted := findEndpointRow(d.EndpointActivity, "external-fill-007", "fill-auth-007-499"); omitted != nil {
		t.Fatalf("late filler endpoint unexpectedly present: %+v", omitted)
	}
	historyOnlyCount := 0
	for _, row := range d.EndpointActivity {
		if row.Provider != provider {
			historyOnlyCount++
		}
	}
	if historyOnlyCount != selectedHistory {
		t.Fatalf("history-only rows kept = %d, want %d", historyOnlyCount, selectedHistory)
	}

	if len(d.Models) != 15 {
		t.Fatalf("models = %d, want 15 (11 priced, 3 unpriced, 1 free provider/model rows)", len(d.Models))
	}
	findModel := func(model, eventProvider string) *dashboardModel {
		t.Helper()
		for i := range d.Models {
			if d.Models[i].Model == model && d.Models[i].Provider == eventProvider {
				return &d.Models[i]
			}
		}
		t.Fatalf("model row %s/%s missing: %+v", model, eventProvider, d.Models)
		return nil
	}
	checkModel := func(model, eventProvider string, wantReq, wantTokens int64, wantCost float64, wantDefined bool) {
		t.Helper()
		m := findModel(model, eventProvider)
		if m.Requests != wantReq || m.Tokens != wantTokens || m.Cost == nil || !closeFloat(*m.Cost, wantCost) || !m.CostKnown || m.CostDefined != wantDefined {
			t.Fatalf("model %s/%s = %+v, want req=%d tok=%d cost=%.9f known=true defined=%v", model, eventProvider, m, wantReq, wantTokens, wantCost, wantDefined)
		}
	}
	checkModel("model-priced", provider, 28, 4200, costOf(2800, 1400), true)
	checkModel("model-unpriced", provider, 16, 2400, 0, false)
	checkModel("model-free:free", provider, 11, 1650, 0, true)
	checkModel("model-priced", mixedProvider, 29, 4350, costOf(2900, 1450), true)
	checkModel("model-unpriced", mixedProvider, 4, 600, 0, false)
	checkModel("model-priced", "", 8, 1200, costOf(800, 400), true)
	checkModel("model-unpriced", "", 1, 150, 0, false)
	fillerModelCost := costOf(40000, 20000)
	for p := 0; p < historyProviders; p++ {
		checkModel("model-priced", fmt.Sprintf("external-fill-%03d", p), 4000, 60000, fillerModelCost, true)
	}

	if len(d.Accounts) != 250 {
		t.Fatalf("accounts = %d, want 250 capped account rows", len(d.Accounts))
	}
	findAccount := func(accountProvider, account string) *dashboardAccount {
		t.Helper()
		for i := range d.Accounts {
			if d.Accounts[i].Provider == accountProvider && d.Accounts[i].Account == account {
				return &d.Accounts[i]
			}
		}
		t.Fatalf("account %q/%q missing: %+v", accountProvider, account, d.Accounts)
		return nil
	}
	checkAccount := func(accountProvider, account string, wantReq, wantTokens int64, wantCost float64, wantDefined bool) {
		t.Helper()
		a := findAccount(accountProvider, account)
		if a.Requests != wantReq || a.Tokens != wantTokens || a.Cost == nil || !closeFloat(*a.Cost, wantCost) || !a.CostKnown || a.CostDefined != wantDefined {
			t.Fatalf("account %q/%q = %+v, want req=%d tok=%d cost=%.9f known=true defined=%v", accountProvider, account, a, wantReq, wantTokens, wantCost, wantDefined)
		}
	}
	checkAccount(provider, dashboardAccountLabel(sortedAuths[0]), 13, 1950, costOf(1300, 650), true)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[1]), 12, 1800, 0, false)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[2]), 11, 1650, 0, true)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[3]), 10, 1500, costOf(600, 300), false)
	checkAccount(provider, dashboardAccountLabel(sortedAuths[4]), 9, 1350, costOf(900, 450), true)
	checkAccount(mixedProvider, "Unattributed", 12, 1800, costOf(800, 400), false)
	checkAccount(mixedProvider, dashboardAccountLabel(acctAuth), 11, 1650, costOf(1100, 550), true)
	checkAccount(mixedProvider, dashboardAccountLabel(trailingAuth), 10, 1500, costOf(1000, 500), true)
	checkAccount("", "Unattributed", 9, 1350, costOf(800, 400), false)
	checkAccount("external-fill-000", dashboardAccountLabel("fill-auth-000-000"), 8, 120, fillerCost, true)
	checkAccount("external-fill-000", dashboardAccountLabel("fill-auth-000-240"), 8, 120, fillerCost, true)

	wire, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{`"auth_index"`, "bulk-key-000", "fill-auth-000-000", "acct-1", sortedAuths[0]} {
		if strings.Contains(string(wire), leak) {
			t.Fatalf("dashboard JSON leaked raw auth/key value %q", leak)
		}
	}
	t.Logf("INDEXED_NEAR_CAP_PROOF configured_keys=%d configured_active=%d configured_idle=%d history_groups=%d selected_history=%d truncated=%d endpoint_rows=%d models=%d accounts=%d events=%d priced_cost=%.9f overlay_elapsed=%s history_elapsed=%s total_elapsed=%s history_budget=%s upstream_index_count=%v upstream_index_price=%v fallback_timestamp=%v",
		configuredKeys, activeConfiguredCount, zeroConfiguredCount, expectedHistoryGroups, selectedHistory, expectedTruncated,
		len(d.EndpointActivity), len(d.Models), len(d.Accounts), totalEvents, 1.306, overlayElapsed, historyElapsed, totalElapsed, dashboardHistoryTimeout,
		strings.Contains(countPlan, "idx_usage_events_upstream"), strings.Contains(priceIndexedPlan, "idx_usage_events_upstream"), strings.Contains(priceFallbackPlan, "idx_usage_events_timestamp"))
}

// TestDashboardOverlayTimeoutPreservesHistoryDiagnosticsAndTruncation forces
// the advisory endpoint overlay to fail after the failure breakdown and
// asserts that assembled summary/accounts/models/breakdown diagnostics and
// the initial configured-row truncation signaling all survive.
func TestDashboardOverlayTimeoutPreservesHistoryDiagnosticsAndTruncation(t *testing.T) {
	const keys = quotaMaxEndpointEntries + 44
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, keys))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	if _, err := db.Exec(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, failure_status, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,1,503,'external-503','model-priced','acct-503',100,50,150)`, nowMinus60s()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	origFactory, origAfter, origOverlay := dashboardHistoryContextFactory, dashboardAfterFailureBreakdownHook, dashboardBeforeEndpointActivityHook
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardAfterFailureBreakdownHook = origAfter
		dashboardBeforeEndpointActivityHook = origOverlay
	})
	var cancel context.CancelFunc
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		return ctx, cancel
	}
	dashboardAfterFailureBreakdownHook = nil
	dashboardBeforeEndpointActivityHook = func() {
		if cancel != nil {
			cancel()
		}
	}

	d := decodeDashboard(t, serveManagementRequest(dashboardRequest("all")))
	if d.Summary == nil || d.Summary.Requests != 1 || d.Summary.Failed != 1 || d.Summary.Tokens != 150 {
		t.Fatalf("summary lost when overlay canceled: %+v", d.Summary)
	}
	if len(d.Accounts) != 1 || len(d.Models) != 1 {
		t.Fatalf("accounts/models lost when overlay canceled: accounts=%d models=%d", len(d.Accounts), len(d.Models))
	}
	if !hasFailureIssue(d.Issues, 503, 1) {
		t.Fatalf("failure breakdown diagnostic erased by overlay cancellation: %+v", d.Issues)
	}
	if len(d.EndpointActivity) != quotaMaxEndpointEntries {
		t.Fatalf("configured fallback rows = %d, want %d", len(d.EndpointActivity), quotaMaxEndpointEntries)
	}
	if !d.EndpointActivityUnavailable {
		t.Fatal("overlay timeout/cancellation did not set endpoint_activity_unavailable=true")
	}
	if d.EndpointActivityTruncated != keys-quotaMaxEndpointEntries {
		t.Fatalf("truncation signaling lost/changed on overlay failure: %d, want %d", d.EndpointActivityTruncated, keys-quotaMaxEndpointEntries)
	}
	for _, row := range d.EndpointActivity {
		if row.Provider != "openai-compatible-bulk" || row.Status != "Enabled · usage only" || row.Requests != 0 || row.TotalTokens != 0 {
			t.Fatalf("configured fallback row changed: %+v", row)
		}
	}
	sawOverlayWarning := false
	for _, issue := range d.Issues {
		if strings.Contains(issue.Message, "Endpoint activity is unavailable") {
			sawOverlayWarning = true
		}
		if strings.Contains(issue.Message, "request history is unavailable") {
			t.Fatalf("history unexpectedly marked unavailable: %+v", d.Issues)
		}
	}
	if !sawOverlayWarning {
		t.Fatalf("advisory overlay failure warning missing: %+v", d.Issues)
	}
}
