package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-59 regressions.

// A1: foreign credential embedded in a larger path segment must be
// attributed → non-owner provider makes zero requests; owner works.
func TestR59EmbeddedForeignCredentialBlocked(t *testing.T) {
	alphaCred := "alpha59secret"
	var alphaHits, betaHits int
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		alphaHits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean59")))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		betaHits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean59")))
	})
	embedded := "/v1/prefix-" + alphaCred + "-suffix/models"
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Alpha59\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + alphaCred + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Beta59\n          base-url: " + srvB.URL + embedded + "\n" +
		"          keys:\n            - api-key: \"kbeta59\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: embedded,
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if betaHits != 0 {
		t.Fatalf("non-owner must make zero requests via embedded-credential path, got %d", betaHits)
	}
	if alphaHits == 0 {
		t.Fatal("owner path must still fetch successfully")
	}
}

// A2: YAML non-decimal integer spelling equal to a harvested
// credential → overwrite must not expose normalized value in
// report, stored status, or history.
func TestR59YAMLNonDecimalIntCredential(t *testing.T) {
	// 0x3E8 == 1000 decimal. Credential is the hex spelling.
	cred := "0x3E8"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","context_length":2000}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Hex59\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              max-context-length: 0x3E8\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Mode: "always",
		Fields: []string{"max-context-length"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	joined := rep.Error
	for _, pr := range rep.Providers {
		for _, ch := range pr.Changes {
			for _, f := range ch.Fields {
				joined += sprint57(f.Before) + sprint57(f.After)
			}
		}
	}
	if strings.Contains(joined, "1000") {
		t.Fatalf("normalized credential value must not appear in report: %q", joined)
	}
	p.mu.Lock()
	stored := p.last
	p.mu.Unlock()
	if stored != nil {
		s2 := stored.Error
		for _, pr := range stored.Providers {
			for _, ch := range pr.Changes {
				for _, f := range ch.Fields {
					s2 += sprint57(f.Before) + sprint57(f.After)
				}
			}
		}
		if strings.Contains(s2, "1000") {
			t.Fatalf("stored status leaked normalized credential: %q", s2)
		}
	}
	// History file must not contain the normalized value either.
	histPath := filepath.Join(filepath.Dir(path), ".model-transparency-history.json")
	if raw, err := os.ReadFile(histPath); err == nil {
		if strings.Contains(string(raw), "1000") && !rep.Written {
			t.Fatalf("history leaked normalized credential: %s", raw)
		}
	}
	// Unit: yamlIntForm mirrors yamlIntValue spellings.
	if v, ok := yamlIntForm("0x3E8"); !ok || v != 1000 {
		t.Fatalf("yamlIntForm hex: %v %v", v, ok)
	}
	if !numericForms([]string{cred})["1000"] {
		t.Fatal("numericForms must include YAML-decoded rendering")
	}
}

func sprint57(v any) string {
	switch t := v.(type) {
	case int64:
		return intToStr57(t)
	case string:
		return t
	default:
		return ""
	}
}

func intToStr57(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}
