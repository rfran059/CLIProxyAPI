package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-50 regressions.

// A1: malformed raw query in configured URL → preflight incomplete,
// zero requests; malformed redirect query → terminal, no further
// dispatch, no write.
func TestR50MalformedQueryPreflightAndRedirect(t *testing.T) {
	// Unit: urlSecFlagEx bad on malformed raw query.
	_, _, bad := urlSecFlagEx("http://host/v1/models?bad=%zz", "")
	if !bad {
		t.Fatal("malformed raw query must flag bad harvest")
	}
	// Configured malformed query URL: zero hits.
	hits := 0
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean50")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BadQ50\n          base-url: \"" + srv.URL + "/v1?bad=%zz\"\n" +
		"          keys:\n            - api-key: \"kbadq50\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatalf("malformed configured query must fail closed: %+v", rep)
	}
	if hits != 0 {
		t.Fatalf("zero upstream requests required, got %d", hits)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
	// Redirect with malformed query: terminal after first provider;
	// healthy second provider must NOT be contacted.
	var hits2 int
	var hits3 int
	redirSrv := nsrvT(t, func(w hw, r *http.Request) {
		hits2++
		http.Redirect(w, r, "/v1/models?bad=%zz", http.StatusFound)
	})
	goodSrv := nsrvT(t, func(w hw, r *http.Request) {
		hits3++
		wb(w, dataBody(modelJ("auto/model-c", "Clean50")))
	})
	content2 := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Redir50\n          base-url: " + redirSrv.URL + "\n" +
		"          keys:\n            - api-key: \"kredir50\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Good50\n          base-url: " + goodSrv.URL + "\n" +
		"          keys:\n            - api-key: \"kgood50\"\n" +
		"          models:\n            - name: auto/model-c\n"
	path2, _ := writeProbeCfg(t, content2)
	before2 := string(rd(path2))
	p2 := &pluginState{cfg: Config{ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep2, err2 := p2.runSync(ctxBG, syncOpts{})
	if err2 == nil {
		t.Fatalf("malformed redirect must fail the run: %+v", rep2)
	}
	if hits3 != 0 {
		t.Fatalf("no subsequent dispatch after malformed redirect, got %d hits", hits3)
	}
	if string(rd(path2)) != before2 {
		t.Fatal("live config must be unchanged after malformed redirect")
	}
	dir := filepath.Dir(path2)
	if n := countGlob50(t, filepath.Join(dir, "config.yaml.bak-modeltransparency-*")); n != 0 {
		t.Fatalf("no backup expected, found %d", n)
	}
	_ = hits2
}

func countGlob50(t *testing.T, pat string) int {
	t.Helper()
	m, err := filepath.Glob(pat)
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

// A2: fragment value with literal plus + encoded delimiter: decoded
// form preserves '+'.
func TestR50FragmentPlusPreserved(t *testing.T) {
	set := newSens()
	forms, _, _ := urlSecFlagEx("http://host/v1/models#k=a+b%26r50secret", "")
	accumSec(set, forms...)
	if !scrubberHas(set.list(), "a+b&r50secret") {
		t.Fatalf("plus-preserved decoded form must be harvested: %v", forms)
	}
	if got := scrubScalar("x a+b&r50secret y", set.list()); strings.Contains(got, "r50secret") {
		t.Fatalf("plus-preserved reflection must scrub: %q", got)
	}
}

// A3: legacy credential-bearing path + implicit-ish resolution:
// scope check uses the resolved document (credential in CPA config
// only) so an out-of-scope management selector is rejected.
func TestR50LegacyPathScopeUsesResolvedDoc(t *testing.T) {
	cred := "r50legacycred50"
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean50"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Alpha50\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Beta50\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbeta50\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/" + cred + "/models",
	}}
	// Alpha50 owns the credential → selector for Alpha50 allowed;
	// selector for Beta50 (not in configured scope) rejected BEFORE
	// dispatch. Scope leg uses resolved doc forms.
	rep, errRun := p.runSync(ctxBG, syncOpts{Provider: "Beta50"})
	if errRun == nil {
		t.Fatalf("out-of-scope selector must be rejected: %+v", rep)
	}
	if !strings.Contains(errRun.Error(), "provider selection rejected") {
		t.Fatalf("expected scope rejection, got: %v", errRun)
	}
}

// B: timeout bound — every accepted value yields positive duration
// ≤ maxTimeoutSec; huge values clamp.
func TestR50TimeoutBound(t *testing.T) {
	for _, sec := range []int{0, -5, 1, 20, 600, 601, 1 << 40} {
		c := Config{TimeoutSeconds: sec}
		d := c.timeout()
		if d <= 0 || d > time.Duration(maxTimeoutSec)*time.Second {
			t.Fatalf("TimeoutSeconds=%d → %v out of positive bounded range", sec, d)
		}
	}
	wd := Config{TimeoutSeconds: 1 << 40}.withDefaults()
	if wd.TimeoutSeconds > maxTimeoutSec {
		t.Fatalf("withDefaults must clamp, got %d", wd.TimeoutSeconds)
	}
	_ = os.Args
}
