package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// Round-26 regressions.

// A2: a !!binary-tagged "api-keys" key on the LIVE document must not let
// cfgDoc.providers treat the modern source as absent and fall back to
// the legacy list with a scoped override.
func TestR26BinaryTaggedLiveSourceNoLegacy(t *testing.T) {
	var hitsLegacy int32
	srvLegacy := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsLegacy, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	// !!binary base64("api-keys")
	content := "config-version: 8\n" +
		"defs:\n    ak: &ak\n        openai-compatibility:\n" +
		"            - name: ScopedProv\n              base-url: http://127.0.0.1:1\n" +
		"              keys:\n                - api-key: \"knested26\"\n" +
		"              models:\n                - name: auto/model-a\n" +
		"!!binary YXBpLWtleXM=: *ak\n" +
		"openai-compatibility:\n" +
		"    - name: ScopedProv\n      base-url: " + srvLegacy.URL + "\n" +
		"      keys:\n        - api-key: \"klegacy26\"\n" +
		"      models:\n        - name: auto/model-a\n"
	path, before := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys: map[string]string{"ScopedProv": "r26scopedsecret"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomic.LoadInt32(&hitsLegacy) != 0 {
		t.Fatalf("legacy provider contacted via binary-tagged live source, hits=%d", hitsLegacy)
	}
	if after := string(rd(path)); after != before {
		t.Fatal("binary-tagged live source must not write")
	}
}

// A3: selection-independent harvest — a KEYLESS filtered provider's
// group-proxy userinfo and a models_paths config value must be masked
// when reflected by an earlier provider. Separate canaries; a clean
// write exercises history.
func TestR26PreHarvestKeylessProxyAndModelsPaths(t *testing.T) {
	proxyUser := "r26proxyusersecret"
	proxyPass := "r26proxypasssecret"
	pathTok := "r26modelspathsecret"
	hdrTok := "r26hdrsecretzz"
	var hitsA int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		// Display name carries all four canaries (contaminated proposal);
		// context_length is a CLEAN change so the run still writes and
		// persists history, exercising the history assertion.
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"X %s Y %s Z %s W %s","context_length":8192}]}`, proxyUser, proxyPass, pathTok, hdrTok))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA26\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original26\n" +
		"              max-context-length: 777\n" +
		// Filtered, KEYLESS provider: group proxy only, no keys at all.
		"        - name: ProvKeyless\n          base-url: http://127.0.0.1:1\n" +
		"          proxy-url: \"http://" + proxyUser + ":" + proxyPass + "@127.0.0.1:3128\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		// Filtered provider with header credential.
		"        - name: ProvHdr\n          base-url: http://127.0.0.1:1\n" +
		"          headers:\n            Authorization: \"Bearer " + hdrTok + "\"\n" +
		"          keys:\n            - api-key: \"keyH26\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:       []string{"ProvA"},
		OverwriteFields: []string{"display-name"},
		ModelsPaths:     map[string]string{"ProvKeyless": "/v1/models?tok=" + pathTok},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a clean write (history must be exercised)")
	}
	if atomic.LoadInt32(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	canaries := []string{proxyUser, proxyPass, pathTok, hdrTok}
	surf := reportSurface(rep) + reportSurface(p.last)
	for _, leak := range canaries {
		if strings.Contains(surf, leak) {
			t.Fatalf("canary %q leaked into reports: %q", leak, surf)
		}
	}
	live := string(rd(path))
	for _, leak := range canaries {
		if modelFieldsContain(live, leak) {
			t.Fatalf("canary %q persisted into live model fields:\n%s", leak, live)
		}
	}
	hist, errHist := os.ReadFile(path + histS)
	if errHist != nil {
		t.Fatalf("history must exist after a clean write: %v", errHist)
	}
	for _, leak := range canaries {
		if strings.Contains(string(hist), leak) {
			t.Fatalf("canary %q leaked into history:\n%s", leak, string(hist))
		}
	}
}

// A4: numeric context-length contaminated by a LATE-discovered numeric
// credential (provider B's redirect mints it as a bearing segment whose
// decimal form equals the proposed context length) must be rejected in
// phase 2, preserving the existing value; a clean numeric still lands.
func TestR26LateNumericCredentialRejected(t *testing.T) {
	// The numeric credential exists ONLY as provider B's redirect-minted
	// terminal path segment (B's own API key is unrelated). It is
	// discovered during B's fetch — after A's proposal was computed —
	// so only the phase-2 int64 guard can reject it.
	numCred := "424242"
	var hitsA, hitsB int32
	var sawRedirect atomic.Bool
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"CleanA","context_length":424242}]}`)
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		if !strings.HasSuffix(r.URL.Path, "/"+numCred) {
			http.Redirect(w, r, "/v1/"+numCred, http.StatusFound)
			return
		}
		sawRedirect.Store(true)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA26n\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: OriginalA26\n" +
		"              max-context-length: 777\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB26unrelated\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !sawRedirect.Load() {
		t.Fatal("provider B's redirect was never received; late-mint interleaving not proven")
	}
	if !rep.Written {
		t.Fatal("expected a write (Provider B clean; A's display-name clean)")
	}
	if atomic.LoadInt32(&hitsA) == 0 || atomic.LoadInt32(&hitsB) == 0 {
		t.Fatalf("both providers must fetch: A=%d B=%d", hitsA, hitsB)
	}
	live := string(rd(path))
	if strings.Contains(live, "424242") && modelFieldsContain(live, numCred) {
		t.Fatalf("late numeric credential persisted as context length:\n%s", live)
	}
	if !strings.Contains(live, "max-context-length: 777") {
		t.Fatalf("existing context length must be preserved:\n%s", live)
	}
	// Control: clean numeric update lands.
	srvC := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"CleanC","context_length":8192}]}`)
	})
	contentC := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvC\n          base-url: " + srvC.URL + "\n" +
		"          keys:\n            - api-key: \"keyC26n\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              max-context-length: 777\n"
	pathC, _ := writeProbeCfg(t, contentC)
	pC := &pluginState{cfg: Config{ConfigPath: pathC, BackupKeep: 10, Fields: allF, Mode: "always"}}
	repC, errC := pC.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errC)
	if !repC.Written || !strings.Contains(string(rd(pathC)), "8192") {
		t.Fatalf("clean numeric update must land: %+v\n%s", repC, string(rd(pathC)))
	}
}

// A5: management views mask identities that equal known credentials;
// report masking covers Endpoint/ConfigPath/Backup distinct canaries.
func TestR26ViewAndReportMasking(t *testing.T) {
	// The credential VALUE "r26viewsecret" is configured as an API key;
	// provider identities equal to that value must never be published.
	cred := "r26viewsecret"
	cfg := Config{
		APIKeys:     map[string]string{"PlainName": cred, "OtherName": "k2"},
		Providers:   []string{cred, "PlainName"},
		ModelsPaths: map[string]string{cred: "/v1/x", "PlainName": "/v1/y"},
		APIKey:      "global26",
	}
	if view := marshalView(cfg); strings.Contains(view, cred) {
		t.Fatalf("marshalView leaked credential identity:\n%s", view)
	}
	red := redactCfg(cfg)
	for _, name := range red.Providers {
		if strings.Contains(name, cred) {
			t.Fatalf("redactCfg leaked credential identity: %q", name)
		}
	}
	for name := range red.APIKeys {
		if strings.Contains(name, cred) {
			t.Fatalf("redactCfg api_keys leaked credential identity: %q", name)
		}
	}
	for name := range red.ModelsPaths {
		if strings.Contains(name, cred) {
			t.Fatalf("redactCfg models_paths leaked credential identity: %q", name)
		}
	}
	// Report surfaces: Endpoint / ConfigPath / Backup with distinct canaries.
	epTok := "r26eptoksecret"
	cpTok := "r26cptoksecret"
	bkTok := "r26bktoksecret"
	rep := &RunReport{
		OK:         false,
		ConfigPath: "/tmp/" + cpTok + "/config.yaml",
		Backup:     "/tmp/" + bkTok + ".bak",
		Providers: []ProviderReport{{
			Name:     "ProvX",
			Endpoint: "/v1/models?tok=" + epTok,
		}},
	}
	maskReport(rep, []string{epTok, cpTok, bkTok})
	surf := reportSurface(rep) + rep.ConfigPath + rep.Backup
	for _, leak := range []string{epTok, cpTok, bkTok} {
		if strings.Contains(surf, leak) {
			t.Fatalf("report field leaked canary %q: %q", leak, surf)
		}
	}
}

// B1: a matched bare model must produce exactly ONE display-name
// proposal (no duplicate from the fallback path): counts in report AND
// persisted history.
func TestR26BareMatchSingleDisplayProposal(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"UpstreamName26"}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BareProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbare26\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomic.LoadInt32(&hits) == 0 {
		t.Fatal("provider never fetched")
	}
	if len(rep.Providers) != 1 || len(rep.Providers[0].Changes) != 1 {
		t.Fatalf("expected one provider change: %+v", rep.Providers)
	}
	fields := rep.Providers[0].Changes[0].Fields
	displayCount := 0
	for _, f := range fields {
		if f.Field == "display-name" {
			displayCount++
		}
	}
	if displayCount != 1 {
		t.Fatalf("expected exactly one display-name proposal, got %d in %+v", displayCount, fields)
	}
	hist, errHist := os.ReadFile(path + histS)
	if errHist != nil {
		t.Fatalf("history missing: %v", errHist)
	}
	if n := strings.Count(string(hist), `"display_name": "UpstreamName26"`); n > 1 {
		t.Fatalf("history duplicated the display-name entry (%d times):\n%s", n, string(hist))
	}
}
