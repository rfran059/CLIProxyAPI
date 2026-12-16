package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func TestConfigSaveStalledSidecarDoesNotBlockInterceptorDispatch(t *testing.T) {
	interceptResetCache()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean"))) })
	path, _ := writeProbeCfg(t, "config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		"        - name: StallProv\n          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"kstall\"\n          models:\n            - name: auto/model-a\n")
	req, errM := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("config_path: " + path + "\nsync_on_start: false\nintercept_responses: true\n"),
		SchemaVersion: 12,
	})
	mustNoErr(t, errM)
	raw, errReg := handleReg(req)
	mustNoErr(t, errReg)
	var reg abiRegistration
	if err := json.Unmarshal(mtUnwrap(t, raw), &reg); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	if !reg.Capabilities.ResponseInterceptor {
		t.Fatal("interceptor capability must be enabled for barrier test")
	}
	abiState.RLock()
	p := abiState.plugin
	abiState.RUnlock()
	if p == nil {
		t.Fatal("registered plugin state missing")
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()
	configSaveBarrier = func() {
		enteredOnce.Do(func() { close(entered) })
		<-release
	}
	defer func() { configSaveBarrier = nil }()

	updateDone := make(chan struct {
		status int
		err    error
	}, 1)
	go func() {
		resp, errP := p.updateConfigP(pluginapi.ManagementRequest{
			Method: "POST",
			Path:   "/model-transparency/config",
			Body:   []byte(`{"config":{"timeout_seconds":44}}`),
		})
		updateDone <- struct {
			status int
			err    error
		}{resp.StatusCode, errP}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("save did not reach sidecar barrier")
	}

	// While settings I/O is stalled, a canceled interceptor invocation must
	// still dispatch and return promptly (enable flag read is lock-free and
	// the save holds no settings mutex during sidecar I/O).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	payload := mtInterceptReq(t, mtPlainListBody, http.Header{})
	dispatchDone := make(chan error, 1)
	go func() {
		rawResp, errI := handleABIMethod(ctx, pluginabi.MethodResponseInterceptAfter, payload)
		if errI != nil {
			dispatchDone <- errI
			return
		}
		var resp pluginapi.ResponseInterceptResponse
		if err := json.Unmarshal(mtUnwrap(t, rawResp), &resp); err != nil {
			dispatchDone <- err
			return
		}
		if len(resp.Body) != 0 {
			dispatchDone <- &dispatchBodyError{}
			return
		}
		dispatchDone <- nil
	}()
	select {
	case errD := <-dispatchDone:
		if errD != nil {
			t.Fatalf("canceled interceptor dispatch while save stalled: %v", errD)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("interceptor dispatch blocked while settings save stalled on sidecar I/O")
	}
	releaseFn()
	select {
	case res := <-updateDone:
		if res.err != nil || res.status != http.StatusOK {
			t.Fatalf("stalled save final result status=%d err=%v", res.status, res.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stalled save did not complete after release")
	}
}

type dispatchBodyError struct{}

func (*dispatchBodyError) Error() string { return "canceled dispatch must pass response through untouched" }
