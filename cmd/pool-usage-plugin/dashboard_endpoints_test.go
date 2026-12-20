//go:build cgo

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dashboard_endpoints_test.go covers dynamic active-endpoint discovery:
// enabled config groups, usage-only providers, disabled suppression,
// active codex auth indices, cost/usage aggregates, prototype/delimiter
// safe keys, and the readQuotaConfig metadata snapshot (no credentials).

type endpointTestRow struct {
	provider  string
	authIndex string
	model     string
	input     int64
	output    int64
	cacheRead int64
	failed    int64
	canceled  int64
}

func endpointTestConfig(groups []quotaOpenAIGroup, codexIndices []string) quotaConfig {
	return quotaConfig{
		openaiGroups: groups,
		codexIndices: codexIndices,
	}
}

func endpointTestTX(t *testing.T, rows []endpointTestRow) *sql.Tx {
	t.Helper()
	db := testModelDB(t)
	now := time.Now().UnixMilli()
	for _, row := range rows {
		insertEventWithAccount(t, db, now-1000, row.model, row.provider, row.authIndex, row.input, row.output, row.cacheRead, 0)
		if row.failed != 0 || row.canceled != 0 {
			if _, err := db.Exec(`UPDATE usage_events SET failed=?, canceled=? WHERE rowid = (SELECT max(rowid) FROM usage_events WHERE provider=? AND auth_index=? AND model=?)`,
				row.failed, row.canceled, row.provider, row.authIndex, row.model); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := db.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES
		('m-priced', 2, 4, 0, 0, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func findEndpointRow(rows []dashboardEndpoint, provider, auth string) *dashboardEndpoint {
	credentialID := dashboardCredentialWireID(auth)
	for i := range rows {
		if rows[i].Provider != provider {
			continue
		}
		if credentialID != "" && rows[i].CredentialID == credentialID {
			return &rows[i]
		}
		if auth == "" && rows[i].CredentialID == "" && rows[i].AuthIndex == "" {
			return &rows[i]
		}
		if auth != "" && rows[i].AuthIndex == auth {
			return &rows[i]
		}
	}
	return nil
}

func endpointTestGroup(name, provider, baseURL, host, _ string, disabled bool, indices ...string) quotaOpenAIGroup {
	return quotaOpenAIGroup{
		Name:       name,
		Provider:   provider,
		BaseURL:    baseURL,
		Host:       host,
		Disabled:   disabled,
		IsGoat:     baseURL == quotaGoatConfigBaseURL,
		identity:   quotaOpenAIEndpointIdentity(provider, baseURL),
		keyIndices: append([]string(nil), indices...),
	}
}

func endpointTestWindow(vendor, window string, reportedKeys ...string) poolUsageWindow {
	auths := map[string]struct{}{}
	for _, key := range reportedKeys {
		if key != "" {
			auths[key] = struct{}{}
		}
	}
	return poolUsageWindow{
		Vendor:        vendor,
		Window:        window,
		Used:          0,
		Capacity:      100,
		Reported:      len(auths),
		Accounts:      len(auths),
		reportedAuths: auths,
	}
}

func endpointTestReportKey(group quotaOpenAIGroup, authIndex string) string {
	return poolUsageEndpointAuthKey(group.identity, authIndex)
}

func endpointTestCredentialFor(cfg quotaConfig, token string) (quotaGoatCredential, bool) {
	for _, cred := range cfg.goat {
		if cred.apiKey == token {
			return cred, true
		}
	}
	return quotaGoatCredential{}, false
}

func endpointTestGoatHandler(req *http.Request, email string, used, monthlyRemaining float64) *http.Response {
	switch req.URL.Path {
	case "/alpha/whoami":
		if req.URL.RawQuery != "limits=1" {
			return quotaTestResponse(http.StatusBadRequest, `{}`)
		}
		return quotaTestResponse(http.StatusOK, quotaTestGoatWhoami(email))
	case "/alpha/billing/subscriptions":
		return quotaTestResponse(http.StatusOK, quotaTestGoatSubscription)
	case "/alpha/billing/credits":
		return quotaTestResponse(http.StatusOK, quotaTestGoatCredits(used, 100, used*2, 200, monthlyRemaining))
	}
	return quotaTestResponse(http.StatusNotFound, `{}`)
}

func TestDashboardEndpointActivityActiveDisabledAndUsageOnly(t *testing.T) {
	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "openai-compatible-joe ai", authIndex: "acct-joe", model: "m-free:free", input: 1000, output: 100},
		{provider: "openai-compatible-joe ai", authIndex: "acct-joe-2", model: "m-priced", input: 2000, output: 200, failed: 1},
		{provider: "openai-compatible-ccd1", authIndex: "acct-ccd1", model: "m-priced", input: 500, output: 50},
		{provider: "codex", authIndex: "codex-1", model: "m-priced", input: 300, output: 30},
		{provider: "openai-compatible-old", authIndex: "acct-old", model: "m-priced", input: 700, output: 70},
		{provider: "external-unknown", authIndex: "acct-external", model: "m-priced", input: 200, output: 20},
		{provider: "openai-compatible-removed", authIndex: "acct-removed", model: "m-priced", input: 400, output: 40},
	})
	cfg := endpointTestConfig([]quotaOpenAIGroup{
		endpointTestGroup("CCD1", "openai-compatible-ccd1", "https://api.commandcode.ai/provider/v1", "api.commandcode.ai", "CommandCode", false, "acct-ccd1"),
		endpointTestGroup("Joe AI", "openai-compatible-joe ai", "https://cc.joeai.live/v1", "cc.joeai.live", "Joe Ai", false, "acct-joe", "acct-joe-2"),
		endpointTestGroup("Old Group", "openai-compatible-old", "https://api.commandcode.ai/provider/v1", "api.commandcode.ai", "CommandCode", true, "acct-old"),
	}, []string{"codex-1"})
	ccdGroup := cfg.openaiGroups[0]
	ccdWindow := endpointTestWindow("CommandCode", "5h", endpointTestReportKey(ccdGroup, "acct-ccd1"))
	ccdWindow.Reported = 1
	ccdWindow.Accounts = 1
	codexWindow := endpointTestWindow("Codex", "5h", poolUsageEndpointAuthKey(poolUsageCodexEndpointIdentity, "codex-1"))
	codexWindow.Reported = 1
	codexWindow.Accounts = 1

	d := &dashboardData{Windows: []poolUsageWindow{ccdWindow, codexWindow}}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	if len(d.EndpointActivity) != 5 {
		t.Fatalf("endpoint rows = %d, want 5 (disabled old and removed group suppressed): %+v", len(d.EndpointActivity), d.EndpointActivity)
	}
	joe1 := findEndpointRow(d.EndpointActivity, "openai-compatible-joe ai", "acct-joe")
	if joe1 == nil {
		t.Fatalf("missing Joe AI acct-joe: %+v", d.EndpointActivity)
	}
	if joe1.Name != "Joe AI" || joe1.Host != "cc.joeai.live" || joe1.HasQuota || joe1.QuotaVendor != "" {
		t.Errorf("Joe AI metadata = %+v", joe1)
	}
	if joe1.Status != "Enabled · usage only" {
		t.Errorf("Joe AI status = %q, want enabled/usage-only", joe1.Status)
	}
	if joe1.Requests != 1 || joe1.TotalTokens != 1100 || joe1.Cost == nil || !joe1.CostKnown || !joe1.CostDefined || *joe1.Cost != 0 {
		t.Errorf("Joe AI activity = %+v, want 1 request/1100 tokens/$0 defined", joe1)
	}
	joe2 := findEndpointRow(d.EndpointActivity, "openai-compatible-joe ai", "acct-joe-2")
	if joe2 == nil || joe2.Requests != 1 || joe2.Failed != 1 || joe2.TotalTokens != 2200 {
		t.Errorf("Joe AI second auth missing/wrong: %+v", joe2)
	}
	if joe2.Cost == nil || *joe2.Cost <= 0 || !joe2.CostDefined {
		t.Errorf("Joe AI priced cost = %v known=%v defined=%v, want >0 defined", joe2.Cost, joe2.CostKnown, joe2.CostDefined)
	}
	ccd1 := findEndpointRow(d.EndpointActivity, "openai-compatible-ccd1", "acct-ccd1")
	if ccd1 == nil || !ccd1.HasQuota || ccd1.QuotaVendor != "CommandCode" || ccd1.Status != "Enabled · quota" {
		t.Errorf("CCD1 quota metadata = %+v", ccd1)
	}
	codex := findEndpointRow(d.EndpointActivity, "codex", "codex-1")
	if codex == nil || !codex.HasQuota || codex.QuotaVendor != "Codex" || codex.Status != "Enabled · quota" {
		t.Errorf("codex quota metadata = %+v", codex)
	}
	unknown := findEndpointRow(d.EndpointActivity, "external-unknown", "acct-external")
	if unknown == nil || unknown.HasQuota || unknown.Status != "Usage only · no config" {
		t.Errorf("usage-only row = %+v", unknown)
	}
	if unknown.Name != "External Unknown" {
		t.Errorf("usage-only display name = %q, want External Unknown", unknown.Name)
	}
	if findEndpointRow(d.EndpointActivity, "openai-compatible-removed", "acct-removed") != nil {
		t.Error("removed openai-compatible group/auth with historical usage must be suppressed")
	}
	for i := range d.EndpointActivity {
		if d.EndpointActivity[i].Requests == 400 {
			t.Errorf("removed group usage leaked into row %+v", d.EndpointActivity[i])
		}
	}
	if findEndpointRow(d.EndpointActivity, "openai-compatible-old", "acct-old") != nil {
		t.Error("disabled config group with historical usage must be suppressed")
	}
	// The disabled group's 7 requests must not leak into any other row.
	for i := range d.EndpointActivity {
		if d.EndpointActivity[i].Requests == 7 {
			t.Errorf("disabled group usage leaked into row %+v", d.EndpointActivity[i])
		}
	}
}

func TestDashboardEndpointActivityZeroUsageEnabledAndInactiveCodex(t *testing.T) {
	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "codex", authIndex: "codex-2", model: "m-priced", input: 100, output: 10},
	})
	cfg := endpointTestConfig([]quotaOpenAIGroup{
		{Name: "Idle", Provider: "openai-compatible-idle", BaseURL: "https://example.test/v1", Host: "example.test"},
		{Name: "Idle GOAT", Provider: "openai-compatible-goatidle", BaseURL: "https://api.commandcode.ai/provider/v1", Host: "api.commandcode.ai", IsGoat: true},
		endpointTestGroup("Idle Keyed", "openai-compatible-idlekeyed", "https://idlekeyed.example/v1", "idlekeyed.example", "Idle Keyed", false, "idle-key-1"),
	}, []string{"codex-1"})

	codexWindow := endpointTestWindow("Codex", "5h", poolUsageEndpointAuthKey(poolUsageCodexEndpointIdentity, "codex-1"))
	codexWindow.Reported = 1
	codexWindow.Accounts = 1
	d := &dashboardData{Windows: []poolUsageWindow{codexWindow}}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	if findEndpointRow(d.EndpointActivity, "openai-compatible-idle", "") != nil {
		t.Errorf("keyless enabled group must not create an active row: %+v", d.EndpointActivity)
	}
	if findEndpointRow(d.EndpointActivity, "openai-compatible-goatidle", "") != nil {
		t.Errorf("keyless enabled GOAT group must not create an active row: %+v", d.EndpointActivity)
	}
	idle := findEndpointRow(d.EndpointActivity, "openai-compatible-idlekeyed", "idle-key-1")
	if idle == nil {
		t.Fatalf("missing zero-usage eligible enabled keyed group row: %+v", d.EndpointActivity)
	}
	if idle.Requests != 0 || idle.CostKnown || idle.Cost != nil {
		t.Errorf("idle row = %+v, want zero activity and unknown cost", idle)
	}
	if idle.Status != "Enabled · usage only" || idle.Name != "Idle Keyed" || idle.Host != "idlekeyed.example" {
		t.Errorf("idle keyed row = %+v", idle)
	}
	if findEndpointRow(d.EndpointActivity, "codex", "codex-2") != nil {
		t.Error("codex auth absent from the auth directory must be suppressed even with usage")
	}
	codexIdle := findEndpointRow(d.EndpointActivity, "codex", "codex-1")
	if codexIdle == nil {
		t.Fatalf("current zero-usage codex auth should appear as a configured endpoint: %+v", d.EndpointActivity)
	}
	if codexIdle.Requests != 0 || !codexIdle.HasQuota || codexIdle.QuotaVendor != "Codex" {
		t.Errorf("zero-usage codex row = %+v, want zero activity with reported Codex quota", codexIdle)
	}
	if d.EndpointActivityUnavailable {
		t.Errorf("healthy zero-usage overlay marked unavailable")
	}
}

func TestDashboardEndpointActivityNoDelimiterOrPrototypeCollisions(t *testing.T) {
	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "__proto__", authIndex: "a1", model: "m-priced", input: 10, output: 1},
		{provider: "constructor", authIndex: "a2", model: "m-priced", input: 20, output: 2},
		{provider: "P|Q", authIndex: "a3", model: "m-priced", input: 40, output: 4},
		{provider: "P", authIndex: "a4", model: "m-priced", input: 80, output: 8},
		{provider: "P|Q", authIndex: "a5", model: "m-priced", input: 5, output: 1},
	})
	cfg := endpointTestConfig(nil, nil)
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	if len(d.EndpointActivity) != 5 {
		t.Fatalf("rows = %d, want 5 distinct provider/auth keys: %+v", len(d.EndpointActivity), d.EndpointActivity)
	}
	want := map[string]int64{
		"__proto__\x00a1":   1,
		"constructor\x00a2": 1,
		"P|Q\x00a3":         1,
		"P\x00a4":           1,
		"P|Q\x00a5":         1,
	}
	for _, row := range d.EndpointActivity {
		key := row.Provider + "\x00" + row.AuthIndex
		if want[key] != row.Requests {
			t.Errorf("row %q/%q requests = %d, want %d", row.Provider, row.AuthIndex, row.Requests, want[key])
		}
	}
	tokens := map[string]int64{}
	for _, row := range d.EndpointActivity {
		tokens[row.Provider+"\x00"+row.AuthIndex] = row.TotalTokens
	}
	if tokens["P|Q\x00a3"] != 44 || tokens["P|Q\x00a5"] != 6 || tokens["P\x00a4"] != 88 {
		t.Errorf("delimiter/auth totals not distinct: %+v", tokens)
	}
	if findEndpointRow(d.EndpointActivity, "P|Q", "a3") == nil || findEndpointRow(d.EndpointActivity, "P|Q", "a5") == nil {
		t.Error("delimiter-bearing providers with different auth indices must stay distinct")
	}
}

func TestDashboardDisplayNameAndLabel(t *testing.T) {
	cases := map[string]string{
		"openai-compatible-joe ai": "Joe Ai",
		"openai-compatible-ccf1":   "Ccf1",
		"codex":                    "Codex",
		"__proto__":                "Proto",
		"":                         "Unknown",
		"openai-compatible-":       "Unknown",
	}
	for in, want := range cases {
		if got := dashboardDisplayName(in); got != want {
			t.Errorf("dashboardDisplayName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := dashboardEndpointLabel("Joe AI", "cc.joeai.live"); got != "Joe AI · cc.joeai.live" {
		t.Errorf("label with host = %q", got)
	}
	if got := dashboardEndpointLabel("Codex", ""); got != "Codex" {
		t.Errorf("label without host = %q", got)
	}
	if got := dashboardAccountLabel(""); got != "Unattributed" {
		t.Errorf("empty account label = %q", got)
	}
}

func TestReadQuotaConfigOpenAIMetadataNoCredentials(t *testing.T) {
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.yaml")
	configYAML := `openai-compatibility:
  - name: "CCD1"
    base-url: "https://api.commandcode.ai/provider/v1"
    api-key-entries:
      - api-key: "dummy-goat-key-should-not-be-stored"
  - name: "Joe AI"
    base-url: "https://cc.joeai.live/v1"
    api-key-entries:
      - api-key: "dummy-joe-key-should-not-be-stored"
  - name: "Old-Group"
    base-url: "https://api.commandcode.ai/provider/v1"
    disabled: true
    api-key-entries:
      - api-key: "dummy-old-key-should-not-be-stored"
auth-dir: ` + filepath.Join(root, "oauth") + "\n"
	if err := os.WriteFile(cfgPath, []byte(configYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(root, "oauth")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexAuth := map[string]any{
		"type":         "codex",
		"access_token": "dummy-codex-token",
		"account_id":   "codex-test",
		"disabled":     false,
	}
	raw, err := json.Marshal(codexAuth)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "codex-test.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 3 {
		t.Fatalf("openaiGroups = %d, want 3: %+v", len(cfg.openaiGroups), cfg.openaiGroups)
	}
	groups := map[string]quotaOpenAIGroup{}
	for _, group := range cfg.openaiGroups {
		groups[group.Provider] = group
	}
	joe, ok := groups["openai-compatible-joe ai"]
	if !ok || joe.Name != "Joe AI" || joe.Host != "cc.joeai.live" || joe.IsGoat || joe.Disabled {
		t.Errorf("Joe AI group = %+v", joe)
	}
	ccd1, ok := groups["openai-compatible-ccd1"]
	if !ok || !ccd1.IsGoat || ccd1.Host != "api.commandcode.ai" || ccd1.Disabled {
		t.Errorf("CCD1 group = %+v", ccd1)
	}
	old, ok := groups["openai-compatible-old-group"]
	if !ok || !old.Disabled || !old.IsGoat {
		t.Errorf("Old Group provider/key = %+v (present? %v)", old, ok)
	}
	if len(cfg.codexIndices) != 1 || cfg.codexIndices[0] == "" {
		t.Fatalf("codexIndices = %v, want one non-empty index", cfg.codexIndices)
	}
	if len(cfg.codex) != 1 || cfg.codex[0].index != cfg.codexIndices[0] {
		t.Errorf("codex credentials/indices mismatch: %d %v", len(cfg.codex), cfg.codexIndices)
	}
	// The snapshot must not contain the dummy secrets anywhere in its
	// observable metadata (the struct has no key fields; assert the wire
	// metadata strings do not echo them).
	for _, group := range cfg.openaiGroups {
		encoded, _ := json.Marshal(group)
		for _, secret := range []string{"dummy-goat-key", "dummy-joe-key", "dummy-old-key"} {
			if strings.Contains(string(encoded), secret) {
				t.Errorf("openai group metadata leaked credential material: %s", encoded)
			}
		}
	}
}

func TestDashboardEndpointDiscriminatorCredentialFree(t *testing.T) {
	for _, baseURL := range []string{
		"",
		"https://same.example/v1",
		"https://same.example:443/v1",
		"http://same.example:80/v1",
		"https://same.example/provider/v1",
		"not a valid url",
	} {
		if got := dashboardEndpointDiscriminator(baseURL); got != "" {
			t.Errorf("dashboardEndpointDiscriminator(%q) = %q, want empty for standard/default base", baseURL, got)
		}
	}
	checkOpaque := func(rawURL string) string {
		t.Helper()
		got := dashboardEndpointDiscriminator(rawURL)
		if len(got) != 35 || !strings.HasPrefix(got, "ep-") || !isLowerHex(got[3:]) {
			t.Fatalf("dashboardEndpointDiscriminator(%q) = %q, want opaque ep-<32 hex>", rawURL, got)
		}
		for _, leak := range []string{"same.example", "path", "sk-dum", "secret", "user", "pass", "token", "leak", "/", ":", "provider"} {
			if strings.Contains(got, leak) {
				t.Errorf("discriminator %q leaked raw path/credential/port text %q", got, leak)
			}
		}
		return got
	}
	secretClean := checkOpaque("https://same.example/provider/v1/sk-dum...path")
	secretDirty := checkOpaque("https://user:pass@same.example/provider/v1/sk-dum...path?token=leak#frag")
	if secretClean != secretDirty {
		t.Errorf("userinfo/query/fragment changed discriminator: %q vs %q", secretClean, secretDirty)
	}
	slash := checkOpaque("https://same.example/foo/bar")
	if got := checkOpaque("https://same.example/foo/bar/"); got != slash {
		t.Errorf("trailing slash canonical identity changed discriminator: %q vs %q", slash, got)
	}
	// Distinct full base identities that old raw-path normalization collapsed
	// must remain distinct opaque discriminators.
	distinct := map[string]string{
		"port-8000":         checkOpaque("https://same.example:8000/v1"),
		"port-9000":         checkOpaque("https://same.example:9000/v1"),
		"path-a":            checkOpaque("https://same.example/path-a"),
		"path-b":            checkOpaque("https://same.example/path-b"),
		"foo-slash":         slash,
		"foo-dash":          checkOpaque("https://same.example/foo-bar"),
		"secret-path-clean": secretClean,
		"secret-path-alt":   checkOpaque("https://same.example/provider/v1/sk-dum...path-2"),
	}
	seen := map[string]string{}
	for name, got := range distinct {
		if prev, dup := seen[got]; dup {
			t.Errorf("opaque discriminator collision between %s and %s: %q", prev, name, got)
		}
		seen[got] = name
	}
	if slash == distinct["foo-dash"] {
		t.Errorf("/foo/bar and /foo-bar share discriminator %q; full canonical identity must be hashed", slash)
	}
	if got := dashboardEndpointLabelWithDiscriminator("Same", "same.example", "ep-0123456789abcdef"); got != "Same · same.example · ep-0123456789abcdef" {
		t.Errorf("label with opaque discriminator = %q", got)
	}
}

func TestDashboardEndpointWireIDsKeyedAndCredentialFree(t *testing.T) {
	keyA := []byte("test-endpoint-wire-key-A-0123456789")
	restoreA := dashboardSetEndpointWireKeyForTest(keyA)
	defer restoreA()
	identity := "openai-compatibility\x00secret-group\x00https://same.example/provider/v1/sk-dum...path"
	first := dashboardOpaqueEndpointID(identity)
	if len(first) != 35 || !strings.HasPrefix(first, "ep-") || !isLowerHex(first[3:]) {
		t.Fatalf("endpoint_id = %q, want opaque ep-<32 hex>", first)
	}
	if got := dashboardOpaqueEndpointID(identity); got != first {
		t.Fatalf("same identity+key changed ID: %q vs %q", first, got)
	}
	if strings.Contains(first, "sk-dum") || strings.Contains(first, "/provider") || strings.Contains(first, "secret-group") {
		t.Fatalf("keyed endpoint ID leaked raw identity/path text: %q", first)
	}
	// Prove this is keyed and not the former unkeyed SHA-256 presentation.
	oldDigest := sha256.Sum256([]byte(identity))
	oldUnkeyed := fmt.Sprintf("ep-%x", oldDigest[:12])
	if first == oldUnkeyed {
		t.Fatalf("endpoint ID still equals the old unkeyed SHA-256 value %q", oldUnkeyed)
	}
	restoreB := dashboardSetEndpointWireKeyForTest([]byte("test-endpoint-wire-key-B-9876543210"))
	second := dashboardOpaqueEndpointID(identity)
	restoreB()
	if second == first {
		t.Fatalf("different HMAC keys produced the same endpoint ID %q", first)
	}
	if got := dashboardOpaqueEndpointID(identity); got != first {
		t.Fatalf("restoring key A did not restore stable ID: %q vs %q", first, got)
	}
	// Distinct full endpoint identities remain distinct under key A.
	port8000 := dashboardEndpointDiscriminator("https://same.example:8000/v1")
	port9000 := dashboardEndpointDiscriminator("https://same.example:9000/v1")
	pathA := dashboardEndpointDiscriminator("https://same.example/path-a")
	pathB := dashboardEndpointDiscriminator("https://same.example/path-b")
	slash := dashboardEndpointDiscriminator("https://same.example/foo/bar")
	dash := dashboardEndpointDiscriminator("https://same.example/foo-bar")
	ids := []string{port8000, port9000, pathA, pathB, slash, dash}
	seen := map[string]bool{}
	for _, id := range ids {
		if len(id) != 35 || !strings.HasPrefix(id, "ep-") || !isLowerHex(id[3:]) {
			t.Fatalf("discriminator = %q, want opaque ep-<32 hex>", id)
		}
		if seen[id] {
			t.Fatalf("distinct endpoint identity shared keyed discriminator %q", id)
		}
		seen[id] = true
	}
	if slash == dash || port8000 == port9000 || pathA == pathB {
		t.Fatalf("collision-similar identities were not separated: %v", ids)
	}
	// Wire credential/account identifiers are keyed, domain-separated,
	// stable within this key, and never the raw auth index or old unkeyed
	// 4-byte digest.
	rawAuth := "secret-auth-index-for-keyed-tests"
	credA := dashboardCredentialWireID(rawAuth)
	if len(credA) != 37 || !strings.HasPrefix(credA, "cred-") || !isLowerHex(credA[5:]) {
		t.Fatalf("credential_id = %q, want opaque cred-<32 hex>", credA)
	}
	if strings.Contains(credA, rawAuth) || credA == rawAuth {
		t.Fatalf("credential_id leaked raw auth index: %q", credA)
	}
	oldCredDigest := sha256.Sum256([]byte(rawAuth))
	if credA == fmt.Sprintf("cred-%x", oldCredDigest[:16]) || dashboardAccountLabel(rawAuth) == fmt.Sprintf("%x", oldCredDigest[:4]) {
		t.Fatalf("credential/account identifier still uses unkeyed SHA-256")
	}
	if got := dashboardCredentialWireID(rawAuth); got != credA {
		t.Fatalf("same key/auth changed credential_id: %q vs %q", got, credA)
	}
	acctA := dashboardAccountLabel(rawAuth)
	if len(acctA) != 32 || !isLowerHex(acctA) || strings.Contains(acctA, rawAuth) {
		t.Fatalf("account label = %q, want opaque 32-hex keyed label", acctA)
	}
	restoreCredB := dashboardSetEndpointWireKeyForTest([]byte("test-endpoint-wire-key-C-5555555555"))
	credB := dashboardCredentialWireID(rawAuth)
	acctB := dashboardAccountLabel(rawAuth)
	restoreCredB()
	if credB == credA || acctB == acctA {
		t.Fatalf("different HMAC keys produced stable credential/account identifiers: cred=%q acct=%q", credB, acctB)
	}
	if got := dashboardCredentialWireID(rawAuth); got != credA || dashboardAccountLabel(rawAuth) != acctA {
		t.Fatalf("restoring key A did not restore credential/account identifiers")
	}
}

func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func TestDashboardEndpointActivityProviderSuppressionNamespaceBoundary(t *testing.T) {
	// The synthesized provider namespace is exactly "openai-compatible-*"
	// plus the exact reserved key "openai-compatibility". The bare
	// "openai-compatible" string is not generated by CPA's
	// util.OpenAICompatibleProviderKey/config_auth_index; it is retained as
	// an outside name, as are prefix neighbours such as
	// "openai-compatibleproxy".
	for _, provider := range []string{"openai-compatible-removedgroup", "openai-compatible-x", "openai-compatibility", "OpenAI-Compatible-Removed"} {
		if !dashboardIsSynthesizedOpenAICompatProvider(provider) {
			t.Errorf("provider %q must be recognized as synthesized namespace", provider)
		}
		if !dashboardSuppressedHistoricalProvider(provider) {
			t.Errorf("provider %q must be suppressed as history-only", provider)
		}
	}
	for _, provider := range []string{"openai-compatible", "openai-compatibleproxy", "openai-compatible_proxy", "openai-compatibleproxy-v1", "codexproxy", "external-unknown", ""} {
		if dashboardIsSynthesizedOpenAICompatProvider(provider) {
			t.Errorf("provider %q is outside the synthesized namespace and must not be suppressed", provider)
		}
		if dashboardSuppressedHistoricalProvider(provider) {
			t.Errorf("provider %q is outside the suppressed history namespaces", provider)
		}
	}
	if !dashboardSuppressedHistoricalProvider("codex") {
		t.Error("unconfigured codex history must be suppressed")
	}
	if dashboardSuppressedHistoricalProvider("Codex") {
		t.Error("outside-case-safe check: existing behavior suppresses lowercase codex only")
	}

	tx := endpointTestTX(t, []endpointTestRow{
		{provider: "openai-compatible-kept", authIndex: "acct-kept", model: "m-priced", input: 100, output: 10},
		{provider: "openai-compatible-removedgroup", authIndex: "acct-removed", model: "m-priced", input: 200, output: 20},
		{provider: "openai-compatible-old", authIndex: "acct-old", model: "m-priced", input: 300, output: 30},
		{provider: "openai-compatible", authIndex: "acct-bare", model: "m-priced", input: 400, output: 40},
		{provider: "openai-compatibility", authIndex: "acct-default", model: "m-priced", input: 500, output: 50},
		{provider: "openai-compatibleproxy", authIndex: "acct-proxy", model: "m-priced", input: 600, output: 60},
		{provider: "openai-compatible-proxy", authIndex: "acct-hyphen-proxy", model: "m-priced", input: 700, output: 70},
		{provider: "openai-compatible_proxy", authIndex: "acct-underscore-proxy", model: "m-priced", input: 800, output: 80},
		{provider: "external-unknown", authIndex: "acct-external", model: "m-priced", input: 900, output: 90},
		{provider: "codex", authIndex: "codex-removed", model: "m-priced", input: 1000, output: 100},
		{provider: "Codex", authIndex: "acct-upper-codex", model: "m-priced", input: 1100, output: 110},
	})
	cfg := endpointTestConfig([]quotaOpenAIGroup{
		endpointTestGroup("Kept", "openai-compatible-kept", "https://kept.example/v1", "kept.example", "Kept", false, "acct-kept"),
	}, nil)
	d := &dashboardData{}
	if err := dashboardReadEndpointActivity(context.Background(), tx, nowMinus60s(), time.Now().UnixMilli(), cfg, d.Windows, d); err != nil {
		t.Fatal(err)
	}
	if len(d.EndpointActivity) != 6 {
		t.Fatalf("rows = %d, want 6 (kept configured + 1 bare exact outside + 4 outside namespace): %+v", len(d.EndpointActivity), d.EndpointActivity)
	}
	kept := findEndpointRow(d.EndpointActivity, "openai-compatible-kept", "acct-kept")
	if kept == nil || kept.Requests != 1 || kept.TotalTokens != 110 || kept.Status != "Enabled · usage only" {
		t.Errorf("configured kept row = %+v, want active usage-only with usage", kept)
	}
	for _, tc := range []struct {
		provider string
		auth     string
		tokens   int64
	}{
		{"openai-compatible", "acct-bare", 440},
		{"openai-compatibleproxy", "acct-proxy", 660},
		{"openai-compatible_proxy", "acct-underscore-proxy", 880},
		{"external-unknown", "acct-external", 990},
		{"Codex", "acct-upper-codex", 1210},
	} {
		row := findEndpointRow(d.EndpointActivity, tc.provider, tc.auth)
		if row == nil {
			t.Errorf("outside/legacy history row %s/%s was suppressed: %+v", tc.provider, tc.auth, d.EndpointActivity)
			continue
		}
		if row.Requests != 1 || row.TotalTokens != tc.tokens || row.HasQuota || row.Status != "Usage only · no config" {
			t.Errorf("outside history row %+v, want usage-only no-config 1 request / %d tokens", row, tc.tokens)
		}
	}
	for _, tc := range []struct{ provider, auth string }{
		{"openai-compatible-removedgroup", "acct-removed"},
		{"openai-compatible-old", "acct-old"},
		{"openai-compatibility", "acct-default"},
		{"openai-compatible-proxy", "acct-hyphen-proxy"},
		{"codex", "codex-removed"},
	} {
		if findEndpointRow(d.EndpointActivity, tc.provider, tc.auth) != nil {
			t.Errorf("suppressed history row %s/%s leaked into active endpoints", tc.provider, tc.auth)
		}
	}
}

// TestDashboardEndpointURLBoundaryAndIdleConfigured uses the real config
// reader/handler: malformed or hostless keyed base URLs must not gain active
// credential indices or healthy idle rows, while a valid idle generic endpoint
// stays discovered with keyed IDs, zero usage and usage-only/no-quota status.
func TestDashboardEndpointURLBoundaryAndIdleConfigured(t *testing.T) {
	for _, raw := range []string{
		"http://example.test:80:90/v1",
		"http://[::1/v1",
		"http://[::1]:80:90/v1",
		"http://2001:db8::1/v1",
		"http://example.test:65536/v1",
		"http://example.test:0/v1",
		"http://example.test:99999/v1",
		"http://example.test:/v1",
		"http://[fe80::1%25]:18081/v1",
		"http://[fe80::1%ethA]:18081/v1",
		"https://example..test/v1",
		"https://.example.com/v1",
		"https://example..com:8080/v1",
		"https://example.com../v1",
		"https://example.com。./v1",
		"https://bücher.example。。/v1",
		"https://bücher.example。./v1",
		"https://bücher.example。.:8080/v1",
		"https://。example.com/v1",
		"https://./v1",
		"https://-bad.example/v1",
		"https://bad-.example/v1",
		"https://" + strings.Repeat("a", 64) + ".example/v1",
		"https://" + strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 63) + "/v1",
		"https://exa_mple.example/v1",
		"https://bad-.example:8080/v1",
	} {
		if quotaEndpointBaseURLUsable(raw) {
			t.Fatalf("quotaEndpointBaseURLUsable(%q) = true, want false", raw)
		}
	}
	for _, raw := range []string{
		"http://127.0.0.1:18081/v1",
		"http://localhost:18081/v1",
		"http://example.com./v1",
		"https://bücher.example。/v1",
		"https://xn--bcher-kva.example./v1",
		"https://xn--bcher-kva.example/v1",
		"https://bücher.example/v1",
		"https://" + strings.Repeat("a", 63) + ".example/v1",
		"https://" + strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61) + "/v1",
		"http://[2001:db8::1]:18081/v1",
		"http://[2001:db8::1]/v1",
		"http://[::1]/v1",
		"http://[fe80::1%25ethA]:18081/v1",
		"https://example.test:443/v1",
	} {
		if !quotaEndpointBaseURLUsable(raw) {
			t.Fatalf("quotaEndpointBaseURLUsable(%q) = false, want true", raw)
		}
	}
	longLabel := strings.Repeat("a", 64)
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "BadPlain"
    base-url: "not-a-url"
    api-key-entries:
      - api-key: "invalid-plain-key"
  - name: "BadHostless"
    base-url: "http://"
    api-key-entries:
      - api-key: "invalid-hostless-key"
  - name: "BadEmptyHost"
    base-url: "http://:8080/v1"
    api-key-entries:
      - api-key: "invalid-emptyhost-key"
  - name: "BadRelative"
    base-url: "/v1"
    api-key-entries:
      - api-key: "invalid-relative-key"
  - name: "BadScheme"
    base-url: "ftp://valid.example/v1"
    api-key-entries:
      - api-key: "invalid-scheme-key"
  - name: "BadPortHigh"
    base-url: "http://valid.example:65536/v1"
    api-key-entries:
      - api-key: "invalid-port-high-key"
  - name: "BadPortZero"
    base-url: "http://valid.example:0/v1"
    api-key-entries:
      - api-key: "invalid-port-zero-key"
  - name: "BadPortMax"
    base-url: "http://valid.example:99999/v1"
    api-key-entries:
      - api-key: "invalid-port-max-key"
  - name: "BadMultiColon"
    base-url: "http://example.test:80:90/v1"
    api-key-entries:
      - api-key: "invalid-multicolon-key"
  - name: "BadMissingBracket"
    base-url: "http://[::1/v1"
    api-key-entries:
      - api-key: "invalid-bracket-key"
  - name: "BadBracketPort"
    base-url: "http://[::1]:80:90/v1"
    api-key-entries:
      - api-key: "invalid-bracketport-key"
  - name: "BadUnbracketIPv6"
    base-url: "http://2001:db8::1/v1"
    api-key-entries:
      - api-key: "invalid-unbracketipv6-key"
  - name: "BadEmptyZone"
    base-url: "http://[fe80::1%25]:18081/v1"
    api-key-entries:
      - api-key: "invalid-emptyzone-key"
  - name: "BadDoubleDot"
    base-url: "https://example..test/v1"
    api-key-entries:
      - api-key: "invalid-doubledot-key"
  - name: "BadLeadingDot"
    base-url: "https://.example.com/v1"
    api-key-entries:
      - api-key: "invalid-leadingdot-key"
  - name: "BadDoubleDotPort"
    base-url: "https://example..com:8080/v1"
    api-key-entries:
      - api-key: "invalid-doubledotport-key"
  - name: "BadRepeatedRootDot"
    base-url: "https://example.com../v1"
    api-key-entries:
      - api-key: "invalid-repeatedrootdot-key"
  - name: "BadMixedRootDot"
    base-url: "https://example.com。./v1"
    api-key-entries:
      - api-key: "invalid-mixedrootdot-key"
  - name: "BadIDNRepeatedRoot"
    base-url: "https://bücher.example。。/v1"
    api-key-entries:
      - api-key: "invalid-idnrepeatedroot-key"
  - name: "BadIDNMixedRootPort"
    base-url: "https://bücher.example。.:8080/v1"
    api-key-entries:
      - api-key: "invalid-idnmixedrootport-key"
  - name: "BadIDNLeadingRoot"
    base-url: "https://。example.com/v1"
    api-key-entries:
      - api-key: "invalid-idnleadingroot-key"
  - name: "BadLeadingHyphen"
    base-url: "https://-bad.example/v1"
    api-key-entries:
      - api-key: "invalid-leadinghyphen-key"
  - name: "BadTrailingHyphen"
    base-url: "https://bad-.example/v1"
    api-key-entries:
      - api-key: "invalid-trailinghyphen-key"
  - name: "BadLongLabel"
    base-url: "https://`+longLabel+`.example/v1"
    api-key-entries:
      - api-key: "invalid-longlabel-key"
  - name: "ValidIdle"
    base-url: "http://127.0.0.1:18081/v1"
    api-key-entries:
      - api-key: "valid-idle-key"
  - name: "ValidSingleLabel"
    base-url: "http://localhost:18081/v1"
    api-key-entries:
      - api-key: "valid-singlelabel-key"
  - name: "ValidZoneIdle"
    base-url: "http://[fe80::1%25ethA]:18081/v1"
    api-key-entries:
      - api-key: "valid-zone-idle-key"
  - name: "ValidNormalHost"
    base-url: "https://api.example.test:18081/v1"
    api-key-entries:
      - api-key: "valid-normalhost-key"
  - name: "ValidTrailingDot"
    base-url: "https://Example.COM./v1"
    api-key-entries:
      - api-key: "valid-trailingdot-key"
  - name: "ValidPunycode"
    base-url: "https://xn--bcher-kva.example/v1"
    api-key-entries:
      - api-key: "valid-punycode-key"
  - name: "ValidIDNRootDot"
    base-url: "https://bücher.example。/v1"
    api-key-entries:
      - api-key: "valid-idnrootdot-key"
  - name: "ValidPunyRootDot"
    base-url: "https://xn--bcher-kva.example./v1"
    api-key-entries:
      - api-key: "valid-punyrrootdot-key"
  - name: "ValidIPv6"
    base-url: "http://[2001:db8::1]:18081/v1"
    api-key-entries:
      - api-key: "valid-ipv6-key"
  - name: "ValidIPv6NoPort"
    base-url: "http://[2001:db8::1]/v1"
    api-key-entries:
      - api-key: "valid-ipv6-noport-key"
`)
	cfg, errRead := readQuotaConfig(cfgPath)
	if errRead != nil {
		t.Fatal(errRead)
	}
	invalidNames := map[string]bool{"BadPlain": true, "BadHostless": true, "BadEmptyHost": true, "BadRelative": true, "BadScheme": true, "BadPortHigh": true, "BadPortZero": true, "BadPortMax": true, "BadMultiColon": true, "BadMissingBracket": true, "BadBracketPort": true, "BadUnbracketIPv6": true, "BadEmptyZone": true, "BadDoubleDot": true, "BadLeadingDot": true, "BadDoubleDotPort": true, "BadRepeatedRootDot": true, "BadMixedRootDot": true, "BadIDNRepeatedRoot": true, "BadIDNMixedRootPort": true, "BadIDNLeadingRoot": true, "BadLeadingHyphen": true, "BadTrailingHyphen": true, "BadLongLabel": true}
	var validGroup *quotaOpenAIGroup
	validGroups := map[string]*quotaOpenAIGroup{}
	for i := range cfg.openaiGroups {
		group := &cfg.openaiGroups[i]
		if invalidNames[group.Name] {
			if len(group.keyIndices) != 0 {
				t.Fatalf("ineligible base group %q got active key indices: %+v", group.Name, group.keyIndices)
			}
			continue
		}
		switch group.Name {
		case "ValidIdle", "ValidSingleLabel", "ValidZoneIdle", "ValidNormalHost", "ValidTrailingDot", "ValidPunycode", "ValidIDNRootDot", "ValidPunyRootDot", "ValidIPv6", "ValidIPv6NoPort":
			validGroups[group.Name] = group
			if group.Name == "ValidIdle" {
				validGroup = group
			}
		}
	}
	if validGroup == nil || len(validGroup.keyIndices) != 1 || !poolUsageIDPattern.MatchString(validGroup.keyIndices[0]) {
		t.Fatalf("valid idle group = %+v, want one keyed active index", validGroup)
	}
	for _, name := range []string{"ValidIdle", "ValidSingleLabel", "ValidZoneIdle", "ValidNormalHost", "ValidTrailingDot", "ValidPunycode", "ValidIDNRootDot", "ValidPunyRootDot", "ValidIPv6", "ValidIPv6NoPort"} {
		group := validGroups[name]
		if group == nil || len(group.keyIndices) != 1 || !poolUsageIDPattern.MatchString(group.keyIndices[0]) {
			t.Fatalf("valid group %q = %+v, want one keyed active index", name, group)
		}
	}
	validKey := validGroup.keyIndices[0]
	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	if errClose := db.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow { return nil })
	resp := serveManagementRequest(dashboardRequest("all"))
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard status = %d body=%s", resp.StatusCode, resp.Body)
	}
	rawBody := string(resp.Body)
	d := decodeDashboard(t, resp)
	// Invalid repeated/mixed trailing separator groups must never materialize
	// an active keyed row/account, and their raw keys, bases, hosts and ports
	// must not leak into dashboard JSON.
	invalidLeakNames := []string{"BadRepeatedRootDot", "BadMixedRootDot", "BadIDNRepeatedRoot", "BadIDNMixedRootPort", "BadIDNLeadingRoot"}
	configLeaks := []string{
		`"auth_index"`,
		"invalid-repeatedrootdot-key", "invalid-mixedrootdot-key", "invalid-idnrepeatedroot-key", "invalid-idnmixedrootport-key", "invalid-idnleadingroot-key",
		"https://example.com../v1", "https://example.com。./v1", "https://bücher.example。。/v1", "https://bücher.example。./v1", "https://bücher.example。.:8080/v1", "https://。example.com/v1",
		"example.com..", "example.com。.", "bücher.example。。", "bücher.example。.", ":8080",
	}
	for _, name := range invalidLeakNames {
		for _, row := range d.EndpointActivity {
			if row.Name == name {
				t.Fatalf("ineligible separator group %q rendered as active row: %+v", name, row)
			}
		}
		for _, account := range d.Accounts {
			if strings.Contains(account.Provider, name) || strings.Contains(account.Account, name) {
				t.Fatalf("ineligible separator group %q rendered as account: %+v", name, account)
			}
		}
	}
	for _, leak := range configLeaks {
		if strings.Contains(rawBody, leak) {
			t.Fatalf("dashboard JSON leaked ineligible separator/config value %q: %s", leak, rawBody)
		}
	}
	if len(d.EndpointActivity) != 10 {
		t.Fatalf("active endpoint rows = %d, want 10 valid idle rows: %+v", len(d.EndpointActivity), d.EndpointActivity)
	}
	row := findEndpointRow(d.EndpointActivity, validGroup.Provider, validKey)
	if row == nil {
		t.Fatalf("valid idle row missing: %+v", d.EndpointActivity)
	}
	if row.Name != "ValidIdle" || row.Provider != validGroup.Provider || row.Host != "127.0.0.1" || !strings.HasPrefix(row.Endpoint, "ValidIdle · 127.0.0.1 · ep-") || row.Status != "Enabled · usage only" || row.HasQuota || row.QuotaVendor != "" || row.Requests != 0 || row.TotalTokens != 0 || !strings.HasPrefix(row.CredentialID, "cred-") || row.Account != dashboardAccountLabel(validKey) || !strings.HasPrefix(row.EndpointID, "ep-") || !strings.HasPrefix(row.EndpointDiscriminator, "ep-") {
		t.Fatalf("valid idle row = %+v, want keyed zero-usage usage-only row", row)
	}
	for _, name := range []string{"ValidIPv6", "ValidIPv6NoPort"} {
		group := validGroups[name]
		key := group.keyIndices[0]
		ipv6Row := findEndpointRow(d.EndpointActivity, group.Provider, key)
		if ipv6Row == nil {
			t.Fatalf("valid %s row missing: %+v", name, d.EndpointActivity)
		}
		if ipv6Row.Name != name || ipv6Row.Provider != group.Provider || ipv6Row.Host != "2001:db8::1" || !strings.HasPrefix(ipv6Row.Endpoint, name+" · 2001:db8::1") || ipv6Row.Status != "Enabled · usage only" || ipv6Row.HasQuota || ipv6Row.QuotaVendor != "" || ipv6Row.Requests != 0 || ipv6Row.TotalTokens != 0 || !strings.HasPrefix(ipv6Row.CredentialID, "cred-") || ipv6Row.Account != dashboardAccountLabel(key) || !strings.HasPrefix(ipv6Row.EndpointID, "ep-") {
			t.Fatalf("valid %s row = %+v, want keyed zero-usage usage-only row", name, ipv6Row)
		}
		if name == "ValidIPv6" && !strings.HasPrefix(ipv6Row.EndpointDiscriminator, "ep-") {
			t.Fatalf("valid IPv6 explicit-port row discriminator = %q, want ep- keyed discriminator", ipv6Row.EndpointDiscriminator)
		}
		if name == "ValidIPv6NoPort" && ipv6Row.EndpointDiscriminator != "" {
			t.Fatalf("valid bracket-only IPv6 standard /v1 row discriminator = %q, want empty", ipv6Row.EndpointDiscriminator)
		}
	}
	for _, tc := range []struct{ name, host string }{{"ValidSingleLabel", "localhost"}, {"ValidZoneIdle", "fe80::1%ethA"}, {"ValidNormalHost", "api.example.test"}} {
		group := validGroups[tc.name]
		key := group.keyIndices[0]
		row := findEndpointRow(d.EndpointActivity, group.Provider, key)
		if row == nil {
			t.Fatalf("valid %s row missing: %+v", tc.name, d.EndpointActivity)
		}
		if row.Name != tc.name || row.Provider != group.Provider || row.Host != tc.host || !strings.HasPrefix(row.Endpoint, tc.name+" · "+tc.host+" · ep-") || row.Status != "Enabled · usage only" || row.HasQuota || row.QuotaVendor != "" || row.Requests != 0 || row.TotalTokens != 0 || !strings.HasPrefix(row.CredentialID, "cred-") || row.Account != dashboardAccountLabel(key) || !strings.HasPrefix(row.EndpointID, "ep-") || !strings.HasPrefix(row.EndpointDiscriminator, "ep-") {
			t.Fatalf("valid %s row = %+v, want keyed zero-usage usage-only row preserving host %q", tc.name, row, tc.host)
		}
	}
	for _, tc := range []struct{ name, host string }{
		{"ValidTrailingDot", "example.com."},
		{"ValidPunycode", "xn--bcher-kva.example"},
		{"ValidIDNRootDot", "bücher.example。"},
		{"ValidPunyRootDot", "xn--bcher-kva.example."},
	} {
		group := validGroups[tc.name]
		key := group.keyIndices[0]
		row := findEndpointRow(d.EndpointActivity, group.Provider, key)
		if row == nil {
			t.Fatalf("valid %s row missing: %+v", tc.name, d.EndpointActivity)
		}
		if row.Name != tc.name || row.Provider != group.Provider || row.Host != tc.host || row.Endpoint != tc.name+" · "+tc.host || row.Status != "Enabled · usage only" || row.HasQuota || row.QuotaVendor != "" || row.Requests != 0 || row.TotalTokens != 0 || !strings.HasPrefix(row.CredentialID, "cred-") || row.Account != dashboardAccountLabel(key) || !strings.HasPrefix(row.EndpointID, "ep-") || row.EndpointDiscriminator != "" {
			t.Fatalf("valid %s row = %+v, want keyed zero-usage usage-only standard row preserving host %q", tc.name, row, tc.host)
		}
	}
	for _, invalidName := range []string{"BadPlain", "BadHostless", "BadEmptyHost", "BadRelative", "BadScheme", "BadPortHigh", "BadPortZero", "BadPortMax", "BadMultiColon", "BadMissingBracket", "BadBracketPort", "BadUnbracketIPv6", "BadEmptyZone", "BadDoubleDot", "BadLeadingDot", "BadDoubleDotPort", "BadRepeatedRootDot", "BadMixedRootDot", "BadIDNRepeatedRoot", "BadIDNMixedRootPort", "BadIDNLeadingRoot", "BadLeadingHyphen", "BadTrailingHyphen", "BadLongLabel"} {
		for _, existing := range d.EndpointActivity {
			if existing.Name == invalidName {
				t.Fatalf("ineligible group %q rendered as active row: %+v", invalidName, existing)
			}
		}
	}
}

// TestDashboardEndpointScopedIPv6ZoneCasePreserved proves scoped IPv6 zone
// identifiers are case-sensitive in endpoint identity and presentation. A zone
// in URL authority is percent-encoded as %25<zone> and becomes %<zone> after
// net/url's single unescape; canonicalization lowercases only the IPv6 address
// portion, preserves the zone bytes exactly, and does not double-unescape.
// The config uses the same group name/provider/base path/port for both groups
// (the endpoint identity bytes differ only in zone case); each group has its
// own API key so two distinct configured credential rows exist under the same
// synthesized provider instead of collapsing through duplicate auth indices.
func TestDashboardEndpointScopedIPv6ZoneCasePreserved(t *testing.T) {
	const rawUpper = "http://[FE80::1%25ethA]:18081/v1"
	const rawLower = "http://[FE80::1%25etha]:18081/v1"
	canonicalUpper := quotaCanonicalEndpointBase(rawUpper)
	canonicalLower := quotaCanonicalEndpointBase(rawLower)
	if canonicalUpper != "http://[fe80::1%ethA]:18081/v1" || canonicalLower != "http://[fe80::1%etha]:18081/v1" {
		t.Fatalf("zone canonicalization = %q / %q, want lowercased address with exact zone case", canonicalUpper, canonicalLower)
	}
	if canonicalUpper == canonicalLower {
		t.Fatalf("zone case folded into one canonical base: %q", canonicalUpper)
	}
	if got := quotaCanonicalEndpointBase("http://[FE80::1]:18081/v1"); got != "http://[fe80::1]:18081/v1" {
		t.Fatalf("non-zone IPv6 canonical base = %q, want lowercased address", got)
	}
	if got := quotaCanonicalEndpointBase("HTTP://Pool.Example:18081/v1"); got != "http://pool.example:18081/v1" {
		t.Fatalf("non-zone IPv4/host canonical base = %q, want lowercased host", got)
	}

	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, `config-version: 8
host: "127.0.0.1"
port: 8317
auth-dir: "`+filepath.ToSlash(authDir)+`"
openai-compatibility:
  - name: "Zone"
    base-url: "http://[fe80::1%25ethA]:18081/v1"
    api-key-entries:
      - api-key: "zone-key-a"
  - name: "Zone"
    base-url: "http://[fe80::1%25etha]:18081/v1"
    api-key-entries:
      - api-key: "zone-key-b"
`)
	cfg, err := readQuotaConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.openaiGroups) != 2 || len(cfg.goat) != 0 {
		t.Fatalf("zone groups = %+v (goat=%d), want 2 usage-only groups", cfg.openaiGroups, len(cfg.goat))
	}
	var groupUpper, groupLower *quotaOpenAIGroup
	for i := range cfg.openaiGroups {
		switch cfg.openaiGroups[i].Host {
		case "fe80::1%ethA":
			groupUpper = &cfg.openaiGroups[i]
		case "fe80::1%etha":
			groupLower = &cfg.openaiGroups[i]
		}
	}
	if groupUpper == nil || groupLower == nil {
		t.Fatalf("zone hosts lost case: %+v, want fe80::1%%ethA and fe80::1%%etha", cfg.openaiGroups)
	}
	if groupUpper.Provider != "openai-compatible-zone" || groupLower.Provider != groupUpper.Provider || groupUpper.Name != "Zone" || groupLower.Name != "Zone" || groupUpper.BaseURL == "" || groupLower.BaseURL == "" {
		t.Fatalf("zone same-provider metadata = %+v / %+v", groupUpper, groupLower)
	}
	if groupUpper.identity == groupLower.identity {
		t.Fatalf("zone-case groups collapsed to one endpoint identity: %q", groupUpper.identity)
	}
	if len(groupUpper.keyIndices) != 1 || len(groupLower.keyIndices) != 1 {
		t.Fatalf("zone key indices = %+v / %+v, want one each", groupUpper.keyIndices, groupLower.keyIndices)
	}
	keyUpper, keyLower := groupUpper.keyIndices[0], groupLower.keyIndices[0]
	if keyUpper == "" || keyLower == "" || keyUpper == keyLower {
		t.Fatalf("zone configured auth indices = %q / %q, want distinct", keyUpper, keyLower)
	}

	db := dashboardTestOpenDB(t, filepath.Join(root, "usage-records", "usage.db"))
	insertEventWithAccount(t, db, nowMinus60s(), "model-priced", groupUpper.Provider, keyUpper, 100, 11, 0, 0)
	insertEventWithAccount(t, db, nowMinus60s(), "model-priced", groupLower.Provider, keyLower, 200, 22, 0, 0)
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
	for _, leak := range []string{`"auth_index"`, "zone-key-a", "zone-key-b", "http://[fe80", "%25ethA", "%25etha", keyUpper, keyLower} {
		if strings.Contains(rawBody, leak) {
			t.Fatalf("dashboard JSON leaked raw key/base/auth value %q: %s", leak, rawBody)
		}
	}
	d := decodeDashboard(t, resp)
	if len(d.EndpointActivity) != 2 {
		t.Fatalf("zone endpoint rows = %d, want 2 distinct rows: %+v", len(d.EndpointActivity), d.EndpointActivity)
	}
	rowUpper := findEndpointRow(d.EndpointActivity, groupUpper.Provider, keyUpper)
	rowLower := findEndpointRow(d.EndpointActivity, groupLower.Provider, keyLower)
	if rowUpper == nil || rowLower == nil {
		t.Fatalf("zone rows missing: %+v", d.EndpointActivity)
	}
	if rowUpper.Host != "fe80::1%ethA" || rowLower.Host != "fe80::1%etha" {
		t.Fatalf("zone host labels folded case: %q / %q", rowUpper.Host, rowLower.Host)
	}
	if !strings.HasPrefix(rowUpper.EndpointID, "ep-") || !strings.HasPrefix(rowLower.EndpointID, "ep-") || rowUpper.EndpointID == rowLower.EndpointID {
		t.Fatalf("zone endpoint IDs collided/missing: %q / %q", rowUpper.EndpointID, rowLower.EndpointID)
	}
	if !strings.HasPrefix(rowUpper.EndpointDiscriminator, "ep-") || !strings.HasPrefix(rowLower.EndpointDiscriminator, "ep-") || rowUpper.EndpointDiscriminator == rowLower.EndpointDiscriminator {
		t.Fatalf("zone discriminators collided/missing: %q / %q", rowUpper.EndpointDiscriminator, rowLower.EndpointDiscriminator)
	}
	if !strings.HasPrefix(rowUpper.CredentialID, "cred-") || !strings.HasPrefix(rowLower.CredentialID, "cred-") || rowUpper.CredentialID == rowLower.CredentialID || rowUpper.CredentialID != dashboardCredentialWireID(keyUpper) || rowLower.CredentialID != dashboardCredentialWireID(keyLower) || rowUpper.Account != dashboardAccountLabel(keyUpper) || rowLower.Account != dashboardAccountLabel(keyLower) {
		t.Fatalf("zone credential/account identities changed: %+v / %+v", rowUpper, rowLower)
	}
	if !strings.Contains(rowUpper.Endpoint, "Zone · fe80::1%ethA") || !strings.Contains(rowLower.Endpoint, "Zone · fe80::1%etha") || rowUpper.Endpoint == rowLower.Endpoint {
		t.Fatalf("zone endpoint labels folded/collided: %q / %q", rowUpper.Endpoint, rowLower.Endpoint)
	}
	if rowUpper.Requests != 1 || rowUpper.TotalTokens != 111 || rowLower.Requests != 1 || rowLower.TotalTokens != 222 || rowUpper.Status != "Enabled · usage only" || rowLower.Status != "Enabled · usage only" || rowUpper.HasQuota || rowLower.HasQuota || rowUpper.QuotaVendor != "" || rowLower.QuotaVendor != "" {
		t.Fatalf("zone rows merged/altered: upper=%+v lower=%+v, want separate 111/222 usage-only rows", rowUpper, rowLower)
	}
	t.Logf("ZONE_CASE_PROOF canonical_upper=%q canonical_lower=%q rows=%d host_upper=%q host_lower=%q requests=%d/%d tokens=%d/%d",
		canonicalUpper, canonicalLower, len(d.EndpointActivity), rowUpper.Host, rowLower.Host, rowUpper.Requests, rowLower.Requests, rowUpper.TotalTokens, rowLower.TotalTokens)
}

func nowMinus60s() int64 { return time.Now().Add(-60 * time.Second).UnixMilli() }
