//go:build cgo

package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// dashboard_endpoints.go builds the dynamic active-endpoint list. Configured
// endpoint metadata (current enabled+keyed openai-compatibility groups and
// current codex auth indices) is derived from the CPA config snapshot
// independently of SQLite, so it survives a missing history DB or an
// advisory history-read failure. When usage history is available, observed
// activity for those current (provider, auth-index) keys is overlaid from
// usage_events; historical rows for removed/disabled/keyless auths remain in
// usage_events/analytics/aggregates only and never create active rows.
//
// Join identities are stable endpoint/config identity + auth index; display
// names and quota vendor labels are rendering data only. Per-auth quota
// backing comes only from credentials that actually reported a quota window
// (pool totals stay on the quota windows themselves, never copied per auth).

const (
	quotaMaxEndpointEntries = 256
	dashboardUnknownName    = "Unknown"
)

type dashboardEndpointKey struct {
	Provider  string
	AuthIndex string
}

type dashboardEndpointActivity struct {
	Requests        int64
	Failed          int64
	Canceled        int64
	TotalTokens     int64
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	Cost            float64
	CostKnown       bool
	CostDefined     bool
}

func (a *dashboardEndpointActivity) mergeCounts(other *dashboardEndpointActivity) {
	a.Requests += other.Requests
	a.Failed += other.Failed
	a.Canceled += other.Canceled
	a.TotalTokens += other.TotalTokens
	a.InputTokens += other.InputTokens
	a.OutputTokens += other.OutputTokens
	a.CacheReadTokens += other.CacheReadTokens
}

// dashboardReportedQuotaVendors maps stable (endpoint identity + auth index)
// report keys to the display quota vendor of the window(s) that auth actually
// reported. Vendor labels are never used as the join key.
func dashboardReportedQuotaVendors(windows []poolUsageWindow) map[string]string {
	reported := map[string]string{}
	for _, window := range windows {
		if window.Vendor == "" {
			continue
		}
		for authKey := range window.reportedAuths {
			if authKey != "" {
				reported[authKey] = window.Vendor
			}
		}
	}
	return reported
}

func dashboardConfiguredEndpointStatus(hasQuota, configured bool) string {
	return dashboardEndpointStatus(hasQuota, configured)
}

// dashboardIsSynthesizedOpenAICompatProvider reports whether a usage provider
// key is in CPA's synthesized OpenAI-compatible provider namespace. CPA's
// util.OpenAICompatibleProviderKey emits the exact reserved key
// "openai-compatibility" for unnamed/default groups and the
// "openai-compatible-<name>" namespace for named groups (the same exact pair
// config_auth_index recognizes). The bare "openai-compatible" string and
// arbitrary prefix neighbours such as "openai-compatibleproxy" are outside
// that generated namespace and remain visible as history-only providers.
func dashboardIsSynthesizedOpenAICompatProvider(provider string) bool {
	p := strings.ToLower(provider)
	return p == "openai-compatibility" || strings.HasPrefix(p, "openai-compatible-")
}

// dashboardSuppressedHistoricalProvider reports whether a history-only
// (provider, auth-index) group must not become an active endpoint row: the
// codex namespace and CPA's synthesized openai-compatible namespace are
// config-only, so any historical key not matching the current config is a
// removed/disabled/keyless auth and stays in aggregates only.
func dashboardSuppressedHistoricalProvider(provider string) bool {
	return provider == "codex" || dashboardIsSynthesizedOpenAICompatProvider(provider)
}

// dashboardHistoryOnlyProviderFilterSQL mirrors
// dashboardSuppressedHistoricalProvider for SQL-side filtering before any
// history-only endpoint candidate is grouped/materialized. It intentionally
// uses the exact reserved key plus the exact "openai-compatible-" prefix,
// never a broad "openai-compatible" prefix or the bare non-generated string.
const dashboardHistoryOnlyProviderFilterSQL = `(coalesce(provider,'') = 'codex' OR lower(coalesce(provider,'')) = 'openai-compatibility' OR lower(coalesce(provider,'')) LIKE 'openai-compatible-%')`

// dashboardAttributionAuthIndexSQL maps NULL/blank/ASCII-whitespace-only auth
// attribution to ” while preserving every nonempty value exactly. It is used
// mirror-identically in candidate SELECT/GROUP BY, count GROUP BY, configured
// and selected-key pricing JOINs, and Go-side keyed identifiers.
const dashboardAttributionAuthIndexSQL = `(CASE WHEN trim(coalesce(auth_index,''), char(9,10,11,12,13,32)) = '' THEN '' ELSE auth_index END)`
const dashboardAttributionAuthIndexAliasSQL = `(CASE WHEN trim(coalesce(e.auth_index,''), char(9,10,11,12,13,32)) = '' THEN '' ELSE e.auth_index END)`

// dashboardAttributionAuthIndex is the Go-side counterpart: blank/ASCII
// whitespace-only means off-wire Unattributed (""); every other auth index,
// including Unicode whitespace such as U+00A0, is an exact identifier and is
// never trimmed before HMAC/sorting/joining.
func dashboardAttributionAuthIndex(authIndex string) string {
	if strings.Trim(authIndex, "	\n\v\f\r ") == "" {
		return ""
	}
	return authIndex
}

// dashboardEndpointWireKeyMu guards the process-local HMAC key used for all
// endpoint wire IDs. The key is generated with crypto/rand at plugin init and
// is deliberately never logged, serialized, written to config, or exposed in
// dashboard JSON. It only correlates opaque IDs within this running core.
var dashboardEndpointWireKeyMu sync.Mutex
var dashboardEndpointWireKey []byte

func dashboardEnsureEndpointWireKey() []byte {
	dashboardEndpointWireKeyMu.Lock()
	defer dashboardEndpointWireKeyMu.Unlock()
	if len(dashboardEndpointWireKey) == 0 {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			// Entropy failure is not a recoverable display condition: fail
			// closed rather than emit guessable endpoint identifiers.
			panic("pooled-usage: crypto/rand unavailable for endpoint wire key")
		}
		dashboardEndpointWireKey = key
	}
	return dashboardEndpointWireKey
}

// dashboardSetEndpointWireKeyForTest is the only supported test injection
// point. Production code never calls it; the returned function restores the
// prior process key (including the lazily generated key) for subsequent tests.
func dashboardSetEndpointWireKeyForTest(key []byte) func() {
	dashboardEndpointWireKeyMu.Lock()
	old := append([]byte(nil), dashboardEndpointWireKey...)
	dashboardEndpointWireKey = append([]byte(nil), key...)
	dashboardEndpointWireKeyMu.Unlock()
	return func() {
		dashboardEndpointWireKeyMu.Lock()
		dashboardEndpointWireKey = append([]byte(nil), old...)
		dashboardEndpointWireKeyMu.Unlock()
	}
}

func dashboardKeyedHex(domain, identity string, size int) string {
	if size <= 0 {
		size = 16
	}
	if size > sha256.Size {
		size = sha256.Size
	}
	key := dashboardEnsureEndpointWireKey()
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(domain))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(identity))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:size])
}

func dashboardKeyedEndpointID(domain, identity string) string {
	// 128-bit truncation keeps the existing ep- presentation while making
	// offline guessing against a low-entropy path credential impractical.
	return "ep-" + dashboardKeyedHex(domain, identity, 16)
}

// dashboardCredentialWireID derives the keyed opaque identifier used on the
// dashboard wire/UI for a credential. It is deterministic within the running
// core so endpoint_activity, accounts, model/tile/table correlations agree,
// but it is never the raw core auth_index and never an unkeyed hash. The raw
// auth_index remains server-side for joins and quota matching only.
func dashboardCredentialWireID(authIndex string) string {
	authIndex = dashboardAttributionAuthIndex(authIndex)
	if authIndex == "" {
		return ""
	}
	return "cred-" + dashboardKeyedHex("pooled-usage/auth-index", authIndex, 16)
}

// dashboardEndpointDiscriminator builds the stable opaque discriminator
// appended identically to activity tiles and Active endpoints rows so
// same-name/same-host groups on different ports or base paths can be matched.
// It keyed-HMACs the full non-userinfo canonical endpoint base identity
// (scheme://host[:port] + canonical full path; query/fragment/userinfo are
// never included) into "ep-" + 32 hex chars. Raw path text is NEVER rendered:
// configured base paths can contain credentials/secrets, so only this
// non-reversible keyed ID is exposed in dashboard JSON and view labels. Host
// remains the separate non-secret display context. Standard "/v1" and built-in
// CommandCode "/provider/v1" bases with default ports omit this prefix to keep
// ordinary existing labels unchanged; same-name/same-host collisions are
// resolved with the keyed endpoint ID in dashboardDisambiguateEndpointLabels.
func dashboardEndpointDiscriminator(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	canonical := quotaCanonicalEndpointBase(raw)
	if canonical == "" {
		return ""
	}
	nonDefaultPort := u.Port() != "" && !dashboardDefaultPort(u.Scheme, u.Port())
	path := strings.Trim(u.EscapedPath(), "/")
	lowerPath := strings.ToLower(path)
	if !nonDefaultPort && (lowerPath == "" || lowerPath == "v1" || lowerPath == "provider/v1") {
		return ""
	}
	return dashboardKeyedEndpointID("pooled-usage/endpoint-base", canonical)
}

func dashboardDefaultPort(scheme, port string) bool {
	switch strings.ToLower(scheme) {
	case "http":
		return port == "80"
	case "https":
		return port == "443"
	}
	return false
}

// dashboardOpaqueEndpointID keyed-HMACs a credential-free stable endpoint
// identity into an opaque wire ID for grouping activity tiles/rows. The
// underlying identity is exact provider/config identity + canonical base URL
// (scheme, host, port, base path); raw display names and API keys/tokens are
// never exposed. Nonempty identities are hashed byte-for-byte (including
// trailing/leading whitespace); only an actually empty/all-whitespace absent
// sentinel maps to the legacy "unknown" identity. The 128-bit keyed digest
// prevents offline guessing of low-entropy path credentials from the
// dashboard wire value.
func dashboardOpaqueEndpointID(identity string) string {
	if strings.TrimSpace(identity) == "" {
		identity = "unknown"
	}
	return dashboardKeyedEndpointID("pooled-usage/endpoint-id", identity)
}

// dashboardEndpointCandidate is the lightweight configured-endpoint
// descriptor selected/filter/sorted/counted BEFORE any full row, keyed hash,
// URL parse/discriminator or label is materialized. The same bounded candidate
// selection is reused by the initial response, advisory-breakdown fallback,
// timeout/cancellation path and healthy history overlay.
type dashboardEndpointCandidate struct {
	key              dashboardEndpointKey
	endpointIdentity string
	name             string
	host             string
	baseURL          string
	configured       bool
}

// dashboardConfiguredEndpointSelection is the request-local bounded configured
// selection plus the exact pre-cap configured candidate count. rows are raw
// materialized rows for only the selected candidates; callers copy them before
// final label resolution so fallback/overlay can reuse the same selection.
type dashboardConfiguredEndpointSelection struct {
	rows      []dashboardEndpoint
	total     int
	truncated int
}

// dashboardEndpointMaterializeHook is nil in production. Tests set it to
// observe which configured candidates enter full row materialization (and
// therefore keyed hashing); unselected candidates must never reach it.
var dashboardEndpointMaterializeHook func(provider, authIndex string)

// dashboardSelectConfiguredEndpointCandidates filters and deduplicates the
// configured candidates, orders them deterministically by provider+auth-index,
// and counts before capping. Only this lightweight selection crosses the cap;
// no full row, HMAC endpoint/credential/account ID, discriminator or label is
// built for unselected candidates.
func dashboardSelectConfiguredEndpointCandidates(cfg quotaConfig, max int) ([]dashboardEndpointCandidate, int) {
	if max < 0 {
		max = 0
	}
	candidates := make([]dashboardEndpointCandidate, 0, len(cfg.codexIndices)+16)
	seen := map[dashboardEndpointKey]bool{}
	add := func(key dashboardEndpointKey, endpointIdentity, name, host, baseURL string, configured bool) {
		key.AuthIndex = dashboardAttributionAuthIndex(key.AuthIndex)
		if key.Provider == "" && key.AuthIndex == "" {
			return
		}
		if seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, dashboardEndpointCandidate{
			key:              key,
			endpointIdentity: endpointIdentity,
			name:             name,
			host:             host,
			baseURL:          baseURL,
			configured:       configured,
		})
	}
	for _, group := range cfg.openaiGroups {
		if group.Disabled || len(group.keyIndices) == 0 {
			continue
		}
		identity := group.identity
		if identity == "" {
			identity = quotaOpenAIEndpointIdentity(group.Provider, group.BaseURL)
		}
		for _, index := range group.keyIndices {
			index = dashboardAttributionAuthIndex(index)
			if index == "" {
				continue
			}
			add(dashboardEndpointKey{Provider: group.Provider, AuthIndex: index},
				identity, group.Name, group.Host, group.BaseURL, true)
		}
	}
	for _, index := range cfg.codexIndices {
		index = dashboardAttributionAuthIndex(index)
		if index == "" {
			continue
		}
		add(dashboardEndpointKey{Provider: "codex", AuthIndex: index},
			poolUsageCodexEndpointIdentity, "Codex", "", "", true)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].key.Provider != candidates[j].key.Provider {
			return candidates[i].key.Provider < candidates[j].key.Provider
		}
		return candidates[i].key.AuthIndex < candidates[j].key.AuthIndex
	})
	total := len(candidates)
	if len(candidates) > max {
		candidates = candidates[:max]
	}
	return candidates, total
}

// dashboardMaterializeConfiguredEndpoints builds full rows ONLY for the
// already-selected bounded candidates. It is the only place configured rows
// compute keyed HMAC IDs/discriminators and labels.
func dashboardMaterializeConfiguredEndpoints(candidates []dashboardEndpointCandidate, windows []poolUsageWindow) []dashboardEndpoint {
	reported := dashboardReportedQuotaVendors(windows)
	out := make([]dashboardEndpoint, 0, len(candidates))
	for _, candidate := range candidates {
		if dashboardEndpointMaterializeHook != nil {
			dashboardEndpointMaterializeHook(candidate.key.Provider, candidate.key.AuthIndex)
		}
		key := candidate.key
		endpointIdentity := candidate.endpointIdentity
		quotaVendor := ""
		if endpointIdentity != "" && key.AuthIndex != "" {
			quotaVendor = reported[poolUsageEndpointAuthKey(endpointIdentity, key.AuthIndex)]
		}
		hasQuota := quotaVendor != ""
		stableID := endpointIdentity
		if stableID == "" {
			stableID = "provider\x00" + key.Provider
		}
		discriminator := dashboardEndpointDiscriminator(candidate.baseURL)
		host := quotaEndpointHostPreservingZoneCase(strings.TrimSpace(candidate.host))
		out = append(out, dashboardEndpoint{
			Endpoint:              dashboardEndpointLabelWithDiscriminator(candidate.name, host, discriminator),
			EndpointID:            dashboardOpaqueEndpointID(stableID),
			EndpointDiscriminator: discriminator,
			Status:                dashboardConfiguredEndpointStatus(hasQuota, candidate.configured),
			Name:                  candidate.name,
			Provider:              key.Provider,
			Host:                  host,
			AuthIndex:             key.AuthIndex,
			CredentialID:          dashboardCredentialWireID(key.AuthIndex),
			Account:               dashboardAccountLabel(key.AuthIndex),
			HasQuota:              hasQuota,
			QuotaVendor:           quotaVendor,
		})
	}
	sortEndpointsStable(out)
	if out == nil {
		out = []dashboardEndpoint{}
	}
	return out
}

// dashboardPrepareConfiguredEndpointSelection selects/counts/caps lightweight
// configured candidates first, then materializes rows only for the selected
// bounded set. truncated is the exact number of configured candidates omitted
// by the cap.
func dashboardPrepareConfiguredEndpointSelection(cfg quotaConfig, windows []poolUsageWindow, max int) dashboardConfiguredEndpointSelection {
	candidates, total := dashboardSelectConfiguredEndpointCandidates(cfg, max)
	rows := dashboardMaterializeConfiguredEndpoints(candidates, windows)
	truncated := total - len(rows)
	if truncated < 0 {
		truncated = 0
	}
	return dashboardConfiguredEndpointSelection{rows: rows, total: total, truncated: truncated}
}

// dashboardConfiguredEndpointSelectionFor returns the request-local bounded
// configured selection, preparing it at most once when a direct history-read
// test path starts without the initial dashboard response.
func dashboardConfiguredEndpointSelectionFor(d *dashboardData, cfg quotaConfig, windows []poolUsageWindow) *dashboardConfiguredEndpointSelection {
	if d != nil && d.configuredEndpointSelection != nil {
		return d.configuredEndpointSelection
	}
	selection := dashboardPrepareConfiguredEndpointSelection(cfg, windows, quotaMaxEndpointEntries)
	if d != nil {
		d.configuredEndpointSelection = &selection
	}
	return &selection
}

// dashboardBaseEndpointActivity builds bounded configured active endpoint rows
// without touching SQLite: one zero-usage row per selected current usable
// credential auth index of an enabled keyed openai-compatibility group, plus
// one row per selected current codex auth index. Keyless, disabled,
// removed/historical auths are not active. Per-auth has_quota/quota_vendor is
// set only when that exact credential reported a quota window.
func dashboardBaseEndpointActivity(cfg quotaConfig, windows []poolUsageWindow) []dashboardEndpoint {
	selection := dashboardPrepareConfiguredEndpointSelection(cfg, windows, quotaMaxEndpointEntries)
	rows := make([]dashboardEndpoint, len(selection.rows))
	copy(rows, selection.rows)
	dashboardDisambiguateEndpointLabels(rows)
	return rows
}

// dashboardReadEndpointActivity fills d.EndpointActivity with one row per
// active endpoint for the requested period. It runs on the dashboard's
// read-only transaction, so activity, costs, and history bounds share one
// snapshot. Configured rows are built first; a query failure is advisory and
// leaves the already-built configured rows intact (the caller adds a warning).
func dashboardReadEndpointActivity(ctx context.Context, db dashboardQuerier, sinceMs, untilMs int64, cfg quotaConfig, windows []poolUsageWindow, d *dashboardData) error {
	d.EndpointActivityUnavailable = false
	selection := dashboardConfiguredEndpointSelectionFor(d, cfg, windows)
	configuredRows := make([]dashboardEndpoint, len(selection.rows))
	copy(configuredRows, selection.rows)
	configuredTruncated := selection.truncated
	prices, err := dashboardLoadPrices(ctx, db)
	if err != nil {
		return err
	}
	// The bounded configured selection already chose and counted at most the
	// shared row cap before materialization; only that selected set can join
	// the overlay, and history-only rows use the remaining slots.
	historyLimit := quotaMaxEndpointEntries - len(configuredRows)
	if historyLimit < 0 {
		historyLimit = 0
	}

	agg := make(map[dashboardEndpointKey]*dashboardEndpointActivity, len(configuredRows)+historyLimit)
	get := func(k dashboardEndpointKey) *dashboardEndpointActivity {
		if a, ok := agg[k]; ok {
			return a
		}
		a := &dashboardEndpointActivity{CostDefined: true}
		agg[k] = a
		return a
	}

	// Configured counts: only the bounded configured (provider, auth-index)
	// keys are joined/grouped in SQL; removed synthesized and other historical
	// groups are never read into Go.
	if len(configuredRows) > 0 {
		configuredKeys := make([]dashboardEndpointKey, 0, len(configuredRows))
		for _, row := range configuredRows {
			configuredKeys = append(configuredKeys, dashboardEndpointKey{Provider: row.Provider, AuthIndex: dashboardAttributionAuthIndex(row.AuthIndex)})
		}
		readCounts := func(q dashboardEndpointSQL) error {
			if errBudget := dashboardHistoryApplyBusyBudget(ctx, db); errBudget != nil {
				return errBudget
			}
			rows, errQuery := db.QueryContext(ctx, q.Query, q.Args...)
			if errQuery != nil {
				return errQuery
			}
			for rows.Next() {
				var provider, auth string
				var counts dashboardEndpointActivity
				if errScan := rows.Scan(&provider, &auth, &counts.Requests, &counts.Failed, &counts.Canceled,
					&counts.TotalTokens, &counts.InputTokens, &counts.OutputTokens, &counts.CacheReadTokens); errScan != nil {
					_ = rows.Close()
					return errScan
				}
				get(dashboardEndpointKey{Provider: provider, AuthIndex: auth}).mergeCounts(&counts)
			}
			if errRows := rows.Err(); errRows != nil {
				_ = rows.Close()
				return errRows
			}
			_ = rows.Close()
			return nil
		}
		for _, q := range dashboardEndpointCountQueries(configuredKeys, sinceMs, untilMs) {
			if errQuery := readCounts(q); errQuery != nil {
				return errQuery
			}
		}
	}

	// History-only candidates: filter suppressed provider namespaces before
	// grouping in SQL, bound the candidate list to the remaining cap slots,
	// and stream only those top rows into Go. count(*) OVER () carries the
	// exact pre-limit candidate count for truncation without retaining all
	// high-cardinality groups.
	selectedHistory := make([]dashboardEndpointKey, 0, historyLimit)
	historyTotal := int64(0)
	historyList, historyCount := dashboardEndpointHistoryQueries(sinceMs, untilMs, historyLimit)
	if historyLimit > 0 {
		if errBudget := dashboardHistoryApplyBusyBudget(ctx, db); errBudget != nil {
			return errBudget
		}
		rows, errQuery := db.QueryContext(ctx, historyList.Query, historyList.Args...)
		if errQuery != nil {
			return errQuery
		}
		for rows.Next() {
			var k dashboardEndpointKey
			var counts dashboardEndpointActivity
			var total int64
			if errScan := rows.Scan(&k.Provider, &k.AuthIndex, &counts.Requests, &counts.Failed, &counts.Canceled,
				&counts.TotalTokens, &counts.InputTokens, &counts.OutputTokens, &counts.CacheReadTokens, &total); errScan != nil {
				_ = rows.Close()
				return errScan
			}
			historyTotal = total
			selectedHistory = append(selectedHistory, k)
			get(k).mergeCounts(&counts)
		}
		if errRows := rows.Err(); errRows != nil {
			_ = rows.Close()
			return errRows
		}
		_ = rows.Close()
	} else {
		if errBudget := dashboardHistoryApplyBusyBudget(ctx, db); errBudget != nil {
			return errBudget
		}
		if errCount := db.QueryRowContext(ctx, historyCount.Query, historyCount.Args...).Scan(&historyTotal); errCount != nil {
			return errCount
		}
	}

	applyActivity := func(row *dashboardEndpoint, activity *dashboardEndpointActivity) {
		row.Requests = activity.Requests
		row.Failed = activity.Failed
		row.Canceled = activity.Canceled
		row.TotalTokens = activity.TotalTokens
		row.InputTokens = activity.InputTokens
		row.OutputTokens = activity.OutputTokens
		row.CacheReadTokens = activity.CacheReadTokens
		if activity.CostKnown {
			cost := activity.Cost
			row.Cost = &cost
		}
		row.CostKnown = activity.CostKnown
		row.CostDefined = activity.CostDefined
	}

	historyRows := make([]dashboardEndpoint, 0, len(selectedHistory))
	for _, k := range selectedHistory {
		name := dashboardDisplayName(k.Provider)
		row := dashboardEndpoint{
			Endpoint:     dashboardEndpointLabel(name, ""),
			EndpointID:   dashboardOpaqueEndpointID("provider\x00" + k.Provider),
			Status:       dashboardEndpointStatus(false, false),
			Name:         name,
			Provider:     k.Provider,
			AuthIndex:    k.AuthIndex,
			CredentialID: dashboardCredentialWireID(k.AuthIndex),
			Account:      dashboardAccountLabel(k.AuthIndex),
		}
		historyRows = append(historyRows, row)
	}

	// Cost slices: price each selected (provider, auth, model) aggregate with
	// the same $0.00-base/defined rules as the account and model tables. The
	// wanted-key join bounds this query to at most the capped configured rows
	// plus the selected history-only candidates.
	selectedKeys := make([]dashboardEndpointKey, 0, len(configuredRows)+len(selectedHistory))
	for _, row := range configuredRows {
		selectedKeys = append(selectedKeys, dashboardEndpointKey{Provider: row.Provider, AuthIndex: dashboardAttributionAuthIndex(row.AuthIndex)})
	}
	selectedKeys = append(selectedKeys, selectedHistory...)
	if len(selectedKeys) > 0 {
		for _, q := range dashboardEndpointPricingQueries(selectedKeys, sinceMs, untilMs) {
			if errBudget := dashboardHistoryApplyBusyBudget(ctx, db); errBudget != nil {
				return errBudget
			}
			costRows, errQuery := db.QueryContext(ctx, q.Query, q.Args...)
			if errQuery != nil {
				return errQuery
			}
			for costRows.Next() {
				var provider, auth, model string
				var input, output, cacheRead, cacheCreation int64
				if errScan := costRows.Scan(&provider, &auth, &model, &input, &output, &cacheRead, &cacheCreation); errScan != nil {
					_ = costRows.Close()
					return errScan
				}
				a, ok := agg[dashboardEndpointKey{Provider: provider, AuthIndex: auth}]
				if !ok {
					continue
				}
				p, found := dashboardPriceFor(prices, model)
				a.Cost += dashboardComponentCost(p, input, output, cacheRead, cacheCreation)
				if !dashboardCostDefined(p, found, model, input, output, cacheRead, cacheCreation) {
					a.CostDefined = false
				}
				a.CostKnown = true
			}
			if errRows := costRows.Err(); errRows != nil {
				_ = costRows.Close()
				return errRows
			}
			_ = costRows.Close()
		}
	}

	for i := range historyRows {
		k := dashboardEndpointKey{Provider: historyRows[i].Provider, AuthIndex: historyRows[i].AuthIndex}
		applyActivity(&historyRows[i], get(k))
	}
	for i := range configuredRows {
		k := dashboardEndpointKey{Provider: configuredRows[i].Provider, AuthIndex: configuredRows[i].AuthIndex}
		applyActivity(&configuredRows[i], get(k))
	}
	rows, capTruncated := dashboardCapEndpointActivityRows(configuredRows, historyRows, quotaMaxEndpointEntries)
	// Resolve canonical names and label collisions ONCE over the final
	// combined configured + history-only row set, so tiles and table rows
	// consume the same final label and duplicate labels cannot survive from
	// the separately-built configured/history slices.
	dashboardDisambiguateEndpointLabels(rows)
	omittedHistory := historyTotal - int64(len(selectedHistory))
	if omittedHistory < 0 {
		omittedHistory = 0
	}
	d.EndpointActivity = rows
	d.EndpointActivityTruncated = configuredTruncated + capTruncated + int(omittedHistory)
	return nil
}

type dashboardEndpointSQL struct {
	Query string
	Args  []any
}

// dashboardEndpointUpstreamIndexExprAliasSQL mirrors the exact expression in
// production's idx_usage_events_upstream DDL:
//
//	CASE WHEN TRIM(auth_index) != '' THEN 'auth:' || TRIM(auth_index)
//	     ELSE 'provider:' || TRIM(provider) END
//
// It is used only for wanted keys whose attributed auth_index is nonempty:
// SQLite TRIM() strips spaces only, so for a nonempty exact auth the indexed
// expression equals 'auth:' || TRIM(wanted auth) and can seek the production
// index. Exact provider/auth attribution predicates remain in the JOIN so the
// index only narrows candidates and semantics are unchanged.
const dashboardEndpointUpstreamIndexExprAliasSQL = `(CASE WHEN TRIM(e.auth_index) != '' THEN 'auth:' || TRIM(e.auth_index) ELSE 'provider:' || TRIM(e.provider) END)`

func dashboardEndpointWantedKeySets(keys []dashboardEndpointKey) (indexed, fallback []dashboardEndpointKey) {
	indexed = make([]dashboardEndpointKey, 0, len(keys))
	fallback = make([]dashboardEndpointKey, 0, len(keys))
	for _, key := range keys {
		if key.AuthIndex != "" {
			indexed = append(indexed, key)
		} else {
			fallback = append(fallback, key)
		}
	}
	return indexed, fallback
}

// dashboardEndpointWantedIndexedCTE builds the literal wanted list carrying
// the exact indexed upstream key for nonblank attribution joins. The Go trim
// removes ASCII spaces only, matching SQLite TRIM()'s default character set
// in the production index expression; tabs/newlines/newer whitespace are not
// stripped here either and remain covered by the exact attribution predicate.
func dashboardEndpointWantedIndexedCTE(keys []dashboardEndpointKey) (string, []any) {
	var b strings.Builder
	b.WriteString("WITH wanted(provider, auth_index, upstream_key) AS (VALUES ")
	args := make([]any, 0, len(keys)*3)
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("(?,?,?)")
		args = append(args, k.Provider, k.AuthIndex, "auth:"+strings.Trim(k.AuthIndex, " "))
	}
	b.WriteByte(')')
	return b.String(), args
}

func dashboardEndpointCountQueries(keys []dashboardEndpointKey, sinceMs, untilMs int64) []dashboardEndpointSQL {
	indexed, fallback := dashboardEndpointWantedKeySets(keys)
	queries := make([]dashboardEndpointSQL, 0, 2)
	selectCounts := ` SELECT coalesce(e.provider,''),` + dashboardAttributionAuthIndexAliasSQL + `,count(*),
  coalesce(sum(CASE WHEN e.failed<>0 AND coalesce(e.canceled,0)=0 THEN 1 ELSE 0 END),0),
  coalesce(sum(CASE WHEN e.canceled<>0 THEN 1 ELSE 0 END),0),coalesce(sum(e.total_tokens),0),
  coalesce(sum(e.input_tokens),0),coalesce(sum(e.output_tokens),0),coalesce(sum(e.cache_read_tokens),0)`
	if len(indexed) > 0 {
		cte, args := dashboardEndpointWantedIndexedCTE(indexed)
		query := cte + selectCounts + `
  FROM wanted w CROSS JOIN usage_events e ON ` + dashboardEndpointUpstreamIndexExprAliasSQL + ` = w.upstream_key AND coalesce(e.provider,'') = w.provider AND ` + dashboardAttributionAuthIndexAliasSQL + ` = w.auth_index
  WHERE e.timestamp_ms BETWEEN ? AND ? GROUP BY 1,2`
		args = append(args, sinceMs, untilMs)
		queries = append(queries, dashboardEndpointSQL{Query: query, Args: args})
	}
	if len(fallback) > 0 {
		filter, filterArgs := dashboardEndpointBlankProviderFilterSQL(fallback)
		query := selectCounts + `
  FROM usage_events e WHERE e.timestamp_ms BETWEEN ? AND ? AND ` + dashboardAttributionAuthIndexAliasSQL + ` = '' AND ` + filter + ` GROUP BY 1,2`
		args := append([]any{sinceMs, untilMs}, filterArgs...)
		queries = append(queries, dashboardEndpointSQL{Query: query, Args: args})
	}
	return queries
}

func dashboardEndpointPricingQueries(keys []dashboardEndpointKey, sinceMs, untilMs int64) []dashboardEndpointSQL {
	indexed, fallback := dashboardEndpointWantedKeySets(keys)
	queries := make([]dashboardEndpointSQL, 0, 2)
	selectPrices := ` SELECT coalesce(e.provider,''),` + dashboardAttributionAuthIndexAliasSQL + `,coalesce(e.model,''),
  coalesce(sum(e.input_tokens),0),coalesce(sum(e.output_tokens),0),coalesce(sum(e.cache_read_tokens),0),coalesce(sum(e.cache_creation_tokens),0)`
	if len(indexed) > 0 {
		cte, args := dashboardEndpointWantedIndexedCTE(indexed)
		query := cte + selectPrices + `
  FROM wanted w CROSS JOIN usage_events e ON ` + dashboardEndpointUpstreamIndexExprAliasSQL + ` = w.upstream_key AND coalesce(e.provider,'') = w.provider AND ` + dashboardAttributionAuthIndexAliasSQL + ` = w.auth_index
  WHERE e.timestamp_ms BETWEEN ? AND ? GROUP BY 1,2,3`
		args = append(args, sinceMs, untilMs)
		queries = append(queries, dashboardEndpointSQL{Query: query, Args: args})
	}
	if len(fallback) > 0 {
		filter, filterArgs := dashboardEndpointBlankProviderFilterSQL(fallback)
		query := selectPrices + `
  FROM usage_events e WHERE e.timestamp_ms BETWEEN ? AND ? AND ` + dashboardAttributionAuthIndexAliasSQL + ` = '' AND ` + filter + ` GROUP BY 1,2,3`
		args := append([]any{sinceMs, untilMs}, filterArgs...)
		queries = append(queries, dashboardEndpointSQL{Query: query, Args: args})
	}
	return queries
}

func dashboardEndpointHistoryQueries(sinceMs, untilMs int64, historyLimit int) (list, count dashboardEndpointSQL) {
	inner := `SELECT coalesce(provider,'') AS provider, ` + dashboardAttributionAuthIndexSQL + ` AS auth_index, count(*) AS requests,
  coalesce(sum(CASE WHEN failed<>0 AND coalesce(canceled,0)=0 THEN 1 ELSE 0 END),0) AS failed,
  coalesce(sum(CASE WHEN canceled<>0 THEN 1 ELSE 0 END),0) AS canceled,
  coalesce(sum(total_tokens),0) AS total_tokens,
  coalesce(sum(input_tokens),0) AS input_tokens,
  coalesce(sum(output_tokens),0) AS output_tokens,
  coalesce(sum(cache_read_tokens),0) AS cache_read_tokens
  FROM usage_events WHERE timestamp_ms BETWEEN ? AND ? AND NOT ` + dashboardHistoryOnlyProviderFilterSQL + ` GROUP BY 1,2`
	list.Query = `SELECT provider,auth_index,requests,failed,canceled,total_tokens,input_tokens,output_tokens,cache_read_tokens,count(*) OVER ()
  FROM (` + inner + `) ORDER BY requests DESC, total_tokens DESC, provider, auth_index LIMIT ?`
	list.Args = []any{sinceMs, untilMs, historyLimit}
	count.Query = `SELECT count(*) FROM (SELECT 1 FROM usage_events WHERE timestamp_ms BETWEEN ? AND ? AND NOT ` + dashboardHistoryOnlyProviderFilterSQL + ` GROUP BY coalesce(provider,''),` + dashboardAttributionAuthIndexSQL + `)`
	count.Args = []any{sinceMs, untilMs}
	return list, count
}

// dashboardEndpointBlankProviderFilterSQL builds a bounded IN filter for
// blank/whitespace-only attribution keys (the fallback branch). Driving the
// query from the timestamp range and filtering the selected provider list in
// one predicate scans the selected period once; the previous wanted VALUES
// join drove one timestamp-range scan per selected provider. The exact
// attribution predicate is applied alongside this filter, so the production
// nonblank idx_usage_events_upstream path remains unchanged and blank-key
// matching stays exact (including NULL/empty/ASCII-whitespace attribution).
func dashboardEndpointBlankProviderFilterSQL(keys []dashboardEndpointKey) (string, []any) {
	var b strings.Builder
	b.WriteString("coalesce(e.provider,'') IN (")
	args := make([]any, 0, len(keys))
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
		args = append(args, k.Provider)
	}
	b.WriteByte(')')
	return b.String(), args
}

// dashboardCapEndpointActivityRows applies the single deterministic cap used
// on both healthy and degraded endpoint-activity paths. Configured rows are
// sorted stable and kept first (zero-use configured endpoints cannot be
// crowded out by busy history-only rows); history-only rows fill remaining
// slots, busiest-first with stable provider/auth tiebreak. The second return
// value is the number of candidate rows omitted by the cap.
func dashboardCapEndpointActivityRows(configured, history []dashboardEndpoint, max int) ([]dashboardEndpoint, int) {
	if max < 0 {
		max = 0
	}
	configuredCopy := append([]dashboardEndpoint(nil), configured...)
	historyCopy := append([]dashboardEndpoint(nil), history...)
	sort.SliceStable(configuredCopy, func(i, j int) bool {
		return dashboardEndpointLess(&configuredCopy[i], &configuredCopy[j])
	})
	sort.SliceStable(historyCopy, func(i, j int) bool {
		if historyCopy[i].Requests != historyCopy[j].Requests {
			return historyCopy[i].Requests > historyCopy[j].Requests
		}
		if historyCopy[i].TotalTokens != historyCopy[j].TotalTokens {
			return historyCopy[i].TotalTokens > historyCopy[j].TotalTokens
		}
		return dashboardEndpointLess(&historyCopy[i], &historyCopy[j])
	})
	total := len(configuredCopy) + len(historyCopy)
	out := make([]dashboardEndpoint, 0, max)
	for _, row := range configuredCopy {
		if len(out) >= max {
			break
		}
		out = append(out, row)
	}
	for _, row := range historyCopy {
		if len(out) >= max {
			break
		}
		out = append(out, row)
	}
	sortEndpointsStable(out)
	truncated := total - len(out)
	if truncated < 0 {
		truncated = 0
	}
	return out, truncated
}

func dashboardEndpointLess(a, b *dashboardEndpoint) bool {
	if a.Provider != b.Provider {
		return a.Provider < b.Provider
	}
	return a.AuthIndex < b.AuthIndex
}

func sortEndpointsStable(rows []dashboardEndpoint) {
	sort.SliceStable(rows, func(i, j int) bool { return dashboardEndpointLess(&rows[i], &rows[j]) })
}

// dashboardAccountLabel is the keyed, domain-separated account presentation
// used by both the accounts table and endpoint rows. It is derived from the
// raw auth index with the process-local HMAC key, so it correlates within a
// running core but is neither the core index nor an unkeyed offline-guessable
// digest. Empty auth index remains the explicit legacy "Unattributed" label.
func dashboardAccountLabel(authIndex string) string {
	authIndex = dashboardAttributionAuthIndex(authIndex)
	if authIndex == "" {
		return "Unattributed"
	}
	return dashboardKeyedHex("pooled-usage/account-label", authIndex, 16)
}

// dashboardDisplayName turns a usage provider key into a human label.
// The openai-compatible- prefix is CPA's synthesized provider namespace,
// not part of the operator-facing name; snake/kebab separators and camel
// humps get spaces, and each word is capitalized. It is display data only:
// all lookups and grouping still use the exact provider key.
func dashboardDisplayName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return dashboardUnknownName
	}
	s = strings.TrimPrefix(s, "openai-compatible-")
	if s == "" {
		return dashboardUnknownName
	}
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.ReplaceAll(s, "-", " ")
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s) + 8)
	upperRun := 0
	for i, r := range runes {
		if i > 0 {
			prev := runes[i-1]
			next := rune(0)
			if i+1 < len(runes) {
				next = runes[i+1]
			}
			camelBoundary := false
			if r >= 'a' && r <= 'z' && prev >= 'A' && prev <= 'Z' {
				// Split acronyms from words (JSONData) but keep a
				// single leading capital attached to its word (Same).
				camelBoundary = upperRun > 1
			} else if r >= 'A' && r <= 'Z' && next >= 'a' && next <= 'z' && prev >= 'a' && prev <= 'z' {
				camelBoundary = true
			}
			if camelBoundary {
				b.WriteByte(' ')
			}
		}
		b.WriteRune(r)
		if r >= 'A' && r <= 'Z' {
			upperRun++
		} else {
			upperRun = 0
		}
	}
	words := strings.Split(strings.Join(strings.Fields(b.String()), " "), " ")
	for i, word := range words {
		if word == "" {
			continue
		}
		runes := []rune(word)
		words[i] = strings.ToUpper(string(runes[0])) + string(runes[1:])
	}
	return strings.Join(words, " ")
}

func dashboardEndpointLabel(name, host string) string {
	name = strings.TrimSpace(name)
	host = strings.TrimSpace(host)
	if name == "" {
		name = dashboardUnknownName
	}
	if host == "" {
		return name
	}
	return name + " · " + host
}

func dashboardEndpointLabelWithDiscriminator(name, host, discriminator string) string {
	label := dashboardEndpointLabel(name, host)
	discriminator = strings.TrimSpace(discriminator)
	if discriminator == "" {
		return label
	}
	return label + " · " + discriminator
}

// dashboardCanonicalEndpointHost picks one deterministic canonical hostname
// for all rows sharing the same EndpointID. Hostnames are case-insensitive,
// so the canonical form lowercases the host portion while preserving any
// scoped IPv6 zone identifier case (zone case is significant).
func dashboardCanonicalEndpointHost(hosts map[string]bool) string {
	canonical := ""
	for host := range hosts {
		host = quotaEndpointHostPreservingZoneCase(strings.TrimSpace(host))
		if host == "" {
			continue
		}
		if canonical == "" || host < canonical {
			canonical = host
		}
	}
	return canonical
}

// dashboardCanonicalEndpointName picks one deterministic human name for all
// rows that share the same keyed EndpointID (the same endpoint/provider/
// credential-endpoint identity). Case-only configured/history differences
// such as "Pool" vs "pool" therefore cannot yield different labels or let a
// tile and its table rows pick different first names.
func dashboardCanonicalEndpointName(names map[string]bool) string {
	canonical := ""
	for name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if canonical == "" || name < canonical {
			canonical = name
		}
	}
	if canonical == "" {
		return dashboardUnknownName
	}
	return canonical
}

// dashboardDisambiguateEndpointLabels resolves labels ONCE over the final
// combined endpoint row set. Tiles and the Active endpoints table consume the
// exact same backend final label.
//
//  1. Every row is assigned its keyed opaque wire credential ID (raw auth
//     indices stay server-side) and a stable endpoint identity.
//  2. All rows sharing one endpoint identity receive one canonical human name
//     and one canonical host (hostnames are case-insensitive, so all rows of
//     an identity use the lowercased canonical identity host). This removes
//     casing/configured-name/URL-host differences for the SAME identity.
//  3. Distinct identities sharing one final human base label are all
//     disambiguated: every colliding row gets a backend-generated keyed opaque
//     suffix, so no duplicate labels survive. Raw path text is never rendered.
func dashboardDisambiguateEndpointLabels(rows []dashboardEndpoint) {
	if len(rows) == 0 {
		return
	}
	for i := range rows {
		if rows[i].CredentialID == "" && dashboardAttributionAuthIndex(rows[i].AuthIndex) != "" {
			rows[i].CredentialID = dashboardCredentialWireID(rows[i].AuthIndex)
		}
		id := rows[i].EndpointID
		if id == "" {
			id = dashboardKeyedEndpointID("pooled-usage/endpoint-label", rows[i].Provider+"\x00"+rows[i].Name+"\x00"+rows[i].Host)
			rows[i].EndpointID = id
		}
	}

	// Canonical name and host per endpoint identity. Hostnames are
	// case-insensitive; all labels for one endpoint_id must spell the host
	// identically (the canonical lowercased identity host).
	namesByIdentity := make(map[string]map[string]bool, len(rows))
	hostsByIdentity := make(map[string]map[string]bool, len(rows))
	for _, row := range rows {
		id := row.EndpointID
		if namesByIdentity[id] == nil {
			namesByIdentity[id] = map[string]bool{}
		}
		namesByIdentity[id][strings.TrimSpace(row.Name)] = true
		if hostsByIdentity[id] == nil {
			hostsByIdentity[id] = map[string]bool{}
		}
		hostsByIdentity[id][quotaEndpointHostPreservingZoneCase(strings.TrimSpace(row.Host))] = true
	}
	canonicalNames := make(map[string]string, len(namesByIdentity))
	for id, names := range namesByIdentity {
		canonicalNames[id] = dashboardCanonicalEndpointName(names)
	}
	canonicalHosts := make(map[string]string, len(hostsByIdentity))
	for id, hosts := range hostsByIdentity {
		canonicalHosts[id] = dashboardCanonicalEndpointHost(hosts)
	}
	for i := range rows {
		if canonical := canonicalNames[rows[i].EndpointID]; canonical != "" {
			rows[i].Name = canonical
		}
		rows[i].Host = canonicalHosts[rows[i].EndpointID]
		rows[i].Endpoint = dashboardEndpointLabelWithDiscriminator(rows[i].Name, rows[i].Host, rows[i].EndpointDiscriminator)
	}

	// Group the final rows by their (now canonical) human base label and
	// inspect all distinct endpoint identities in each group.
	type collisionGroup struct {
		rows []int
		ids  map[string]bool
	}
	groups := make(map[string]*collisionGroup, len(rows))
	for i := range rows {
		base := dashboardEndpointLabel(rows[i].Name, rows[i].Host)
		g := groups[base]
		if g == nil {
			g = &collisionGroup{ids: map[string]bool{}}
			groups[base] = g
		}
		g.rows = append(g.rows, i)
		g.ids[rows[i].EndpointID] = true
	}
	for _, g := range groups {
		if len(g.ids) < 2 {
			continue
		}
		// Prefer an existing per-identity discriminator only when it is
		// unique across all identities in this collision group; otherwise
		// fall back to the identity's keyed EndpointID. Every row of an
		// identity receives the same suffix, and every colliding label is
		// suffixed so the combined response has no duplicate labels.
		descByID := map[string]string{}
		for _, idx := range g.rows {
			id := rows[idx].EndpointID
			if desc := strings.TrimSpace(rows[idx].EndpointDiscriminator); desc != "" && descByID[id] == "" {
				descByID[id] = desc
			}
		}
		descCounts := map[string]int{}
		for _, desc := range descByID {
			descCounts[desc]++
		}
		suffixByID := map[string]string{}
		for id := range g.ids {
			desc := descByID[id]
			if desc != "" && descCounts[desc] == 1 {
				suffixByID[id] = desc
			} else {
				suffixByID[id] = id
			}
		}
		for _, idx := range g.rows {
			suffix := suffixByID[rows[idx].EndpointID]
			rows[idx].EndpointDiscriminator = suffix
			rows[idx].Endpoint = dashboardEndpointLabelWithDiscriminator(rows[idx].Name, rows[idx].Host, suffix)
		}
	}
}

func dashboardEndpointStatus(hasQuota, configured bool) string {
	if hasQuota {
		return "Enabled · quota"
	}
	if configured {
		return "Enabled · usage only"
	}
	return "Usage only · no config"
}
