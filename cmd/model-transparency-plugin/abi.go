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
extern int ModelTransparencyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void ModelTransparencyPluginFree(void*, size_t);
extern void ModelTransparencyPluginShutdown(void);
*/
import "C"
import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"sync"
	"unsafe"
)

const maxCGoBytesLen = C.size_t(1<<31 - 1)

var abiState = struct {
	sync.RWMutex
	host      *C.cliproxy_host_api
	plugin    *pluginState
	shutting  bool
	retire    context.CancelFunc
	retireCtx context.Context
	inFlight  sync.WaitGroup
}{}
var lcMu sync.Mutex

type abiEnvelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *abiError       `json:"error,omitempty"`
}
type abiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type abiLCReq struct {
	ConfigYAML    []byte `json:"config_yaml"`
	PluginDir     string `json:"plugin_dir,omitempty"`
	SchemaVersion uint32 `json:"schema_version,omitempty"`
}

const maxPluginSchemaVersion uint32 = 8

func negotiatedPluginSchemaVersion(host uint32) uint32 {
	if host == 0 || host > maxPluginSchemaVersion {
		return maxPluginSchemaVersion
	}
	return host
}

type abiRegistration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  abiCapabilities    `json:"capabilities"`
}
type abiCapabilities struct {
	ManagementAPI       bool `json:"management_api"`
	ResponseInterceptor bool `json:"response_interceptor,omitempty"`
}

func main() {}
func retireGeneration() *pluginState {
	abiState.Lock()
	prevRetire := abiState.retire
	prevPlugin := abiState.plugin
	abiState.plugin = nil
	abiState.shutting = true
	abiState.retireCtx = nil
	abiState.retire = nil
	abiState.Unlock()
	if prevRetire != nil {
		prevRetire()
	}
	abiState.inFlight.Wait()
	stopBg()
	interceptResetCache()
	return prevPlugin
}
func publishGeneration(host *C.cliproxy_host_api, p *pluginState) {
	abiState.Lock()
	if host != nil {
		abiState.host = host
	}
	abiState.plugin = p
	abiState.shutting = false
	abiState.retireCtx, abiState.retire = context.WithCancel(context.Background())
	abiState.Unlock()
}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if host == nil || plugin == nil {
		return 1
	}
	lcMu.Lock()
	defer lcMu.Unlock()
	retireGeneration()
	publishGeneration(host, nil)
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.ModelTransparencyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.ModelTransparencyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.ModelTransparencyPluginShutdown)
	return 0
}

//export ModelTransparencyPluginCall
func ModelTransparencyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeABI(response, abiErrEnv("invalid_method", "method is required"))
		return 0
	}
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		if requestLen > maxCGoBytesLen {
			writeABI(response, abiErrEnv("request_too_large", "request payload is too large"))
			return 0
		}
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handleABIMethod(context.Background(), C.GoString(method), requestBytes)
	if errHandle != nil {
		writeABI(response, abiErrEnv("plugin_error", errHandle.Error()))
		return 0
	}
	writeABI(response, raw)
	return 0
}

//export ModelTransparencyPluginFree
func ModelTransparencyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export ModelTransparencyPluginShutdown
func ModelTransparencyPluginShutdown() {
	lcMu.Lock()
	defer lcMu.Unlock()
	abiState.Lock()
	abiState.shutting = true
	abiState.plugin = nil
	abiState.host = nil
	retire := abiState.retire
	abiState.retireCtx = nil
	abiState.retire = nil
	abiState.Unlock()
	if retire != nil {
		retire()
	}
	abiState.inFlight.Wait()
	stopBg()
}
func handleABIMethod(ctx context.Context, method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return handleReg(request)
	case pluginabi.MethodResponseInterceptAfter:
		p, callCtx, done, errP := beginCall()
		if errP != nil {
			// Fail open: unregistered / shutting-down interceptor returns
			// the response untouched.
			return interceptOKEnv(pluginapi.ResponseInterceptResponse{})
		}
		defer done()
		if !p.interceptsResponses() {
			// intercept_responses: false suppresses dispatch as well as the
			// advertised capability (exactly one interceptor stays active).
			return interceptOKEnv(pluginapi.ResponseInterceptResponse{})
		}
		// The fetch must observe BOTH the invocation context and the
		// generation context (retire cancels callCtx).
		merged := ctx
		if merged == nil {
			merged = context.Background()
		}
		callMerge, cancelMerge := context.WithCancel(merged)
		stopGen := context.AfterFunc(callCtx, cancelMerge)
		stopInv := context.AfterFunc(merged, cancelMerge)
		defer func() {
			stopGen()
			stopInv()
			cancelMerge()
		}()
		return handleResponseIntercept(callMerge, p, request)
	}
	p, callCtx, done, errPlugin := beginCall()
	if errPlugin != nil {
		return nil, errPlugin
	}
	defer done()
	if callCtx != nil {
		ctx = callCtx
	}
	switch method {
	case pluginabi.MethodManagementRegister:
		var req pluginapi.ManagementRegistrationRequest
		if errD := json.Unmarshal(request, &req); errD != nil {
			return nil, errD
		}
		resp, errCall := p.RegisterManagement(ctx, req)
		if errCall != nil {
			return nil, errCall
		}
		out := abiManagementRegistration{
			Routes:    make([]abiMgmtRoute, 0, len(resp.Routes)),
			Resources: make([]abiMgmtRoute, 0, len(resp.Resources)),
		}
		for _, route := range resp.Routes {
			out.Routes = append(out.Routes, abiMgmtRoute{
				Method:      route.Method,
				Path:        route.Path,
				Menu:        route.Menu,
				Description: route.Description,
			})
		}
		for _, route := range resp.Resources {
			out.Resources = append(out.Resources, abiMgmtRoute{
				Path:        route.Path,
				Menu:        route.Menu,
				Description: route.Description,
			})
		}
		return abiOKEnv(out)
	case pluginabi.MethodManagementHandle:
		var req pluginapi.ManagementRequest
		if errD := json.Unmarshal(request, &req); errD != nil {
			return nil, errD
		}
		resp, errCall := p.HandleManagement(ctx, req)
		if errCall != nil {
			return nil, errCall
		}
		return abiOKEnv(resp)
	case pluginabi.MethodRequestComplete:
		return abiOKEnv(struct{}{})
	default:
		return abiErrEnv("unknown_method", "unknown method: "+method), nil
	}
}
func handleReg(request []byte) ([]byte, error) {
	var req abiLCReq
	if errD := json.Unmarshal(request, &req); errD != nil {
		return nil, errD
	}
	lcMu.Lock()
	defer lcMu.Unlock()
	abiState.RLock()
	shutting := abiState.shutting
	abiState.RUnlock()
	if shutting {
		return nil, fmt.Errorf("model-transparency plugin is shutting down")
	}
	p, errBuild := buildPlug(req.ConfigYAML, req.PluginDir)
	if errBuild != nil {
		return nil, errBuild
	}
	retireGeneration()
	publishGeneration(nil, p)
	p.startBg()
	return abiOKEnv(abiRegistration{
		SchemaVersion: negotiatedPluginSchemaVersion(req.SchemaVersion),
		Metadata:      p.metadata(),
		Capabilities: abiCapabilities{
			ManagementAPI:       true,
			ResponseInterceptor: p.interceptsResponses(),
		},
	})
}
func beginCall() (*pluginState, context.Context, func(), error) {
	abiState.Lock()
	defer abiState.Unlock()
	if abiState.shutting {
		return nil, nil, nil, fmt.Errorf("model-transparency plugin is shutting down")
	}
	if abiState.plugin == nil {
		return nil, nil, nil, fmt.Errorf("model-transparency plugin is not registered")
	}
	if abiState.retireCtx == nil {
		abiState.retireCtx, abiState.retire = context.WithCancel(context.Background())
	}
	ctx := abiState.retireCtx
	abiState.inFlight.Add(1)
	return abiState.plugin, ctx, abiState.inFlight.Done, nil
}
func abiOKEnv(v any) ([]byte, error) {
	raw, errM := json.Marshal(v)
	if errM != nil {
		return nil, errM
	}
	return json.Marshal(abiEnvelope{OK: true, Result: raw})
}
func abiErrEnv(code, message string) []byte {
	raw, _ := json.Marshal(abiEnvelope{OK: false, Error: &abiError{Code: code, Message: message}})
	return raw
}
func writeABI(response *C.cliproxy_buffer, raw []byte) {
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

type abiMgmtRoute struct {
	Method      string `json:"method,omitempty"`
	Path        string `json:"path,omitempty"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}
type abiManagementRegistration struct {
	Routes    []abiMgmtRoute `json:"routes,omitempty"`
	Resources []abiMgmtRoute `json:"resources,omitempty"`
}
