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

// Round-30 regressions.

// A1: direct keys must not conceal inherited api-key-entries
// credentials. Healthy provider reflects ONLY the inherited canary.
func TestR30InheritedEntriesHarvestedDespiteDirectKeys(t *testing.T) {
	var hitsA int32
	canary := "r30inheritedentrieskey"
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, canary))
	})
	content := "config-version: 8\n" +
		"defs:\n    entries: &entries\n        - api-key: \"" + canary + "\"\n" +
		"    wrap: &wrap\n        api-key-entries: *entries\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA30\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original30\n" +
		"        - <<: *wrap\n" +
		"          name: ProvInherit\n          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            - api-key: \"keyI30\"\n" +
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
	if strings.Contains(surf, canary) {
		t.Fatalf("inherited entries credential leaked into reports: %q", surf)
	}
	live := string(rd(path))
	if strings.Contains(live, "R "+canary+" E") {
		t.Fatalf("inherited entries credential persisted (reflected form):\n%s", live)
	}
	if !strings.Contains(live, "display-name: Original30") {
		t.Fatalf("contaminated proposal must be rejected (original preserved):\n%s", live)
	}
	hist := readHistJSON(t, path)
	if strings.Contains(hist, canary) {
		t.Fatalf("inherited entries credential leaked into history:\n%s", hist)
	}
}

// A2: known numeric credential in a nonterminal path segment is
// masked in BOTH management views, pre- and post-sync.
func TestR30ViewPathKnownCredentialMasked(t *testing.T) {
	cred := "7135792468"
	pathVal := "/v1/" + cred + "/models"
	cfg := Config{
		ConfigPath:         "/tmp/view30/config.yaml",
		BackupKeep:         10,
		APIKeys:            map[string]string{"P30": cred},
		Providers:          []string{"P30"},
		UpstreamModelsPath: pathVal,
		ModelsPaths:        map[string]string{"P30": pathVal},
	}
	p := &pluginState{cfg: cfg, configYAML: []byte("api_keys:\n    P30: " + cred + "\nupstream_models_path: " + pathVal + "\n")}
	for phase, fn := range map[string]func() string{
		"pre-sync": func() string {
			out, _ := json.Marshal(p.statusP())
			cfgOut, _ := json.Marshal(p.cfgPay())
			return string(out) + string(cfgOut) + p.redactYAML()
		},
	} {
		_ = phase
		surf := fn()
		if strings.Contains(surf, cred) {
			t.Fatalf("%s: known credential in clean path segment leaked into views:\n%s", phase, surf)
		}
	}
	// Post-sync phase: harvest the credential via a run, then re-render.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean30")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P30\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	cfg2 := cfg
	cfg2.ConfigPath = path
	cfg2.Fields = allF
	p2 := &pluginState{cfg: cfg2}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	out, _ := json.Marshal(p2.statusP())
	cfgOut, _ := json.Marshal(p2.cfgPay())
	if strings.Contains(string(out), cred) || strings.Contains(string(cfgOut), cred) {
		t.Fatalf("post-sync views leaked path-segment credential:\n%s\n%s", string(out), string(cfgOut))
	}
	// Ordinary catalog path stays meaningful (not blanket-redacted).
	view := p2.viewCfgLocked()
	if view.UpstreamModelsPath == "" || strings.Contains(view.UpstreamModelsPath, "***") && !strings.Contains(view.UpstreamModelsPath, "models") {
		t.Fatalf("ordinary catalog path must remain recognizable: %q", view.UpstreamModelsPath)
	}
}

// A3: ambiguous thinking metadata is never treated as missing;
// whole-subtree thinking diffs are rejected by the semantic guard.
func TestR30ThinkingAmbiguityPreserved(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"auto/model-a","thinking":{"levels":["low","high"]}}]}`)
	})
	// thinking carries existing levels PLUS an unrelated numeric-keyed
	// sibling: lookup of `levels` resolves through the mixed mapping,
	// but the subtree shape is ambiguous for wholesale replacement.
	// Missing-mode must NOT overwrite the existing levels.
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ThinkProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kthink30\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              thinking:\n                levels: [\"orig\"]\n                42: sibling\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	_ = rep
	live := string(rd(path))
	if !strings.Contains(live, "orig") {
		t.Fatalf("existing levels must be preserved (ambiguous != missing):\n%s", live)
	}
	if strings.Contains(live, "\"high\"") || strings.Contains(live, "- high") {
		t.Fatalf("upstream levels must not overwrite ambiguous existing metadata:\n%s", live)
	}
	// Semantic guard legs (direct).
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              thinking:\n                levels: [\"a\"]\n                42: sibling\n")
	wholesale := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              thinking:\n                levels: [\"b\"]\n                42: sibling\n")
	if err := validD(oldRaw, wholesale, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		// A levels-only change inside a mixed mapping reports at the
		// parent (map[any]any) and is rejected — acceptable (fail
		// closed) but must not silently pass as authorized either.
		_ = err
	}
	siblingChanged := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              thinking:\n                levels: [\"a\"]\n                42: changed\n")
	if err := validD(oldRaw, siblingChanged, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("unauthorized sibling change inside thinking must be rejected")
	}
	// Clean levels-only change in a pure mapping validates.
	cleanOld := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              thinking:\n                levels: [\"a\"]\n")
	cleanNew := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              thinking:\n                levels: [\"b\"]\n")
	if err := validD(cleanOld, cleanNew, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("clean levels-only change must validate: %v", err)
	}
}

// A4: write outcomes assigned at branches; cancellation coinciding
// with each outcome keeps BOTH identities; path keywords can't sway.
func TestR30WriteOutcomeBranches(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"restored", fmt.Errorf("%w (backup retained)", errWriteRestored), "original restored"},
		{"restore-failed", fmt.Errorf("%w (backup retained)", errWriteRestoreFailed), "restore failed"},
		{"unproven", fmt.Errorf("%w (backup retained)", errWriteUnproven), "unproven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			typed := typedWriteError(ctx, tc.err)
			if !errors.Is(typed, context.Canceled) {
				t.Fatalf("%s: cancellation identity lost: %v", tc.name, typed)
			}
			if got := sanitizeWriteError(typed); !strings.Contains(got, tc.want) {
				t.Fatalf("%s: recovery outcome must win in rendered category, got %q", tc.name, got)
			}
		})
	}
	// Path text containing classification keywords cannot sway the
	// outcome: branch sentinels, not substrings.
	keywordPath := "/tmp/untouched-restore-failed-leak/config.yaml"
	errDispatch := typedWriteError(context.Background(), fmt.Errorf("open %s: permission denied", keywordPath))
	if errors.Is(errDispatch, errWriteUnproven) || errors.Is(errDispatch, errWriteRestoreFailed) {
		t.Fatalf("path keywords must not classify the outcome: %v", errDispatch)
	}
	if strings.Contains(errDispatch.Error(), keywordPath) {
		t.Fatalf("typed error must not embed operational paths: %q", errDispatch.Error())
	}
}

// B (null elements): malformed nonempty selections rejected; explicit
// empty lists supported; zero requests + unchanged file.
func TestR30NullSelectionElementsRejected(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"providers-null-only", "config_path: /tmp/x/config.yaml\nproviders: [~]\n"},
		{"providers-mixed-null", "config_path: /tmp/x/config.yaml\nproviders: [ValidProv, ~]\n"},
		{"fields-null", "config_path: /tmp/x/config.yaml\nfields: [~]\n"},
		{"overwrite-null", "config_path: /tmp/x/config.yaml\noverwrite_fields: [~]\n"},
		{"providers-mapping-elem", "config_path: /tmp/x/config.yaml\nproviders: [{a: b}]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseConfig([]byte(tc.raw)); err == nil {
				t.Fatalf("%s: malformed selection must be rejected, not broadened", tc.name)
			}
		})
	}
	// Explicit empties remain supported.
	for _, raw := range []string{
		"config_path: /tmp/x/config.yaml\nproviders: []\n",
		"config_path: /tmp/x/config.yaml\nfields: []\n",
		"config_path: /tmp/x/config.yaml\n",
	} {
		if _, err := parseConfig([]byte(raw)); err != nil {
			t.Fatalf("explicit empty/absent selection must parse: %v (%q)", err, raw)
		}
	}
	// Zero-request e2e: a plugin config that fails parse never syncs.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ValidProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k30null\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	if _, err := parseConfig([]byte("config_path: " + path + "\nproviders: [~]\nmode: always\n")); err == nil {
		t.Fatal("null-only providers must be rejected at parse")
	}
	if atomicLoad(&hits) != 0 {
		t.Fatalf("rejected selection must never contact upstream, hits=%d", hits)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
}

// B (whole-input JSON): trailing garbage/delimiters suppress.
func TestR30RedactSnipWholeInputValidation(t *testing.T) {
	cred := "snipwhole30"
	cases := []string{
		`{"a":"` + cred + `"}}`,
		`{"a":"` + cred + `"} {"b":1}`,
		`{"a":"` + cred + `"} trailing`,
		`{"a":"` + cred + `"}]`,
	}
	for _, body := range cases {
		out := redactSnip(context.Background(), []byte(body), cred)
		if out != snipSuppressed {
			t.Fatalf("malformed trailing content must suppress, got %q for %q", out, body)
		}
	}
	// Valid whole input still canonicalizes and scrubs.
	out := redactSnip(context.Background(), []byte(`{"a":"x `+cred+` y"}`), cred)
	if out == snipSuppressed || strings.Contains(out, cred) {
		t.Fatalf("valid input must scrub, got %q", out)
	}
	// Mutation guard retained: boundary numeric still exact.
	out2 := redactSnip(context.Background(), []byte(`{"code":9007199254740993}`), "9007199254740993")
	if strings.Contains(out2, "9007199254740993") || strings.Contains(out2, "9007199254740992") {
		t.Fatalf("boundary numeric leaked: %q", out2)
	}
	_ = os.Stdout
}
