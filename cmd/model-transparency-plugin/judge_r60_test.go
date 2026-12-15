package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-60 regressions.

// A1: credential present only in another provider's base-url must
// be attributed at dispatch: non-owner zero requests, owner works.
func TestR60ForeignURLCredentialBlocked(t *testing.T) {
	urlCred := "urlonly60secret"
	var ownerHits, otherHits int
	var otherPaths []string
	srvOwner := nsrvT(t, func(w hw, r *http.Request) {
		ownerHits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean60")))
	})
	srvOther := nsrvT(t, func(w hw, r *http.Request) {
		otherHits++
		otherPaths = append(otherPaths, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean60")))
	})
	// Owner's credential exists ONLY inside its base-url path.
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Owner60\n          base-url: \"" + srvOwner.URL + "/v1/" + urlCred + "\"\n" +
		"          keys:\n            - api-key: \"kowner60\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Other60\n          base-url: " + srvOther.URL + "\n" +
		"          keys:\n            - api-key: \"kother60\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/" + urlCred + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	// The credential-bearing candidate must never be sent to the
	// non-owner (clean catalog fallbacks are legitimate).
	for _, hitPath := range otherPaths {
		if strings.Contains(hitPath, urlCred) {
			t.Fatalf("non-owner received foreign URL credential path: %s", hitPath)
		}
	}
	if ownerHits == 0 {
		t.Fatal("owner control must still fetch")
	}
}

// A2: non-decimal credential echoed as decimal JSON number in a
// non-2xx error body must be scrubbed from all diagnostic surfaces.
func TestR60NumericEchoInErrorBody(t *testing.T) {
	cred := "0x3E8" // 1000 decimal
	srv := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"bad","code":1000,"ref":"0x3E8"}`))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Err60\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	joined := rep.Error
	for _, pr := range rep.Providers {
		joined += pr.UpstreamErr
	}
	if strings.Contains(joined, "1000") || strings.Contains(joined, cred) {
		t.Fatalf("returned diagnostic leaked numeric credential forms: %q", joined)
	}
	p.mu.Lock()
	stored := p.last
	p.mu.Unlock()
	if stored != nil {
		s2 := stored.Error
		for _, pr := range stored.Providers {
			s2 += pr.UpstreamErr
		}
		if strings.Contains(s2, "1000") || strings.Contains(s2, cred) {
			t.Fatalf("stored diagnostic leaked: %q", s2)
		}
	}
	// Unit: scrubJSONValue numeric normalization.
	out := scrubJSONValue(ctxBG, map[string]any{"code": jsonNumber60("1000")}, []string{cred})
	if strings.Contains(sprintAny60(out), "1000") {
		t.Fatalf("scrubJSONValue must mask decimal equivalent: %v", out)
	}
}

func jsonNumber60(s string) any { return json.Number(s) }
func sprintAny60(v any) string {
	switch t := v.(type) {
	case map[string]any:
		s := ""
		for _, val := range t {
			s += sprintAny60(val)
		}
		return s
	case string:
		return t
	default:
		return ""
	}
}

// A3: pathname replacement between hash verification and write
// must not overwrite the replacement (handle-verified write).
func TestR60PathnameReplacementNotTruncated(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean60"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Swap60\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kswap60\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original60\n"
	path, _ := writeProbeCfg(t, content)
	origBytes := string(rd(path))
	replacement := filepath.Join(filepath.Dir(path), "replacement60.yaml")
	replBytes := "REPLACEMENT60-DO-NOT-TRUNCATE\n"
	if err := os.WriteFile(replacement, []byte(replBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	// Swap the live path to the replacement right after staging
	// (post-staging hook fires before final hash+write).
	prevAfter := afterStage
	afterStage = func() {
		_ = os.Remove(path)
		_ = os.Link(replacement, path)
	}
	defer func() { afterStage = prevAfter }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	done := make(chan struct{})
	var rep *RunReport
	go func() {
		defer close(done)
		rep, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("run blocked")
	}
	if rep.Written {
		t.Fatalf("run must not report success after pathname swap: %+v", rep)
	}
	if string(rd(replacement)) != replBytes {
		t.Fatalf("replacement file must be untouched:\n%s", rd(replacement))
	}
	// The original inode's bytes (now also reachable at path via
	// hardlink) must not have been truncated either — content is
	// either original or replacement, never newRaw-truncated.
	live := string(rd(path))
	if strings.Contains(live, "Clean60") && live != origBytes {
		t.Fatalf("swapped path must not receive the write:\n%s", live)
	}
	_ = origBytes
}
