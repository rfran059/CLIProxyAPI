package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// Round-47 regressions.

// A1: pre-harvest failures must not expose the live config path in the
// returned or stored report (CPA-only credential embedded in path).
func TestR47PreHarvestFailureWithholdsPath(t *testing.T) {
	cred := "r47pathcred47"
	parent := t.TempDir()
	cfgPath := parent + "/" + cred + "/config.yaml"
	// Config file missing → loadDoc fails pre-harvest.
	p := &pluginState{cfg: Config{
		ConfigPath: cfgPath, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKey: "pluginkey47",
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil && rep.Error == "" {
		t.Fatalf("missing config must fail: %+v", rep)
	}
	if strings.Contains(rep.ConfigPath, cred) || strings.Contains(repCfgPath(p), cred) {
		t.Fatalf("pre-harvest failure leaked path credential: rep=%q stored=%q", rep.ConfigPath, repCfgPath(p))
	}
	if rep.ConfigPath != "" {
		t.Fatalf("pre-harvest report path must be withheld, got %q", rep.ConfigPath)
	}
	// Second leg: previously successful run, then failing harvest
	// (unreachable upstream) — stored report still withholds path
	// credential until the new run's harvest completes.
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean47"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P47\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path2, _ := writeProbeCfg(t, content)
	p2 := &pluginState{cfg: Config{ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always"}}
	repOK, _ := p2.runSync(ctxBG, syncOpts{})
	if !repOK.Written && repOK.ChangedFields == 0 {
		// first run may only fill; require harvest success marker:
		if repOK.ConfigPath == "" {
			t.Fatalf("verified run must publish path: %+v", repOK)
		}
	}
	// Break the config (unparsable) → next run fails pre-harvest.
	if err := osWriteFile47(path2, "api-keys: [unclosed\n"); err != nil {
		t.Fatal(err)
	}
	rep2, _ := p2.runSync(ctxBG, syncOpts{})
	if strings.Contains(rep2.ConfigPath, cred) || strings.Contains(repCfgPath(p2), cred) {
		t.Fatalf("post-success pre-harvest failure leaked path credential")
	}
}

func repCfgPath(p *pluginState) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		return ""
	}
	return p.last.ConfigPath
}

// A2: URL fragment forms harvested like other credential positions.
func TestR47FragmentHarvested(t *testing.T) {
	frag := "r47fragcred"
	set := newSens()
	forms, over, _ := urlSecFlagEx("http://host/v1/models#"+frag, "")
	if over {
		t.Fatal("fragment harvest must not overflow")
	}
	accumSec(set, forms...)
	if !scrubberHas(set.list(), frag) {
		t.Fatalf("fragment value must be harvested: %v", forms)
	}
	enc := "%72%34%37fragcred" // decodes to r47fragcred
	set2 := newSens()
	forms2, _, _ := urlSecFlagEx("http://host/v1/models#"+enc, "")
	accumSec(set2, forms2...)
	if !scrubberHas(set2.list(), frag) {
		t.Fatalf("decoded fragment form must be harvested: %v", forms2)
	}
}

func scrubberHas(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func osWriteFile47(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// B1: indexed repair of malformed original rejected without overwrite,
// accepted with it (validD root gate).
func TestR47ValidDIndexedMalformedGating(t *testing.T) {
	oldRaw := []byte("api-keys:\n    openai-compatibility:\n        - name: Prov47\n          models:\n            - name: auto/model-a\n              input-modalities: [text, null]\n")
	newRaw := []byte("api-keys:\n    openai-compatibility:\n        - name: Prov47\n          models:\n            - name: auto/model-a\n              input-modalities: [text, image]\n")
	allowed := map[int]bool{0: true}
	noOv := Config{Mode: "", Fields: []string{"input-modalities"}}
	if err := validD(oldRaw, newRaw, noOv, allowed); err == nil {
		t.Fatal("indexed repair of malformed original must be rejected without overwrite")
	}
	ov := Config{Mode: "always", Fields: []string{"input-modalities"}, OverwriteFields: []string{"input-modalities"}}
	if err := validD(oldRaw, newRaw, ov, allowed); err != nil {
		t.Fatalf("indexed repair with overwrite must pass: %v", err)
	}
	// Thinking levels variant.
	oldT := []byte("api-keys:\n    openai-compatibility:\n        - name: Prov47\n          models:\n            - name: auto/model-a\n              thinking:\n                levels: [low, null]\n")
	newT := []byte("api-keys:\n    openai-compatibility:\n        - name: Prov47\n          models:\n            - name: auto/model-a\n              thinking:\n                levels: [low, high]\n")
	if err := validD(oldT, newT, noOv2(), allowed); err == nil {
		t.Fatal("indexed thinking repair must be rejected without overwrite")
	}
	if err := validD(oldT, newT, ovT(), allowed); err != nil {
		t.Fatalf("indexed thinking repair with overwrite must pass: %v", err)
	}
}

func noOv2() Config { return Config{Mode: "", Fields: []string{"thinking"}} }
func ovT() Config {
	return Config{Mode: "always", Fields: []string{"thinking"}, OverwriteFields: []string{"thinking"}}
}

// B2: malformed existing list whose surviving scalars equal the target
// is still repaired under overwrite (structural no-op check).
func TestR47StructuralRepairDespiteScalarEquality(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","name":"Clean47","reasoning":true,"supported_reasoning_levels":[{"effort":"low"}],"modalities":{"input":["text"]}}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Fix47\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kfix47\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              input-modalities: [text, {bad: shape}]\n" +
		"              thinking:\n                levels: [low, {bad: shape}]\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Mode: "always",
		Fields:          []string{"display-name", "input-modalities", "thinking"},
		OverwriteFields: []string{"input-modalities", "thinking"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	live := string(rd(path))
	if strings.Contains(live, "bad: shape") {
		t.Fatalf("structural repair must replace malformed elements: err=%v rep=%+v\n%s", errRun, rep, live)
	}
	if !rep.Written {
		t.Fatalf("structural repair run must write: err=%v rep=%+v", errRun, rep)
	}
}
