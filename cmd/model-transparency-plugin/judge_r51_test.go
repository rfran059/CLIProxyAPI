package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-51 regressions.

// A1: two-credential provider whose first credential hits a
// malformed redirect — no second request may follow.
func TestR51MalformedRedirectStopsCredentialRetry(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		if strings.Contains(r.URL.Path, "first") {
			http.Redirect(w, r, "/v1/models?bad=%zz", http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean51")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: TwoCred51\n          base-url: " + srv.URL + "/first\n" +
		"          keys:\n            - api-key: \"credone51\"\n            - api-key: \"credtwo51\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original51\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatalf("malformed redirect must fail the run: %+v", rep)
	}
	if hits != 1 {
		t.Fatalf("exactly one request (no credential retry) expected, got %d", hits)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
	if n := countGlob51(t, filepath.Join(filepath.Dir(path), "config.yaml.bak-modeltransparency-*")); n != 0 {
		t.Fatalf("no backup expected, found %d", n)
	}
	if len(rep.Providers) != 0 {
		t.Fatalf("diagnostics must be withheld: %+v", rep.Providers)
	}
}

func countGlob51(t *testing.T, pat string) int {
	t.Helper()
	m, err := filepath.Glob(pat)
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

// A2: credential equal to the complete models path: ownership
// rejects non-owner, redaction masks the full value; clean-path
// control survives.
func TestR51CompletePathCredential(t *testing.T) {
	cred := "/v1/models"
	known := []string{cred}
	if !pathCredKnown("/v1/models", known) {
		t.Fatal("complete-path credential must be detected by pathCredKnown")
	}
	// Ownership: non-owner provider must not own it.
	comps := credentialComponents("/v1/models", known)
	found := false
	for _, c := range comps {
		if c == "/v1/models" {
			found = true
		}
	}
	if !found {
		t.Fatalf("complete path must appear in credential components: %v", comps)
	}
	// Redaction: full mask on diagnostic surface.
	if got := redactPathKnown("/v1/models", []string{cred}); got != "***" {
		t.Fatalf("complete-path credential must mask fully, got %q", got)
	}
	// Clean control: unrelated credential → path shape survives.
	if got := redactPathKnown("/v1/models", []string{"othercred51"}); got != "/v1/models" {
		t.Fatalf("clean path control must survive, got %q", got)
	}
	// Cross-provider: Beta does not own Alpha's path-credential.
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean51"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Alpha51\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"/v1/models\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Beta51\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbeta51\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models",
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	for _, pr := range rep.Providers {
		if pr.Name == "Beta51" && pr.Endpoint == "/v1/models" && pr.Upstream > 0 {
			t.Fatalf("non-owning provider must not fetch via credential path: %+v", pr)
		}
	}
}

// B: interval bound — zero, max, above max; duration always sane.
func TestR51IntervalBound(t *testing.T) {
	for _, mins := range []int{0, 1, 1440, 1441, 1 << 40} {
		wd := Config{IntervalMinutes: mins}.withDefaults()
		if wd.IntervalMinutes < 0 || wd.IntervalMinutes > maxIntervalMin {
			t.Fatalf("IntervalMinutes=%d → %d out of range", mins, wd.IntervalMinutes)
		}
		if d := time.Duration(wd.IntervalMinutes) * time.Minute; d < 0 {
			t.Fatalf("converted duration negative for %d", mins)
		}
	}
}
