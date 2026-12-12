//go:build cgo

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

static int call_stored_host(const char* method, const uint8_t* req, size_t req_len, cliproxy_buffer* resp) {
	if (stored_host == NULL || stored_host->call == NULL) {
		return -1;
	}
	return stored_host->call(stored_host->host_ctx, method, req, req_len, resp);
}

static void free_stored_host_buffer(void* ptr, size_t len) {
	if (stored_host == NULL || stored_host->free_buffer == NULL) {
		return;
	}
	stored_host->free_buffer(ptr, len);
}
*/
import "C"

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// model-efforts: broadcast each model's already-resolved thinking levels onto
// plain /v1/models responses as reasoning_efforts. Levels are fetched live
// from CPA itself (the grok-shell twin of /v1/models, which CPA already
// emits with levels) using the caller's own Authorization. No model IDs,
// level lists, provider names, ports, or ladders are hardcoded anywhere:
// if CPA declares nothing for a model, nothing is injected for it. (CPA
// itself defaults undeclared models to its own thinking levels — see
// config.example.yaml — so the twin normally declares every model.)

const (
	pluginVersion = "0.1.0"

	// Levels are public catalog metadata, identical for every caller, so a
	// short TTL is safe and keeps reloads cheap. Failures are not cached.
	levelsCacheTTL = 30 * time.Second

	// Twin fetch bounds: model lists are small; anything larger is not a
	// catalog we should trust or spend time on.
	maxTwinBodyBytes     = 4 << 20
	maxInterceptBodySize = 8 << 20

	// JSON field carrying the per-call host callback context CPA opens for
	// this interceptor invocation. The host requires it on host.http.do
	// calls made from within an intercept (see rpc_client.go).
	hostCallbackIDJSON = "host_callback_id"
)

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type emptyResponse struct{}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	ResponseInterceptor bool `json:"response_interceptor"`
}

// --- process state (single plugin instance per DLL load) ---

type levelsCache struct {
	byModel   map[string][]string
	fetchedAt time.Time
}

// pluginState holds the levels cache plus two indirection points so tests
// can stub the live twin fetch and the host callback without cgo. The
// defaults are wired in init() to break the initialization cycle between
// the state literal and the functions it points at.
var pluginState struct {
	sync.Mutex
	cache levelsCache
	now   func() time.Time
	// fetchLevels is indirected for tests; production uses fetchLevelsLive.
	fetchLevels func(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error)
	// hostCall performs one host callback (host.http.do) and returns the
	// result payload inside the standard {ok,result,error} envelope.
	hostCall func(method string, payload []byte) ([]byte, error)
}

func init() {
	pluginState.now = time.Now
	pluginState.fetchLevels = fetchLevelsLive
	pluginState.hostCall = hostCallLive
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	C.store_host_api(host)
	setHostcallHostAPI(host)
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
	pluginState.cache = levelsCache{}
	pluginState.Unlock()
}

func handlePluginMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return okEnvelope(pluginRegistration())
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		pluginState.Lock()
		pluginState.cache = levelsCache{}
		pluginState.Unlock()
		return okEnvelope(emptyResponse{})
	case pluginabi.MethodResponseInterceptAfter:
		return handleResponseIntercept(request)
	default:
		return errorEnvelope("unknown_method", "unknown method"), nil
	}
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "model-efforts",
			Version:          pluginVersion,
			Author:           "local",
			GitHubRepository: "local/unpublished",
		},
		Capabilities: registrationCapability{ResponseInterceptor: true},
	}
}

// rpcResponseInterceptRequest mirrors the host's wire shape
// (internal/pluginhost/rpc_schema.go): the embedded intercept request plus
// the per-call host callback ID used for in-intercept host calls.
