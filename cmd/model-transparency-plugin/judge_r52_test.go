package main

import (
	"net/http"
	"strings"
	"testing"
)

// Round-52 regressions.

// A1: unparseable Location (fails Go client redirect parsing before
// CheckRedirect) must terminate through incomplete-harvest: no next
// credential attempt, diagnostics withheld.
func TestR52UnparseableLocationStopsRetry(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		w.Header().Set("Location", "http://host/%zz-bad-location")
		w.WriteHeader(http.StatusFound)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Redir52\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"credone52\"\n            - api-key: \"credtwo52\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original52\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatalf("unparseable Location must fail the run: %+v", rep)
	}
	if hits != 1 {
		t.Fatalf("no next-credential attempt allowed, got %d hits", hits)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
	if len(rep.Providers) != 0 {
		t.Fatalf("diagnostics must be withheld: %+v", rep.Providers)
	}
	if strings.Contains(errRun.Error(), "%zz") {
		t.Fatalf("raw Location must not be emitted: %v", errRun)
	}
}

// A2: CPA-harvested credential equal to the complete models path:
// after a verified harvest, /status (structured) and /config (both
// representations) mask it fully; clean-path control stays visible.
func TestR52HarvestedCompletePathMaskedInViews(t *testing.T) {
	cred := "/v1/models"
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean52"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Alpha52\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	if !p.sensVerified {
		p.mu.Unlock()
		t.Fatal("harvest must verify views")
	}
	// Structured view (/status config representation).
	v := p.viewCfgLocked()
	yamlView := p.redactYAML()
	p.mu.Unlock()
	if v.UpstreamModelsPath != "***" {
		t.Fatalf("structured view must fully mask complete-path credential, got %q", v.UpstreamModelsPath)
	}
	if strings.Contains(yamlView, "upstream_models_path: /v1/models") || strings.Contains(yamlView, "upstream_models_path: '/v1/models'") {
		t.Fatalf("YAML view must mask complete-path credential: %s", yamlView)
	}
	// Clean control: different credential → path visible.
	p2 := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKey:             "pluginkey52",
		UpstreamModelsPath: "/v1/models",
	}, sensVerified: true}
	p2.sensNow = newSens()
	p2.sensNow.add("unrelated52cred")
	p2.mu.Lock()
	v2 := p2.viewCfgLocked()
	p2.mu.Unlock()
	if v2.UpstreamModelsPath == "***" || v2.UpstreamModelsPath == "" {
		t.Fatalf("clean-path control must remain visible, got %q", v2.UpstreamModelsPath)
	}
}
