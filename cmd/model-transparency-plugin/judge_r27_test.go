package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	pluginapi "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

// Round-27 regressions.

// A1: identity shapes — missing name, malformed name, binary-encoded
// duplicate — each leaves the slot unaccounted and blocks scoped
// routing for an otherwise-eligible plain target.
func TestR27IdentityShapesUnaccounted(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	target := "        - name: PlainTarget\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kplain27\"\n" +
		"          models:\n            - name: auto/model-a\n"
	shapes := []struct{ name, item string }{
		{"missing-name", "        - base-url: http://127.0.0.1:1\n          keys:\n            - api-key: \"kghostmissing\"\n          models:\n            - name: auto/model-a\n"},
		{"sequence-name", "        - name: [PlainTarget]\n          base-url: http://127.0.0.1:1\n          keys:\n            - api-key: \"kghostseq\"\n          models:\n            - name: auto/model-a\n"},
		{"binary-name", "        - name: !!binary UGxhaW5UYXJnZXQ=\n          base-url: http://127.0.0.1:1\n          keys:\n            - api-key: \"kghostbin\"\n          models:\n            - name: auto/model-a\n"},
		{"empty-name", "        - name: \"\"\n          base-url: http://127.0.0.1:1\n          keys:\n            - api-key: \"kghostempty\"\n          models:\n            - name: auto/model-a\n"},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" + target + tc.item
			path, _ := writeProbeCfg(t, content)
			doc, errLoad := loadDoc(path)
			mustNoErr(t, errLoad)
			provs, errProvs := doc.providers()
			mustNoErr(t, errProvs)
			if len(provs) != 2 || !provs[1].unaccounted {
				t.Fatalf("shape %s: second slot must be unaccounted: %+v", tc.name, provs)
			}
			p := &pluginState{cfg: Config{
				ConfigPath: path, BackupKeep: 10,
				APIKeys: map[string]string{"PlainTarget": "r27scopedsecret"},
			}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			p2 := &pluginState{cfg: Config{
				ConfigPath: path, BackupKeep: 10,
				ModelsPaths: map[string]string{"PlainTarget": "/v1/models?tok=r27pathtok"},
			}}
			_, _ = p2.runSync(ctxBG, syncOpts{})
			if atomicLoad(&hits) != 0 {
				t.Fatalf("shape %s: scoped routing must be refused, hits=%d", tc.name, hits)
			}
		})
	}
}

func atomicAdd(p *int32) { atomic.AddInt32(p, 1) }
func atomicLoad(p *int32) int32 {
	return atomic.LoadInt32(p)
}

// A4: independent harvest — alias-valued collections and BOTH
// collections present. Each subtest carries exactly one canary source.
func TestR27HarvestAliasAndBothCollections(t *testing.T) {
	cases := []struct {
		name       string
		secondProv string
		canary     string
	}{
		{
			"alias-keys-collection",
			"        - name: ProvAlias\n          base-url: http://127.0.0.1:1\n" +
				"          keys: *sharedkeys\n" +
				"          models:\n            - name: auto/model-a\n",
			"r27aliaskeysecret",
		},
		{
			"both-collections-keys-win-routing",
			"        - name: ProvBoth\n          base-url: http://127.0.0.1:1\n" +
				"          keys:\n            - api-key: \"keyboth27\"\n" +
				"          api-key-entries:\n            - api-key: \"r27entrieskeysecret\"\n" +
				"          models:\n            - name: auto/model-a\n",
			"r27entrieskeysecret",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hitsA int32
			srvA := nsrvT(t, func(w hw, r *http.Request) {
				atomicAdd(&hitsA)
				wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, tc.canary))
			})
			content := "config-version: 8\n" +
				"defs:\n    sharedkeys: &sharedkeys\n        - api-key: \"r27aliaskeysecret\"\n" +
				"api-keys:\n    openai-compatibility:\n" +
				"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
				"          keys:\n            - api-key: \"keyA27\"\n" +
				"          models:\n            - name: auto/model-a\n" +
				"              display-name: Original27\n" +
				"              max-context-length: 777\n" +
				tc.secondProv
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
			if strings.Contains(surf, tc.canary) {
				t.Fatalf("canary leaked into reports: %q", surf)
			}
			live := string(rd(path))
			if modelFieldsContain(live, tc.canary) {
				t.Fatalf("canary persisted into live model fields:\n%s", live)
			}
			hist := readHistJSON(t, path)
			if strings.Contains(hist, tc.canary) {
				t.Fatalf("canary leaked into history:\n%s", hist)
			}
		})
	}
}

func readHistJSON(t *testing.T, cfgPath string) string {
	t.Helper()
	raw, err := os.ReadFile(cfgPath + histS)
	if err != nil {
		t.Fatalf("history must exist: %v", err)
	}
	return string(raw)
}

func decodeHist(t *testing.T, cfgPath string) []histRun {
	t.Helper()
	raw, err := os.ReadFile(cfgPath + histS)
	if err != nil {
		t.Fatalf("history must exist: %v", err)
	}
	var runs []histRun
	if err := json.Unmarshal(raw, &runs); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	return runs
}

// A5: serialized /config and /status never carry path-component,
// identity, or directory canaries; raw_config_yaml included.
func TestR27SerializedViewsMasked(t *testing.T) {
	dirCanary := "r27dircanarysecret"
	pathTok := "r27pathtoksecret"
	identCred := "r27identcredsecret"
	dir := filepath.Join(t.TempDir(), dirCanary)
	mustNoErr(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\n"), 0o644))
	cfg := Config{
		ConfigPath:         path,
		APIKeys:            map[string]string{"PlainName": identCred},
		Providers:          []string{identCred},
		ModelsPaths:        map[string]string{"PlainName": "/v1/models?tok=" + pathTok},
		UpstreamModelsPath: "/v1/models?tok=" + pathTok,
	}
	p := &pluginState{cfg: cfg, configYAML: []byte("api_keys:\n    PlainName: " + identCred + "\n")}
	// Publish via the sanctioned store path (masking applied), exactly as
	// runSync does — never by injecting an unmasked snapshot directly.
	seed := newSens()
	seed.add(identCred, pathTok, dirCanary)
	p.sensNow = seed
	p.storeRep(&RunReport{ConfigPath: path, Backup: path + ".bak-" + pathTok})
	for _, canary := range []string{dirCanary, pathTok, identCred} {
		statusOut, _ := json.Marshal(p.statusP())
		if strings.Contains(string(statusOut), canary) {
			t.Fatalf("status leaked %q:\n%s", canary, string(statusOut))
		}
		cfgOut, _ := json.Marshal(p.cfgPay())
		if strings.Contains(string(cfgOut), canary) {
			t.Fatalf("config leaked %q:\n%s", canary, string(cfgOut))
		}
		// Production raw-config rendering (union of configured forms +
		// run-harvested set), as served by /config's raw_config_yaml.
		view := p.redactYAML()
		if strings.Contains(view, canary) {
			t.Fatalf("raw_config_yaml leaked %q:\n%s", canary, view)
		}
	}
	if p.cfg.ConfigPath != path {
		t.Fatalf("view masking mutated operational config path: %q", p.cfg.ConfigPath)
	}
}

// A6: failure paths — missing config with credential-bearing path,
// overflow withholding, failed-history logging category.
func TestR27EarlyFailurePathsMasked(t *testing.T) {
	cred := "r27earlycredsecret"
	missingDir := filepath.Join(t.TempDir(), cred)
	mustNoErr(t, os.MkdirAll(missingDir, 0o755))
	missingPath := filepath.Join(missingDir, "config.yaml")
	p := &pluginState{cfg: Config{
		ConfigPath: missingPath, BackupKeep: 10,
		APIKeys: map[string]string{"P": cred},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("expected load failure")
	}
	if rep != nil && strings.Contains(reportSurface(rep), cred) {
		t.Fatalf("returned report leaked credential on load failure: %q", reportSurface(rep))
	}
	if p.last != nil && strings.Contains(reportSurface(p.last), cred) {
		t.Fatalf("stored status leaked credential on load failure: %q", reportSurface(p.last))
	}
	if strings.Contains(errRun.Error(), cred) {
		t.Fatalf("returned error leaked credential: %q", errRun.Error())
	}
	if s := sanitizeFSError(fmt.Errorf("open %s: no such file", missingPath)); strings.Contains(s, cred) {
		t.Fatalf("sanitizeFSError leaked: %q", s)
	}
	big := &RunReport{ConfigPath: "/tmp/" + cred + "/config.yaml", Backup: "/tmp/x.bak", Error: "e"}
	set := newSens()
	for i := 0; i < 200; i++ {
		set.add(fmt.Sprintf("%s%03d", strings.Repeat("k", 3000), i))
	}
	if !set.overflowed() {
		t.Fatal("overflow fixture must overflow")
	}
	p2 := &pluginState{sensNow: set}
	p2.storeRep(big)
	if p2.last == nil || p2.last.ConfigPath != "" || p2.last.Backup != "" {
		t.Fatalf("overflow store must withhold path fields: %+v", p2.last)
	}
	rep2 := &RunReport{ConfigPath: "/tmp/" + cred + "/config.yaml", Backup: "/tmp/x.bak"}
	p2.maskRun(rep2)
	if rep2.ConfigPath != "" || rep2.Backup != "" {
		t.Fatalf("overflow maskRun must withhold path fields: %+v", rep2)
	}
}

// A7: same-origin redirect matrix.
func TestR27SameOriginRedirects(t *testing.T) {
	cases := []struct {
		name   string
		first  string
		second string
		same   bool
	}{
		{"identical", "http://127.0.0.1:8080/v1/models", "http://127.0.0.1:8080/v1/x", true},
		{"http-to-https-upgrade", "http://h.example/v1/models", "https://h.example/v1/x", false},
		{"https-to-http-downgrade", "https://h.example/v1/models", "http://h.example/v1/x", false},
		{"explicit-default-port", "http://h.example/v1/models", "http://h.example:80/v1/x", true},
		{"explicit-https-default", "https://h.example/v1/models", "https://h.example:443/v1/x", true},
		{"different-port", "http://h.example:8080/v1/models", "http://h.example:9090/v1/x", false},
		{"different-host", "http://a.example/v1/models", "http://b.example/v1/models", false},
		{"case-insensitive-host", "http://EXAMPLE.test/v1/models", "http://example.test/v1/x", true},
		{"https-implicit-vs-explicit-8443", "https://h.example/v1/models", "https://h.example:8443/v1/x", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, errA := url.Parse(tc.first)
			b, errB := url.Parse(tc.second)
			mustNoErr(t, errA)
			mustNoErr(t, errB)
			if got := sameOrigin(b, a); got != tc.same {
				t.Fatalf("sameOrigin(%s, %s) = %v, want %v", tc.second, tc.first, got, tc.same)
			}
		})
	}
	var hitsCross int32
	srvCross := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsCross)
		wb(w, dataBody(modelJ("auto/model-a", "Cross")))
	})
	srvUp := nsrvT(t, func(w hw, r *http.Request) {
		target := strings.Replace(srvCross.URL, "http://", "https://", 1)
		http.Redirect(w, r, target+"/v1/models", http.StatusFound)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: UpProv\n          base-url: " + srvUp.URL + "\n" +
		"          keys:\n            - api-key: \"k27up\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsCross) != 0 {
		t.Fatalf("cross-origin (scheme-upgrade) redirect must not be followed, hits=%d", hitsCross)
	}
	_ = errRun
}

// B1: semantic guard — type changes and literal dotted keys rejected.
func TestR27ValidDTypeStrictAndDottedKeys(t *testing.T) {
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          disabled: true\n          models:\n            - name: auto/model-a\n              alias: model-a\n")
	newRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          disabled: \"true\"\n          models:\n            - name: auto/model-a\n              alias: model-a\n")
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("bool->string type change must be rejected as unexpected")
	}
	// Type-strict scalar comparison (direct): unlike types are never
	// equal, however similar their text. (validD legs below use
	// non-target fields, since authorized fields may change type via
	// applyFlds by design.)
	if sameScalar(true, "true") || sameScalar(5, "5") || sameScalar(int64(5), "5") {
		t.Fatal("sameScalar must be type-strict")
	}
	if !sameScalar(5, int64(5)) || !sameScalar(int64(5), 5) || !sameScalar("x", "x") || !sameScalar(true, true) || !sameScalar(nil, nil) {
		t.Fatal("sameScalar must accept genuinely equal values")
	}
	oldRaw2 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          weight: 5\n          models:\n            - name: auto/model-a\n")
	newRaw2 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          weight: \"5\"\n          models:\n            - name: auto/model-a\n")
	if err := validD(oldRaw2, newRaw2, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("int->string type change on a non-target field must be rejected as unexpected")
	}
	oldRaw3 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n")
	newRaw3 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          \"models.0.display-name\": injected\n          models:\n            - name: auto/model-a\n")
	if err := validD(oldRaw3, newRaw3, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("literal dotted key masquerading as model path must be rejected")
	}
	oldRaw4 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n")
	newRaw4 := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          models:\n            - name: auto/model-a\n              alias: model-a\n              display-name: Pretty\n")
	if err := validD(oldRaw4, newRaw4, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("authorized display-name change must validate: %v", err)
	}
}

// B2: credential-equal unmatched name — diagnostic retains its category
// and classification is 400 (typed), for preview and sync alike.
func TestR27NoMatchCredentialNameClassification(t *testing.T) {
	credName := "r27nomatchcred"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: " + credName + "\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + credName + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF,
		Providers: []string{"NoSuchProvider"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("expected no-match failure")
	}
	if !strings.HasPrefix(rep.Error, "no provider matched") {
		t.Fatalf("diagnostic must retain its category, got %q", rep.Error)
	}
	if strings.Contains(rep.Error, credName) {
		t.Fatalf("diagnostic leaked the credential name: %q", rep.Error)
	}
	for _, dry := range []bool{true, false} {
		req := pluginapi.ManagementRequest{Method: "POST", Path: routeP + "/sync"}
		if dry {
			req.Method = "GET"
			req.Path = routeP + "/preview"
		}
		resp, errResp := p.handleSync(ctxBG, req, dry)
		mustNoErr(t, errResp)
		if resp.StatusCode != 400 {
			t.Fatalf("dry=%v: want 400, got %d body=%s", dry, resp.StatusCode, string(resp.Body))
		}
		if strings.Contains(string(resp.Body), credName) {
			t.Fatalf("dry=%v: response leaked credential name: %s", dry, string(resp.Body))
		}
	}
}

// B3: bare-match history counts decoded (exact field lists).
func TestR27BareHistoryCountsDecoded(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"UpstreamName27"}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BareProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbare27\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	if len(rep.Providers) != 1 || len(rep.Providers[0].Changes) != 1 {
		t.Fatalf("expected one provider change: %+v", rep.Providers)
	}
	runs := decodeHist(t, path)
	if len(runs) != 1 || len(runs[0].Providers) != 1 || len(runs[0].Providers[0].Changes) != 1 {
		t.Fatalf("history shape unexpected: %+v", runs)
	}
	histFields := runs[0].Providers[0].Changes[0].Fields
	displayCount, aliasCount := 0, 0
	for _, f := range histFields {
		switch f.Field {
		case "display-name":
			displayCount++
			if f.After != "UpstreamName27" {
				t.Fatalf("history display-name after=%v", f.After)
			}
		case "alias":
			aliasCount++
		}
	}
	if displayCount != 1 {
		t.Fatalf("history must contain exactly one display-name change, got %d (%+v)", displayCount, histFields)
	}
	if aliasCount != 1 {
		t.Fatalf("history must contain exactly one alias change for this bare fixture, got %d", aliasCount)
	}
	repFields := rep.Providers[0].Changes[0].Fields
	if len(repFields) != len(histFields) {
		t.Fatalf("report/history field counts diverge: report=%d history=%d", len(repFields), len(histFields))
	}
	_ = yaml.Node{}
}
