package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/http/httpproxy"
	"gopkg.in/yaml.v3"
)

// Round-19 regressions.

func TestR19MergePrecedenceUnresolvedTerminal(t *testing.T) {
	// Sequence merge: higher-priority candidate is excessively deep
	// (unresolved) hiding disabled:true; lower-priority says false.
	// Precedence must make this unresolved → skip, zero requests.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	deep := "disabled: true"
	for i := 0; i < 40; i++ {
		deep = "<<: { " + deep + " }"
	}
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Prec\n" +
		"          base-url: " + srv.URL + "\n" +
		"          <<: [{ " + deep + " }, { disabled: false }]\n" +
		"          keys:\n            - api-key: \"key-19\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := t.TempDir() + "/config.yaml"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	_ = errRun // ambiguous identity fails closed: the run may error
	if hits != 0 {
		t.Fatalf("unresolved higher-priority merge must skip provider, hits=%d", hits)
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("precedence case must leave config unchanged")
	}
	// Direct lookup proof: the anchor-free sequence reports unresolved
	// (the lower-priority disabled:false must NOT decide).
	var doc yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte(content), &doc))
	root := docRoot(&doc)
	prov := mapLk(mapLk(root, "api-keys"), "openai-compatibility")
	if prov == nil || prov.Kind != yaml.SequenceNode || len(prov.Content) == 0 {
		t.Fatal("fixture broken: provider node not found")
	}
	if node, un := mapLkState(prov.Content[0], "disabled"); !un || node != nil {
		t.Fatalf("direct precedence lookup = (%v, unresolved=%v), want (nil,true)", node, un)
	}
}

func TestR19PerPageRevalidationModels(t *testing.T) {
	secret := "latePageTok19"
	var page int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		page++
		switch page {
		case 1:
			wb(w, `{"data":[{"id":"auto/model-a","name":"`+secret+` model"}],`+
				`"has_more":true,"last_id":"cur19"}`)
		case 2:
			http.Redirect(w, r, "/v1/"+secret+"/models", 302)
		default:
			wb(w, `{"data":[{"id":"auto/model-b","name":"Clean"}]}`)
		}
	})
	models, errF := fetchPages(ctxBG, &http.Client{}, srv.URL+"/v1/models", "key-19", nil, newSens())
	mustNoErr(t, errF)
	for _, m := range models {
		if strings.Contains(m.DisplayName, secret) || strings.Contains(m.ID, secret) {
			t.Fatalf("late-page credential survived revalidation: %+v", m)
		}
	}
	if len(models) == 0 {
		t.Fatal("expected at least the clean page-2 model")
	}
}

func TestR19ParseErrorSanitized(t *testing.T) {
	cases := []string{
		"api_key: 12345canary-value\nmodes: [unclosed\n",
		"api_keys: \"canaryscalarvalue\"\n",
		"api_keys:\n    prov: [1,2,\n",
		"models_paths: 98765canary\n",
		"api_key: [canaryseq]\n",
	}
	for _, tc := range cases {
		_, err := parseConfig([]byte(tc))
		if err == nil {
			t.Fatalf("malformed config must error: %q", tc)
		}
		noErrLeak(t, err, "12345canary", "canaryscalar", "98765canary", "canaryseq")
	}
}

func TestR19LegacyNamespaceSurvivesPrune(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(cfgPath, []byte("config-version: 8\n"), 0o644))
	ts := "20260101-120000.000000"
	legacy := filepath.Join(dir, "config.yaml"+bakPrefLegacy+ts)
	foreign := filepath.Join(dir, "config.yaml.bak-foreign-"+ts)
	manual := filepath.Join(dir, "manual-recovery.yaml")
	collide := filepath.Join(dir, "config.yaml"+bakPref+ts+"-1")
	contracted := filepath.Join(dir, "config.yaml"+bakPref+ts)
	for _, f := range []string{legacy, foreign, manual, collide, contracted} {
		mustNoErr(t, os.WriteFile(f, []byte("x"), 0o644))
	}
	// Retention 0: contracted namespace prunes all; others survive.
	pruneBackups(cfgPath, 0)
	for _, keep := range []string{legacy, foreign, manual} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("foreign/legacy file must survive pruning: %s: %v", filepath.Base(keep), err)
		}
	}
	// Contracted + collision-suffixed files are in-namespace: with keep=0
	// they may be pruned (donor suite covers keep>0 retention).
	if _, err := os.Stat(contracted); err == nil {
		t.Fatal("contracted backup must be pruned at retention 0")
	}
	if _, err := os.Stat(collide); err == nil {
		t.Fatal("contracted collision-suffixed backup must be pruned at retention 0")
	}
}

func TestR19PortableFailedWriteStatus(t *testing.T) {
	// Controlled server returning metadata that REQUIRES a write; a
	// seam-injected live-write failure must be counted exactly once and
	// published as OK=false/Written=false in returned AND stored reports.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "FreshName19")))
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\n"+
		"api-keys:\n    openai-compatibility:\n"+
		"        - name: FailedWrite\n"+
		"          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"key-19fw\"\n"+
		"          models:\n            - name: auto/model-a\n"), 0o644))
	orig := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	// Seed a distinguishable prior successful report in p.last.
	prior := &RunReport{OK: true, Written: true}
	p.last = prior
	marker := "injected-fw-marker-19"
	writeCalls := 0
	real := writeIPReal
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		writeCalls++
		_, _ = real(dst, data[:3], mode)
		return fmt.Errorf("%s", marker)
	})()
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("runSync must surface the injected write failure")
	}
	if hits == 0 {
		t.Fatal("upstream was never contacted; write path not exercised")
	}
	if writeCalls != 1 {
		t.Fatalf("live-write stub must be invoked exactly once, calls=%d", writeCalls)
	}
	if rep == nil || rep.OK || rep.Written {
		t.Fatalf("returned report must show OK=false Written=false, got %+v", rep)
	}
	// Sanitized-category contract (round 28 A6 supersedes the raw-marker
	// expectation): the failure surfaces in report + status by category,
	// the raw injected text never passes through verbatim, and the live
	// bytes keep the partial-write residue (unproven ownership).
	if !strings.Contains(rep.Error, "write ownership unproven") {
		t.Fatalf("returned report must carry the sanitized write category, got %q", rep.Error)
	}
	if strings.Contains(rep.Error, marker) {
		t.Fatalf("raw injected error text must not pass through verbatim, got %q", rep.Error)
	}
	// Stored status: p.last replaced with the failed report.
	stored := p.last
	if stored == nil || stored == prior {
		t.Fatal("stored report was not replaced")
	}
	if stored.OK || stored.Written {
		t.Fatalf("stored report must show OK=false Written=false, got %+v", stored)
	}
	if !strings.Contains(stored.Error, "write ownership unproven") {
		t.Fatalf("stored report must carry the sanitized write category, got %q", stored.Error)
	}
	if strings.Contains(stored.Error, marker) {
		t.Fatalf("stored report must not carry the raw injected text, got %q", stored.Error)
	}
	// Live bytes: partial 3-byte residue preserved (unproven ownership),
	// a recovery backup exists.
	if got := rd(path); len(got) != 3 {
		t.Fatalf("live file must hold the 3-byte residue, len=%d", len(got))
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "config.yaml"+bakPref+"*"))
	if len(backups) == 0 {
		t.Fatal("recovery backup must exist after failed write")
	}
	_ = orig
}

func TestR19JSONIntBoundaries(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"128000", 128000},
		{"128000.0", 128000},
		{"1.28e5", 128000},
		{"128000.5", 0},
		{"9007199254740993", 9007199254740993}, // 2^53+1: exact via Number
		{"9223372036854775807", 9223372036854775807},
		{"9223372036854775808", 0}, // overflow
		{"1e30", 0},                // integral float spelling beyond int64
		{"-42", -42},
		{"\"128000\"", 0},
		{"null", 0},
	}
	for _, tc := range cases {
		if got := jsonInt(json.RawMessage(tc.raw)); got != tc.want {
			t.Fatalf("jsonInt(%s) = %d, want %d", tc.raw, got, tc.want)
		}
	}
	// YAML integers through possiblyMax guard: fractional existing value
	// is not a valid int (yaml.v3 Decode rejects), so overwrite proceeds
	// only when upstream int is valid — covered by donor suite; here we
	// pin yamlIntValue behavior directly.
	var n yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("12.5\n"), &n))
	if _, ok := yamlIntValue(docRoot(&n)); ok {
		t.Fatal("fractional YAML scalar must not decode as int")
	}
}

func TestR19LookupAmbiguityTerminal(t *testing.T) {
	models := []upModel{
		{ID: "ns1/shared-model-x19"},
		{ID: "ns2/shared-model-x19"},
		{ID: "other/shared-model-x19-preview"},
	}
	idx := buildIdx(models)
	// Bare tier state: the shared bare name is ambiguous in exact tier.
	if !idx.ambExact["shared-model-x19"] {
		t.Fatal("fixture broken: bare name must be ambiguous in exact tier")
	}
	// Ambiguous bare base: must NOT resolve to the preview variant.
	if _, ok := idx.lookup("shared-model-x19", ""); ok {
		t.Fatal("ambiguous bare name must not resolve via decorated fallback")
	}
	// Exact qualified identifier still resolves.
	if m, ok := idx.lookup("ns1/shared-model-x19", ""); !ok || m.ID != "ns1/shared-model-x19" {
		t.Fatalf("exact qualified lookup broken: %v %v", m, ok)
	}
	// Legitimate suffix fallback with a single candidate still works.
	idx2 := buildIdx([]upModel{{ID: "solo/widget19-preview"}})
	if m, ok := idx2.lookup("widget19", ""); !ok || m.ID != "solo/widget19-preview" {
		t.Fatalf("suffix fallback broken: %v %v", m, ok)
	}
}

func TestR19ProxyNonLoopback(t *testing.T) {
	// Environment-proxy resolution through resolveProxySnap with an
	// injected snapshot: non-loopback selects the proxy, loopback and
	// NO_PROXY bypass, direct/none bypass against the same config.
	envCfg := &httpproxy.Config{
		HTTPSProxy: "http://envuser:envpass19@proxy.local:3128",
		NoProxy:    "internal.example.com",
	}
	target := "https://api.example.com/v1/models"
	picked, err := resolveProxySnap("", target, envCfg)
	mustNoErr(t, err)
	if picked == nil || picked.Host != "proxy.local:3128" {
		t.Fatalf("env proxy not selected for non-loopback: %v", picked)
	}
	// Harvesting through the production callback form: selected proxy
	// credentials enter the sensitive set.
	forms, over := proxyFormsFlag(picked.String())
	if over {
		t.Fatal("single env proxy must not overflow")
	}
	if !hasStr(forms, "envpass19") || !hasStr(forms, "envuser") {
		t.Fatalf("env proxy credentials not harvested: %v", forms)
	}
	// Loopback bypass (stdlib semantics).
	loopPicked, errL := resolveProxySnap("", "http://127.0.0.1:19001/v1/models", envCfg)
	mustNoErr(t, errL)
	if loopPicked != nil {
		t.Fatalf("loopback must bypass env proxy, got %v", loopPicked)
	}
	// NO_PROXY bypass.
	noPicked, errN := resolveProxySnap("", "https://internal.example.com/v1/models", envCfg)
	mustNoErr(t, errN)
	if noPicked != nil {
		t.Fatalf("NO_PROXY host must bypass, got %v", noPicked)
	}
	// direct/none bypass against the same configured snapshot.
	for _, bypass := range []string{"direct", "none"} {
		got, errB := resolveProxySnap(bypass, target, envCfg)
		mustNoErr(t, errB)
		if got != nil {
			t.Fatalf("%s must bypass env proxy, got %v", bypass, got)
		}
	}
}
