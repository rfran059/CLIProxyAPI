package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Round-35 regressions.

// A (raw-first components): credential ending in '/' recognized;
// query-specific escaping (+ for space) decoded for query values.
func TestR35TrailingSlashCredentialComponents(t *testing.T) {
	cred := "r35slash/"
	comps := credentialComponents("/v1/models?k="+cred, []string{cred})
	if len(comps) == 0 {
		t.Fatal("query credential ending in '/' must be a component")
	}
	// Encoded separator inside query value.
	comps2 := credentialComponents("/v1/models?k=a%2Fb", []string{"a/b"})
	found := false
	for _, c := range comps2 {
		if c == "a/b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("encoded-separator query credential must match decoded form, got %v", comps2)
	}
	// E2E: B refused with trailing-slash credential in A's path.
	credA := "r35e2eslash/"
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
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB35\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?k=" + credA,
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("B must refuse trailing-slash credential path, hits=%d", hitsB)
	}
}

// A (independent accumulator): consecutive preview/write/no-change
// runs keep a recurring URL credential masked in every surface.
func TestR35RecurringCredentialMaskedAcrossRuns(t *testing.T) {
	cred := "r35recurcred"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean35")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: RecurProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	cfg := Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + cred + "/models",
		Providers:          []string{"RecurProv"},
	}
	p := &pluginState{cfg: cfg}
	// Preview run first (DryRun), then a real write run, then a
	// no-change run. The credential (harvested each run via the path)
	// must be masked in every returned/stored surface.
	for i, dry := range []bool{true, false, false} {
		rep, _ := p.runSync(ctxBG, syncOpts{DryRun: dry})
		surf := reportSurface(rep) + reportSurface(p.last)
		if strings.Contains(surf, cred) {
			t.Fatalf("run %d (dry=%v): recurring credential leaked:\n%q", i, dry, surf)
		}
		if rep.Error != "" {
			t.Fatalf("run %d must be clean: %+v", i, rep)
		}
	}
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	// Snapshot after the sequence contains the credential (it is
	// harvested every run into runOwn).
	p.mu.Lock()
	forms := p.sensNow.list()
	p.mu.Unlock()
	found := false
	for _, f := range forms {
		if f == cred {
			found = true
		}
	}
	if !found {
		t.Fatalf("published snapshot must retain recurring credential, forms=%v", forms)
	}
}

// A (view seeding): pre-first-sync structured views mask BOTH api-key
// and path credentials.
func TestR35PreSyncViewsMaskPathCredentials(t *testing.T) {
	pathCred := "r35pathcred"
	apiKey := "r35apikey"
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "x"
	p := &pluginState{cfg: Config{
		ConfigPath:         path,
		APIKey:             apiKey,
		UpstreamModelsPath: "/v1/" + pathCred + "/models",
	}}
	_ = content
	// Structured view via marshalViewS path (redactCfgS with view state).
	out := marshalViewS(p.cfg, append(cfgCredForms(p.cfg), cfgPathForms(p.cfg)...))
	if strings.Contains(out, pathCred) || strings.Contains(out, apiKey) {
		t.Fatalf("pre-sync view leaked credentials:\n%s", out)
	}
	// viewStateLocked aggregate includes path forms (budget probe).
	p.mu.Lock()
	secrets, _, okBudget := p.viewStateLocked()
	p.mu.Unlock()
	if !okBudget {
		t.Fatal("view aggregate must be within budget")
	}
	hasPath := false
	for _, s := range secrets {
		if s == pathCred || strings.Contains(s, pathCred) {
			hasPath = true
		}
	}
	if !hasPath {
		t.Fatalf("viewStateLocked must include path-derived forms, got %v", secrets)
	}
	// ConfigPath containing the path credential must be scrubbed in views.
	p2 := &pluginState{cfg: Config{
		ConfigPath:         filepath.Join(dir, pathCred+"-config.yaml"),
		APIKey:             apiKey,
		UpstreamModelsPath: "/v1/" + pathCred + "/models",
	}}
	out2 := marshalViewS(p2.cfg, append(cfgCredForms(p2.cfg), cfgPathForms(p2.cfg)...))
	if strings.Contains(out2, pathCred) {
		t.Fatalf("config path credential leaked in view:\n%s", out2)
	}
}

// A (overflow recovery on same instance): over-budget run, then a
// valid run MUST fetch and succeed with agreeing surfaces.
func TestR35OverflowRecoverySameInstance(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean35")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: RecProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"krec35\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	floodSegs := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		floodSegs = append(floodSegs, fmt.Sprintf("oftok%04dXXXXXXXXXXXXXXXXXXXX", i))
	}
	flood := "/v1/" + strings.Join(floodSegs, "/") + "/models"
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: flood,
	}}
	rep1, _ := p.runSync(ctxBG, syncOpts{})
	if rep1.Error == "" {
		t.Fatal("flooded run must withhold (overflow)")
	}
	if atomicLoad(&hits) != 0 {
		t.Fatalf("flooded run must not dispatch, hits=%d", hits)
	}
	// Heal the path on the SAME instance: the next run MUST fetch.
	p.cfg.UpstreamModelsPath = "/v1/models"
	rep2, err2 := p.runSync(ctxBG, syncOpts{})
	if err2 != nil || rep2.Error != "" {
		t.Fatalf("healed run must succeed: err=%v rep=%+v", err2, rep2)
	}
	if atomicLoad(&hits) == 0 {
		t.Fatal("healed run must actually fetch upstream")
	}
	if !rep2.OK {
		t.Fatalf("healed report must be OK: %+v", rep2)
	}
}

// A (shadowed unsupported shapes): nested sequence entry / null
// credential value in a shadowed collection → incomplete, zero dispatch.
func TestR35ShadowedUnsupportedShapesIncomplete(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean35")))
	})
	cases := map[string]string{
		"nested-sequence-entry":    "[[\"deep35\"]]",
		"null-credential-value":    "[{api-key: null}]",
		"mapping-credential-value": "[{api-key: {nested: x}}]",
	}
	for name, entries := range cases {
		content := "config-version: 8\n" +
			"defs:\n    base: &b35\n        keys: " + entries + "\n" +
			"api-keys:\n    openai-compatibility:\n" +
			"        - name: ProvA\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"k35\"\n" +
			"          models:\n            - name: auto/model-a\n" +
			"        - name: ProvShadow\n          <<: *b35\n          base-url: http://127.0.0.1:1\n" +
			"          keys:\n            - api-key: \"explicit35\"\n" +
			"          models:\n            - name: auto/model-a\n"
		path, _ := writeProbeCfg(t, content)
		p := &pluginState{cfg: Config{
			ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
			Providers: []string{"ProvA"},
		}}
		atomic.StoreInt32(&hits, 0)
		before := string(rd(path))
		rep, _ := p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hits) != 0 {
			t.Fatalf("%s: incomplete harvest must stop dispatch, hits=%d", name, hits)
		}
		if rep.Written {
			t.Fatalf("%s: must never write", name)
		}
		if string(rd(path)) != before {
			t.Fatalf("%s: live config must be untouched", name)
		}
		if histExists(path) {
			t.Fatalf("%s: no history may be created", name)
		}
	}
}

func histExists(cfgPath string) bool {
	_, err := os.Stat(cfgPath + histS)
	return err == nil
}

// B (aggregate redirect budget): runSec just below budget + small
// redirect crossing it → redirected endpoint zero hits.
func TestR35AggregateRedirectBudget(t *testing.T) {
	var hitsFinal int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Location", "/v1/small35/models")
			w.WriteHeader(http.StatusFound)
			return
		}
		atomicAdd(&hitsFinal)
		wb(w, dataBody(modelJ("auto/model-a", "Clean35")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: AggProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kagg35\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	// Pre-fill the run budget via a flood path on a FIRST (withheld)
	// run?? No — aggregate is within ONE run: seed via base-url path
	// segments harvest. Use a base-url with many bearing segments so
	// runSec approaches the cap, then redirect adds the crossing.
	segs := make([]string, 0, 250)
	for i := 0; i < 250; i++ {
		segs = append(segs, fmt.Sprintf("aseg%04dXXXXXXXXXXXXXXXXXXXXXX", i))
	}
	floodBase := srv.URL + "/" + strings.Join(segs, "/")
	content2 := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: AggProv\n          base-url: \"" + floodBase + "\"\n" +
		"          keys:\n            - api-key: \"kagg35\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path2, _ := writeProbeCfg(t, content2)
	p := &pluginState{cfg: Config{ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	_ = path
	if rep.Written {
		t.Fatal("aggregate-over-budget redirect must never write")
	}
	if atomicLoad(&hitsFinal) != 0 {
		t.Fatalf("redirected endpoint must receive zero requests, hits=%d", hitsFinal)
	}
}

// B (header ownership): credential from the provider's OWN auth
// header in its models-path query; owner syncs, foreign refused.
func TestR35HeaderOwnership(t *testing.T) {
	hdrTok := "r35hdrtok"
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
		"          headers:\n            X-Auth: \"Bearer " + hdrTok + "\"\n" +
		"          keys:\n            - api-key: \"keyA35\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB35\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	qpath := "/v1/models?k=" + hdrTok
	// Owner leg: ProvA owns the header token → syncs.
	pA := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: qpath, Providers: []string{"ProvA"},
	}}
	repA, _ := pA.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsA) == 0 {
		t.Fatalf("header-owner must sync: %+v", repA)
	}
	// Foreign leg: ProvB with the same path → refused pre-fetch.
	pB := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: qpath, Providers: []string{"ProvB"},
	}}
	_, _ = pB.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("foreign provider must not receive header-credential path, hits=%d", hitsB)
	}
}
