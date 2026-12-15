package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Round-65 regressions.

// A1: shadowed legacy key and absent-provider override are in the
// canonical index used by BOTH filtering and dispatch.
func TestR65ShadowedAndAbsentCanonical(t *testing.T) {
	shadow := "shadow65secret"
	absent := "absent65secret"
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean65")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov65\n          base-url: " + srv.URL + "/" + shadow + "\n" +
		"          keys:\n            - api-key: \"keff65\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKey:             shadow,
		APIKeys:            map[string]string{"Prov65": "keff65", "Gone65": absent},
		UpstreamModelsPath: "/" + absent + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, h := range hits {
		if strings.Contains(h, shadow) || strings.Contains(h, absent) {
			t.Fatalf("credential path dispatched: %s", h)
		}
	}
}

// B1: the full authorization path with large repetitive input
// completes bounded and dispatches nothing foreign.
func TestR65BoundedAuthorization(t *testing.T) {
	foreign := "foreign65secret"
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean65")))
	})
	big := strings.Repeat("aa-bb-cc-dd-ee-ff-", 3000)
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvHuge65\n          base-url: " + srv.URL + "/" + big + "\n" +
		"          keys:\n            - api-key: \"khuge65\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvForeign65\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + foreign + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	done := make(chan struct{})
	go func() {
		_, _ = p.runSync(ctxBG, syncOpts{})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("authorization path unbounded")
	}
	for _, h := range hits {
		if strings.Contains(h, foreign) {
			t.Fatalf("foreign path dispatched: %s", h)
		}
	}
	// Cancelled ctx: ownership refuses.
	cctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if provOwnsCredentialPathCtx(cctx, Config{}, "X", []provCred{{apiKey: "k"}}, "/v1/models", []string{"k"}, nil) {
		t.Fatal("cancelled run must refuse ownership")
	}
}

// B2: final-handle conflict keeps its typed outcome; pre-truncate
// failures are never reported as possible_truncation.
func TestR65WriteOutcomeTyped(t *testing.T) {
	if got := writeOutcomeCode(errWriteConflict); got != "conflict" {
		t.Fatalf("conflict code: %q", got)
	}
	if got := writeOutcomeCode(context.Canceled); got != "canceled" {
		t.Fatalf("cancel code: %q", got)
	}
	if got := writeOutcomeCode(errWriteUnproven); got != "unproven_preopen" {
		t.Fatalf("preopen code: %q", got)
	}
	if got := writeOutcomeCode(errWriteUnprovenPost); got != "possible_truncation" {
		t.Fatalf("post code: %q", got)
	}
	// Deterministic path: final verification conflict via the
	// write stub reports the conflict, not a truncation guess.
	restore := stubWriteIPResult(func(path string, data []byte, mode os.FileMode) error {
		return errWriteConflict
	}, writeResult{opened: true, truncated: false})
	defer restore()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean65"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvW65\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kw65\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original65\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.WriteOutcome == "possible_truncation" || rep.WriteOutcome == "unproven_preopen" {
		t.Fatalf("pre-truncate conflict mislabeled: %q", rep.WriteOutcome)
	}
	if rep.WriteOutcome != "conflict" && rep.WriteOutcome != "restored" {
		t.Fatalf("typed outcome expected: %q", rep.WriteOutcome)
	}
}
