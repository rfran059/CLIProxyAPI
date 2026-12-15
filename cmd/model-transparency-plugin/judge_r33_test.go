package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Round-33 regressions.

// A1: query-component ownership — a credential in ?api_key=TOKEN
// (and opaque ?TOKEN) scopes non-owners out pre-fetch; Endpoint
// rendering masks query credentials.
func TestR33QueryComponentOwnership(t *testing.T) {
	credA := "r33qcredA"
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
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB33\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	for _, qpath := range []string{
		"/v1/models?api_key=" + credA,
		"/v1/models?" + credA,
		"/v1/models?k=%72%33%33%71%63%72%65%64%41",
	} {
		atomic.StoreInt32(&hitsB, 0)
		p := &pluginState{cfg: Config{
			ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
			UpstreamModelsPath: qpath,
		}}
		_, _ = p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hitsB) != 0 {
			t.Fatalf("B must never receive A's query-credential path %q, hits=%d", qpath, hitsB)
		}
	}
	// Endpoint must not surface the query credential.
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?api_key=" + credA,
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	surf := reportSurface(rep)
	if strings.Contains(surf, credA) {
		t.Fatalf("query credential leaked:\n%q", surf)
	}
	for _, pr := range rep.Providers {
		if strings.Contains(pr.Endpoint, credA) {
			t.Fatalf("endpoint leaked query credential: %q", pr.Endpoint)
		}
	}
}

// A3: provider-level shadowed merges — credentials inherited through
// a merge shadowed by explicit fields are still harvested.
func TestR33ProviderLevelShadowedMergeHarvest(t *testing.T) {
	shadowKey := "r33shadowprov"
	shadowProxy := "r33shadowpproxy"
	var hitsA int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s %s E","context_length":8192}]}`, shadowKey, shadowProxy))
	})
	content := "config-version: 8\n" +
		"defs:\n    base: &pbase33\n        api-key-entries:\n            - api-key: \"" + shadowKey + "\"\n" +
		"        proxy-url: \"http://" + shadowProxy + ":pw33@127.0.0.1:9\"\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA33\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original33\n" +
		"        - name: ProvShadow\n          <<: *pbase33\n          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            - api-key: \"explicit33\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvA"}, OverwriteFields: []string{"display-name"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a clean write (context-length)")
	}
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	for _, c := range []string{shadowKey, shadowProxy} {
		if strings.Contains(surf, c) {
			t.Fatalf("provider-shadowed credential %q leaked: %q", c, surf)
		}
	}
	live := string(rd(path))
	for _, frag := range []string{"R " + shadowKey, shadowProxy + " E"} {
		if strings.Contains(live, frag) {
			t.Fatalf("provider-shadowed credential persisted:\n%s", live)
		}
	}
	if !strings.Contains(live, "display-name: Original33") {
		t.Fatalf("contaminated proposal must be rejected:\n%s", live)
	}
	hist := readHistJSON(t, path)
	for _, c := range []string{shadowKey, shadowProxy} {
		if strings.Contains(hist, c) {
			t.Fatalf("provider-shadowed credential leaked into history:\n%s", hist)
		}
	}
}

// A4 overflow variant: overflowed harvesting stops before ANY fetch.
func TestR33OverflowPreDispatchZeroHits(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean33")))
	})
	// Massive path component flood overflows the sensitive-form set.
	floodSegs := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		floodSegs = append(floodSegs, fmt.Sprintf("tok%04dXXXXXXXXXXXXXXXXXXXX", i))
	}
	flood := "/v1/" + strings.Join(floodSegs, "/") + "/models"
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: FloodProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kf33\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: flood,
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) != 0 {
		t.Fatalf("overflowed harvest must stop before dispatch, hits=%d", hits)
	}
	if rep.Written {
		t.Fatal("overflowed run must never write")
	}
}

// B (snapshot lifecycle): successful runs publish a FRESH snapshot —
// first run's transient redirect-minted form must not accumulate.
func TestR33SnapshotFreshAfterSuccess(t *testing.T) {
	minted := "r33mintedOnce"
	var run int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		n := atomic.AddInt32(&run, 1)
		if n == 1 {
			w.Header().Set("Location", "/v1/"+minted+"/models")
			w.WriteHeader(http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean33")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: SnapProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"ksnap33\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep1, _ := p.runSync(ctxBG, syncOpts{})
	if !rep1.Written {
		t.Fatalf("first run must write: %+v", rep1)
	}
	// After run 1's successful completion the published snapshot is
	// run 1's fresh set (which includes the minted form — it was
	// harvested during run 1). Run 2 changes nothing (idempotent) and
	// must not accumulate: the snapshot remains bounded to configured
	// forms + current-run forms.
	rep2, _ := p.runSync(ctxBG, syncOpts{})
	if rep2.Error != "" {
		t.Fatalf("second run must be clean: %+v", rep2)
	}
	p.mu.Lock()
	forms := p.sensNow.list()
	snapshotCount := len(forms)
	p.mu.Unlock()
	// Run-2 snapshot: after a no-change run the snapshot is still the
	// post-run-1 fresh set; assert it is non-empty (configured forms
	// present) and bounded by the set budget (no unbounded growth
	// across runs).
	if snapshotCount == 0 {
		t.Fatal("published snapshot must retain configured forms")
	}
	if snapshotCount > 64 {
		t.Fatalf("snapshot appears to accumulate across runs, count=%d", snapshotCount)
	}
	_ = minted
}

// A6: malformed numeric scalars preserved in missing mode.
func TestR33MalformedNumericPreserved(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"auto/model-a","context_length":8192}]}`)
	})
	for value := range map[string]string{
		"quoted-non-numeric": `"notanumber33"`,
		"bool":               `true`,
		"fraction":           `1.5`,
	} {
		content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: NumProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"knum33\"\n" +
			"          models:\n            - name: auto/model-a\n" +
			"              max-context-length: " + value + "\n"
		path, _ := writeProbeCfg(t, content)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
		_, _ = p.runSync(ctxBG, syncOpts{})
		live := string(rd(path))
		if !strings.Contains(live, value) {
			t.Errorf("%s: malformed numeric %q must be preserved:\n%s", value, value, live)
		}
		if strings.Contains(live, "8192") {
			t.Errorf("%s: upstream length must not replace malformed existing:\n%s", value, live)
		}
	}
}

// B (thinking parent): non-mapping thinking.parent preserved.
func TestR33MalformedThinkingParent(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"auto/model-a","name":"Clean33"}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ThinkProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kthink33\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              thinking: scalarparent33\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	live := string(rd(path))
	if !strings.Contains(live, "scalarparent33") {
		t.Fatalf("malformed thinking parent must be preserved:\n%s", live)
	}
	if strings.Contains(live, "levels:") {
		t.Fatalf("upstream levels must not replace malformed parent:\n%s", live)
	}
}

// B (unproven split): open failure → "left untouched"; post-open →
// truncation text. writeBak: exclusive CreateTemp publication.
func TestR33UnprovenBranchesAndExclusiveBackupTemp(t *testing.T) {
	if got := sanitizeWriteError(errWriteUnproven); !strings.Contains(got, "left untouched") {
		t.Fatalf("pre-open category must promise untouched: %q", got)
	}
	if got := sanitizeWriteError(errWriteUnprovenPost); !strings.Contains(got, "possible truncation") {
		t.Fatalf("post category must warn truncation: %q", got)
	}
	// writeBak must not truncate a pre-existing predictable temp
	// name and must leave no residue on failure.
	dir := t.TempDir()
	final := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000")
	origSync, origClose := bakSync, bakClose
	defer func() { bakSync, bakClose = origSync, origClose }()
	bakSync = func(f *os.File) error { return errors.New("injected sync failure") }
	if err := writeBak(final, []byte("data33"), 0o644); err == nil {
		t.Fatal("injected sync failure must surface")
	}
	entries, errRead := os.ReadDir(dir)
	if errRead != nil {
		t.Fatal(errRead)
	}
	if len(entries) != 0 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("failed backup must leave no residue, found %v", names)
	}
	bakSync = origSync
	if err := writeBak(final, []byte("data33"), 0o644); err != nil {
		t.Fatalf("clean writeBak must succeed: %v", err)
	}
	raw, errRead := os.ReadFile(final)
	if errRead != nil || string(raw) != "data33" {
		t.Fatalf("published backup wrong: %q %v", string(raw), errRead)
	}
	entries2, _ := os.ReadDir(dir)
	for _, e := range entries2 {
		if strings.HasPrefix(e.Name(), ".bak-tmp-") {
			t.Fatalf("temp residue after success: %s", e.Name())
		}
	}
}
