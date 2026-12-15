//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// TestR16RetireTransition exercises the PRODUCTION shared transition
// (retireGeneration + publishGeneration) used by both
// cliproxy_plugin_init and handleReg: a blocked gen-1 call must be
// cancelled and joined before the transition returns, and replacement
// must not publish until then.
func TestR16RetireTransition(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		"        - name: Blocked\n          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"key-blocked-16\"\n"+
		"          models:\n            - name: auto/model-a\n"), 0o644))
	req, errM := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("config_path: " + path + "\nsync_on_start: false\n"),
		SchemaVersion: 12,
	})
	mustNoErr(t, errM)
	_, errReg := handleReg(req)
	mustNoErr(t, errReg)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p, ctx, fin, errB := beginCall()
		if errB != nil {
			t.Errorf("beginCall: %v", errB)
			return
		}
		defer fin()
		// Retire cancels this context; runSync must stop promptly.
		_, errRS := p.runSync(ctx, syncOpts{})
		if errRS == nil {
			t.Errorf("retired call must not succeed")
		}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("blocked call never entered upstream")
	}
	// Real production transition (same calls init/register perform).
	lcMu.Lock()
	transitioned := make(chan struct{})
	go func() {
		defer close(transitioned)
		retireGeneration()
		publishGeneration(nil, nil)
	}()
	select {
	case <-transitioned:
	case <-time.After(20 * time.Second):
		t.Fatal("retire transition deadlocked")
	}
	lcMu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("retired generation call never finished after transition")
	}
	close(release)
	// Restore a usable generation for later lifecycle tests.
	abiState.Lock()
	abiState.shutting = false
	abiState.retireCtx, abiState.retire = context.WithCancel(context.Background())
	abiState.Unlock()
}

// TestR16RetireTransitionBarrier proves join-before-publication
// deterministically: the gen-1 call is held AFTER cancellation is
// observed but BEFORE its inFlight.Done runs; retirement must not
// return (and no replacement may publish) while the barrier is held.
func TestR16RetireTransitionBarrier(t *testing.T) {
	entered := make(chan struct{}, 1)
	cancelledSeen := make(chan struct{})
	releaseFinish := make(chan struct{})
	srv := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done() // unblocks when retire cancels the ctx
		close(cancelledSeen)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		"        - name: Blocked\n          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"key-blocked-16\"\n"+
		"          models:\n            - name: auto/model-a\n"), 0o644))
	req, errM := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("config_path: " + path + "\nsync_on_start: false\n"),
		SchemaVersion: 12,
	})
	mustNoErr(t, errM)
	_, errReg := handleReg(req)
	mustNoErr(t, errReg)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p, ctx, fin, errB := beginCall()
		if errB != nil {
			t.Errorf("beginCall: %v", errB)
			return
		}
		_, _ = p.runSync(ctx, syncOpts{})
		// Hold AFTER runSync returned (cancellation observed upstream)
		// but BEFORE signalling completion.
		<-releaseFinish
		fin()
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("blocked call never entered upstream")
	}
	lcMu.Lock()
	transitioned := make(chan struct{})
	go func() {
		defer close(transitioned)
		retireGeneration()
		publishGeneration(nil, nil)
	}()
	// Cancellation must reach the upstream handler...
	select {
	case <-cancelledSeen:
	case <-time.After(10 * time.Second):
		t.Fatal("retire did not cancel the gen-1 call")
	}
	// ...but retirement must NOT have returned while the call is held
	// before its Done: joining is load-bearing, not incidental.
	select {
	case <-transitioned:
		t.Fatal("retirement returned before in-flight call joined")
	case <-time.After(500 * time.Millisecond):
	}
	// No replacement obtainable while held: plugin is nil + shutting.
	abiState.RLock()
	pluginNil := abiState.plugin == nil
	shuttingNow := abiState.shutting
	abiState.RUnlock()
	if !pluginNil || !shuttingNow {
		t.Fatalf("generation must be unpublished during join: pluginNil=%v shutting=%v", pluginNil, shuttingNow)
	}
	close(releaseFinish)
	select {
	case <-transitioned:
	case <-time.After(15 * time.Second):
		t.Fatal("retirement did not complete after release")
	}
	lcMu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("held call never finished after release")
	}
	abiState.Lock()
	abiState.shutting = false
	abiState.retireCtx, abiState.retire = context.WithCancel(context.Background())
	abiState.Unlock()
}

// TestR16OwnershipSameLengthSave: an intervening same-length,
// different-content save between settledOwned and restoreOwned must be
// detected by the exact-prefix check through the handle and survive.
func TestR16OwnershipSameLengthSave(t *testing.T) {
	path, cfg, doc, newRaw := wCfgFx(t)
	real := writeIPReal
	orig := rd(path)
	sameLen := append([]byte(nil), newRaw[:10]...)
	sameLen[0] ^= 0xFF
	restoreSrc := restoreIP
	defer func() { restoreIP = restoreSrc }()
	var saved writeResult
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, errW := real(dst, data[:10], mode)
		saved = res
		stubResult = res
		if errW != nil {
			return errW
		}
		// Intervening same-length, different-content independent save.
		if errS := os.WriteFile(dst, sameLen, mode); errS != nil {
			return errS
		}
		return errInjectedWrite
	})()
	_, err := writeAt(ctxBG, cfg, doc, newRaw)
	if err == nil {
		t.Fatal("writeAt must surface the injected failure")
	}
	// settledOwned refuses (content mismatch) — file untouched.
	if got := rd(path); string(got) != string(sameLen) {
		t.Fatalf("same-length save clobbered: %q", got)
	}
	// Direct restoreOwned call with the mutated bytes present also refuses.
	if errR := restoreSrc(path, orig, 0o644, saved); errR == nil {
		t.Fatal("restoreOwned must refuse same-length different-content save")
	}
	if got := rd(path); string(got) != string(sameLen) {
		t.Fatalf("restoreOwned clobbered intervening save: %q", got)
	}
	if !strings.Contains(err.Error(), "unproven") && !strings.Contains(err.Error(), "left untouched") {
		t.Fatalf("unexpected error shape: %v", err)
	}
}

var errInjectedWrite = errors.New("injected failure after intervening save")

// TestR19ABIParseErrorSanitized exercises the PRODUCTION envelope path:
// handleABIMethod(register) errors are encoded by ModelTransparencyPluginCall
// via abiErrEnv("plugin_error", err). Decodes the envelope and requires
// the plugin_error code, a sanitized diagnostic, and no canary.
func TestR19ABIParseErrorSanitized(t *testing.T) {
	// Install a known registerable generation first so the failure below
	// is attributable to the malformed config, not lifecycle state.
	dir := t.TempDir()
	goodPath := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(goodPath, []byte("config-version: 8\n"), 0o644))
	goodReq, _ := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("config_path: " + goodPath + "\nsync_on_start: false\n"),
		SchemaVersion: 12,
	})
	if _, errGood := handleABIMethod(context.Background(), pluginabi.MethodPluginRegister, goodReq); errGood != nil {
		t.Fatalf("setup register: %v", errGood)
	}
	// Restore a usable generation on exit (Shutdown would leave
	// shutting=true for later lifecycle tests).
	defer func() {
		abiState.Lock()
		abiState.shutting = false
		abiState.retireCtx, abiState.retire = context.WithCancel(context.Background())
		abiState.Unlock()
	}()
	badReq, _ := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("api_keys: \"abicanary99\"\n"),
		SchemaVersion: 12,
	})
	_, errReg := handleABIMethod(context.Background(), pluginabi.MethodPluginRegister, badReq)
	if errReg == nil {
		t.Fatal("malformed config must fail registration")
	}
	if strings.Contains(errReg.Error(), "abicanary99") {
		t.Fatalf("registration error leaked canary: %v", errReg)
	}
	// Production envelope encoding (same call ModelTransparencyPluginCall
	// makes): decode and verify code + safe message.
	env := abiErrEnv("plugin_error", errReg.Error())
	var decoded abiEnvelope
	mustNoErr(t, json.Unmarshal(env, &decoded))
	if decoded.OK {
		t.Fatal("envelope must be failure")
	}
	if decoded.Error == nil || decoded.Error.Code != "plugin_error" {
		t.Fatalf("envelope code = %+v, want plugin_error", decoded.Error)
	}
	if strings.Contains(decoded.Error.Message, "abicanary99") {
		t.Fatalf("envelope message leaked canary: %q", decoded.Error.Message)
	}
	if !strings.Contains(decoded.Error.Message, "parse plugin config") {
		t.Fatalf("envelope message must carry the sanitized category, got %q", decoded.Error.Message)
	}
}
