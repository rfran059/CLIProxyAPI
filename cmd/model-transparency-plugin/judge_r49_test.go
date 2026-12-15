package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Round-49 regressions.

// A1: malformed URL alongside healthy provider → run stops BEFORE
// dispatch: zero upstream requests, live bytes unchanged, no
// backup/history artifacts, non-nil error.
func TestR49MalformedURLStopsRunBeforeDispatch(t *testing.T) {
	var hits atomic.Int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits.Add(1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean49")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Good49\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kgood49\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original49\n" +
		"        - name: Bad49\n          base-url: \"http://host/%zz\"\n" +
		"          keys:\n            - api-key: \"kbad49secret\"\n" +
		"          models:\n            - name: auto/model-b\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	dir := filepath.Dir(path)
	baksBefore := countGlob(t, filepath.Join(dir, "config.yaml.bak-modeltransparency-*"))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatalf("malformed URL run must return non-nil error: %+v", rep)
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream must receive zero requests, got %d", hits.Load())
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
	if countGlob(t, filepath.Join(dir, "config.yaml.bak-modeltransparency-*")) != baksBefore {
		t.Fatal("no backup may be created")
	}
	// Preview path equally stopped.
	hits.Store(0)
	rep2, err2 := p.runSync(ctxBG, syncOpts{DryRun: true})
	if err2 == nil {
		t.Fatalf("preview must also fail closed: %+v", rep2)
	}
	if hits.Load() != 0 {
		t.Fatalf("preview must make zero requests, got %d", hits.Load())
	}
}

func countGlob(t *testing.T, pat string) int {
	t.Helper()
	m, err := filepath.Glob(pat)
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

// A2: escaped fragment value with encoded delimiter: both
// standalone escaped and decoded forms harvested.
func TestR49EscapedFragmentDelimiter(t *testing.T) {
	set := newSens()
	// Fragment value contains encoded & (%26): splitting escaped
	// form first keeps "a%26bSECRET" together as one component.
	forms, _, _ := urlSecFlagEx("http://host/v1/models#k=a%26r49secret", "")
	accumSec(set, forms...)
	if !scrubberHas(set.list(), "a%26r49secret") {
		t.Fatalf("escaped standalone value must be harvested: %v", forms)
	}
	if !scrubberHas(set.list(), "a&r49secret") {
		t.Fatalf("decoded standalone value must be harvested: %v", forms)
	}
	if got := scrubScalar("x a&r49secret y", set.list()); strings.Contains(got, "r49secret") {
		t.Fatalf("decoded reflection must scrub: %q", got)
	}
	if got := scrubScalar("x a%26r49secret y", set.list()); strings.Contains(got, "r49secret") {
		t.Fatalf("escaped reflection must scrub: %q", got)
	}
}

// A3: implicit discovery success → remove discovered config →
// failed run invalidates verification; views withhold identity.
func TestR49ImplicitDiscoveryInvalidation(t *testing.T) {
	// resPath implicit discovery: look at its contract via cfg
	// with empty ConfigPath in a temp cwd is environment-sensitive;
	// instead exercise the invalidation seam directly: a verified
	// state, then a run whose resolution fails (explicit nonexistent
	// path still exercises pre-resolution clearing).
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean49"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P49\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k49view\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	if !p.sensVerified {
		p.mu.Unlock()
		t.Fatal("trusted run must verify")
	}
	p.mu.Unlock()
	// Point at a removed config (resolution failure path).
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sensVerified {
		t.Fatal("resolution failure must invalidate verification")
	}
	v := p.viewCfgLocked()
	if len(v.Providers) != 0 {
		t.Fatalf("post-failure view must withhold providers: %+v", v.Providers)
	}
	if v.UpstreamModelsPath != "" {
		t.Fatalf("post-failure view must withhold path: %q", v.UpstreamModelsPath)
	}
	if strings.Contains(p.redactYAML(), "k49view") {
		t.Fatal("post-failure YAML view must not contain credential")
	}
}
