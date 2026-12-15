package main

import (
	"net/http"
	"strings"
	"testing"
)

// Round-45 regressions.

// A1: encoded catalog-word credential masked in diagnostic rendering.
func TestR45EncodedCatalogCredentialMaskedInViews(t *testing.T) {
	cred := "models"
	// Encoded form of the credential as a path segment.
	if got := redactPathKnown("/v1/%6dodels", []string{cred}); strings.Contains(got, "%6dodels") || strings.Contains(got, "models") && !strings.Contains(got, "***") {
		t.Fatalf("encoded catalog-word credential must mask, got %q", got)
	}
	if got := redactPathKnown("/v1/models", []string{cred}); !strings.Contains(got, "***") {
		t.Fatalf("literal catalog-word credential must mask, got %q", got)
	}
	// Ordinary catalog route with unrelated credential stays readable.
	if got := redactPathKnown("/v1/models", []string{"someothercred45"}); !strings.Contains(got, "models") {
		t.Fatalf("ordinary catalog route must stay readable, got %q", got)
	}
}

// A2: views before first trusted harvest withhold identity strings.
func TestR45UnverifiedViewsWithhold(t *testing.T) {
	cred := "r45viewcred"
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean45"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: " + cred + "\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k45view\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{cred},
	}}
	// Before any run: identity maps withheld at render (unverified),
	// while plugin-config secrets still mask.
	p.mu.Lock()
	view := p.redactYAML()
	p.mu.Unlock()
	if strings.Contains(view, cred) {
		t.Fatalf("pre-run config view leaked credential-equal name: %s", view)
	}
	// After a successful run: verified, views complete (name masked
	// by credential equality, routes readable).
	_, _ = p.runSync(ctxBG, syncOpts{})
	p.mu.Lock()
	_, _, complete2 := p.viewStateLocked()
	p.mu.Unlock()
	if !complete2 {
		t.Fatal("post-harvest state must be verified/complete")
	}
}

// B1: literal ID tier beats bare-name collision, order-independent.
func TestR45LiteralTierBeatsBareCollision(t *testing.T) {
	models := []upModel{
		{ID: "vendor/model-a", DisplayName: "Namespaced"},
		{ID: "model-a", DisplayName: "Literal"},
	}
	for _, order := range [][]upModel{models, {models[1], models[0]}} {
		idx := buildIdx(order)
		got, ok := idx.lookup("model-a", "")
		if !ok || got.DisplayName != "Literal" {
			t.Fatalf("literal ID must win over bare collision: %+v ok=%v", got, ok)
		}
		got2, ok2 := idx.lookup("vendor/model-a", "")
		if !ok2 || got2.DisplayName != "Namespaced" {
			t.Fatalf("namespaced literal must match: %+v ok=%v", got2, ok2)
		}
	}
	// Genuinely ambiguous bare match (no literal) still rejected.
	amb := buildIdx([]upModel{{ID: "a/model-x"}, {ID: "b/model-x"}})
	if _, ok := amb.lookup("model-x", ""); ok {
		t.Fatal("ambiguous bare match must be rejected")
	}
}
