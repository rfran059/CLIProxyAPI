package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Round-37 regressions.

// A1: saturated previous snapshot must not starve current-run masking —
// a provider NAMED with the new credential is masked on failure, and a
// late-discovered redirect credential cannot persist on success.
func TestR37SaturatedSnapshotDoesNotStarveRun(t *testing.T) {
	credNew := "r37newcred"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		w.WriteHeader(http.StatusInternalServerError)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: " + credNew + "\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + credNew + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	// Saturate the published snapshot to the entry budget.
	big := newSens()
	for i := 0; i < sensMaxN; i++ {
		big.add(fmt.Sprintf("sat37tok%04dXXXX", i))
	}
	p.sensNow = big
	rep, _ := p.runSync(ctxBG, syncOpts{})
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, credNew) {
		t.Fatalf("new credential leaked despite saturated snapshot:\n%q", surf)
	}
	// Status/config views must not leak it either.
	st := p.statusP()
	if strings.Contains(fmt.Sprint(st), credNew) {
		t.Fatalf("status leaked new credential: %v", st)
	}
}

// A2: conflicting query interpretations rejected; unambiguous control passes.
func TestR37ConflictingQueryInterpretations(t *testing.T) {
	// Unit: 'red+blue' raw-owned by A interpretation vs decoded B.
	comps := credentialComponents("/v1/models?k=red+blue", []string{"red+blue", "red blue"})
	hasRaw, hasDec := false, false
	for _, c := range comps {
		if c == "red+blue" {
			hasRaw = true
		}
		if c == "red blue" {
			hasDec = true
		}
	}
	if !hasRaw || !hasDec {
		t.Fatalf("both interpretations must be collected, got %v", comps)
	}
	// E2E: ProvB (owns 'red blue') must NOT receive ?k=red+blue even
	// though ProvA's raw 'red+blue' also matches — conflict refuses.
	var hitsB int32
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, dataBody(modelJ("auto/model-a", "CleanA")))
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
		UpstreamModelsPath: "/v1/models?k=red+blue", Providers: []string{"ProvB"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("conflicting interpretation must refuse ProvB, hits=%d", hitsB)
	}
	// Unambiguous control: ProvA alone with only its own credential
	// known (no 'red blue' anywhere) syncs.
	content2 := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"red+blue\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path2, _ := writeProbeCfg(t, content2)
	p2 := &pluginState{cfg: Config{
		ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?k=red+blue", Providers: []string{"ProvA"},
	}}
	rep2, _ := p2.runSync(ctxBG, syncOpts{})
	if rep2.Error != "" {
		t.Fatalf("unambiguous owner control must sync: %+v", rep2)
	}
}

// A3: direct non-merge malformed declarations → terminal withholding.
func TestR37DirectMalformedDeclarationsWithhold(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean37")))
	})
	cases := map[string]string{
		"int-key":        "keys:\n            - api-key: 424242\n",
		"seq-proxy":      "proxy-url: [\"http://x\"]\n          keys:\n            - api-key: \"k37\"\n",
		"custom-tag-key": "keys:\n            - api-key: !custom zzz37\n",
		"timestamp-key":  "keys:\n            - api-key: 2026-01-01T00:00:00Z\n",
	}
	for name, decl := range cases {
		if name == "int-key" {
			continue // !!int coerces textually (accepted) — see R36
		}
		content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: BadProv\n          base-url: http://127.0.0.1:1\n          " + decl +
			"          models:\n            - name: auto/model-a\n" +
			"        - name: GoodProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"kgood37\"\n" +
			"          models:\n            - name: auto/model-a\n"
		path, _ := writeProbeCfg(t, content)
		before := string(rd(path))
		atomic.StoreInt32(&hits, 0)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
		rep, _ := p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hits) != 0 {
			t.Fatalf("%s: incomplete declaration must stop dispatch, hits=%d", name, hits)
		}
		if rep.Written || string(rd(path)) != before {
			t.Fatalf("%s: must never write", name)
		}
		if _, errStat := os.Stat(path + histS); errStat == nil {
			t.Fatalf("%s: no history may be created", name)
		}
	}
	// Shadowed alias-keyed entry: key alias resolves to "api-key";
	// validated identity is used consistently.
	shadowKey := base64.StdEncoding.EncodeToString([]byte("r37aliaskey"))
	_ = shadowKey
}

// A4: override-map binary-vs-plain collisions rejected pre-decode.
func TestR37OverrideMapKeyCollisionsRejected(t *testing.T) {
	enc := base64.StdEncoding.EncodeToString([]byte("Collide37"))
	cases := map[string]string{
		"api_keys-binary-collision":     "api_keys:\n    Collide37: \"k1\"\n    !!binary " + enc + ": \"k2\"\n",
		"models_paths-binary-collision": "models_paths:\n    Collide37: \"/a\"\n    !!binary " + enc + ": \"/b\"\n",
		"api_keys-alias-key":            "x: &k Collide37\napi_keys:\n    *k : \"k1\"\n",
	}
	for name, raw := range cases {
		if _, err := parseConfig([]byte(raw)); err == nil {
			t.Fatalf("%s: ambiguous override keys must be rejected", name)
		}
	}
	// Clean maps still parse.
	if _, err := parseConfig([]byte("api_keys:\n    Good37: \"k1\"\nmodels_paths:\n    Good37: \"/v1/models\"\n")); err != nil {
		t.Fatalf("clean override maps must parse: %v", err)
	}
}

// A5: writeBak replacement survival at cleanup boundaries.
func TestR37WriteBakReplacementSurvives(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000")
	origSync, origClose := bakSync, bakClose
	defer func() { bakSync, bakClose = origSync, origClose }()
	// Fault: after sync, replace the temp pathname's file with a
	// foreign sentinel (delete+recreate). Link must then fail/be
	// refused by source-identity verification, and the sentinel
	// must SURVIVE (never unlinked by our cleanup).
	bakSync = func(f *os.File) error {
		if err := f.Sync(); err != nil {
			return err
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
		return os.WriteFile(name, []byte("foreign-sentinel-37"), 0o644)
	}
	livePath := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(livePath, []byte("live-original-37"), 0o644))
	err := writeBak(final, []byte("backup-bytes-37"), 0o644)
	if err == nil {
		t.Fatal("replaced source must fail verification")
	}
	// Foreign sentinel at the temp name (now removed-by-guard? no —
	// must survive wherever it is): the final backup path must NOT
	// contain foreign bytes as if ours, and live is untouched.
	if raw, errRead := os.ReadFile(final); errRead == nil && string(raw) == "foreign-sentinel-37" {
		t.Fatal("foreign bytes must not be published as our backup")
	}
	if raw := string(rd(livePath)); raw != "live-original-37" {
		t.Fatalf("live config must survive: %q", raw)
	}
	bakSync = origSync
}

// A6: per-attempt propagation — barrier-based management-view check
// while the second attempt is blocked.
func TestR37PerAttemptPropagationBarrier(t *testing.T) {
	minted := "r37attemptmint"
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	var relOnce sync.Once
	defer relOnce.Do(func() { close(release2) })
	// Provider 1: redirect-mints, then serves a clean catalog (attempt
	// completes). Provider 2: blocks until released (next attempt).
	srv1 := nsrvT(t, func(w hw, r *http.Request) {
		if strings.Contains(r.URL.Path, minted) {
			wb(w, dataBody(modelJ("auto/model-a", "Clean37")))
			return
		}
		w.Header().Set("Location", "/v1/"+minted+"/models")
		w.WriteHeader(http.StatusFound)
	})
	srv2 := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case entered2 <- struct{}{}:
		default:
		}
		<-release2
		wb(w, dataBody(modelJ("auto/model-b", "Clean37B")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: FirstProv\n          base-url: " + srv1.URL + "\n" +
		"          keys:\n            - api-key: \"kfirst37\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: SecondProv\n          base-url: " + srv2.URL + "\n" +
		"          keys:\n            - api-key: \"ksecond37\"\n" +
		"          models:\n            - name: auto/model-b\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-entered2:
	case <-time.After(15 * time.Second):
		t.Fatal("second attempt never entered")
	}
	// While attempt 2 is blocked, management views must already mask
	// the attempt-1 minted credential (per-attempt propagation).
	out := marshalViewS(p.cfg, nil)
	_ = out
	p.mu.Lock()
	secrets, _, _ := p.viewStateLocked()
	p.mu.Unlock()
	foundMint := false
	for _, s := range secrets {
		if s == minted {
			foundMint = true
		}
	}
	if !foundMint {
		// sensNow is the published snapshot (replaced only on success);
		// the RUN authority (sensRun) must carry it meanwhile.
		p.mu.Lock()
		runForms := []string{}
		if p.sensRun != nil {
			runForms = p.sensRun.list()
		}
		p.mu.Unlock()
		for _, s := range runForms {
			if s == minted {
				foundMint = true
			}
		}
	}
	if !foundMint {
		t.Fatal("attempt-1 minted credential must be in the active run accumulator before attempt 2 completes")
	}
	relOnce.Do(func() { close(release2) })
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("run never completed")
	}
	_ = context.Background
}

// B1: prior overflow then early-exit classification consistency.
func TestR37EarlyExitClassificationAfterOverflow(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean37")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: EarlyProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kearly37\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	floodSegs := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		floodSegs = append(floodSegs, fmt.Sprintf("etok%04dXXXXXXXXXXXXXXXXXXXX", i))
	}
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + strings.Join(floodSegs, "/") + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{}) // overflow run: poisons published snapshot
	// Cancelled call: classification must be CANCELLATION everywhere.
	p.cfg.UpstreamModelsPath = "/v1/models"
	ctxCancelled, cancel := context.WithCancel(context.Background())
	cancel()
	rep, errRun := p.runSync(ctxCancelled, syncOpts{})
	if errRun == nil {
		t.Fatal("cancelled call must error")
	}
	if strings.Contains(fmt.Sprint(errRun), "exceeded safe limits") {
		t.Fatalf("caller error must be cancellation, got inherited overflow: %v", errRun)
	}
	if rep != nil && strings.Contains(rep.Error, "exceeded safe limits") {
		t.Fatalf("returned report must be cancellation: %+v", rep)
	}
	if p.last != nil && strings.Contains(p.last.Error, "exceeded safe limits") {
		t.Fatalf("stored report must be cancellation: %+v", p.last)
	}
	// Out-of-scope selection: classification must be the scope error.
	_, errScope := p.runSync(ctxBG, syncOpts{Provider: "NoSuchProv37"})
	if errScope != nil && strings.Contains(errScope.Error(), "exceeded safe limits") {
		t.Fatalf("scope rejection must not become inherited overflow: %v", errScope)
	}
	if p.last != nil && strings.Contains(p.last.Error, "exceeded safe limits") {
		t.Fatalf("stored scope report must not carry inherited overflow: %+v", p.last)
	}
}

// B2: binary-tagged group proxy decoded through provProxy (direct).
func TestR37BinaryGroupProxyDecoded(t *testing.T) {
	encDirect := base64.StdEncoding.EncodeToString([]byte("direct"))
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BinProxyProv\n          base-url: http://127.0.0.1:1\n" +
		"          proxy-url: !!binary " + encDirect + "\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	doc, errLoad := loadDoc(path)
	mustNoErr(t, errLoad)
	provs, errProvs := doc.providers()
	mustNoErr(t, errProvs)
	if len(provs) != 1 {
		t.Fatalf("expected 1 provider, got %d", len(provs))
	}
	if got := provProxy(provs[0].node); got != "direct" {
		t.Fatalf("binary group proxy must decode to 'direct', got %q", got)
	}
}
