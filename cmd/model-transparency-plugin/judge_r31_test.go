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
)

// Round-31 regressions.

// A1: composite exceptions require full scope authorization.
func TestR31CompositeAuthorizationScope(t *testing.T) {
	allowed := map[string]bool{"thinking": true, "input-modalities": true}
	prov0 := map[int]bool{0: true}
	// Addition under an EXCLUDED provider (index 1) must reject.
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: P0\n          models:\n            - name: auto/model-a\n        - name: P1\n          models:\n            - name: auto/model-a\n")
	newRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: P0\n          models:\n            - name: auto/model-a\n        - name: P1\n          models:\n            - name: auto/model-a\n              thinking:\n                levels: [\"x\"]\n")
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, prov0); err == nil {
		t.Fatal("thinking addition under excluded provider must be rejected")
	}
	// Addition with the field NOT configured must reject.
	newRaw2 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: P0\n          models:\n            - name: auto/model-a\n              thinking:\n                levels: [\"x\"]\n")
	cfg := Config{Fields: []string{"display-name"}}
	if err := validD(oldRaw, newRaw2, cfg, prov0); err == nil {
		t.Fatal("thinking addition without the field configured must be rejected")
	}
	// Addition under an unrelated root must reject (alias-to-list
	// shape: the doc root here uses a non-authorized top key).
	oldRaw3 := []byte("config-version: 8\nother:\n    - name: P0\n      models:\n        - name: auto/model-a\n")
	newRaw3 := []byte("config-version: 8\nother:\n    - name: P0\n      models:\n        - name: auto/model-a\n          thinking:\n            levels: [\"x\"]\n")
	if err := validD(oldRaw3, newRaw3, Config{Fields: allF}, prov0); err == nil {
		t.Fatal("thinking addition outside the authorized subtree must be rejected")
	}
	// Positive control: authorized provider+field addition validates
	// (dedicated single-provider documents — reusing the two-provider
	// old doc would also diff the removed provider).
	oneOld := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: P0\n          models:\n            - name: auto/model-a\n")
	if err := validD(oneOld, newRaw2, Config{Fields: allF}, prov0); err != nil {
		t.Fatalf("authorized thinking addition must validate: %v", err)
	}
	_ = allowed
}

// A2: entry-level merges in the secondary collection harvest
// (key + proxy canaries), reflected by a healthy provider.
func TestR31EntryLevelMergeHarvest(t *testing.T) {
	var hitsA int32
	keyCanary := "r31entrykey"
	proxyCanary := "r31entryproxy"
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s %s E","context_length":8192}]}`, keyCanary, proxyCanary))
	})
	content := "config-version: 8\n" +
		"defs:\n    ekey: &ekey\n        api-key: \"" + keyCanary + "\"\n" +
		"        proxy-url: \"http://" + proxyCanary + ":pw31@127.0.0.1:9\"\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA31\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original31\n" +
		"        - name: ProvSecond\n          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            - api-key: \"keyS31\"\n" +
		"          api-key-entries:\n            - <<: *ekey\n          models:\n            - name: auto/model-a\n"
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
	for _, c := range []string{keyCanary, proxyCanary} {
		if strings.Contains(surf, c) {
			t.Fatalf("entry-level merged credential %q leaked into reports: %q", c, surf)
		}
	}
	live := string(rd(path))
	for _, c := range []string{"R " + keyCanary, proxyCanary + " E"} {
		if strings.Contains(live, c) {
			t.Fatalf("entry-level merged credential persisted (reflected):\n%s", live)
		}
	}
	if !strings.Contains(live, "display-name: Original31") {
		t.Fatalf("contaminated proposal must be rejected:\n%s", live)
	}
	hist := readHistJSON(t, path)
	for _, c := range []string{keyCanary, proxyCanary} {
		if strings.Contains(hist, c) {
			t.Fatalf("entry-level merged credential leaked into history:\n%s", hist)
		}
	}
}

// A3: known numeric credential in a nonterminal segment scopes the
// path (parse + management selection + sync), zero unauthorized hits.
func TestR31KnownCredentialPathScoping(t *testing.T) {
	cred := "42424231"
	pathVal := "/v1/" + cred + "/models"
	// Parse-level: global path carrying a known key must be scoped.
	raw := "config_path: /tmp/x/config.yaml\napi_keys:\n    A: " + cred + "\nupstream_models_path: " + pathVal + "\n"
	if _, err := parseConfig([]byte(raw)); err == nil {
		t.Fatal("parse: known-credential path without single-provider scope must be rejected")
	}
	// Scoped control parses.
	rawOK := "config_path: /tmp/x/config.yaml\napi_keys:\n    A: " + cred + "\nproviders: [A]\nupstream_models_path: " + pathVal + "\n"
	if _, err := parseConfig([]byte(rawOK)); err != nil {
		t.Fatalf("scoped known-credential path must parse: %v", err)
	}
	// Sync-level: global path + two providers; the non-owner provider
	// must never receive a request carrying the credential path.
	var hitsA, hitsB int32
	var sawPath atomicBool
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		if strings.Contains(r.URL.Path, cred) {
			sawPath.Store(true)
		}
		wb(w, dataBody(modelJ("auto/model-a", "CleanA")))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB31\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: pathVal,
		APIKeys:            map[string]string{"ProvA": cred},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("non-owner provider must not be contacted with the credential path, hits=%d", hitsB)
	}
	// Management selection leg: preview for ProvB must be refused.
	_, errSel := p.runSync(ctxBG, syncOpts{Provider: "ProvB"})
	if errSel == nil {
		t.Fatal("management selection of a non-owner with a credential path must be refused")
	}
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("refused selection must not contact ProvB, hits=%d", hitsB)
	}
	_ = sawPath
	// Clean versioned control: /v1/models with no known credential works.
	var hitsC int32
	srvC := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsC)
		wb(w, dataBody(modelJ("auto/model-a", "CleanC")))
	})
	contentC := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvC\n          base-url: " + srvC.URL + "\n" +
		"          keys:\n            - api-key: \"keyC31\"\n" +
		"          models:\n            - name: auto/model-a\n"
	pathC, _ := writeProbeCfg(t, contentC)
	pC := &pluginState{cfg: Config{ConfigPath: pathC, BackupKeep: 10, Fields: allF, Mode: "always", UpstreamModelsPath: "/v1/models"}}
	_, _ = pC.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsC) == 0 {
		t.Fatal("clean catalog path control must fetch")
	}
}

type atomicBool struct{ v int32 }

func (b *atomicBool) Store(x bool) {
	if x {
		b.v = 1
	}
}
func (b *atomicBool) Load() bool { return b.v != 0 }

// A4: percent-encoded known credentials mask in views; endpoints too.
func TestR31EncodedKnownCredentialMasked(t *testing.T) {
	cred := "7135792468"
	encFull := "%37%31%33%35%37%39%32%34%36%38" // fully percent-encoded digits
	encPart := "7135792%3468"                   // partially encoded
	for _, seg := range []string{encFull, encPart} {
		pathVal := "/v1/" + seg + "/models"
		cfg := Config{
			ConfigPath:         "/tmp/view31/config.yaml",
			BackupKeep:         10,
			APIKeys:            map[string]string{"P31": cred},
			UpstreamModelsPath: pathVal,
			ModelsPaths:        map[string]string{"P31": pathVal},
		}
		p := &pluginState{cfg: cfg, configYAML: []byte("api_keys:\n    P31: " + cred + "\n")}
		out, _ := json.Marshal(p.statusP())
		cfgOut, _ := json.Marshal(p.cfgPay())
		for _, surf := range []string{string(out), string(cfgOut), p.redactYAML()} {
			if strings.Contains(surf, seg) || strings.Contains(surf, cred) {
				t.Fatalf("encoded known credential %q leaked into views:\n%s", seg, surf)
			}
		}
		// Pre-verification: configured upstream path withheld entirely
		// (it may embed a CPA-only credential in a catalog-shaped
		// segment invisible to plugin-local forms).
		viewPre := p.viewCfgLocked()
		if viewPre.UpstreamModelsPath != "" {
			t.Fatalf("unverified view must withhold upstream path, got %q", viewPre.UpstreamModelsPath)
		}
		// Post-verification (trusted harvest): catalog path shape
		// survives masking (credential segments masked, shape kept).
		p.sensVerified = true
		view := p.viewCfgLocked()
		if !strings.Contains(view.UpstreamModelsPath, "models") {
			t.Fatalf("catalog path shape must survive masking: %q", view.UpstreamModelsPath)
		}
	}
	// Direct renderer: decoded segment comparison.
	if got := redactPathKnown("/v1/"+encPart+"/models", []string{cred}); strings.Contains(got, encPart) || strings.Contains(got, cred) {
		t.Fatalf("redactPathKnown must mask encoded known segment, got %q", got)
	}
	if got := redactPathKnown("/v1/models", []string{cred}); got != "/v1/models" {
		t.Fatalf("clean path must pass through, got %q", got)
	}
}

// A5+B-write: backup locator published on failure paths; branch
// sentinels distinguish every stage through runSync + stored status.
func TestR31BackupLocatorAndBranchOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		setup   func() func()
		wantSub string
	}{
		{"unproven", func() func() {
			real := writeIPReal
			undo := stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
				admin := append(append([]byte(nil), rd(dst)...), "admin\n"...)
				_ = os.WriteFile(dst, admin, mode)
				_, _ = real(dst, data[:5], mode)
				return fmt.Errorf("injected failure")
			})
			return undo
		}, "unproven"},
		{"restore-failed", func() func() {
			real := writeIPReal
			origRestore := restoreIP
			restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
				return fmt.Errorf("injected restore failure")
			}
			restoreFn := stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
				res, _ := real(dst, data[:10], mode)
				stubResult = res
				return fmt.Errorf("injected failure")
			})
			return func() {
				restoreFn()
				restoreIP = origRestore
			}
		}, "restore failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := nsrvT(t, func(w hw, r *http.Request) {
				atomicAdd(&hits)
				wb(w, dataBody(modelJ("auto/model-a", "Clean31")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: WProv\n          base-url: " + srv.URL + "\n" +
				"          keys:\n            - api-key: \"kw31\"\n" +
				"          models:\n            - name: auto/model-a\n"
			path, _ := writeProbeCfg(t, content)
			undo := tc.setup()
			defer undo()
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
			rep, errRun := p.runSync(ctxBG, syncOpts{})
			if errRun == nil {
				t.Fatal("injected write failure must surface")
			}
			if !strings.Contains(errRun.Error(), tc.wantSub) {
				t.Fatalf("returned error must carry %q category, got %q", tc.wantSub, errRun.Error())
			}
			if rep == nil || rep.Backup == "" {
				t.Fatalf("failure report must publish the backup locator, got %+v", rep)
			}
			if p.last == nil || p.last.Backup == "" {
				t.Fatalf("stored status must publish the backup locator, got %+v", p.last)
			}
			// The locator must FIND the retained original bytes.
			raw, errRead := os.ReadFile(rep.Backup)
			if errRead != nil {
				t.Fatalf("backup locator must resolve (scrubbed only if credential-bearing): %v (%q)", errRead, rep.Backup)
			}
			if !strings.Contains(string(raw), "WProv") {
				t.Fatalf("backup must contain the original configuration, got %q", string(raw)[:80])
			}
			if atomicLoad(&hits) == 0 {
				t.Fatal("provider never fetched")
			}
		})
	}
	// Branch sentinels: backup/staging/dir-sync/conflict/reread.
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"backup", fmt.Errorf("%w: %w", errWriteBackup, fmt.Errorf("disk full")), "backup failed"},
		{"staging", fmt.Errorf("%w: %w", errWriteStaging, fmt.Errorf("no space")), "staging failed"},
		{"dirsync", fmt.Errorf("%w: %w", errWriteDirSync, fmt.Errorf("io error")), "directory failed"},
		{"conflict", errWriteConflict, "changed while syncing"},
		{"reread", fmt.Errorf("%w: %w", errWriteReread, fmt.Errorf("gone")), "access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typed := typedWriteError(context.Background(), tc.err)
			if got := sanitizeWriteError(typed); !strings.Contains(got, tc.want) {
				t.Fatalf("branch category lost: got %q want substring %q", got, tc.want)
			}
		})
	}
	// Cancellation coinciding with each recovery outcome.
	for _, tc := range []struct {
		name string
		err  error
		sent error
	}{
		{"restored", fmt.Errorf("%w", errWriteRestored), errWriteRestored},
		{"restore-failed", fmt.Errorf("%w", errWriteRestoreFailed), errWriteRestoreFailed},
		{"unproven", fmt.Errorf("%w", errWriteUnproven), errWriteUnproven},
	} {
		t.Run("cancel-"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			typed := typedWriteError(ctx, tc.err)
			if !errors.Is(typed, context.Canceled) {
				t.Fatalf("cancellation identity lost: %v", typed)
			}
			if !errors.Is(typed, tc.sent) {
				t.Fatalf("recovery sentinel lost: %v", typed)
			}
		})
	}
}

// B-modalities: length-changing replacements authorized at scope,
// rejected out of scope.
func TestR31ModalitiesLengthChanges(t *testing.T) {
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              input-modalities: [text]\n")
	growRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              input-modalities: [text, image]\n")
	if err := validD(oldRaw, growRaw, Config{Fields: allF, Mode: "always"}, map[int]bool{0: true}); err != nil {
		t.Fatalf("authorized modality growth must validate: %v", err)
	}
	shrinkRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              input-modalities: []\n")
	if err := validD(oldRaw, shrinkRaw, Config{Fields: allF, Mode: "always"}, map[int]bool{0: true}); err != nil {
		t.Fatalf("authorized modality shrinkage must validate: %v", err)
	}
	// Out of scope: provider 1 not allowed.
	oldRaw2 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: P0\n          models:\n            - name: auto/model-a\n        - name: P1\n          models:\n            - name: auto/model-a\n              input-modalities: [text]\n")
	newRaw2 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: P0\n          models:\n            - name: auto/model-a\n        - name: P1\n          models:\n            - name: auto/model-a\n              input-modalities: [text, image]\n")
	if err := validD(oldRaw2, newRaw2, Config{Fields: allF, Mode: "always"}, map[int]bool{0: true}); err == nil {
		t.Fatal("modality growth under an excluded provider must be rejected")
	}
	// Empty-list fill in missing mode.
	emptyOld := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              input-modalities: []\n")
	fillNew := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              input-modalities: [text]\n")
	if err := validD(emptyOld, fillNew, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("empty-list fill must validate: %v", err)
	}
}

// B-levels: malformed existing levels preserved in missing mode.
func TestR31MalformedLevelsPreserved(t *testing.T) {
	for _, tc := range []struct{ name, levels string }{
		{"scalar-levels", "levels: origscalar31"},
		{"mapping-levels", "levels:\n                keep: me31"},
		{"mixed-sequence", "levels: [ok31, {nested: x}]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := nsrvT(t, func(w hw, r *http.Request) {
				atomicAdd(&hits)
				wb(w, `{"data":[{"id":"auto/model-a","thinking":{"levels":["low","high"]}}]}`)
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: LevProv\n          base-url: " + srv.URL + "\n" +
				"          keys:\n            - api-key: \"klev31\"\n" +
				"          models:\n            - name: auto/model-a\n" +
				"              thinking:\n                " + tc.levels + "\n"
			path, _ := writeProbeCfg(t, content)
			before := string(rd(path))
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			if atomicLoad(&hits) == 0 {
				t.Fatal("provider never fetched")
			}
			live := string(rd(path))
			for _, orig := range []string{"origscalar31", "keep: me31", "ok31"} {
				if strings.Contains(before, orig) && !strings.Contains(live, orig) {
					t.Fatalf("malformed existing levels must be preserved:\nbefore=%q\nafter=%q", before, live)
				}
			}
			if strings.Contains(live, "\"high\"") || strings.Contains(live, "- high") {
				t.Fatalf("upstream levels must not replace malformed existing metadata:\n%s", live)
			}
		})
	}
}

// B-null-container: present-but-null selection containers rejected.
func TestR31NullSelectionContainersRejected(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"providers-null", "config_path: /tmp/x/config.yaml\nproviders: null\n"},
		{"providers-tilde", "config_path: /tmp/x/config.yaml\nproviders: ~\n"},
		{"fields-null", "config_path: /tmp/x/config.yaml\nfields: null\n"},
		{"overwrite-null", "config_path: /tmp/x/config.yaml\noverwrite_fields: ~\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseConfig([]byte(tc.raw)); err == nil {
				t.Fatalf("%s: present null selection container must be rejected", tc.name)
			}
		})
	}
	// Controls: omitted keys and explicit empty sequences parse.
	for _, raw := range []string{
		"config_path: /tmp/x/config.yaml\n",
		"config_path: /tmp/x/config.yaml\nproviders: []\nfields: []\n",
	} {
		if _, err := parseConfig([]byte(raw)); err != nil {
			t.Fatalf("control must parse: %v", err)
		}
	}
}

// B-legacy positive controls: inherited-only collection harvests
// complete; keyless provider with unrelated valid merge still syncs.
func TestR31InheritedOnlyCollectionComplete(t *testing.T) {
	var hitsA int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, dataBody(modelJ("auto/model-a", "Clean31")))
	})
	content := "config-version: 8\n" +
		"defs:\n    wrap: &wrap31\n        keys:\n            - api-key: \"kinherit31\"\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - <<: *wrap31\n          name: InheritProv\n          base-url: http://127.0.0.1:1\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA31b\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvA"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatalf("inherited-only collection must not poison the run: %+v", rep)
	}
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	// Keyless provider with an unrelated VALID merge also completes.
	var hitsB int32
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB31")))
	})
	contentB := "config-version: 8\n" +
		"defs:\n    meta: &meta31\n        tier: gold\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - <<: *meta31\n          name: KeylessProv\n          base-url: http://127.0.0.1:1\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB31b\"\n" +
		"          models:\n            - name: auto/model-a\n"
	pathB, _ := writeProbeCfg(t, contentB)
	pB := &pluginState{cfg: Config{
		ConfigPath: pathB, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvB"},
	}}
	repB, errRunB := pB.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRunB)
	if !repB.Written {
		t.Fatalf("keyless provider with unrelated valid merge must not poison the run: %+v", repB)
	}
	if atomicLoad(&hitsB) == 0 {
		t.Fatal("provider B never fetched")
	}
	var _ = context.Background
}
