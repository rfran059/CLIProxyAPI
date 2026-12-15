package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Round-38 regressions.

// A1: mixed interpretations — '%72ed+blue' decodes path-wise to A's
// 'red+blue' and query-wise to B's 'red blue'; B refused, A allowed
// only when unambiguous.
func TestR38MixedDecodingConflicts(t *testing.T) {
	comps := credentialComponents("/v1/models?k=%72ed+blue", []string{"red+blue", "red blue"})
	hasRaw, hasDec := false, false
	for _, c := range comps {
		if c == "red+blue" {
			hasDec = true
		}
		if c == "red blue" {
			hasRaw = true
		}
	}
	if !hasRaw || !hasDec {
		t.Fatalf("both path- and query-decoded interpretations required, got %v", comps)
	}
	var hitsA, hitsB int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, dataBody(modelJ("auto/model-a", "CleanA")))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"red+blue\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"red blue\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?k=%72ed+blue", Providers: []string{"ProvB"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("conflicting mixed-decoding must refuse ProvB, hits=%d", hitsB)
	}
}

// A2: direct merge-free malformed shorthand → terminal withholding.
func TestR38DirectMalformedShorthandWithholds(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean38")))
	})
	cases := map[string]string{
		"null-shorthand":   "keys:\n            - null\n",
		"custom-shorthand": "keys:\n            - !custom zzz38\n",
		"null-entry-field": "keys:\n            - api-key: null\n",
	}
	for name, decl := range cases {
		content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: BadProv\n          base-url: http://127.0.0.1:1\n          " + decl +
			"          models:\n            - name: auto/model-a\n" +
			"        - name: GoodProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"kgood38\"\n" +
			"          models:\n            - name: auto/model-a\n"
		path, _ := writeProbeCfg(t, content)
		before := string(rd(path))
		atomic.StoreInt32(&hits, 0)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
		rep, _ := p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hits) != 0 {
			t.Fatalf("%s: must stop dispatch, hits=%d", name, hits)
		}
		if rep.Written || string(rd(path)) != before {
			t.Fatalf("%s: must never write", name)
		}
		if _, errStat := os.Stat(path + histS); errStat == nil {
			t.Fatalf("%s: no history may be created", name)
		}
	}
}

// A4: concurrent cancelled waiter must not disturb active run's
// authority or classification.
func TestR38CancelledWaiterDoesNotDisturbActiveRun(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var relOnce sync.Once
	defer relOnce.Do(func() { close(release) })
	srv := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		wb(w, dataBody(modelJ("auto/model-a", "Clean38")))
	})
	cred := "r38conccred"
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ConcProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	// Saturated inherited snapshot (would poison if consulted).
	big := newSens()
	for i := 0; i < sensMaxN; i++ {
		big.add(fmt.Sprintf("csc38tok%04dXXXX", i))
	}
	p.sensNow = big
	doneActive := make(chan struct{})
	var repActive *RunReport
	go func() {
		defer close(doneActive)
		repActive, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("active run never entered upstream")
	}
	// Competing cancelled invocation while active run is blocked.
	ctxCancelled, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	repWait, errWait := p.runSync(ctxCancelled, syncOpts{})
	if errWait == nil {
		t.Fatal("cancelled waiter must error")
	}
	if repWait != nil && strings.Contains(repWait.Error, "exceeded safe limits") {
		t.Fatalf("waiter classification must be cancellation, not inherited overflow: %+v", repWait)
	}
	// Active run still owns authority and completes cleanly.
	relOnce.Do(func() { close(release) })
	select {
	case <-doneActive:
	case <-time.After(15 * time.Second):
		t.Fatal("active run never completed")
	}
	if repActive == nil || repActive.Error != "" {
		t.Fatalf("active run must complete cleanly despite waiter: %+v", repActive)
	}
	surf := reportSurface(repActive) + reportSurface(p.last)
	if strings.Contains(surf, cred) {
		t.Fatal("active run credential leaked")
	}
	// Views after completion: active run published its snapshot.
	st := p.statusP()
	if strings.Contains(fmt.Sprint(st), cred) {
		t.Fatalf("status leaked credential after concurrent runs: %v", st)
	}
}

// B (per-credential-attempt barrier): attempt 1 mints via redirect
// and fails (500 after redirect); attempt 2 (next credential) blocks;
// views during attempt 2 must already mask attempt-1 forms.
func TestR38PerCredentialAttemptBarrier(t *testing.T) {
	minted := "r38credmint"
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	var relOnce sync.Once
	defer relOnce.Do(func() { close(release2) })
	var calls int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		auth := r.Header.Get("Authorization")
		if strings.Contains(auth, "keyfirst38") {
			if strings.Contains(r.URL.Path, minted) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Location", "/v1/"+minted+"/models")
			w.WriteHeader(http.StatusFound)
			return
		}
		_ = n
		select {
		case entered2 <- struct{}{}:
		default:
		}
		<-release2
		wb(w, dataBody(modelJ("auto/model-a", "Clean38")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: CredProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"keyfirst38\"\n            - api-key: \"keysecond38\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-entered2:
	case <-time.After(15 * time.Second):
		t.Fatal("second credential attempt never entered")
	}
	p.mu.Lock()
	_, _, okBudget := p.viewStateLocked()
	secrets, _, _ := p.viewStateLocked()
	p.mu.Unlock()
	_ = okBudget
	found := false
	for _, s := range secrets {
		if s == minted {
			found = true
		}
	}
	if !found {
		t.Fatal("attempt-1 minted credential must be visible to management views during attempt 2")
	}
	relOnce.Do(func() { close(release2) })
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("run never completed")
	}
}

// B2: binary group proxy with API-key override routes via proxy.
func TestR38BinaryProxyWithOverride(t *testing.T) {
	proxied := "r38proxiedreq"
	var hitsProxy int32
	proxySrv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsProxy)
		wb(w, dataBody(modelJ("auto/model-a", "Clean38")))
	})
	_ = proxied
	proxyURL := "http://" + strings.TrimPrefix(proxySrv.URL, "http://")
	enc := base64.StdEncoding.EncodeToString([]byte(proxyURL))
	// Group proxy is binary-tagged; an api_keys override supplies the
	// credential. Routing must use the DECODED proxy (request hits
	// the proxy), never a direct connection to the dead base-url.
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BinOvrProv\n          base-url: http://127.0.0.1:1\n" +
		"          proxy-url: !!binary " + enc + "\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys: map[string]string{"BinOvrProv": "kovr38"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsProxy) == 0 {
		t.Fatalf("binary group proxy must route override request via proxy: %+v", rep)
	}
	if strings.Contains(reportSurface(rep), "kovr38") {
		t.Fatal("override credential leaked")
	}
}
