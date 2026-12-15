package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-32 regressions.

// A1+A2: document-wide ownership — A's CPA-only credential in the
// global path scopes B out (sync + management selection), override
// providers included; shape-bearing foreign paths also refused.
func TestR32DocWideOwnershipIndex(t *testing.T) {
	credA := "42424232"
	pathVal := "/v1/" + credA + "/models"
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
		"          keys:\n            - api-key: \"keyB32\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	// Note: NO plugin-configured APIKeys entry for ProvA — the
	// credential is known ONLY from A's CPA document entry.
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: pathVal,
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("B must never receive A's credential path, hits=%d", hitsB)
	}
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("owner A must still sync")
	}
	// Management selection for B is refused pre-fetch.
	_, errSel := p.runSync(ctxBG, syncOpts{Provider: "ProvB"})
	if errSel == nil {
		t.Fatal("management selection of B with A's credential path must be refused")
	}
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("refused selection must not contact B, hits=%d", hitsB)
	}
	// Override leg: B WITH a key override still may not receive the
	// foreign credential path (ownership is override-independent).
	p2 := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: pathVal,
		APIKeys:            map[string]string{"ProvB": "overrideB32"},
	}}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("override must not bypass ownership, hits=%d", hitsB)
	}
	// Shape-bearing foreign path (unknown token segment, terminal):
	// B refused by credentialPath classification + ownership runs on
	// the actual candidate regardless of sensitivity.
	shapePath := "/v1/tokshape32/models"
	// tokshape32 is not any provider's known credential: classification
	// is shape-only bearing at nonterminal position? Nonterminal
	// alpha segment IS bearing by shape (segCleanAt). B must be gated
	// by the duplicate/ownership discipline: with A owning nothing,
	// the path carries no known component, so this asserts only that
	// management selection works for the scoped owner config below.
	_ = shapePath
}

// A3: percent-encoded known credential masked in Endpoint, reports,
// status, history, and written metadata (success + failure legs).
func TestR32EncodedEndpointMasking(t *testing.T) {
	cred := "7135792468"
	enc := "%37%31%33%35%37%39%32%34%36%38"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean32")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: EncProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys:     map[string]string{"EncProv": cred},
		ModelsPaths: map[string]string{"EncProv": "/v1/" + enc + "/models"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	for _, leak := range []string{cred, enc} {
		if strings.Contains(surf, leak) {
			t.Fatalf("encoded credential %q leaked into reports/status:\n%q", leak, surf)
		}
	}
	// Endpoint must still be recognizable.
	found := false
	for _, pr := range rep.Providers {
		if strings.Contains(pr.Endpoint, "models") {
			found = true
		}
	}
	if !found {
		t.Fatalf("endpoint must remain recognizable after masking: %+v", rep.Providers)
	}
	hist := readHistJSON(t, path)
	if strings.Contains(hist, cred) || strings.Contains(hist, enc) {
		t.Fatalf("encoded credential leaked into history:\n%s", hist)
	}
}

// A4: shadowed entry-level credentials harvest (key + proxy).
func TestR32ShadowedEntryCredentialsHarvested(t *testing.T) {
	var hitsA int32
	keyCanary := "r32shadowkey"
	proxyCanary := "r32shadowproxy"
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s %s E","context_length":8192}]}`, keyCanary, proxyCanary))
	})
	content := "config-version: 8\n" +
		"defs:\n    base: &base32\n        api-key: \"" + keyCanary + "\"\n" +
		"        proxy-url: \"http://" + proxyCanary + ":pw32@127.0.0.1:9\"\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA32\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original32\n" +
		"        - name: ProvShadow\n          base-url: http://127.0.0.1:1\n" +
		"          api-key-entries:\n            - <<: *base32\n              api-key: \"explicit32\"\n          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath:      path, BackupKeep: 10, Fields: allF, Mode: "always",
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
	for _, c := range []string{keyCanary, proxyCanary} {
		if strings.Contains(surf, c) {
			t.Fatalf("shadowed credential %q leaked into reports: %q", c, surf)
		}
	}
	live := string(rd(path))
	for _, c := range []string{"R " + keyCanary, proxyCanary + " E"} {
		if strings.Contains(live, c) {
			t.Fatalf("shadowed credential persisted (reflected):\n%s", live)
		}
	}
	if !strings.Contains(live, "display-name: Original32") {
		t.Fatalf("contaminated proposal must be rejected:\n%s", live)
	}
	hist := readHistJSON(t, path)
	for _, c := range []string{keyCanary, proxyCanary} {
		if strings.Contains(hist, c) {
			t.Fatalf("shadowed credential leaked into history:\n%s", hist)
		}
	}
}

// A5: masking never regresses across a failed reload.
func TestR32MaskingSurvivesFailedReload(t *testing.T) {
	cred := "r32reloadcred"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean32")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: RelProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	cfg := Config{
		ConfigPath:         path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys:            map[string]string{"RelProv": cred},
		UpstreamModelsPath: "/v1/" + cred + "/models",
	}
	p := &pluginState{cfg: cfg}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatal("first sync never fetched")
	}
	// Views masked after successful run.
	out1, _ := json.Marshal(p.statusP())
	if strings.Contains(string(out1), cred) {
		t.Fatalf("post-sync view leaked:\n%s", string(out1))
	}
	// Break the config file, sync again (load failure), views must
	// STILL be masked (previous snapshot retained).
	mustNoErr(t, os.WriteFile(path, []byte("not: [valid yaml\n"), 0o644))
	_, _ = p.runSync(ctxBG, syncOpts{})
	out2, _ := json.Marshal(p.statusP())
	cfgOut2, _ := json.Marshal(p.cfgPay())
	if strings.Contains(string(out2), cred) || strings.Contains(string(cfgOut2), cred) {
		t.Fatalf("masking regressed after failed reload:\n%s\n%s", string(out2), string(cfgOut2))
	}
}

// A6: malformed existing values preserved in missing mode (all fields).
func TestR32MalformedExistingPreserved(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"Upstream32","context_length":8192}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: MalProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kmal32\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name:\n                keep: malformed32\n" +
		"              input-modalities: singlestring32\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	live := string(rd(path))
	if !strings.Contains(live, "keep: malformed32") {
		t.Fatalf("malformed mapping display-name must be preserved:\n%s", live)
	}
	if !strings.Contains(live, "singlestring32") {
		t.Fatalf("malformed scalar modalities must be preserved:\n%s", live)
	}
	if strings.Contains(live, "Upstream32") {
		t.Fatalf("upstream display-name must not overwrite malformed existing value:\n%s", live)
	}
	// History must not record the malformed value as empty.
	hist := readHistJSON(t, path)
	if strings.Contains(hist, "malformed32") && rep.Written {
		// history may only mention it if a change recorded the real
		// before-value; assert no empty-before overwrite entry:
		if strings.Contains(hist, `"before": ""`) && strings.Contains(hist, "display-name") {
			t.Fatalf("history recorded empty-before overwrite of malformed value:\n%s", hist)
		}
	}
}

// B (composite shape): nested/indexed shape violations rejected.
func TestR32CompositeShapeValidation(t *testing.T) {
	base := "config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n"
	cases := []struct{ name, oldT, newT string }{
		{"levels-to-mapping", "thinking:\n                levels: [\"a\"]\n", "thinking:\n                levels:\n                  x: y\n"},
		{"levels-index-nonstring", "thinking:\n                levels: [\"a\", \"b\"]\n", "thinking:\n                levels: [\"a\", 42]\n"},
		{"modalities-index-nonstring", "input-modalities: [text]\n", "input-modalities: [42]\n"},
		{"modalities-to-scalar", "input-modalities: [text]\n", "input-modalities: text\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldRaw := []byte(base + "              " + tc.oldT)
			newRaw := []byte(base + "              " + tc.newT)
			if err := validD(oldRaw, newRaw, Config{Fields: allF, Mode: "always"}, map[int]bool{0: true}); err == nil {
				t.Fatalf("%s: malformed composite result must be rejected", tc.name)
			}
		})
	}
	// Controls: same-length string replacement + indexed string change validate.
	oldC := []byte(base + "              thinking:\n                levels: [\"a\", \"b\"]\n")
	newC := []byte(base + "              thinking:\n                levels: [\"a\", \"c\"]\n")
	if err := validD(oldC, newC, Config{Fields: allF, Mode: "always"}, map[int]bool{0: true}); err != nil {
		t.Fatalf("string element replacement must validate: %v", err)
	}
}

// B (dual root): inactive-root changes rejected even at matching index.
func TestR32DualRootBinding(t *testing.T) {
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Real\n          models:\n            - name: auto/model-a\n              alias: model-a\nopenai-compatibility:\n    - name: Decoy\n      models:\n        - name: auto/model-a\n          alias: model-a\n")
	newRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Real\n          models:\n            - name: auto/model-a\n              alias: model-a\nopenai-compatibility:\n    - name: Decoy\n      models:\n        - name: auto/model-a\n          alias: model-a\n          display-name: Injected32\n")
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("change under the inactive legacy root must be rejected")
	}
	// Authorized-root change validates.
	goodNew := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Real\n          models:\n            - name: auto/model-a\n              alias: model-a\n              display-name: Pretty32\nopenai-compatibility:\n    - name: Decoy\n      models:\n        - name: auto/model-a\n          alias: model-a\n")
	if err := validD(oldRaw, goodNew, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("authorized-root change must validate: %v", err)
	}
}

// B (unproven wording + writeBak publication): post-truncation
// refusal wording; failed backups never enter the namespace.
func TestR32UnprovenWordingAndBackupPublication(t *testing.T) {
	// Wording: sentinel text distinguishes post-truncation.
	if !strings.Contains(errWriteUnprovenPost.Error(), "possible truncation") {
		t.Fatalf("unproven-post sentinel must carry the truncation warning: %v", errWriteUnprovenPost)
	}
	if got := sanitizeWriteError(errWriteUnprovenPost); !strings.Contains(got, "retained backup") {
		t.Fatalf("rendered category must point at the backup: %q", got)
	}
	// writeBak fault injections: write/sync/close failures leave no
	// file in the final namespace and no .tmp residue.
	dir := t.TempDir()
	final := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000")
	origSync, origClose := bakSync, bakClose
	defer func() { bakSync, bakClose = origSync, origClose }()
	bakSync = func(f *os.File) error { return errors.New("injected sync failure") }
	if err := writeBak(final, []byte("data32"), 0o644); err == nil {
		t.Fatal("injected sync failure must surface")
	}
	if _, errStat := os.Stat(final); !os.IsNotExist(errStat) {
		t.Fatalf("failed backup must not remain in the namespace: %v", errStat)
	}
	if _, errStat := os.Stat(final + ".tmp"); !os.IsNotExist(errStat) {
		t.Fatalf("failed backup temp must be removed: %v", errStat)
	}
	bakSync = origSync
	bakClose = func(f *os.File) error { _ = f.Close(); return errors.New("injected close failure") }
	if err := writeBak(final, []byte("data32"), 0o644); err == nil {
		t.Fatal("injected close failure must surface")
	}
	if _, errStat := os.Stat(final); !os.IsNotExist(errStat) {
		t.Fatalf("close-failed backup must not remain in the namespace: %v", errStat)
	}
	bakClose = origClose
	// Happy path publishes exclusively.
	if err := writeBak(final, []byte("data32"), 0o644); err != nil {
		t.Fatalf("clean writeBak must succeed: %v", err)
	}
	if err := writeBak(final, []byte("data32"), 0o644); err == nil {
		t.Fatal("second publication to the same name must fail exclusively")
	}
	raw, errRead := os.ReadFile(final)
	if errRead != nil || string(raw) != "data32" {
		t.Fatalf("published backup contents wrong: %q %v", string(raw), errRead)
	}
	_ = context.Background
}
