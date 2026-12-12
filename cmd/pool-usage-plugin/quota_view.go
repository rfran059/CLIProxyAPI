package main

import (
	_ "embed"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// quota_view.go serves the public HTML shell for the approved sidebar
// quota view (plan 2026-12-10-pool-usage-view.md). The shell carries no
// quota data and never runs collection; it asks the operator for the
// ordinary CPA client key once per open page, keeps it only in memory,
// and fetches the unchanged bearer-authorized /quota JSON from the same
// origin. The JSON route keeps its exact existing auth contract.

//go:embed quota_view.html
var quotaViewHTML []byte

const quotaViewCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'none'; font-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"

func viewHeaders() http.Header {
	return http.Header{
		"Content-Type":            []string{"text/html; charset=utf-8"},
		"Cache-Control":           []string{"no-store"},
		"Content-Security-Policy": []string{quotaViewCSP},
		"Referrer-Policy":         []string{"no-referrer"},
		"X-Content-Type-Options":  []string{"nosniff"},
	}
}

func viewErrorResponse(status int, code string) pluginapi.ManagementResponse {
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    viewHeaders(),
		Body:       []byte(`{"error":"` + code + `"}`),
	}
}

// isQuotaViewPath reports whether path (short or full resource form)
// names the sidebar shell. Trailing slashes are tolerated, matching the
// JSON route.
func isQuotaViewPath(path string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(path), "/")
	return trimmed == pluginQuotaViewPath || trimmed == pluginQuotaViewFullResource
}

// serveQuotaView is public by design: it serves the static shell with
// no authentication, no config read, and no collection. All data access
// stays behind the bearer-authorized /quota JSON route.
func serveQuotaView(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	if !strings.EqualFold(strings.TrimSpace(req.Method), http.MethodGet) {
		return viewErrorResponse(http.StatusMethodNotAllowed, "method_not_allowed")
	}
	if !isQuotaViewPath(req.Path) {
		return viewErrorResponse(http.StatusNotFound, "not_found")
	}
	if len(req.Body) > 0 {
		return viewErrorResponse(http.StatusBadRequest, "bad_request")
	}
	body := make([]byte, len(quotaViewHTML))
	copy(body, quotaViewHTML)
	return pluginapi.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers:    viewHeaders(),
		Body:       body,
	}
}
