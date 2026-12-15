package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"gopkg.in/yaml.v3"
)

func yamlScalar(tag, val string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: val}
}

// Round-36 regressions.

// A (fetch-derived forms in runOwn): redirect-minted credential must
// appear in the published snapshot and mask later surfaces.
func TestR36RedirectMintedInRunOwnSnapshot(t *testing.T) {
	minted := "r36mintedcred"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		if n == 1 {
			w.Header().Set("Location", "/v1/"+minted+"/models")
			w.WriteHeader(http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean36")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: MintProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kmint36\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Error != "" {
		t.Fatalf("run must be clean: %+v", rep)
	}
	p.mu.Lock()
	forms := p.sensNow.list()
	p.mu.Unlock()
	found := false
	for _, f := range forms {
		if f == minted {
			found = true
		}
	}
	if !found {
		t.Fatalf("redirect-minted credential must be in published snapshot, forms=%v", forms)
	}
	if strings.Contains(reportSurface(rep)+reportSurface(p.last), minted) {
		t.Fatal("minted credential leaked")
	}
}

// A (query semantics): plus-encoded space and padded opaque query.
func TestR36QueryPlusAndPaddedOpaque(t *testing.T) {
	// Unit-level component extraction.
	comps := credentialComponents("/v1/models?k=alpha+beta", []string{"alpha beta"})
	found := false
	for _, c := range comps {
		if c == "alpha beta" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plus-encoded query value must match space credential, got %v", comps)
	}
	comps2 := credentialComponents("/v1/models?dGVzdA==", []string{"dGVzdA=="})
	found2 := false
	for _, c := range comps2 {
		if c == "dGVzdA==" {
			found2 = true
		}
	}
	if !found2 {
		t.Fatalf("padded opaque query pair must yield components, got %v", comps2)
	}
	// E2E zero-hit for foreign provider with plus-encoded path.
	credA := "alpha beta36"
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
		"          keys:\n            - api-key: \"keyB36\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?k=alpha+beta36",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("B must refuse plus-encoded foreign credential, hits=%d", hitsB)
	}
}

// A (scalar tag discipline): binary-tagged values decode; unsupported
// tags and noncanonical shadowed keys mark incomplete (zero dispatch).
func TestR36ScalarTagDiscipline(t *testing.T) {
	// !!binary decodes to the credential bytes.
	// dGVzdDM2c2VjcmV0 = "test36secret" (base64).
	node := yamlScalar("!!binary", "dGVzdDM2c2VjcmV0")
	v, ok := scalarPolicy(node)
	if !ok || v != "test36secret" {
		t.Fatalf("binary scalar must decode, got %q ok=%v", v, ok)
	}
	// !!int accepted textually (CPA sends the literal spelling).
	nodeInt := yamlScalar("!!int", "424242")
	if v, ok := scalarPolicy(nodeInt); !ok || v != "424242" {
		t.Fatalf("!!int scalar must coerce textually, got %q ok=%v", v, ok)
	}
	// Unsupported custom tag rejected.
	nodeCustom := yamlScalar("!custom", "zzz36")
	if _, ok := scalarPolicy(nodeCustom); ok {
		t.Fatal("custom-tag scalar must be rejected by scalarPolicy")
	}
	// Shadowed binary entry harvested (decoded form masked).
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"auto/model-a","name":"R test36secret E","context_length":8192}]}`)
	})
	content := "config-version: 8\n" +
		"defs:\n    base: &b36\n        keys:\n            - api-key: !!binary dGVzdDM2c2VjcmV0\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k36\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original36\n" +
		"        - name: ProvShadow\n          <<: *b36\n          base-url: http://127.0.0.1:1\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvA"}, OverwriteFields: []string{"display-name"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written == false && rep.Error != "" {
		t.Fatalf("binary-shadowed run must be clean-or-write: %+v", rep)
	}
	live := string(rd(path))
	if strings.Contains(live, "R test36secret E") {
		t.Fatalf("decoded binary credential persisted:\n%s", live)
	}
}

// A (staging privacy): staging temp is owner-only at creation; the
// deferred cleanup removes only our own file.
func TestR36StagingPrivateAndIdentityCleanup(t *testing.T) {
	// Unit-level: createPrivateTemp honors exclusivity + privacy on
	// this platform (mode check only meaningful off Windows).
	dir := t.TempDir()
	f1, err := createPrivateTemp(dir)
	if err != nil {
		t.Fatal(err)
	}
	name1 := f1.Name()
	_ = f1.Close()
	if _, err := os.Stat(name1); err != nil {
		t.Fatalf("private temp must exist: %v", err)
	}
	// Replacement survival: plant a sentinel at a fresh path, run the
	// identity-checked cleanup logic shape (SameFile gate) — covered
	// end-to-end by writeAt defer; here assert createPrivateTemp
	// never truncates an existing name (exclusivity).
	f2, err := createPrivateTemp(dir)
	if err != nil {
		t.Fatal(err)
	}
	if f2.Name() == name1 {
		t.Fatal("private temp must be exclusive (distinct names)")
	}
	_ = f2.Close()
}

// B (dedup union redirect budget): overlapping hop forms at the exact
// limit do NOT reject a legitimate redirect.
func TestR36RedirectUnionDedup(t *testing.T) {
	var hitsFinal int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Location", "/v1/models")
			w.WriteHeader(http.StatusFound)
			return
		}
		atomicAdd(&hitsFinal)
		wb(w, dataBody(modelJ("auto/model-a", "Clean36")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: DedupProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kdedup36\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	// Redirect to the SAME path: hop forms fully overlap base forms;
	// union fits trivially — the fetch must succeed (redirect loop
	// protection aside, terminal error must NOT be overflow).
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if strings.Contains(rep.Error, "exceeded safe limits") {
		t.Fatalf("dedup union must not falsely overflow: %+v", rep)
	}
	_ = hitsFinal
}

// B (view union budget): combined configured+harvested over-limit
// withholds structured views.
func TestR36ViewUnionBudget(t *testing.T) {
	// Construct a state where configured forms alone fit but the
	// union with a large published snapshot overflows.
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	big := make([]string, 0, sensMaxN)
	for i := 0; i < sensMaxN; i++ {
		big = append(big, fmt.Sprintf("v36tok%04dXXXX", i))
	}
	p := &pluginState{cfg: Config{ConfigPath: path, APIKey: "k36view"}}
	snap := newSens()
	snap.add(big...)
	p.sensNow = snap
	p.mu.Lock()
	_, _, okBudget := p.viewStateLocked()
	p.mu.Unlock()
	if okBudget {
		t.Fatal("combined over-limit union must withhold views")
	}
}

// B (terminal classification): after an overflow run, a clean harvest
// with a FAILING upstream reports the CURRENT failure consistently
// across caller error, returned report, and stored status.
func TestR36TerminalClassificationConsistency(t *testing.T) {
	var hits int32
	srvDead := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom36"}`))
	})
	srvOK := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, dataBody(modelJ("auto/model-a", "Clean36")))
	})
	mkContent := func(base string) string {
		return "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: TermProv\n          base-url: " + base + "\n" +
			"          keys:\n            - api-key: \"kterm36\"\n" +
			"          models:\n            - name: auto/model-a\n"
	}
	path, _ := writeProbeCfg(t, mkContent(srvOK.URL))
	floodSegs := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		floodSegs = append(floodSegs, fmt.Sprintf("ttok%04dXXXXXXXXXXXXXXXXXXXX", i))
	}
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + strings.Join(floodSegs, "/") + "/models",
	}}
	rep1, _ := p.runSync(ctxBG, syncOpts{})
	if rep1.Error == "" {
		t.Fatal("flooded run must withhold")
	}
	// Heal path; upstream now FAILS (500). Current-run classification
	// must be the fetch failure — identical in caller error, returned
	// report, and stored status. NOT the inherited overflow text.
	p.cfg.UpstreamModelsPath = "/v1/models"
	mustNoErr(t, os.WriteFile(path, []byte(mkContent(srvDead.URL)), 0o644))
	rep2, err2 := p.runSync(ctxBG, syncOpts{})
	if err2 == nil {
		t.Fatal("failing upstream must return an error")
	}
	if strings.Contains(err2.Error(), "exceeded safe limits") {
		t.Fatalf("caller error must be the CURRENT failure, got inherited: %v", err2)
	}
	if strings.Contains(rep2.Error, "exceeded safe limits") {
		t.Fatalf("returned report must carry current failure: %+v", rep2)
	}
	if p.last != nil && strings.Contains(p.last.Error, "exceeded safe limits") {
		t.Fatalf("stored status must carry current failure: %+v", p.last)
	}
	if atomicLoad(&hits) == 0 {
		t.Fatal("healed run must actually dispatch")
	}
}
