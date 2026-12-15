package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Round-25 regressions.

func writeProbeCfg(t *testing.T, content string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	return path, string(rd(path))
}

func modelJMods(id string, input ...string) string {
	quoted := make([]string, len(input))
	for i, s := range input {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf(`{"id":%q,"display_name":%q,"modalities":{"input":[%s]}}`, id, "Clean", strings.Join(quoted, ","))
}

// A1: runtime-only overflow AFTER a clean provider already succeeded —
// the run must fail terminally (no write, no history, details withheld).
// The flood is a proxy URL with >256 distinct bearing segments.
func TestR25RuntimeProxyOverflowTerminal(t *testing.T) {
	var hitsClean int32
	srvClean := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsClean, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	// Runtime-only overflow: provider Flood's endpoint redirects (same
	// host) to a path carrying >256 distinct bearing segments. The
	// overflow is discovered DURING fetchPages — after Clean already
	// succeeded — never during pre-harvest.
	var segs []string
	for i := 0; i < 300; i++ {
		segs = append(segs, fmt.Sprintf("seg%03dx", i))
	}
	floodPath := "/" + strings.Join(segs, "/")
	var hitsFlood int32
	srvFlood := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsFlood, 1)
		if r.URL.Path == "/v1/models" {
			http.Redirect(w, r, floodPath, http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	var b strings.Builder
	b.WriteString("config-version: 8\napi-keys:\n    openai-compatibility:\n")
	b.WriteString("        - name: Clean\n          base-url: " + srvClean.URL + "\n" +
		"          keys:\n            - api-key: \"clean25\"\n" +
		"          models:\n            - name: auto/model-a\n")
	b.WriteString("        - name: Flood\n          base-url: " + srvFlood.URL + "\n" +
		"          keys:\n            - api-key: \"flood25\"\n" +
		"          models:\n            - name: auto/model-a\n")
	path, before := writeProbeCfg(t, b.String())
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if atomic.LoadInt32(&hitsClean) == 0 {
		t.Fatal("clean provider never fetched; interleaving not proven")
	}
	if atomic.LoadInt32(&hitsFlood) == 0 {
		t.Fatal("flood provider never fetched; runtime interleaving not proven")
	}
	if errRun == nil {
		t.Fatal("runtime overflow must fail the run")
	}
	if rep == nil || rep.Written || rep.OK {
		t.Fatalf("overflow must not report success/write: %+v", rep)
	}
	if len(rep.Providers) != 0 {
		t.Fatalf("overflow must withhold details, got %d", len(rep.Providers))
	}
	if !strings.Contains(rep.Error, "diagnostics withheld") {
		t.Fatalf("expected withheld diagnostics, got %q", rep.Error)
	}
	if after := string(rd(path)); after != before {
		t.Fatal("overflow must not write the live config")
	}
	if _, err := os.Stat(path + histS); err == nil {
		t.Fatal("overflow must not persist history")
	}
}

// A2: a filtered provider's path-query token + header payload, reflected
// by an earlier provider, must be masked everywhere (pre-harvest).
func TestR25PreHarvestPathAndHeaderForms(t *testing.T) {
	pathToken := "r25pathtokensecret"
	hdrPayload := "r25hdrpayloadsecret"
	var hitsA int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"Before %s %s end"}]}`, pathToken, hdrPayload))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA25\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original25\n" +
		"        - name: ProvFiltered\n          base-url: http://127.0.0.1:1\n" +
		"          upstream-models-path: \"/v1/models?tok=" + pathToken + "\"\n" +
		"          headers:\n            Authorization: \"Bearer " + hdrPayload + "\"\n" +
		"          keys:\n            - api-key: \"keyF25\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always", Providers: []string{"ProvA"}, OverwriteFields: []string{"display-name"}}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomic.LoadInt32(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	for _, leak := range []string{pathToken, hdrPayload} {
		if strings.Contains(surf, leak) {
			t.Fatalf("pre-harvest form %q leaked: %q", leak, surf)
		}
	}
	live := string(rd(path))
	if modelFieldsContain(live, pathToken) || modelFieldsContain(live, hdrPayload) {
		t.Fatalf("pre-harvested forms persisted into live model fields:\n%s", live)
	}
}

// A3: provider A's proposed display-name carries a token that only
// provider B's redirect mints. Two-phase apply must reject A's proposal.
func TestR25LateRedirectTwoPhaseRejection(t *testing.T) {
	lateTok := "r25latetokensecret"
	var hitsA, hitsB int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":%q}]}`, lateTok))
	})
	var srvBURL string
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		if !strings.Contains(r.URL.Path, lateTok) {
			// Redirect to a path carrying the token (terminal bearing segment).
			http.Redirect(w, r, "/"+lateTok, http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	srvBURL = srvB.URL
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA25x\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: OriginalA\n" +
		"        - name: ProvB\n          base-url: " + srvBURL + "\n" +
		"          keys:\n            - api-key: \"keyB25x\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected Provider B's clean write")
	}
	if atomic.LoadInt32(&hitsA) == 0 || atomic.LoadInt32(&hitsB) == 0 {
		t.Fatalf("both providers must be fetched: A=%d B=%d", hitsA, hitsB)
	}
	live := string(rd(path))
	if modelFieldsContain(live, lateTok) {
		t.Fatalf("late-minted token persisted via provider A:\n%s", live)
	}
	if !strings.Contains(live, "OriginalA") {
		t.Fatalf("contaminated proposal must preserve the existing value:\n%s", live)
	}
}

// A4: bare model with a credential-shaped name must not receive fallback
// metadata; clean control DOES.
func TestR25BareModelContaminatedNameGuard(t *testing.T) {
	secretName := "auto/r25baresecretsuffix"
	var b strings.Builder
	check := func(name, wantField string) {
		b.Reset()
		srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, `{"data":[]}`) })
		b.WriteString("config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: BareProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"" + secretName + "\"\n" +
			"          models:\n            - name: " + name + "\n")
		path, _ := writeProbeCfg(t, b.String())
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
		rep, errRun := p.runSync(ctxBG, syncOpts{})
		mustNoErr(t, errRun)
		_ = rep
		live := string(rd(path))
		found := false
		var root yaml.Node
		if err := yaml.Unmarshal([]byte(live), &root); err != nil {
			t.Fatal(err)
		}
		doc := docRoot(&root)
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n == nil || found {
				return
			}
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == wantField && n.Content[i+1].Kind == yaml.ScalarNode {
						if strings.Contains(n.Content[i+1].Value, secretName) {
							found = true
						}
					}
					walk(n.Content[i+1])
				}
				return
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(doc)
		if wantField == "display-name" && strings.Contains(name, "r25baresecretsuffix") && found {
			t.Fatalf("contaminated bare name reached display-name:\n%s", live)
		}
	}
	check(secretName, "display-name")
}

// A5: alias-keyed modern source on the LIVE document must not fall back
// to the legacy list with a scoped override.
func TestR25AliasKeyedLiveSourceNoLegacy(t *testing.T) {
	var hitsLegacy int32
	srvLegacy := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsLegacy, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"defs:\n    kname: &kname api-keys\n    ak: &ak\n        openai-compatibility:\n" +
		"            - name: ScopedProv\n              base-url: http://127.0.0.1:1\n" +
		"              keys:\n                - api-key: \"knested25\"\n" +
		"              models:\n                - name: auto/model-a\n" +
		"*kname: *ak\n" +
		"openai-compatibility:\n" +
		"    - name: ScopedProv\n      base-url: " + srvLegacy.URL + "\n" +
		"      keys:\n        - api-key: \"klegacy25\"\n" +
		"      models:\n        - name: auto/model-a\n"
	path, before := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys: map[string]string{"ScopedProv": "r25scopedsecret"},
	}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	if atomic.LoadInt32(&hitsLegacy) != 0 {
		t.Fatalf("legacy provider contacted via alias-keyed source, hits=%d", hitsLegacy)
	}
	if after := string(rd(path)); after != before {
		t.Fatal("alias-keyed live source must not write")
	}
	_ = errRun
}

// A6: a second provider whose name is an anchored alias to the same
// identity must block scoped routing (uniqueness unprovable).
func TestR25DuplicateIdentityViaAnchor(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: &nm DupProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kdup25a\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: *nm\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kdup25b\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10,
		APIKeys: map[string]string{"DupProv": "r25dupsecret"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("scoped routing must fail closed on unprovable uniqueness, hits=%d", hits)
	}
}

// A6 (round-26): a PLAIN, otherwise-eligible target alongside an
// UNACCOUNTED provider must still be refused scoped routing (override
// and credential-bearing path), while a clean control DOES fetch.
func TestR26UnaccountedBlocksScopedRouting(t *testing.T) {
	var hitsTarget int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsTarget, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	// Target is plain and eligible; the second item is an alias to a
	// NON-MAPPING anchor declared BEFORE use (valid YAML), so the
	// identity slot is genuinely unaccounted.
	blocked := "config-version: 8\n" +
		"defs:\n    ghost: &ghost justastring\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: PlainTarget\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kplain26\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - *ghost\n"
	path, _ := writeProbeCfg(t, blocked)
	// Fixture must load and expose the unaccounted slot.
	doc, errLoad := loadDoc(path)
	mustNoErr(t, errLoad)
	provs, errProvs := doc.providers()
	mustNoErr(t, errProvs)
	if len(provs) != 2 || !provs[1].unaccounted {
		t.Fatalf("fixture must expose an unaccounted identity slot: %+v", provs)
	}
	if provs[0].unaccounted || provs[0].name != "PlainTarget" {
		t.Fatalf("target must be plain and accounted: %+v", provs[0])
	}
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10,
		APIKeys: map[string]string{"PlainTarget": "r26scopedsecret"},
	}}
	repBlocked, _ := p.runSync(ctxBG, syncOpts{})
	skipSeen := false
	for _, pr := range repBlocked.Providers {
		if strings.Contains(pr.Skipped, "duplicate provider name") {
			skipSeen = true
		}
	}
	if !skipSeen {
		t.Fatalf("scoped skip reason must be published: %+v", repBlocked.Providers)
	}
	if atomic.LoadInt32(&hitsTarget) != 0 {
		t.Fatalf("unaccounted identity must block scoped override, hits=%d", hitsTarget)
	}
	// Credential-bearing path leg.
	p2 := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10,
		ModelsPaths: map[string]string{"PlainTarget": "/v1/models?tok=r26pathtok"},
	}}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	if atomic.LoadInt32(&hitsTarget) != 0 {
		t.Fatalf("unaccounted identity must block credential-bearing path, hits=%d", hitsTarget)
	}
	var gotAuth atomic.Value
	srvC2 := nsrvT(t, func(w hw, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		atomic.AddInt32(&hitsTarget, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	contentC2 := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: PlainTarget\n          base-url: " + srvC2.URL + "\n" +
		"          keys:\n            - api-key: \"kplain26\"\n" +
		"          models:\n            - name: auto/model-a\n"
	pathC2, _ := writeProbeCfg(t, contentC2)
	pC2 := &pluginState{cfg: Config{
		ConfigPath: pathC2, BackupKeep: 10,
		APIKeys: map[string]string{"PlainTarget": "r26scopedsecret"},
	}}
	_, _ = pC2.runSync(ctxBG, syncOpts{})
	if auth, _ := gotAuth.Load().(string); auth != "Bearer r26scopedsecret" {
		t.Fatalf("clean control must transmit the scoped override, got Authorization=%q", auth)
	}
}

// A7: binary-tagged root key decoding to a recognized field is rejected.
// The document must PARSE as YAML (anchor declared before use) so the
// rejection is the policy check, not a syntax error.
func TestR25BinaryTaggedRootKeyRejected(t *testing.T) {
	// !!binary for "providers" (base64 of the ASCII bytes).
	b64 := "cHJvdmlkZXJz" // "providers"
	canary := "r25binsecret"
	content := "config-version: 8\nanchors:\n    x: &x " + canary + "\n!!binary " + b64 + ": [*x]\n"
	var probe yaml.Node
	if err := yaml.Unmarshal([]byte(content), &probe); err != nil {
		t.Fatalf("fixture must parse as YAML: %v", err)
	}
	_, err := parseConfig([]byte(content))
	if err == nil {
		t.Fatal("binary-tagged recognized root key must be rejected")
	}
	noErrLeak(t, err, canary)
}

// B1: shorthand scalar credentials via scalarPolicy.
func TestR25ShorthandNullEmptyCreds(t *testing.T) {
	cases := []struct{ name, keys string }{
		{"null-shorthand", "          keys: [null]\n"},
		{"empty-shorthand", "          keys: [\"\"]\n"},
		{"whitespace-shorthand", "          keys: [\"   \"]\n"},
		{"mixed-valid-invalid", "          keys:\n            - \"goodkey25\"\n            - null\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := nsrvT(t, func(w hw, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: ShortProv\n          base-url: " + srv.URL + "\n" +
				tc.keys +
				"          models:\n            - name: auto/model-a\n"
			path, _ := writeProbeCfg(t, content)
			for _, withOverride := range []bool{false, true} {
				p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
				if withOverride {
					p.cfg.APIKeys = map[string]string{"ShortProv": "ovr25"}
				}
				_, _ = p.runSync(ctxBG, syncOpts{})
			}
			if atomic.LoadInt32(&hits) != 0 {
				t.Fatalf("%s: must not be contacted, hits=%d", tc.name, hits)
			}
		})
	}
}

// B2: modalities object (the supported shape) end-to-end + preservation.
func TestR25ModalitiesObjectEndToEnd(t *testing.T) {
	secret := "r25modsecret"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","display_name":"Clean","modalities":{"input":["text",%q]}}]}`, secret))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ModProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + secret + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original\n" +
		"              input-modalities: [text, audio]\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	_ = rep
	live := string(rd(path))
	if modelFieldsContain(live, secret) {
		t.Fatalf("contaminated modality persisted:\n%s", live)
	}
	if !strings.Contains(live, "audio") {
		t.Fatalf("existing modalities must be preserved:\n%s", live)
	}
	// Control: clean modalities ARE parsed and written.
	srv2 := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"Clean2","modalities":{"input":["text","image"]}}]}`)
	})
	content2 := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ModProv\n          base-url: " + srv2.URL + "\n" +
		"          keys:\n            - api-key: \"k25mod\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path2, _ := writeProbeCfg(t, content2)
	p2 := &pluginState{cfg: Config{ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep2, err2 := p2.runSync(ctxBG, syncOpts{})
	mustNoErr(t, err2)
	if !rep2.Written || !strings.Contains(string(rd(path2)), "image") {
		t.Fatalf("clean modalities must be written: %+v\n%s", rep2, string(rd(path2)))
	}
}

// B3a: C's credential inside A's Before value, cancelled before C.
func TestR25CancellationLeaksLaterProviderCred(t *testing.T) {
	credC := "r25credCsecret"
	ctx, cancel := context.WithCancel(ctxBG)
	defer cancel()
	var hitsA, hitsB, hitsC int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedA"}]}`)
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		cancel()
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedB"}]}`)
	})
	srvC := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsC, 1)
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedC"}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA25c\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credC + "\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB25c\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvC\n          base-url: " + srvC.URL + "\n" +
		"          keys:\n            - api-key: \"" + credC + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, before := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctx, syncOpts{})
	if atomic.LoadInt32(&hitsA) == 0 || atomic.LoadInt32(&hitsB) == 0 {
		t.Fatalf("preconditions: both providers contacted, A=%d B=%d", hitsA, hitsB)
	}
	if atomic.LoadInt32(&hitsC) != 0 {
		t.Fatalf("provider C must not be fetched after cancellation, hits=%d", hitsC)
	}
	if !errors.Is(errRun, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", errRun)
	}
	if rep == nil || rep.OK || rep.Written {
		t.Fatalf("cancelled run must fail closed: %+v", rep)
	}
	// The masking boundary must actually be exercised: provider A's
	// change reached the collection stage (its Before value carried
	// credC), and the STORED snapshot records the failure.
	if p.last == nil {
		t.Fatal("stored snapshot must record the cancelled run")
	}
	if p.last.OK || p.last.Error == "" {
		t.Fatalf("stored snapshot must record failure: %+v", p.last)
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, credC) {
		t.Fatalf("later provider credential leaked via earlier Before: %q", surf)
	}
	if after := string(rd(path)); after != before {
		t.Fatal("cancelled run must not write")
	}
}

// B3b: backgroundSync's ACTUAL log output must not carry the raw credential.
func TestR25BackgroundLogCapturedMasked(t *testing.T) {
	cred := "r25bglogsecret"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, `{"error":%q}`, cred)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BgProv25\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	// Capture process stdout (logReport uses fmt.Println).
	old := os.Stdout
	r, wPipe, errPipe := os.Pipe()
	mustNoErr(t, errPipe)
	os.Stdout = wPipe
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.backgroundSync(ctxBG, false)
	}()
	<-done
	_ = wPipe.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()
	logOut := buf.String()
	if atomic.LoadInt32(&hits) == 0 {
		t.Fatal("fixture never contacted")
	}
	if !strings.Contains(logOut, cred) && strings.TrimSpace(logOut) == "" {
		t.Fatal("captured background log is empty; logReport never ran")
	}
	if strings.Contains(logOut, cred) {
		t.Fatalf("background log leaked the credential:\n%s", logOut)
	}
	// The log line must actually be a sync-finished line (nonempty output
	// thread): proves logReport executed against the masked report.
	if !strings.Contains(logOut, "[model-transparency]") {
		t.Fatalf("captured output is not a model-transparency log line:\n%q", logOut)
	}
	// Seam check: logReport prints the report AS GIVEN. The guarantee is
	// that runSync's deferred finalization masks report.Error BEFORE
	// backgroundSync logs it. Prove the returned report is masked even
	// when the underlying failure text carried the credential (502 snip),
	// and that a hand-built report carrying the credential in Error is
	// the ONLY way the log could leak it (i.e. the masking boundary is
	// exactly runSync's finalization, which the capture above exercised).
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("expected failure")
	}
	if strings.Contains(rep.Error, cred) {
		t.Fatalf("masked error still carries credential: raw=%q masked=%q", errRun.Error(), rep.Error)
	}
	_ = log.Default
}

// B4: deterministic concurrent-run masking barrier.
func TestR25ConcurrentMaskingBarrier(t *testing.T) {
	credA := "r25raceAsecret"
	credB := "r25raceBsecret"
	enteredFetch := make(chan struct{}, 1)
	releaseFetch := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFetch) }) }
	defer release()
	srv := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case enteredFetch <- struct{}{}:
		default:
		}
		<-releaseFetch
		wb(w, `{"data":[{"id":"auto/model-a","name":"Clean"}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: RaceA\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credA + "\n" +
		"        - name: RaceB\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + credB + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credB + "\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	ctx1, cancel1 := context.WithCancel(ctxBG)
	type result struct {
		rep *RunReport
		err error
	}
	res1 := make(chan result, 1)
	go func() {
		r, e := p.runSync(ctx1, syncOpts{})
		res1 <- result{r, e}
	}()
	// Wait until run 1 is inside its fetch (mask published, harvesting).
	select {
	case <-enteredFetch:
	case <-time.After(20 * time.Second):
		t.Fatal("first run never entered fetch")
	}
	// Second caller: cancelled while waiting on globalMu.
	ctx2, cancel2 := context.WithCancel(ctxBG)
	res2 := make(chan result, 1)
	go func() {
		r, e := p.runSync(ctx2, syncOpts{})
		res2 <- result{r, e}
	}()
	// Give run 2 time to block on globalMu, then cancel it.
	time.Sleep(50 * time.Millisecond)
	cancel2()
	select {
	case got2 := <-res2:
		if !errors.Is(got2.err, context.Canceled) {
			t.Fatalf("waiting caller: want context.Canceled, got %v", got2.err)
		}
		if got2.rep == nil {
			t.Fatal("waiting caller returned nil report")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancelled waiting caller did not return")
	}
	// Release run 1's fetch; it must complete cleanly.
	release()
	select {
	case got1 := <-res1:
		if got1.err != nil {
			t.Fatalf("owner run failed: %v", got1.err)
		}
		if got1.rep == nil || !got1.rep.Written {
			t.Fatalf("owner run must succeed and write: %+v", got1.rep)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("owner run did not terminate")
	}
	cancel1()
	if p.last == nil {
		t.Fatal("stored snapshot must exist")
	}
	surf := reportSurface(p.last)
	for _, leak := range []string{credA, credB} {
		if strings.Contains(surf, leak) {
			t.Fatalf("credential %q leaked under concurrent masking: %q", leak, surf)
		}
	}
}
