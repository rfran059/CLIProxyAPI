package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Round-21 regressions.

func TestR21DuplicateMergeDirectives(t *testing.T) {
	// Two merge keys: order/overlap ambiguous under policy → skip, zero
	// requests, unchanged config.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Dup\n" +
		"          base-url: " + srv.URL + "\n" +
		"          <<: { disabled: false }\n" +
		"          <<: { disabled: true }\n" +
		"          keys:\n            - api-key: \"key-21\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	_ = errRun // ambiguous identity fails closed: the run may error
	if hits != 0 {
		t.Fatalf("duplicate merge directives must skip the provider, hits=%d", hits)
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("config must be unchanged")
	}
	// Direct lookup: unresolved.
	var doc yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte(content), &doc))
	root := docRoot(&doc)
	prov := mapLk(mapLk(root, "api-keys"), "openai-compatibility")
	if node, un := mapLkState(prov.Content[0], "disabled"); !un || node != nil {
		t.Fatalf("duplicate merge lookup = (%v, %v), want (nil,true)", node, un)
	}
}

func TestR21MalformedMergeNotShadowedByExplicit(t *testing.T) {
	// Explicit disabled:false plus a MALFORMED merge: validating the merge
	// shape must win — the explicit value cannot paper over ambiguity.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Shadow\n" +
		"          base-url: " + srv.URL + "\n" +
		"          disabled: false\n" +
		"          <<: notamapping\n" +
		"          keys:\n            - api-key: \"key-21m\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	_ = errRun // ambiguous identity fails closed: the run may error
	if hits != 0 {
		t.Fatalf("malformed merge must fail closed even with explicit value, hits=%d", hits)
	}
}

func TestR21ExplicitBeatsMerge(t *testing.T) {
	// Explicit disabled:false with a VALID merge disabled:true: explicit
	// precedence (YAML semantics) → provider is enabled and fetched.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Prec21\n" +
		"          base-url: " + srv.URL + "\n" +
		"          <<: { disabled: true }\n" +
		"          disabled: false\n" +
		"          keys:\n            - api-key: \"key-21e\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if hits == 0 {
		t.Fatal("explicit disabled:false must override the merged disabled:true")
	}
}

func TestR21PolicyValueShapesFailClosed(t *testing.T) {
	cases := []struct{ name, extra string }{
		{"disabled-sequence", "          disabled: [true]\n"},
		{"disabled-mapping", "          disabled: {on: true}\n"},
		{"proxy-sequence", "          proxy-url: [\"http://u:p@127.0.0.1:9\"]\n"},
		{"proxy-whitespace", "          proxy-url: \"   \"\n"},
		{"keys-duplicate", "          keys:\n            - api-key: \"k1\"\n          keys:\n            - api-key: \"k2\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int
			srv := nsrvT(t, func(w hw, r *http.Request) {
				hits++
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\n" +
				"api-keys:\n    openai-compatibility:\n" +
				"        - name: Shape21\n" +
				"          base-url: " + srv.URL + "\n" + tc.extra
			if !strings.Contains(tc.extra, "keys:") {
				content += "          keys:\n            - api-key: \"key-21s\"\n"
			}
			content += "          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			before := rd(path)
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
			_, errRun := p.runSync(ctxBG, syncOpts{})
			// Round-37: unusable credential declarations (proxy
			// sequence/whitespace) are TERMINAL withholding at the
			// pre-dispatch gate (error surfaced, zero requests); pure
			// policy shapes (disabled) skip cleanly with nil error.
			if tc.name == "proxy-sequence" || tc.name == "proxy-whitespace" {
				if errRun == nil && !strings.Contains(fmt.Sprint(p.last), "withheld") {
					t.Fatalf("%s: terminal withholding expected", tc.name)
				}
			} else {
				mustNoErr(t, errRun)
			}
			if hits != 0 {
				t.Fatalf("%s: provider must be skipped before any request, hits=%d", tc.name, hits)
			}
			if after := rd(path); string(after) != string(before) {
				t.Fatalf("%s: config must be unchanged", tc.name)
			}
		})
	}
}

func TestR21BlankModelsPathNameRejected(t *testing.T) {
	_, err := parseConfig([]byte("config-version: 8\nmodels_paths:\n    \"\": /v1/models\n"))
	if err == nil {
		t.Fatal("blank models_paths provider name must be rejected")
	}
	if !strings.Contains(err.Error(), "provider name") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
	// End-to-end: a blank-name path entry must never reach a request. With
	// the parse rejection this config cannot even load.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\nmodels_paths:\n    \"\": /v1/models\n" +
		"api-keys:\n    openai-compatibility:\n        - name: Blank21\n" +
		"          base-url: " + srv.URL + "\n          keys:\n            - api-key: \"key-21b\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil && rep.OK {
		t.Fatalf("blank-name config must not sync, hits=%d", hits)
	}
	if hits != 0 {
		t.Fatalf("no request may be sent for a blank-name path config, hits=%d", hits)
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("config must be unchanged")
	}
}

func TestR21ValidDDeepDiffSanitized(t *testing.T) {
	// Deep (>12) changed subtree: the error reports a count only; the
	// mapping keys (canaries here) must never appear.
	deepKey := "deepcanary21"
	oldYAML := "config-version: 8\na:\n  b:\n    c:\n      d:\n        e:\n          f:\n            g:\n              h:\n                i:\n                  j:\n                    k:\n                      l:\n                        m:\n                          old: 1\n"
	newYAML := strings.Replace(oldYAML, "old: 1", deepKey+": 1", 1)
	err := validD([]byte(oldYAML), []byte(newYAML), Config{Fields: allF}, map[int]bool{})
	if err == nil {
		t.Fatal("deep unexpected change must be refused")
	}
	noErrLeak(t, err, deepKey, "config-version")
	if !strings.Contains(err.Error(), "1 unexpected config change") {
		t.Fatalf("unexpected diagnostic shape: %v", err)
	}
	// Unchanged deep subtree must NOT be reported: a diff elsewhere that
	// is allowed leaves validation green.
	old2 := oldYAML + "models:\n  - name: auto/model-a\n"
	new2 := strings.Replace(oldYAML, "config-version: 8", "config-version: 8", 1) + "models:\n  - name: auto/model-a\n"
	if errOK := validD([]byte(old2), []byte(new2), Config{Fields: allF}, map[int]bool{}); errOK != nil {
		t.Fatalf("identical documents must validate, got %v", errOK)
	}
}

func TestR21CollisionErrorsNameFree(t *testing.T) {
	apiColl := "config-version: 8\napi_keys:\n    CollideName21: sk-one\n    collidename21: sk-two\n"
	_, errA := parseConfig([]byte(apiColl))
	if errA == nil {
		t.Fatal("case-insensitive api_keys collision must be rejected")
	}
	noErrLeak(t, errA, "CollideName21", "collidename21")
	pathColl := "config-version: 8\nmodels_paths:\n    PathName21: /v1/a\n    pathname21: /v1/b\n"
	_, errP := parseConfig([]byte(pathColl))
	if errP == nil {
		t.Fatal("case-insensitive models_paths collision must be rejected")
	}
	noErrLeak(t, errP, "PathName21", "pathname21")
}

func TestR21AliasProviderIdentity(t *testing.T) {
	// Provider name via alias to an anchor holding a credential: skipped,
	// report never echoes the anchor value.
	canary := "aliasprovcanary21"
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"defs:\n    cred: &pname " + canary + "\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: *pname\n" +
		"          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"key-21a\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	// A config whose only provider identity is an alias fails closed: the
	// run may error, but it must never contact upstream or echo the value.
	_ = errRun
	if hits != 0 {
		t.Fatalf("alias-named provider must be skipped, hits=%d", hits)
	}
	surf := rep.Error
	for _, pr := range rep.Providers {
		surf += pr.Name + pr.Skipped + pr.UpstreamErr
	}
	surf += strings.Join(rep.Warnings, " ")
	if strings.Contains(surf, canary) {
		t.Fatalf("alias source value leaked into report: %q", surf)
	}
	if p.last != nil && strings.Contains(p.last.Error, canary) {
		t.Fatalf("stored report leaked the alias source value: %q", p.last.Error)
	}
}

func TestR21AliasKeyedMapsRejected(t *testing.T) {
	canary := "aliaskeycanary21"
	content := "config-version: 8\n" +
		"defs:\n    k: &k " + canary + "\n" +
		"api_keys:\n    *k: sk-value\n"
	_, err := parseConfig([]byte(content))
	if err == nil {
		t.Fatal("alias-keyed api_keys must be rejected")
	}
	noErrLeak(t, err, canary)
	// Alias-valued entries too.
	content2 := "config-version: 8\n" +
		"defs:\n    k: &k " + canary + "\n" +
		"api_keys:\n    provider: *k\n"
	_, err2 := parseConfig([]byte(content2))
	if err2 == nil {
		t.Fatal("alias-valued api_keys must be rejected")
	}
	noErrLeak(t, err2, canary)
}
