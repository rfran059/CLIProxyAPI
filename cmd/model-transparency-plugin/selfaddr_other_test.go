//go:build cgo && !windows

package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Non-Windows cgo builds deliberately lack the OS TCP-table ownership proof,
// so interception must fail open without ever dialing or sending a twin
// request. The plugin state carries a REAL concrete-loopback config so
// discovery reaches the real non-Windows ownership implementation rather than
// exiting early for lack of a config path.
func TestMTNonWindowsInterceptFailsOpenWithoutTwinRequest(t *testing.T) {
	interceptResetCache()
	cfgPath, _ := writeProbeCfg(t, "config-version: 8\nserver:\n  host: \"127.0.0.1\"\n  port: 18888\n")
	if ep := configuredLoopbackEndpoint(cfgPath); ep != "127.0.0.1:18888" {
		t.Fatalf("test config must resolve to a concrete loopback endpoint, got %q", ep)
	}
	p := &pluginState{cfg: Config{ConfigPath: cfgPath, InterceptResponses: true}}
	// The real non-Windows ownership implementation denies ownership.
	if owned, ok := ownedLoopbackEndpoints(uint32(1)); ok || len(owned) != 0 {
		t.Fatalf("non-Windows ownership must fail closed: owned=%v ok=%v", owned, ok)
	}
	if ep := resolveSelfAddress(p); ep != "" {
		t.Fatalf("non-Windows discovery must fail closed for a concrete-loopback config, got %q", ep)
	}

	prevAddr := interceptState.resolveAddr
	interceptState.resolveAddr = resolveSelfAddress
	prevDial := dialTwinFn
	dials := 0
	dialTwinFn = func(ctx context.Context, endpoint string) (net.Conn, error) {
		dials++
		return nil, errTwinRequest
	}
	defer func() {
		interceptState.resolveAddr = prevAddr
		dialTwinFn = prevDial
		interceptResetCache()
	}()

	levels, err := fetchLevelsFromTwin(context.Background(), p, http.Header{"Authorization": {"Bearer k"}})
	if err == nil || len(levels) != 0 {
		t.Fatalf("non-Windows discovery must fail closed: %v %v", levels, err)
	}
	if dials != 0 {
		t.Fatalf("non-Windows build must never dial the twin: dials=%d", dials)
	}
	// Handler path: eligible response passes through untouched with zero dials.
	payload, err := json.Marshal(rpcResponseInterceptRequest{
		ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
			Kind:           pluginapi.ResponseInterceptKindModelList,
			StatusCode:     http.StatusOK,
			Body:           []byte(mtPlainListBody),
			RequestHeaders: http.Header{"Authorization": {"Bearer k"}},
		},
	})
	mustNoErr(t, err)
	raw, errH := handleResponseIntercept(context.Background(), p, payload)
	mustNoErr(t, errH)
	var resp pluginapi.ResponseInterceptResponse
	mustNoErr(t, json.Unmarshal(mtUnwrap(t, raw), &resp))
	if len(resp.Body) != 0 || dials != 0 {
		t.Fatalf("non-Windows handler must pass through without dial: body=%d dials=%d", len(resp.Body), dials)
	}
}
