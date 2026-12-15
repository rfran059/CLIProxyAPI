package main

import (
	"net/http"
	"strings"
	"testing"
)

// Round-53 regressions.

// A1: HTTP 300 (not followed by Go) with credential only in
// Location, echoed in body → credential absent from returned and
// stored diagnostics.
func TestR53UnfollowedRedirectLocationHarvested(t *testing.T) {
	cred := "r53loccred53"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		w.Header().Set("Location", "http://upstream.example/v1/"+cred+"/models")
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = w.Write([]byte(`{"error":"see ` + cred + `"}`))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Redir53\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k53\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if strings.Contains(rep.Error, cred) {
		t.Fatalf("returned diagnostic leaked Location credential: %q", rep.Error)
	}
	for _, pr := range rep.Providers {
		if strings.Contains(pr.UpstreamErr, cred) || strings.Contains(pr.Skipped, cred) {
			t.Fatalf("provider diagnostic leaked Location credential: %+v", pr)
		}
	}
	p.mu.Lock()
	stored := p.last
	p.mu.Unlock()
	if stored != nil {
		if strings.Contains(stored.Error, cred) {
			t.Fatalf("stored diagnostic leaked Location credential: %q", stored.Error)
		}
		for _, pr := range stored.Providers {
			if strings.Contains(pr.UpstreamErr, cred) {
				t.Fatalf("stored provider diagnostic leaked: %+v", pr)
			}
		}
	}
	if strings.Contains(string(rd(path)), "see "+cred) == false && rep.Error == "" && len(rep.Providers) == 0 {
		// Run may have failed closed entirely (withheld) — also a
		// pass, since nothing leaked. Covered above.
	}
}

// A2: encoded equivalent of complete-path credential masked in all
// three representations; clean control visible.
func TestR53EncodedCompletePathMasked(t *testing.T) {
	// Credential (harvested) = decoded form; configured path uses
	// percent-encoded spelling of the same complete path.
	credSrc := []string{"/v1/models"}
	enc := "/v1/%6dodels"
	if got := redactPathKnown(enc, credSrc); got != "***" {
		t.Fatalf("encoded complete-path credential must mask fully, got %q", got)
	}
	// Clean control survives.
	if got := redactPathKnown(enc, []string{"unrelated53"}); got == "***" {
		t.Fatal("clean encoded path control must not fully mask")
	}
	// Through the views after a verified harvest whose CPA
	// credential equals the decoded complete path.
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean53"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Alpha53\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"/v1/models\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: enc,
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	if !p.sensVerified {
		p.mu.Unlock()
		t.Fatal("harvest must verify")
	}
	v := p.viewCfgLocked()
	yamlView := p.redactYAML()
	p.mu.Unlock()
	if v.UpstreamModelsPath == enc || strings.Contains(v.UpstreamModelsPath, "%6dodels") {
		t.Fatalf("structured view leaked encoded credential path: %q", v.UpstreamModelsPath)
	}
	if strings.Contains(yamlView, "%6dodels") {
		t.Fatalf("YAML view leaked encoded credential path: %s", yamlView)
	}
}
