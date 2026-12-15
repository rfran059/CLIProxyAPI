package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// Round-48 regressions.

// A1: escaped fragment + key=value fragment value harvested; a
// standalone reflection of the value is scrubbed.
func TestR48FragmentEscapedAndKeyValue(t *testing.T) {
	cred := "r48fragval48"
	set := newSens()
	// key=value fragment: standalone value form must be present.
	forms, _, bad := urlSecFlagEx("http://host/v1/models#tok="+cred, "")
	if bad {
		t.Fatal("well-formed URL must not flag bad")
	}
	accumSec(set, forms...)
	if !scrubberHas(set.list(), cred) {
		t.Fatalf("key=value fragment value must be harvested: %v", forms)
	}
	if got := scrubScalar("reflect "+cred+" end", set.list()); strings.Contains(got, cred) {
		t.Fatalf("standalone fragment value reflection must scrub: %q", got)
	}
	// EscapedFragment canonical form harvested even when RawFragment
	// absent (space in fragment → EscapedFragment differs).
	set2 := newSens()
	forms2, _, _ := urlSecFlagEx("http://host/v1/models#"+cred+" tail", "")
	accumSec(set2, forms2...)
	if !scrubberHas(set2.list(), cred) {
		t.Fatalf("escaped-fragment path must harvest value: %v", forms2)
	}
}

// A2: unparseable declared URL fails closed (incomplete), even
// alongside a healthy provider.
func TestR48UnparseableURLFailsClosed(t *testing.T) {
	set := newSens()
	addURLSecEx(set, "ht tp://bad%zz/"+strings.Repeat("x", 8), "")
	if !set.incompleteState() {
		t.Fatal("unparseable URL harvest must mark incomplete")
	}
	// urlSecFlagEx bad flag direct:
	_, _, bad := urlSecFlagEx("http://host/%zz", "")
	if !bad {
		t.Fatal("invalid escape URL must flag bad")
	}
	// Healthy provider still runs; malformed sibling withholds.
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean48"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Good48\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kgood48\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Bad48\n          base-url: \"http://host/%zz\"\n" +
		"          keys:\n            - api-key: \"kbad48secret\"\n" +
		"          models:\n            - name: auto/model-b\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Error == "" || len(rep.Providers) != 0 {
		t.Fatalf("malformed sibling must withhold diagnostics: %+v", rep)
	}
	if rep.ConfigPath != "" {
		t.Fatalf("path must be withheld on incomplete harvest: %q", rep.ConfigPath)
	}
}

// A3: after a successful run, a failed harvest invalidates view
// verification: /config + /status withhold identity/path again.
func TestR48ViewVerificationInvalidatedOnFailedHarvest(t *testing.T) {
	cred := "r48viewcred48"
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean48"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P48\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + cred + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	verified := p.sensVerified
	v1 := p.viewCfgLocked()
	p.mu.Unlock()
	if !verified {
		t.Fatal("successful harvest must verify views")
	}
	if v1.UpstreamModelsPath == "" {
		t.Fatal("verified view must render (masked) path")
	}
	// Break config → next run fails pre-harvest.
	if err := osWriteFile48(path, "api-keys: [unclosed\n"); err != nil {
		t.Fatal(err)
	}
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	verified2 := p.sensVerified
	v2 := p.viewCfgLocked()
	yaml2 := p.redactYAML()
	p.mu.Unlock()
	if verified2 {
		t.Fatal("failed harvest must invalidate view verification")
	}
	if v2.UpstreamModelsPath != "" || strings.Contains(v2.UpstreamModelsPath, cred) {
		t.Fatalf("post-failure view must withhold path: %q", v2.UpstreamModelsPath)
	}
	if strings.Contains(yaml2, cred) {
		t.Fatalf("post-failure YAML view leaked credential: %s", yaml2)
	}
}

func osWriteFile48(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// B: integer 123 modality vs upstream "123" — type-strict shape rule.
func TestR48IntModalityRepairedUnderOverwrite(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","modalities":{"input":["123"]}}]}`)
	})
	mk := func() string {
		return "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: Int48\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"kint48\"\n" +
			"          models:\n            - name: auto/model-a\n" +
			"              input-modalities: [123]\n"
	}
	// Overwrite: repaired to string form.
	path, _ := writeProbeCfg(t, mk())
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Mode: "always",
		Fields: []string{"input-modalities"}, OverwriteFields: []string{"input-modalities"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	live := string(rd(path))
	if strings.Contains(live, "[123]") || strings.Contains(live, "- 123") {
		t.Fatalf("int modality must be repaired under overwrite: %+v\n%s", rep, live)
	}
	if !strings.Contains(live, "123") {
		t.Fatalf("repaired value must land: %+v\n%s", rep, live)
	}
	// Missing mode: preserved.
	path2, _ := writeProbeCfg(t, mk())
	p2 := &pluginState{cfg: Config{
		ConfigPath: path2, BackupKeep: 10, Mode: "",
		Fields: []string{"input-modalities"},
	}}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	live2 := string(rd(path2))
	if !strings.Contains(live2, "123") {
		t.Fatalf("missing mode must preserve existing value: %s", live2)
	}
}
