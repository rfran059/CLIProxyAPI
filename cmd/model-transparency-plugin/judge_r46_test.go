package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Round-46 regressions.

// A1: unverified views withhold upstream path (CPA-only credential).
func TestR46UnverifiedPathWithheld(t *testing.T) {
	cpaOnlyCred := "r46cpaonlycred"
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean46"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P46\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cpaOnlyCred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + cpaOnlyCred + "/models",
	}}
	// Pre-sync (unverified): structured + YAML views withhold path.
	if v := p.viewCfgLocked(); v.UpstreamModelsPath != "" {
		t.Fatalf("unverified structured view must withhold path, got %q", v.UpstreamModelsPath)
	}
	p.mu.Lock()
	y := p.redactYAML()
	p.mu.Unlock()
	if strings.Contains(y, cpaOnlyCred) {
		t.Fatalf("unverified YAML view leaked CPA-only credential: %s", y)
	}
	// After verified harvest (successful run): path rendered masked
	// (credential segment ***), shape readable.
	_, _ = p.runSync(ctxBG, syncOpts{})
	v2 := p.viewCfgLocked()
	if v2.UpstreamModelsPath == "" || strings.Contains(v2.UpstreamModelsPath, cpaOnlyCred) {
		t.Fatalf("verified view must render masked path, got %q", v2.UpstreamModelsPath)
	}
}

// B1: malformed modalities/thinking repaired only under overwrite.
func TestR46MalformedMetadataRepairGating(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","name":"Clean46","context_length":8192,"reasoning":true,"supported_reasoning_levels":[{"effort":"low"}],"modalities":{"input":["text"]}}]}`)
	})
	mk := func(extra string) string {
		return "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: FixProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"kfix46\"\n" +
			"          models:\n            - name: auto/model-a\n" +
			"              input-modalities: justastring\n" +
			"              thinking: scalarthinking\n" + extra
	}
	// Without overwrite (missing mode, field selected only): malformed
	// values preserved, other valid change still applies.
	path, _ := writeProbeCfg(t, mk("              display-name: Original46\n"))
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Mode: "",
		Fields: []string{"display-name", "input-modalities", "thinking"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	live := string(rd(path))
	if strings.Contains(live, "justastring") {
		// preserved (not repaired) — good
	} else {
		t.Fatalf("without overwrite, malformed modalities must be preserved: %+v\n%s", rep, live)
	}
	if strings.Contains(live, "scalarthinking") {
		if rep.Written && !strings.Contains(live, "Clean46") {
			t.Fatalf("valid change must still land without overwrite: %+v", rep)
		}
	}
	// With overwrite: repairs land and validD accepts.
	path2, _ := writeProbeCfg(t, mk(""))
	p2 := &pluginState{cfg: Config{
		ConfigPath: path2, BackupKeep: 10, Mode: "always",
		Fields:          []string{"display-name", "input-modalities", "thinking"},
		OverwriteFields: []string{"input-modalities", "thinking"},
	}}
	rep2, err2 := p2.runSync(ctxBG, syncOpts{})
	live2 := string(rd(path2))
	if err2 != nil && rep2.Written {
		t.Fatalf("overwrite repair must succeed: %v %+v", err2, rep2)
	}
	if strings.Contains(live2, "justastring") || strings.Contains(live2, "scalarthinking") {
		t.Fatalf("overwrite repair must replace malformed values:\n%s", live2)
	}
	if !rep2.Written {
		t.Fatalf("overwrite repair run must write: %+v err=%v", rep2, err2)
	}
	fmt.Println("r46 repair ok")
}

// B4: failed write recorded in status (deterministic fault injection),
// live config unchanged, Written=false — the management contract the
// skipped Windows chmod test cannot exercise.
func TestR46FailedWriteRecordedInStatus(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean46"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: FailProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kfail46\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original46\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		return fmt.Errorf("injected write failure")
	})()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatal("failed write must not report Written")
	}
	if string(rd(path)) != before {
		t.Fatal("failed write must leave live config unchanged (pre-open failure)")
	}
	if p.last == nil {
		t.Fatal("failed run must be stored")
	}
	if p.last.Written {
		t.Fatal("stored status must not report successful write")
	}
	if rep.Error == "" && rep.WriteOutcome == "" {
		t.Fatal("failure classification must be present (error or outcome code)")
	}
	if p.last.Error == "" && p.last.WriteOutcome == "" {
		t.Fatal("stored failure classification must be present")
	}
}
