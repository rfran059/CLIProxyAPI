//go:build cgo

package main

/*
// This file's C helpers are TU-local `static`s (cgo compiles each
// file's preamble separately; extern definitions collide at link).
// hostcallStoredHost below is set from the Go side by
// setHostcallHostAPI(), called from cliproxy_plugin_init.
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

static const cliproxy_host_api* hostcall_stored_host;

static void hostcall_store(const cliproxy_host_api* host) {
	hostcall_stored_host = host;
}

static int hostcall_call(const char* method, const uint8_t* req, size_t req_len, cliproxy_buffer* resp) {
	if (hostcall_stored_host == NULL || hostcall_stored_host->call == NULL) {
		return -1;
	}
	return hostcall_stored_host->call(hostcall_stored_host->host_ctx, method, req, req_len, resp);
}

static void hostcall_free(void* ptr, size_t len) {
	if (hostcall_stored_host == NULL || hostcall_stored_host->free_buffer == NULL) {
		return;
	}
	hostcall_stored_host->free_buffer(ptr, len);
}
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unsafe"

)


var (
	errNoHost          = &simpleError{"no host for twin fetch"}
	errNoAuth          = &simpleError{"no authorization for twin fetch"}
	errTwinBadStatus   = &simpleError{"twin fetch failed"}
	errHostUnavailable = &simpleError{"host callback unavailable"}
)

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

// setHostcallHostAPI registers this TU's copy of the host API so
// hostCallLive (this file) reaches the same CPA host callbacks as
// plugin.go's helpers. Called from cliproxy_plugin_init.
func setHostcallHostAPI(host *C.cliproxy_host_api) {
	C.hostcall_store(host)
}

// hostCallLive performs one host callback through the stored C host API and
// unwraps the {ok,result,error} envelope. The raw result payload is
// returned; envelope errors become a generic error (never echoed).
func hostCallLive(method string, payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, errHostUnavailable
	}
	cMethod := C.CString(method)
	if cMethod == nil {
		return nil, errHostUnavailable
	}
	defer C.free(unsafe.Pointer(cMethod))

	var reqPtr *C.uint8_t
	if len(payload) > 0 {
		reqPtr = (*C.uint8_t)(C.CBytes(payload))
		if reqPtr == nil {
			return nil, errHostUnavailable
		}
		defer C.free(unsafe.Pointer(reqPtr))
	}

	var resp C.cliproxy_buffer
	code := C.hostcall_call(cMethod, reqPtr, C.size_t(len(payload)), &resp)
	if code != 0 || resp.ptr == nil || resp.len == 0 {
		return nil, errHostUnavailable
	}
	defer C.hostcall_free(resp.ptr, resp.len)

	raw := C.GoBytes(resp.ptr, C.int(resp.len))
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		return nil, errHostUnavailable
	}
	if len(env.Result) == 0 {
		return []byte("{}"), nil
	}
	return env.Result, nil
}

// --- body merge ---

// mergeReasoningEfforts injects reasoning_efforts into each list entry whose
// id has declared levels. Returns (nil,false) on any shape it does not
// fully understand (fail-open).
func mergeReasoningEfforts(body []byte, levels map[string][]string) ([]byte, bool) {
	if len(body) == 0 || len(levels) == 0 {
		return nil, false
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, false
	}
	changed := false
	for _, key := range []string{"data", "models"} {
		entries, ok := doc[key].([]any)
		if !ok {
			continue
		}
		for _, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				continue
			}
			id, _ := entry["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			modelLevels, exists := levels[id]
			if !exists || len(modelLevels) == 0 {
				continue
			}
			efforts := make([]any, 0, len(modelLevels))
			for _, level := range modelLevels {
				efforts = append(efforts, map[string]any{"value": level})
			}
			entry["reasoning_efforts"] = efforts
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	rewritten, errMarshal := json.Marshal(doc)
	if errMarshal != nil {
		return nil, false
	}
	return rewritten, true
}

// --- ABI helpers (same shapes as pool-usage) ---

// debugLog stages are written only when MODEL_EFFORTS_DEBUG is set, and
// carry error classes/stage names only — never header values, bodies, or
// callback IDs.
func debugLog(stage string, err error) {
	if os.Getenv("MODEL_EFFORTS_DEBUG") == "" {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "model-efforts: %s: %v\n", stage, err)
		return
	}
	fmt.Fprintf(os.Stderr, "model-efforts: %s\n", stage)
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
