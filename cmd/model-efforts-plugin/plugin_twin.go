//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Raw per-model decoding: each entry's reasoning_efforts is decoded
// INDEPENDENTLY (json.RawMessage) so one malformed declaration cannot
// abort the whole catalog — that model simply gets no injection while
// valid neighbors still broadcast. Element shapes are validated
// wholesale per model (see extractEffortValues).
type twinEntry struct {
	ID               string          `json:"id"`
	ReasoningEfforts json.RawMessage `json:"reasoning_efforts"`
}

type twinResponse struct {
	Data []twinEntry `json:"data"`
}

// fetchLevelsLive GETs CPA's own /v1/models with a grok-shell User-Agent
// (the one path where CPA already broadcasts resolved thinking levels),
// reusing the caller's Authorization. Results are cached for
// levelsCacheTTL; failures are never cached and never carry credentials
// into logs (none are emitted).
func fetchLevelsLive(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error) {
	pluginState.Lock()
	cached := pluginState.cache
	pluginState.Unlock()
	if len(cached.byModel) > 0 && pluginState.now().Sub(cached.fetchedAt) < levelsCacheTTL {
		return cached.byModel, nil
	}

	levels, errFetch := fetchLevelsFromTwin(ctx, headers, callbackID)
	if errFetch != nil {
		// Fresh-only: an expired cache is never served. On refresh
		// failure the error propagates and the interceptor returns the
		// original body untouched — never rewrite with stale levels
		// that a reconfigured provider may no longer support.
		return nil, errFetch
	}

	pluginState.Lock()
	pluginState.cache = levelsCache{byModel: levels, fetchedAt: pluginState.now()}
	pluginState.Unlock()
	return levels, nil
}

func fetchLevelsFromTwin(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error) {
	_ = ctx
	// The ONLY destination ever used is this process's own verified
	// loopback listener (exact-PID match in the OS connection table).
	// Request headers are NEVER used for addressing: Go strips Host
	// from http.Header, and any forwarded Host value would be
	// attacker-controlled — forwarding the caller's Authorization to
	// it would leak credentials. Discovery failure means pass-through.
	//
	// Redirect/proxy posture (host transport, http_bridge.go):
	// checkPluginRedirect strips credential headers (Authorization,
	// api-key/token/secret-family) on ANY cross-origin redirect hop,
	// and same-origin redirects by construction stay on this verified
	// host:port. Any 3xx that reaches us as the final status is treated
	// as failure below (only 200 is accepted), so a redirect chain can
	// never turn into a successful broadcast from another endpoint.
	host := selfAddressFn()
	if host == "" {
		debugLog("twin: no self address", nil)
		return nil, errNoHost
	}
	auth := strings.TrimSpace(headers.Get("Authorization"))
	if auth == "" {
		debugLog("twin: no authorization header", nil)
		return nil, errNoAuth
	}
	base := "http://" + host

	reqHeaders := http.Header{}
	reqHeaders.Set("Authorization", auth)
	ua := headers.Get("User-Agent")
	reqHeaders.Set("User-Agent", strings.TrimSpace(ua+" grok-shell-compatible"))

	// Wire shape mirrors rpcHostHTTPRequest (host_callbacks.go:24-34):
	// flat method/url/headers plus host_callback_id for in-intercept calls.
	payload, errMarshal := json.Marshal(map[string]any{
		"method":           http.MethodGet,
		"url":              base + "/v1/models",
		"headers":          mapHeader(reqHeaders),
		hostCallbackIDJSON: callbackID,
	})
	if errMarshal != nil {
		debugLog("twin: marshal payload", errMarshal)
		return nil, errMarshal
	}
	raw, errCall := pluginState.hostCall(pluginabi.MethodHostHTTPDo, payload)
	if errCall != nil {
		debugLog("twin: host.http.do call", errCall)
		return nil, errCall
	}
	debugLog("twin: host.http.do returned", nil)
	var resp pluginapi.HTTPResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		debugLog("twin: unmarshal HTTPResponse", err)
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || len(resp.Body) == 0 || len(resp.Body) > maxTwinBodyBytes {
		debugLog(fmt.Sprintf("twin: bad status %d bodylen=%d", resp.StatusCode, len(resp.Body)), nil)
		return nil, errTwinBadStatus
	}
	return parseLevels(resp.Body)
}

func mapHeader(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, values := range h {
		copied := make([]string, len(values))
		copy(copied, values)
		out[k] = copied
	}
	return out
}

// parseLevels extracts id -> levels from a grok-format model list body.
// Entries are decoded INDEPENDENTLY (json.RawMessage per entry): a
// non-object entry or non-string id rejects only that entry, never
// the whole catalog. Values are normalized strictly (blank element
// rejects that model's whole declaration; see normalizeLevelsStrict).
func parseLevels(body []byte) (map[string][]string, error) {
	var envelope struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(envelope.Data))
	for _, rawEntry := range envelope.Data {
		var entry twinEntry
		if err := json.Unmarshal(rawEntry, &entry); err != nil {
			continue // non-object entry: skip this model only
		}
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			continue
		}
		rawValues, shapeOK := valuesOf(entry)
		if !shapeOK {
			continue // malformed shape for THIS model only (see valuesOf)
		}
		levels, ok := normalizeLevelsStrict(rawValues)
		if !ok {
			// Malformed declaration for THIS model (blank/duplicate-free
			// but empty element): inject nothing for it. Other models
			// are unaffected; Hermes's strict consumer rejects partial
			// sets, so broadcasting a sanitized subset would silently
			// narrow the route on corrupt data.
			continue
		}
		if len(levels) > 0 {
			out[id] = levels
		}
	}
	return out, nil
}

// valuesOf extracts effort values from one model's raw declaration,
// validating element shape wholesale: every element must be an object
// with a string "value", or a bare string (legacy) — homogeneous only.
// Any other shape (mixed, null, number, missing/non-string value)
// yields ok=false for THIS model only.
func valuesOf(entry twinEntry) ([]string, bool) {
	if len(entry.ReasoningEfforts) == 0 {
		return nil, true
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(entry.ReasoningEfforts, &raw); err != nil {
		return nil, false
	}
	values := make([]string, 0, len(raw))
	sawObj, sawStr := false, false
	for _, el := range raw {
		var obj struct {
			Value *string `json:"value"`
		}
		if err := json.Unmarshal(el, &obj); err == nil && obj.Value != nil {
			sawObj = true
			values = append(values, *obj.Value)
			continue
		}
		var s string
		if err := json.Unmarshal(el, &s); err == nil {
			sawStr = true
			values = append(values, s)
			continue
		}
		return nil, false
	}
	if sawObj && sawStr {
		return nil, false
	}
	return values, true
}

// normalizeLevelsStrict normalizes a declared level list, rejecting the
// WHOLE declaration (ok=false) when any element is blank after trimming.
// Case/whitespace normalization and dedupe (order preserved) apply to
// well-formed declarations. Vocabulary validation deliberately does NOT
// happen here — the plugin must not hardcode the level vocabulary; the
// consumer (Hermes) rejects out-of-vocabulary elements wholesale.
func normalizeLevelsStrict(values []string) ([]string, bool) {
	var out []string
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		level := strings.ToLower(strings.TrimSpace(value))
		if level == "" {
			return nil, false
		}
		if _, exists := seen[level]; exists {
			continue
		}
		seen[level] = struct{}{}
		out = append(out, level)
	}
	return out, true
}
