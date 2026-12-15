package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Round-29 regressions.

// A1: scoped numeric path anchor aliased into a numeric tuning field
// is rejected at parse (upstream_models_path is a sensitive subtree).
func TestR29UpstreamPathAnchorEscapeRejected(t *testing.T) {
	raw := "config_path: /tmp/x/config.yaml\nupstream_models_path: &k 424242\nbackup_keep: *k\n"
	if _, err := parseConfig([]byte(raw)); err == nil {
		t.Fatal("credential anchor on upstream_models_path aliased into backup_keep must be rejected")
	}
	// Control: same anchor, no alias flow (api_keys subtree is the
	// credential home; upstream_models_path alone is rejected by the
	// scoping rule for a different reason, so anchor there instead).
	rawOK := "config_path: /tmp/x/config.yaml\napi_keys:\n    A: &k 424242\nbackup_keep: 5\n"
	if _, err := parseConfig([]byte(rawOK)); err != nil {
		t.Fatalf("control must parse: %v", err)
	}
}

// A2: nested provider/header merges — the merged header credential
// must be harvested even when the provider has direct keys; the
// skipped provider's name/warning must not publish it.
func TestR29NestedMergeHeaderHarvest(t *testing.T) {
	var hitsA int32
	hdrCred := "r29nesthdr"
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, hdrCred))
	})
	content := "config-version: 8\n" +
		"defs:\n    hdrs: &hdrs\n        Authorization: \"Bearer " + hdrCred + "\"\n" +
		"    hdrwrap: &hdrwrap\n        headers:\n            <<: *hdrs\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA29\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original29\n" +
		"        - <<: *hdrwrap\n" +
		"          name: &nm " + hdrCred + "\n" +
		"          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            - api-key: \"keyN29\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:       []string{"ProvA"},
		OverwriteFields: []string{"display-name"},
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
	if strings.Contains(surf, hdrCred) {
		t.Fatalf("nested-merged header credential leaked into reports: %q", surf)
	}
	live := string(rd(path))
	// The canary legitimately remains in the fixture's OWN configured
	// declarations (defs anchor + the second provider's configured
	// name — pre-existing content the plugin never wrote). The
	// invariant: ProvA's model fields carry the ORIGINAL display-name
	// (contaminated proposal rejected) while the clean context-length
	// landed, and the REFLECTED form appears nowhere.
	if strings.Contains(live, "R "+hdrCred+" E") {
		t.Fatalf("reflected credential persisted into live config:\n%s", live)
	}
	if !strings.Contains(live, "display-name: Original29") {
		t.Fatalf("contaminated display-name proposal must be rejected (original preserved):\n%s", live)
	}
	if !strings.Contains(live, "max-context-length: 8192") {
		t.Fatalf("clean context-length update must land:\n%s", live)
	}
	hist := readHistJSON(t, path)
	if strings.Contains(hist, hdrCred) {
		t.Fatalf("nested-merged header credential leaked into history:\n%s", hist)
	}
}

// A3: numeric credential above 2^53 reflected in an HTTP error body
// never appears — neither literal nor float64-rounded.
func TestR29RedactSnipNumericBoundary(t *testing.T) {
	cred := "9007199254740993" // 2^53 + 1
	cases := []string{
		`{"error":"bad key 9007199254740993 here"}`,
		`{"code":9007199254740993}`,
		`{"nested":{"code":9007199254740993}}`,
		`plain failure 9007199254740993 tail`,
	}
	for _, body := range cases {
		out := redactSnip(context.Background(), []byte(body), cred)
		if strings.Contains(out, cred) {
			t.Fatalf("literal credential leaked: %q -> %q", body, out)
		}
		if strings.Contains(out, "9007199254740992") {
			t.Fatalf("rounded representation leaked: %q -> %q", body, out)
		}
	}
	// e2e: upstream 400 body reflecting the boundary credential.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"error":"rejected %s and %s"}`, cred, cred)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BoundProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, cred) || strings.Contains(surf, "9007199254740992") {
		t.Fatalf("boundary credential (or rounded form) leaked:\n%q", surf)
	}
}

// B (headers): explicit-tag allowlist for header names AND values.
func TestR29HeaderTagAllowlist(t *testing.T) {
	nameCases := []struct{ name, hdr string }{
		{"int-value", "X-T: !!int 5"},
		{"binary-value", "X-T: !!binary aGk="},
		{"custom-value", "X-T: !mytag hello"},
		{"int-name", "!!int 5: hello"},
		{"float-value", "X-T: !!float 1.5"},
	}
	for _, tc := range nameCases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := nsrvT(t, func(w hw, r *http.Request) {
				atomicAdd(&hits)
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: TagProv\n          base-url: " + srv.URL + "\n" +
				"          keys:\n            - api-key: \"ktag29\"\n" +
				"          headers:\n            " + tc.hdr + "\n" +
				"          models:\n            - name: auto/model-a\n"
			path, _ := writeProbeCfg(t, content)
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			if atomicLoad(&hits) != 0 {
				t.Fatalf("%s: non-string header declaration must be rejected before transport", tc.name)
			}
		})
	}
	// Positive control: quoted-string value is accepted and sent.
	var gotVal string
	srvOK := nsrvT(t, func(w hw, r *http.Request) {
		gotVal = r.Header.Get("X-Trace")
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	contentOK := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: OkProv\n          base-url: " + srvOK.URL + "\n" +
		"          keys:\n            - api-key: \"kok29\"\n" +
		"          headers:\n            X-Trace: \"quoted-ok-29\"\n" +
		"          models:\n            - name: auto/model-a\n"
	pathOK, _ := writeProbeCfg(t, contentOK)
	pOK := &pluginState{cfg: Config{ConfigPath: pathOK, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = pOK.runSync(ctxBG, syncOpts{})
	if gotVal != "quoted-ok-29" {
		t.Fatalf("quoted-string header must be sent, got %q", gotVal)
	}
}

// B (identity): present-but-invalid provider names are unsafe:
// zero requests, no writes; a valid neighbor still syncs.
func TestR29InvalidIdentityUnsafe(t *testing.T) {
	var hitsBad, hitsGood int32
	srvGood := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsGood)
		wb(w, dataBody(modelJ("auto/model-a", "GoodPlus")))
	})
	srvBad := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsBad)
		wb(w, dataBody(modelJ("auto/model-a", "BadPlus")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: !!int 424242\n          base-url: " + srvBad.URL + "\n" +
		"          keys:\n            - api-key: \"kbad29\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: GoodProv\n          base-url: " + srvGood.URL + "\n" +
		"          keys:\n            - api-key: \"kgood29\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	doc, errLoad := loadDoc(path)
	mustNoErr(t, errLoad)
	provs, errProvs := doc.providers()
	mustNoErr(t, errProvs)
	if len(provs) != 2 || !provs[0].unsafe || !provs[0].unaccounted {
		t.Fatalf("invalid identity must be unsafe+unaccounted: %+v", provs)
	}
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomicLoad(&hitsBad) != 0 {
		t.Fatalf("invalid-identity provider must never be contacted, hits=%d", hitsBad)
	}
	if atomicLoad(&hitsGood) == 0 {
		t.Fatal("valid neighboring provider must remain usable")
	}
	if !rep.Written {
		t.Fatal("valid neighbor's update must land")
	}
	live := string(rd(path))
	if strings.Contains(live, "BadPlus") {
		t.Fatalf("bad provider's metadata must not persist:\n%s", live)
	}
}

// B (yamlInt): underscore integral floats and scientific notation
// preserve existing limits in missing mode; fractional/overflow safe.
func TestR29YAMLIntSeparators(t *testing.T) {
	for tok, want := range map[string]int64{
		"1_024.0":            1024,
		"1_024":              1024,
		"1e3":                1000,
		"1.024e3":            1024,
		"1024.0":             1024,
		"9007199254740993.0": 9007199254740993,
	} {
		var node yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte("v: "+tok+"\n"), &node))
		got, ok := yamlIntValue(mapLk(docRoot(&node), "v"))
		if !ok || got != want {
			t.Fatalf("yamlIntValue(%q) = %d,%v want %d,true", tok, got, ok, want)
		}
	}
	for tok := range map[string]bool{"1.5": true, "1__024": true, "_1024": true, "1024_": true, "1e100": true, "99999999999999999999999": true} {
		var node yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte("v: \""+tok+"\"\n"), &node))
		if _, ok := yamlIntValue(mapLk(docRoot(&node), "v")); ok {
			t.Fatalf("yamlIntValue(%q) must be rejected", tok)
		}
	}
	// e2e missing mode: existing 1_024.0 limit preserved, not overwritten.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean29")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: SepProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"ksep29\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              max-context-length: 1_024.0\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	_ = rep
	live := string(rd(path))
	// Invariant: the existing underscore-spelled limit is preserved in
	// missing mode (never treated as missing and overwritten). A new
	// display-name may legitimately be added.
	if !(strings.Contains(live, "1_024.0") || strings.Contains(live, "max-context-length: 1024")) {
		t.Fatalf("existing underscore limit must be preserved in missing mode:\n%s", live)
	}
}

// B (collectDiff): unchanged numeric-keyed sections survive; changed
// ones are rejected.
func TestR29NumericKeyedSectionDiff(t *testing.T) {
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\nextra:\n    200: ok\n    404: missing\n")
	sameRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              display-name: Pretty29\nextra:\n    200: ok\n    404: missing\n")
	if err := validD(oldRaw, sameRaw, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("unchanged numeric-keyed section must survive: %v", err)
	}
	changedRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              display-name: Pretty29\nextra:\n    200: changed\n    404: missing\n")
	if err := validD(oldRaw, changedRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("changed numeric-keyed section must be rejected")
	}
}

// B (write outcomes): typed distinctions + cancellation identity.
func TestR29TypedWriteOutcomes(t *testing.T) {
	if got := sanitizeWriteError(errWriteRestored); !strings.Contains(got, "restored") {
		t.Fatalf("restored category lost: %q", got)
	}
	if got := sanitizeWriteError(errWriteRestoreFailed); !strings.Contains(got, "restore failed") {
		t.Fatalf("restore-failed category lost: %q", got)
	}
	if got := sanitizeWriteError(errWriteUnproven); !strings.Contains(got, "unproven") {
		t.Fatalf("unproven category lost: %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	typed := typedWriteError(ctx, fmt.Errorf("replace config: %w", context.Canceled))
	if !errors.Is(typed, context.Canceled) {
		t.Fatalf("cancellation identity must survive typedWriteError, got %v", typed)
	}
	if got := sanitizeWriteError(typed); got != "context canceled" {
		t.Fatalf("cancellation category: %q", got)
	}
	// e2e: failed in-place write + failed restore surfaces the typed
	// restore-failed category in BOTH the returned error and status.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean29")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: WProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kw29\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	real := writeIPReal
	origRestore := restoreIP
	restoreCalls := 0
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, _ := real(dst, data[:10], mode)
		stubResult = res
		return fmt.Errorf("injected in-place write failure")
	})()
	restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
		restoreCalls++
		return fmt.Errorf("injected restore failure")
	}
	defer func() { restoreIP = origRestore }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("failed write + failed restore must surface an error")
	}
	if !strings.Contains(errRun.Error(), "restore failed") {
		t.Fatalf("returned error must carry restore-failed category, got %q", errRun.Error())
	}
	if restoreCalls != 1 {
		t.Fatalf("restore must be attempted exactly once, calls=%d", restoreCalls)
	}
	if rep == nil || !strings.Contains(rep.Error, "restore failed") {
		t.Fatalf("returned report must carry restore-failed category, got %+v", rep)
	}
	if p.last == nil || !strings.Contains(p.last.Error, "restore failed") {
		t.Fatalf("stored status must carry restore-failed category, got %+v", p.last)
	}
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
}

// B (views): aggregate configured overflow fails closed pre-sync.
func TestR29ViewAggregateOverflow(t *testing.T) {
	cred := "r29aggcred"
	// Many individually-valid URL paths whose combined credential
	// forms exceed the aggregate count budget.
	paths := map[string]string{}
	for i := 0; i < 3000; i++ {
		paths[fmt.Sprintf("P%d", i)] = fmt.Sprintf("/v1/models?tok=tok29_%d", i)
	}
	cfg := Config{
		ConfigPath:  "/tmp/" + cred + "/config.yaml",
		APIKeys:     map[string]string{"P0": cred},
		ModelsPaths: paths,
	}
	p := &pluginState{cfg: cfg}
	out, _ := json.Marshal(p.statusP())
	if strings.Contains(string(out), cred) || strings.Contains(string(out), "tok29_") {
		t.Fatalf("aggregate-overflow view must withhold:\n%s", string(out)[:400])
	}
	cfgOut, _ := json.Marshal(p.cfgPay())
	if strings.Contains(string(cfgOut), cred) || strings.Contains(string(cfgOut), "tok29_") {
		t.Fatalf("aggregate-overflow config view must withhold:\n%s", string(cfgOut)[:400])
	}
	raw := p.redactYAML()
	if strings.Contains(raw, cred) {
		t.Fatalf("aggregate-overflow raw_config_yaml must withhold:\n%s", raw[:400])
	}
}

// B3 (memo scope): repeated validations stay bounded across reloads
// and depth variation (behavioral: diamond graph via runSync path is
// covered in R28; here: many consecutive mergeSourceValid calls).
func TestR29MergeValidationScopedBounded(t *testing.T) {
	var node yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("d0: &d0 {v: 1}\nd1: &d1 {<<: *d0}\nd2: &d2 {<<: *d1}\nroot: *d2\n"), &node))
	root := docRoot(&node)
	for i := 0; i < 50; i++ {
		seen := map[*yaml.Node]bool{}
		if !mergeSourceValid(mapLk(root, "root"), seen, 0) {
			t.Fatal("valid merge chain must validate every time (no global state poisoning)")
		}
	}
	// Depth-dependent result must not leak across calls: an over-deep
	// chain fails at depth>32 regardless of prior shallow success.
	deep := "x: &x0 {v: 1}\n"
	for i := 1; i < 40; i++ {
		deep += fmt.Sprintf("x%d: &x%d {<<: *x%d}\n", i, i, i-1)
	}
	var deepNode yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte(deep), &deepNode))
	deepRoot := docRoot(&deepNode)
	if mergeSourceValid(mapLk(deepRoot, "x39"), map[*yaml.Node]bool{}, 0) {
		t.Fatal("over-deep merge chain must fail closed at any call order")
	}
}
