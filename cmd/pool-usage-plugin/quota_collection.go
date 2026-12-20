package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

// poolUsageWindow is the pooled quota for one vendor window. It carries no
// credential, account identity, or upstream response data.
type poolUsageWindow struct {
	Vendor            string  `json:"vendor"`
	Window            string  `json:"window"`
	Used              float64 `json:"used"`
	Capacity          float64 `json:"capacity"`
	Reported          int     `json:"reported"`
	Accounts          int     `json:"accounts"`
	TightestRemaining float64 `json:"tightest_remaining"`
	CooldownAccounts  int     `json:"cooldown_accounts"`
	// reportedAuths is an internal per-auth report (endpoint identity + auth
	// index keys) for the current credentials that actually produced this
	// window. It is never serialized; dashboard rows use it to mark only
	// reporting auths quota-backed while pool totals stay on public fields.
	reportedAuths map[string]struct{}
}

const (
	poolUsageMaxProbed        = 20
	poolUsageMaxConcurrency   = 4
	poolUsageMaxResponseBytes = 256 * 1024
	poolUsageRequestTimeout   = 10 * time.Second

	poolUsageCodexVendor = "Codex"
	poolUsageGoatVendor  = "CommandCode"

	// poolUsageCodexEndpointIdentity is the stable identity of the built-in
	// Codex OAuth/vendor endpoint. It cannot collide with an openai-compatibility
	// config identity.
	poolUsageCodexEndpointIdentity = "codex"

	poolUsageCodexURL           = "https://chatgpt.com/backend-api/wham/usage"
	poolUsageGoatBaseURL        = "https://api.commandcode.ai"
	poolUsageGoatWhoamiPath     = "/alpha/whoami?limits=1"
	poolUsageGoatSubscriptions  = "/alpha/billing/subscriptions"
	poolUsageGoatCreditsPath    = "/alpha/billing/credits"
	poolUsageGoatPlanID         = "individual-goat"
	poolUsageGoatMonthlyCredits = 70.0
	poolUsageGoatConfigBaseURL  = "https://api.commandcode.ai/provider/v1"

	poolUsageCodexUserAgent = "codex-tui/0.149.1 (Windows)"
	poolUsageGoatUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
)

var poolUsageIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,160}$`)

type quotaRoundTripperContextKey struct{}

// poolUsageRoundTripperFor, when non-nil, supplies the per-credential
// transport. Production leaves it nil (CPA per-auth proxy transport below);
// tests inject a fake transport through it.
var poolUsageRoundTripperFor func(auth *coreauth.Auth) http.RoundTripper

var poolUsageProxyTransports sync.Map // map[string]http.RoundTripper

var poolUsageDirectTransport http.RoundTripper = func() http.RoundTripper {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok && transport != nil {
		return transport.Clone()
	}
	return &http.Transport{Proxy: nil}
}()

// collectPluginQuota aggregates Codex and CommandCode (GOAT) quota windows
// across distinct accounts from a plugin-local quotaConfig. A missing or
// failed account is never assumed unused: it still counts in accounts, so
// reported may be < accounts. Upstream credentials and identities stay
// inside this process; URLs are fixed constants, never data-derived.
// Upstream errors/statuses/bodies are never returned or logged.
func collectPluginQuota(ctx context.Context, cfg quotaConfig) []poolUsageWindow {
	if ctx == nil {
		ctx = context.Background()
	}
	auths := quotaConfigAuths(cfg)
	windows := make([]poolUsageWindow, 0, 5)
	windows = append(windows, collectCodexPoolUsage(ctx, auths)...)
	windows = append(windows, collectGoatPoolUsage(ctx, auths)...)
	return windows
}

// quotaConfigAuths materializes in-process coreauth.Auth records from the
// plugin-local snapshot. Credentials exist only for these records and only
// for the duration of the collection call.
func quotaConfigAuths(cfg quotaConfig) []*coreauth.Auth {
	auths := make([]*coreauth.Auth, 0, len(cfg.codex)+len(cfg.goat))
	for _, cred := range cfg.codex {
		if cred.index == "" {
			continue
		}
		auths = append(auths, &coreauth.Auth{
			ID:       "codex:" + cred.index,
			Index:    cred.index,
			Provider: "codex",
			Status:   coreauth.StatusActive,
			ProxyURL: cred.proxyURL,
			Metadata: cred.metadata,
		})
	}
	for _, cred := range cfg.goat {
		if cred.index == "" || strings.TrimSpace(cred.apiKey) == "" {
			continue
		}
		auths = append(auths, &coreauth.Auth{
			ID:       "openai-compatibility:commandcode",
			Index:    cred.index,
			Provider: "openai-compatibility",
			Status:   coreauth.StatusActive,
			ProxyURL: cred.proxyURL,
			Attributes: map[string]string{
				"source":      "config:commandcode",
				"api_key":     cred.apiKey,
				"base_url":    poolUsageGoatConfigBaseURL,
				"endpoint_id": cred.endpointID,
			},
		})
	}
	return auths
}

// --- transport ---

func poolUsageTransport(ctx context.Context, auth *coreauth.Auth) http.RoundTripper {
	if poolUsageRoundTripperFor != nil {
		if rt := poolUsageRoundTripperFor(auth); rt != nil {
			return rt
		}
	}
	if ctx != nil {
		if rt, ok := ctx.Value(quotaRoundTripperContextKey{}).(http.RoundTripper); ok && rt != nil {
			return rt
		}
	}
	if auth != nil {
		if proxyStr := strings.TrimSpace(auth.ProxyURL); proxyStr != "" {
			if rt, ok := poolUsageProxyTransports.Load(proxyStr); ok {
				if transport, okCast := rt.(http.RoundTripper); okCast && transport != nil {
					return transport
				}
			}
			if transport, _, errBuild := proxyutil.BuildHTTPTransport(proxyStr); errBuild == nil && transport != nil {
				actual, _ := poolUsageProxyTransports.LoadOrStore(proxyStr, transport)
				if stored, okCast := actual.(http.RoundTripper); okCast && stored != nil {
					return stored
				}
				return transport
			}
		}
	}
	return poolUsageDirectTransport
}

func poolUsageClient(ctx context.Context, auth *coreauth.Auth) *http.Client {
	return &http.Client{
		Transport: poolUsageTransport(ctx, auth),
		Timeout:   poolUsageRequestTimeout,
		// Never follow a redirect: a 3xx is treated as a missing reply and
		// credentials are never sent to a data-derived Location.
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// poolUsageGet performs one bounded GET to a fixed URL and decodes a bounded
// JSON body. Any failure (transport, non-200, oversize, invalid JSON) yields
// nil, which callers treat as a missing account reply.
func poolUsageGet(ctx context.Context, auth *coreauth.Auth, url string, headers http.Header) any {
	token := poolUsageTokenForAuth(auth)
	if token == "" {
		return nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, poolUsageRequestTimeout)
	defer cancel()
	req, errReq := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if errReq != nil {
		return nil
	}
	req.Header = headers.Clone()
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, errDo := poolUsageClient(ctx, auth).Do(req)
	if errDo != nil || resp == nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, poolUsageMaxResponseBytes+1))
	if errRead != nil || len(body) > poolUsageMaxResponseBytes {
		return nil
	}
	payload, ok := poolUsageDecodeJSON(body)
	if !ok {
		return nil
	}
	return payload
}

func poolUsageDecodeJSON(body []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var payload any
	if errDecode := decoder.Decode(&payload); errDecode != nil {
		return nil, false
	}
	var trailing any
	if errTrailing := decoder.Decode(&trailing); errTrailing != io.EOF {
		return nil, false
	}
	return payload, true
}

// poolUsageTokenForAuth resolves the bearer token from an in-process auth
// record, mirroring CPA's management token resolution order (metadata
// access token, token, api_key, session token, then attributes). Codex
// records with use_siwc enabled use the nested siwc access token, matching
// CPA's authAccessToken behavior for non-Codex-client quota probes.
func poolUsageTokenForAuth(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if coreauth.IsCodexUseSIWC(auth) {
		if siwc, okSIWC := auth.Metadata["siwc"].(map[string]any); okSIWC {
			for _, key := range []string{"access_token", "accessToken"} {
				if token, okToken := siwc[key].(string); okToken && strings.TrimSpace(token) != "" {
					return strings.TrimSpace(token)
				}
			}
		}
		// Fail closed: an enabled SIWC record with no usable nested token
		// must not fall back to the outer token.
		return ""
	}
	if v := poolUsageTokenFromMetadata(auth.Metadata); v != "" {
		return v
	}
	if auth.Attributes != nil {
		if v := strings.TrimSpace(auth.Attributes["api_key"]); v != "" {
			return v
		}
		if v := strings.TrimSpace(auth.Attributes["session_token"]); v != "" {
			return v
		}
	}
	return ""
}

func poolUsageTokenFromMetadata(metadata map[string]any) string {
	if len(metadata) == 0 {
		return ""
	}
	for _, key := range []string{"accessToken", "access_token"} {
		if v, ok := metadata[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if tokenRaw, ok := metadata["token"]; ok && tokenRaw != nil {
		switch typed := tokenRaw.(type) {
		case string:
			if v := strings.TrimSpace(typed); v != "" {
				return v
			}
		case map[string]any:
			for _, key := range []string{"access_token", "accessToken"} {
				if v, okKey := typed[key].(string); okKey && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		case map[string]string:
			for _, key := range []string{"access_token", "accessToken"} {
				if v := strings.TrimSpace(typed[key]); v != "" {
					return v
				}
			}
		}
	}
	for _, key := range []string{"id_token", "api_key", "session_token", "cookie"} {
		if v, ok := metadata[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// --- small typed getters over decoded JSON (UseNumber) ---

func poolUsageAsMap(value any) map[string]any {
	if row, ok := value.(map[string]any); ok {
		return row
	}
	return nil
}

func poolUsageNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, errParse := typed.Float64()
		if errParse != nil {
			return 0, false
		}
		return parsed, true
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	default:
		return 0, false
	}
}

func poolUsagePercent(value any) (float64, bool) {
	parsed, okNumber := poolUsageNumber(value)
	if !okNumber || parsed < 0 || parsed > 100 {
		return 0, false
	}
	return parsed, true
}

func poolUsageNonNegative(value any) (float64, bool) {
	parsed, okNumber := poolUsageNumber(value)
	if !okNumber || parsed < 0 || parsed > 1e12 {
		return 0, false
	}
	return parsed, true
}

// poolUsageWindowSeconds accepts only integer JSON numbers, mirroring the
// reference parser's strict int check (18000.0 does not qualify).
func poolUsageWindowSeconds(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, errParse := typed.Int64()
		if errParse != nil {
			return 0, false
		}
		return parsed, true
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	default:
		return 0, false
	}
}

func poolUsageTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case json.Number:
		parsed, errParse := typed.Float64()
		return errParse == nil && parsed != 0
	case float64:
		return typed != 0
	default:
		return true
	}
}

func poolUsageSuccessTrue(payload any, key string) bool {
	row := poolUsageAsMap(payload)
	if row == nil {
		return false
	}
	value, okValue := row[key].(bool)
	return okValue && value
}

func poolUsageBoundedIndex(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	index := strings.TrimSpace(auth.EnsureIndex())
	if !poolUsageIDPattern.MatchString(index) {
		return ""
	}
	return index
}

func poolUsageMetadataString(auth *coreauth.Auth, key string) string {
	if auth == nil || auth.Metadata == nil {
		return ""
	}
	if value, ok := auth.Metadata[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// poolUsageRunBounded runs work over indices [first, lastExclusive) with at
// most poolUsageMaxConcurrency goroutines.
func poolUsageRunBounded(ctx context.Context, first, lastExclusive int, work func(index int)) {
	if first >= lastExclusive {
		return
	}
	semaphore := make(chan struct{}, poolUsageMaxConcurrency)
	var wg sync.WaitGroup
	for index := first; index < lastExclusive; index++ {
		if ctx.Err() != nil {
			return
		}
		semaphore <- struct{}{}
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			defer func() { <-semaphore }()
			work(slot)
		}(index)
	}
	wg.Wait()
}

// poolUsageEndpointIdentity returns the stable endpoint/config identity for
// an in-process built-in quota auth record. Display labels are never joins.
func poolUsageEndpointIdentity(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if auth.Attributes != nil {
		if id := strings.TrimSpace(auth.Attributes["endpoint_id"]); id != "" {
			return id
		}
	}
	if strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		return poolUsageCodexEndpointIdentity
	}
	return strings.TrimSpace(auth.Provider)
}

// poolUsageEndpointAuthKey joins one stable endpoint identity with one auth
// index (NUL-separated, never a display vendor/label).
func poolUsageEndpointAuthKey(identity, authIndex string) string {
	return identity + "\x00" + authIndex
}

func poolUsageAuthKey(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	index := poolUsageBoundedIndex(auth)
	if index == "" {
		return ""
	}
	return poolUsageEndpointAuthKey(poolUsageEndpointIdentity(auth), index)
}

func poolUsageWindowReportAuth(window *poolUsageWindow, authKey string) {
	if window == nil || authKey == "" {
		return
	}
	if window.reportedAuths == nil {
		window.reportedAuths = make(map[string]struct{})
	}
	window.reportedAuths[authKey] = struct{}{}
}

// --- Codex ---

type poolUsageCodexTarget struct {
	auth    *coreauth.Auth
	account string
	cooled  bool
}

func poolUsageCodexAccountID(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if idToken := poolUsageMetadataString(auth, "id_token"); idToken != "" {
		if claims, errParse := codexauth.ParseJWTToken(idToken); errParse == nil && claims != nil {
			if account := strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID); poolUsageIDPattern.MatchString(account) {
				return account
			}
		}
	}
	for _, key := range []string{"chatgpt_account_id", "account_id"} {
		if account := poolUsageMetadataString(auth, key); poolUsageIDPattern.MatchString(account) {
			return account
		}
	}
	return ""
}

func poolUsageCodexTargets(auths []*coreauth.Auth) []poolUsageCodexTarget {
	selected := make([]poolUsageCodexTarget, 0)
	positions := make(map[string]int)
	for _, auth := range auths {
		if auth == nil || auth.Disabled || auth.Status == coreauth.StatusDisabled {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
			continue
		}
		index := poolUsageBoundedIndex(auth)
		if index == "" {
			continue
		}
		account := poolUsageCodexAccountID(auth)
		key := "target\x00" + index
		if account != "" {
			key = "account\x00" + account
		}
		target := poolUsageCodexTarget{auth: auth, account: account, cooled: auth.Unavailable}
		if position, exists := positions[key]; exists {
			// Prefer a non-cooled credential for the same account, as the
			// reference collector does; first non-cooled wins otherwise.
			if selected[position].cooled && !target.cooled {
				selected[position] = target
			}
			continue
		}
		positions[key] = len(selected)
		selected = append(selected, target)
	}
	return selected
}

func poolUsageParseCodex(payload any) map[string]float64 {
	if poolUsageAsMap(payload) == nil {
		return map[string]float64{}
	}
	limits := poolUsageAsMap(poolUsageAsMap(payload)["rate_limit"])
	if limits == nil {
		return map[string]float64{}
	}
	windows := make(map[string]float64)
	for _, name := range []string{"primary_window", "secondary_window"} {
		row := poolUsageAsMap(limits[name])
		if row == nil {
			continue
		}
		seconds, okSeconds := poolUsageWindowSeconds(row["limit_window_seconds"])
		if !okSeconds {
			continue
		}
		var label string
		switch seconds {
		case 18000:
			label = "5h"
		case 604800:
			label = "weekly"
		default:
			continue
		}
		if value, okValue := poolUsagePercent(row["used_percent"]); okValue {
			windows[label] = value
		}
	}
	return windows
}

func poolUsageAggregateCodex(rows []map[string]float64) []poolUsageWindow {
	windows := make([]poolUsageWindow, 0, 2)
	for _, label := range []string{"5h", "weekly"} {
		var reportedValues []float64
		for _, row := range rows {
			if value, present := row[label]; present {
				if _, okPercent := poolUsagePercent(value); okPercent {
					reportedValues = append(reportedValues, value)
				}
			}
		}
		if len(reportedValues) == 0 {
			continue
		}
		used := 0.0
		maximum := 0.0
		cooldown := 0
		for _, value := range reportedValues {
			used += value
			if value > maximum {
				maximum = value
			}
			if value >= 100 {
				cooldown++
			}
		}
		windows = append(windows, poolUsageWindow{
			Vendor:            poolUsageCodexVendor,
			Window:            label,
			Used:              used,
			Capacity:          100 * float64(len(reportedValues)),
			Reported:          len(reportedValues),
			Accounts:          len(rows),
			TightestRemaining: 100 - maximum,
			CooldownAccounts:  cooldown,
		})
	}
	return windows
}

func collectCodexPoolUsage(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow {
	targets := poolUsageCodexTargets(auths)
	if len(targets) == 0 {
		return nil
	}
	probe := func(target poolUsageCodexTarget) map[string]float64 {
		headers := http.Header{}
		headers.Set("User-Agent", poolUsageCodexUserAgent)
		if target.account != "" {
			headers.Set("Chatgpt-Account-Id", target.account)
		}
		payload := poolUsageGet(ctx, target.auth, poolUsageCodexURL, headers)
		if payload == nil {
			return map[string]float64{}
		}
		return poolUsageParseCodex(payload)
	}
	rows := make([]map[string]float64, len(targets))
	for index := range rows {
		rows[index] = map[string]float64{}
	}
	// Probe one target before fanning out, then at most the remaining
	// targets up to the probed cap; the rest count as missing accounts.
	rows[0] = probe(targets[0])
	lastProbed := len(targets)
	if lastProbed > poolUsageMaxProbed {
		lastProbed = poolUsageMaxProbed
	}
	if lastProbed > 1 {
		poolUsageRunBounded(ctx, 1, lastProbed, func(index int) {
			rows[index] = probe(targets[index])
		})
	}
	windows := poolUsageAggregateCodex(rows)
	for index := range windows {
		label := windows[index].Window
		for targetIndex, row := range rows {
			if value, present := row[label]; present {
				if _, okPercent := poolUsagePercent(value); okPercent {
					poolUsageWindowReportAuth(&windows[index], poolUsageAuthKey(targets[targetIndex].auth))
				}
			}
		}
	}
	return windows
}

// --- CommandCode GOAT ---

type poolUsageCreditWindow struct {
	used     float64
	capacity float64
}

func poolUsageIsGoatAuth(auth *coreauth.Auth) bool {
	if auth == nil || auth.Disabled || auth.Status == coreauth.StatusDisabled {
		return false
	}
	attrs := auth.Attributes
	if !strings.HasPrefix(auth.ID, "openai-compatibility:") ||
		!strings.HasPrefix(attrs["source"], "config:") ||
		strings.TrimSpace(attrs["api_key"]) == "" ||
		attrs["base_url"] != poolUsageGoatConfigBaseURL {
		return false
	}
	return poolUsageBoundedIndex(auth) != ""
}

func poolUsageGoatTargets(auths []*coreauth.Auth) []*coreauth.Auth {
	targets := make([]*coreauth.Auth, 0)
	seen := make(map[string]bool)
	for _, auth := range auths {
		if !poolUsageIsGoatAuth(auth) {
			continue
		}
		index := poolUsageBoundedIndex(auth)
		if seen[index] {
			continue
		}
		seen[index] = true
		targets = append(targets, auth)
	}
	return targets
}

func poolUsageGoatIdentity(payload any) string {
	if !poolUsageSuccessTrue(payload, "success") {
		return ""
	}
	row := poolUsageAsMap(payload)
	user := poolUsageAsMap(row["user"])
	if user == nil {
		return ""
	}
	var account string
	for _, key := range []string{"email", "id", "userName"} {
		if value, okValue := user[key].(string); okValue && value != "" {
			account = value
			break
		}
	}
	account = strings.TrimSpace(account)
	if account == "" || len(account) > 320 {
		return ""
	}
	tenant := ""
	if org := poolUsageAsMap(row["org"]); org != nil {
		if login, okLogin := org["login"].(string); okLogin {
			tenant = login
		}
	}
	return tenant + "\x00" + strings.ToLower(account)
}

func poolUsageParseGoat(credits any, subscription any) map[string]poolUsageCreditWindow {
	result := make(map[string]poolUsageCreditWindow)
	if !poolUsageSuccessTrue(subscription, "success") {
		return result
	}
	sub := poolUsageAsMap(poolUsageAsMap(subscription)["data"])
	if sub == nil {
		return result
	}
	if planID, okPlan := sub["planId"].(string); !okPlan || planID != poolUsageGoatPlanID {
		return result
	}
	creditsRow := poolUsageAsMap(credits)
	if creditsRow == nil {
		return result
	}
	if limits := poolUsageAsMap(creditsRow["windowLimits"]); limits != nil {
		if limited, okLimited := limits["limited"].(bool); okLimited && limited {
			for _, pair := range []struct{ name, label string }{{"fiveHour", "5h"}, {"weekly", "weekly"}} {
				row := poolUsageAsMap(limits[pair.name])
				if row == nil {
					continue
				}
				used, okUsed := poolUsageNonNegative(row["used"])
				capacity, okCapacity := poolUsageNonNegative(row["cap"])
				if okUsed && okCapacity && capacity != 0 {
					result[pair.label] = poolUsageCreditWindow{used: used, capacity: capacity}
				}
			}
		}
	}
	if balance := poolUsageAsMap(creditsRow["credits"]); balance != nil {
		if remaining, okRemaining := poolUsageNonNegative(balance["monthlyCredits"]); okRemaining && remaining <= poolUsageGoatMonthlyCredits {
			result["monthly"] = poolUsageCreditWindow{
				used:     poolUsageGoatMonthlyCredits - remaining,
				capacity: poolUsageGoatMonthlyCredits,
			}
		}
	}
	return result
}

func poolUsageAggregateGoat(rows []map[string]poolUsageCreditWindow) []poolUsageWindow {
	windows := make([]poolUsageWindow, 0, 3)
	for _, label := range []string{"5h", "weekly", "monthly"} {
		var reported []poolUsageCreditWindow
		for _, row := range rows {
			if value, present := row[label]; present {
				reported = append(reported, value)
			}
		}
		if len(reported) == 0 {
			continue
		}
		used := 0.0
		capacity := 0.0
		tightest := 100.0
		cooldown := 0
		for _, value := range reported {
			used += value.used
			capacity += value.capacity
			remaining := 100 * (1 - value.used/value.capacity)
			if remaining < tightest {
				tightest = remaining
			}
			if value.used >= value.capacity {
				cooldown++
			}
		}
		if tightest < 0 {
			tightest = 0
		}
		windows = append(windows, poolUsageWindow{
			Vendor:            poolUsageGoatVendor,
			Window:            label,
			Used:              used,
			Capacity:          capacity,
			Reported:          len(reported),
			Accounts:          len(rows),
			TightestRemaining: tightest,
			CooldownAccounts:  cooldown,
		})
	}
	return windows
}

func collectGoatPoolUsage(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow {
	targets := poolUsageGoatTargets(auths)
	if len(targets) == 0 {
		return nil
	}
	goatHeaders := http.Header{}
	goatHeaders.Set("User-Agent", poolUsageGoatUserAgent)
	get := func(auth *coreauth.Auth, path string) any {
		return poolUsageGet(ctx, auth, poolUsageGoatBaseURL+path, goatHeaders)
	}

	probedCount := len(targets)
	if probedCount > poolUsageMaxProbed {
		probedCount = poolUsageMaxProbed
	}
	missing := len(targets) - probedCount

	identities := make([]string, probedCount)
	poolUsageRunBounded(ctx, 0, probedCount, func(index int) {
		identities[index] = poolUsageGoatIdentity(get(targets[index], poolUsageGoatWhoamiPath))
	})

	// Same-account dedup: first verified credential per identity wins.
	seenIdentity := make(map[string]bool)
	uniqueTargets := make([]*coreauth.Auth, 0, probedCount)
	for index, identity := range identities {
		if identity == "" {
			missing++
			continue
		}
		if seenIdentity[identity] {
			continue
		}
		seenIdentity[identity] = true
		uniqueTargets = append(uniqueTargets, targets[index])
	}

	probe := func(auth *coreauth.Auth) (map[string]poolUsageCreditWindow, bool) {
		subscription := get(auth, poolUsageGoatSubscriptions)
		if poolUsageSuccessTrue(subscription, "success") {
			if data := poolUsageAsMap(poolUsageAsMap(subscription)["data"]); data != nil {
				if planID, present := data["planId"]; present && poolUsageTruthy(planID) {
					if planText, okText := planID.(string); !okText || planText != poolUsageGoatPlanID {
						return nil, true // confirmed non-GOAT: excluded from the pool
					}
				}
			}
		}
		return poolUsageParseGoat(get(auth, poolUsageGoatCreditsPath), subscription), false
	}

	probedRows := make([]map[string]poolUsageCreditWindow, len(uniqueTargets))
	excluded := make([]bool, len(uniqueTargets))
	if len(uniqueTargets) > 0 {
		poolUsageRunBounded(ctx, 0, len(uniqueTargets), func(index int) {
			probedRows[index], excluded[index] = probe(uniqueTargets[index])
		})
	}
	rows := make([]map[string]poolUsageCreditWindow, 0, len(uniqueTargets)+missing)
	authKeys := make([]string, 0, len(uniqueTargets)+missing)
	for index, row := range probedRows {
		if excluded[index] {
			continue
		}
		if row == nil {
			row = map[string]poolUsageCreditWindow{}
		}
		rows = append(rows, row)
		authKeys = append(authKeys, poolUsageAuthKey(uniqueTargets[index]))
	}
	for count := 0; count < missing; count++ {
		rows = append(rows, map[string]poolUsageCreditWindow{})
		authKeys = append(authKeys, "")
	}
	windows := poolUsageAggregateGoat(rows)
	for index := range windows {
		label := windows[index].Window
		for rowIndex, row := range rows {
			if _, present := row[label]; present && authKeys[rowIndex] != "" {
				poolUsageWindowReportAuth(&windows[index], authKeys[rowIndex])
			}
		}
	}
	return windows
}
