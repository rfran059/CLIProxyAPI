package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

static const cliproxy_host_api* stored_host;

static void store_host_api(const cliproxy_host_api* host) {
	stored_host = host;
}
*/
import "C"

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

// Native CPA plugin adapter: resource authorization, bounded caching, and
// the C ABI bridge. Quota collection and local config reading live in the
// sibling quota_* files (readQuotaConfig / collectPluginQuota).
//
// Security prerequisite, stated plainly: stock CPA resource callbacks carry
// no authoritative peer address. This adapter therefore trusts nothing
// per-request about locality. It serves data only when the explicitly
// configured local config binds loopback (readQuotaConfig enforces that
// via quotaConfig.loopback), every request presents exactly one valid
// Bearer client key, and no forwarding headers are present. It does not
// claim peer-IP verification.

const (
	pluginQuotaResourcePath     = "/quota"
	pluginQuotaFullResource     = "/v0/resource/plugins/pooled-usage/quota"
	pluginQuotaViewPath         = "/view"
	pluginQuotaViewFullResource = "/v0/resource/plugins/pooled-usage/view"
	pluginQuotaCacheTTL         = 30 * time.Second
	pluginQuotaCollectDeadline  = 8 * time.Second
	pluginMaxLifecycleYAML      = 1 << 20
)

// quotaResponseBody is the fixed fields contract: {"windows":[...]} where
// each window carries vendor/window/used/capacity/reported/accounts/
// tightest_remaining/cooldown_accounts (poolUsageWindow JSON tags in
// quota_collection.go).
type quotaResponseBody struct {
	Windows []poolUsageWindow `json:"windows"`
}

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type lifecycleRequest struct {
	ConfigYAML []byte `json:"config_yaml"`
}

// pluginInstanceSettings is the plugin-specific block under
// plugins.configs.pooled-usage. Only config_path is honored; host defaults
// (enabled/priority) are added by CPA and ignored here beyond presence.
type pluginInstanceSettings struct {
	ConfigPath string `yaml:"config_path"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	ManagementAPI bool `json:"management_api"`
}

type managementRegistrationResponse struct {
	Routes    []dashboardRouteSpec      `json:"routes,omitempty"`
	Resources []pluginapi.ResourceRoute `json:"resources,omitempty"`
}

type emptyResponse struct{}

// --- process state (single plugin instance per DLL load) ---

var pluginState = struct {
	sync.Mutex
	configPath string // resolved absolute path; never echoed
	configured bool
	cache      []poolUsageWindow
	cacheAt    time.Time
	now        func() time.Time
	collect    func(ctx context.Context, cfg quotaConfig) []poolUsageWindow
	readConfig func(path string) (quotaConfig, error)
}{now: time.Now, collect: collectPluginQuota, readConfig: readQuotaConfig}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	// Generate the process-local endpoint wire-ID key exactly once at plugin
	// init. It stays in memory only and is never serialized/logged.
	dashboardEnsureEndpointWireKey()
	C.store_host_api(host)
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handlePluginMethod(C.GoString(method), requestBytes)
	if errHandle != nil {
		// Never echo raw arguments or error text across the ABI.
		writeResponse(response, errorEnvelope("plugin_error", "plugin operation failed"))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, len C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
	_ = len
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	pluginState.Lock()
	pluginState.cache = nil
	pluginState.cacheAt = time.Time{}
	pluginState.configured = false
	pluginState.configPath = ""
	pluginState.Unlock()
}

func handlePluginMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		applyPluginSettings(request)
		return okEnvelope(pluginRegistration())
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		pluginState.Lock()
		pluginState.cache = nil
		pluginState.cacheAt = time.Time{}
		pluginState.Unlock()
		return okEnvelope(emptyResponse{})
	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRegistrationResponse{Routes: []dashboardRouteSpec{{Method: http.MethodGet, Path: dashboardRoute}}, Resources: []pluginapi.ResourceRoute{
			{
				Path:        pluginQuotaViewPath,
				Menu:        "Pooled Usage",
				Description: "Pooled quota and request activity dashboard (management key required for data).",
			},
			{
				Path:        pluginQuotaResourcePath,
				Description: "Bounded aggregate quota snapshot (client-key authorized, loopback bind required).",
			},
		}})
	case pluginabi.MethodManagementHandle:
		return handleQuotaManagement(request)
	default:
		return errorEnvelope("unknown_method", "unknown method"), nil
	}
}

// pluginVersion is the single source of truth for the plugin version.
// The installed DLL filename MUST be pooled-usage-v<pluginVersion>.dll:
// the CPA pluginhost derives load priority and the "plugin loaded"
// version from the filename and silently discards files whose name
// version does not match the dispatch Version. Bump it here ONLY and
// rebuild via scripts/build-install-pool-usage.sh, which reads this
// constant so filename and registration can never diverge.
const pluginVersion = "0.2.46"

func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "pooled-usage",
			Version:          pluginVersion,
			Author:           "local",
			GitHubRepository: "local/unpublished",
			ConfigFields: []pluginapi.ConfigField{{
				Name:        "config_path",
				Type:        pluginapi.ConfigFieldTypeString,
				Description: "Absolute path to the local CPA config file read (read-only) by this plugin.",
			}},
		},
		Capabilities: registrationCapability{ManagementAPI: true},
	}
}

// applyPluginSettings resolves an explicit absolute config_path from the
// plugin instance settings. Anything else (missing, relative, oversized,
// malformed YAML) leaves the plugin unconfigured: fail closed, no echo.
func applyPluginSettings(request []byte) {
	pluginState.Lock()
	defer pluginState.Unlock()
	pluginState.configPath = ""
	pluginState.configured = false
	pluginState.cache = nil
	pluginState.cacheAt = time.Time{}

	var lifecycle lifecycleRequest
	if len(request) == 0 || len(request) > pluginMaxLifecycleYAML*2 {
		return
	}
	if err := json.Unmarshal(request, &lifecycle); err != nil {
		return
	}
	if len(lifecycle.ConfigYAML) == 0 || len(lifecycle.ConfigYAML) > pluginMaxLifecycleYAML {
		return
	}
	var settings pluginInstanceSettings
	if err := yaml.Unmarshal(lifecycle.ConfigYAML, &settings); err != nil {
		return
	}
	resolved, ok := resolveExplicitConfigPath(settings.ConfigPath)
	if !ok {
		return
	}
	pluginState.configPath = resolved
	pluginState.configured = true
}

func resolveExplicitConfigPath(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 4096 {
		return "", false
	}
	if !filepath.IsAbs(raw) {
		return "", false
	}
	cleaned := filepath.Clean(raw)
	if !filepath.IsAbs(cleaned) {
		return "", false
	}
	return cleaned, true
}

func handleQuotaManagement(request []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if len(request) == 0 {
		return okEnvelope(pluginapi.ManagementResponse{
			StatusCode: http.StatusBadRequest,
			Headers:    jsonHeaders(),
			Body:       []byte(`{"error":"bad_request"}`),
		})
	}
	if err := json.Unmarshal(request, &req); err != nil {
		return okEnvelope(pluginapi.ManagementResponse{
			StatusCode: http.StatusBadRequest,
			Headers:    jsonHeaders(),
			Body:       []byte(`{"error":"bad_request"}`),
		})
	}
	resp := serveManagementRequest(req)
	return okEnvelope(resp)
}

// serveManagementRequest dispatches the public /view shell (no auth, no
// collection) and the unchanged bearer-authorized /quota JSON route.
// Anything else is a JSON 404 and never reveals routing details.
func serveManagementRequest(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	if req.Path == dashboardRoute || req.Path == "/v0/management"+dashboardRoute {
		return serveDashboard(req)
	}
	if isQuotaViewPath(req.Path) {
		return serveQuotaView(req)
	}
	if isQuotaResourcePath(req.Path) {
		return servePluginQuota(context.Background(), req)
	}
	return quotaErrorResponse(http.StatusNotFound, "not_found")
}

func jsonHeaders() http.Header {
	return http.Header{
		"Content-Type":  []string{"application/json"},
		"Cache-Control": []string{"no-store"},
	}
}

func quotaErrorResponse(status int, code string) pluginapi.ManagementResponse {
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    jsonHeaders(),
		Body:       []byte(`{"error":"` + code + `"}`),
	}
}

// servePluginQuota authorizes on EVERY request before any cache hit:
// configured -> read config fresh -> loopback -> forwarding headers ->
// single Bearer credential -> allowsClientKey. Only then cache/collect.
func servePluginQuota(ctx context.Context, req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	if !strings.EqualFold(strings.TrimSpace(req.Method), http.MethodGet) {
		return quotaErrorResponse(http.StatusMethodNotAllowed, "method_not_allowed")
	}
	if !isQuotaResourcePath(req.Path) {
		return quotaErrorResponse(http.StatusNotFound, "not_found")
	}
	if len(req.Body) > 0 {
		return quotaErrorResponse(http.StatusBadRequest, "bad_request")
	}

	pluginState.Lock()
	configured := pluginState.configured
	configPath := pluginState.configPath
	readConfig := pluginState.readConfig
	pluginState.Unlock()
	if !configured || configPath == "" || readConfig == nil {
		return quotaErrorResponse(http.StatusForbidden, "forbidden")
	}

	cfg, errRead := readConfig(configPath)
	if errRead != nil {
		return quotaErrorResponse(http.StatusForbidden, "forbidden")
	}
	if !cfg.loopback {
		return quotaErrorResponse(http.StatusForbidden, "forbidden")
	}
	if hasForwardingHeaders(req.Headers) {
		return quotaErrorResponse(http.StatusForbidden, "forbidden")
	}
	key, okKey := bearerClientKey(req.Headers)
	if !okKey || !cfg.allowsClientKey(key) {
		return quotaErrorResponse(http.StatusUnauthorized, "unauthorized")
	}
	windows, ok := quotaSnapshot(ctx, configPath, cfg, false)
	if !ok {
		return quotaErrorResponse(http.StatusForbidden, "forbidden")
	}
	return quotaOKResponse(windows)
}

// quotaSnapshot returns the cached pool-quota windows when they are
// fresh (pluginQuotaCacheTTL) unless force is set; force==true asks
// the collector for a fresh upstream reading (dashboard refresh=1).
func quotaSnapshot(ctx context.Context, configPath string, cfg quotaConfig, force bool) ([]poolUsageWindow, bool) {
	pluginState.Lock()
	defer pluginState.Unlock()
	collect, nowFn := pluginState.collect, pluginState.now
	if collect == nil {
		collect = collectPluginQuota
	}
	if nowFn == nil {
		nowFn = time.Now
	}

	// Re-check identity under lock: a reconfigure during auth must not
	// serve a snapshot collected under different settings.
	if !pluginState.configured || pluginState.configPath != configPath {
		return nil, false
	}
	if !force && pluginState.cache != nil && nowFn().Sub(pluginState.cacheAt) < pluginQuotaCacheTTL {
		cp := make([]poolUsageWindow, len(pluginState.cache))
		copy(cp, pluginState.cache)
		return cp, true
	}
	collectCtx, cancel := context.WithTimeout(ctx, pluginQuotaCollectDeadline)
	defer cancel()
	windows := sanitizePluginQuotaWindows(collect(collectCtx, cfg))
	stored := make([]poolUsageWindow, len(windows))
	copy(stored, windows)
	pluginState.cache = stored
	pluginState.cacheAt = nowFn()
	return stored, true
}

func quotaOKResponse(windows []poolUsageWindow) pluginapi.ManagementResponse {
	if windows == nil {
		windows = []poolUsageWindow{}
	}
	body, errMarshal := json.Marshal(quotaResponseBody{Windows: windows})
	if errMarshal != nil {
		return quotaErrorResponse(http.StatusInternalServerError, "internal_error")
	}
	return pluginapi.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers:    jsonHeaders(),
		Body:       body,
	}
}

func isQuotaResourcePath(path string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(path), "/")
	return trimmed == pluginQuotaResourcePath || trimmed == pluginQuotaFullResource
}

// forwardingHeaders are rejected outright: they must never be used to
// establish locality, and their presence means a proxy may be in path.
var forwardingHeaders = []string{
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port",
	"X-Real-Ip", "Forwarded", "Via",
}

func hasForwardingHeaders(headers http.Header) bool {
	for _, name := range forwardingHeaders {
		if len(headers.Values(name)) > 0 {
			return true
		}
	}
	return false
}

// bearerClientKey extracts exactly one Bearer credential. Multiple
// Authorization header values, non-Bearer schemes, empty tokens, and
// embedded whitespace are all rejected.
func bearerClientKey(headers http.Header) (string, bool) {
	values := headers.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	value := strings.TrimSpace(values[0])
	scheme, token, found := strings.Cut(value, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	// A second credential glued into the same value is still multiple.
	if strings.Contains(token, ",") && strings.Contains(strings.ToLower(token), "bearer") {
		return "", false
	}
	return token, true
}

// sanitizePluginQuotaWindows mirrors the stock route contract: known
// vendors/windows only, finite non-negative numbers, capped row count.
func sanitizePluginQuotaWindows(in []poolUsageWindow) []poolUsageWindow {
	out := make([]poolUsageWindow, 0, len(in))
	for _, w := range in {
		if len(out) >= 64 {
			break
		}
		if w.Vendor != "Codex" && w.Vendor != "CommandCode" {
			continue
		}
		if w.Window != "5h" && w.Window != "weekly" && w.Window != "monthly" {
			continue
		}
		if math.IsNaN(w.Used) || math.IsInf(w.Used, 0) || w.Used < 0 {
			continue
		}
		if math.IsNaN(w.Capacity) || math.IsInf(w.Capacity, 0) || w.Capacity < 0 {
			continue
		}
		if math.IsNaN(w.TightestRemaining) || math.IsInf(w.TightestRemaining, 0) {
			continue
		}
		if w.Reported < 0 {
			w.Reported = 0
		}
		if w.Accounts < 0 {
			w.Accounts = 0
		}
		if w.CooldownAccounts < 0 {
			w.CooldownAccounts = 0
		}
		if w.CooldownAccounts > w.Reported {
			w.CooldownAccounts = w.Reported
		}
		out = append(out, w)
	}
	return out
}

func okEnvelope(v any) ([]byte, error) {
	raw, errMarshal := json.Marshal(v)
	if errMarshal != nil {
		return nil, errMarshal
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}
