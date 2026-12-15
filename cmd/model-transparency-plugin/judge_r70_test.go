package main

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-70 regressions.

// A1: a MIXED percent-encoded credential crossing the 64 KiB cutoff
// leaves no fragment anywhere (oversized bodies are suppressed).
func TestR70MixedEncodedOversizedSuppressed(t *testing.T) {
	key := "k70/secret70+x"
	// Mixed encoding: some chars escaped with %XX, some raw.
	mixed := "k70%2Fsecret70%2Bx"
	head := strings.Repeat("a", 65536-len(mixed)/2)
	body := head + mixed + strings.Repeat("b", 200)
	if got := redactSnip(ctxBG, []byte(body), key); got != snipSuppressed {
		for k := 6; k <= len(mixed); k += 3 {
			if strings.Contains(got, mixed[:k]) {
				t.Fatalf("fragment %q survived: %q", mixed[:k], got)
			}
		}
	}
	srv := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, body)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov70\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + key + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	for _, surf := range []string{rep.Error, mustJSON(t, p.statusP())} {
		if strings.Contains(surf, mixed[:12]) {
			t.Fatalf("credential fragment in report surface")
		}
	}
}

// A2: backup removed after the live-handle checks (during the final
// verification read) aborts before truncation, no backup claimed.
func TestR70BackupGoneAtFinalGuard(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean70"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvG70\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kg70\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original70\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	dir := filepath.Dir(path)
	prevRead := readAllHandleFn
	readAllHandleFn = func(f *os.File) ([]byte, error) {
		out, err := io.ReadAll(f)
		matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		return out, err
	}
	defer func() { readAllHandleFn = prevRead }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("must not write without a provable backup: %+v", rep)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched")
	}
	if rep.Backup != "" {
		t.Fatalf("must not claim a retained backup: %q", rep.Backup)
	}
	if rep.WriteOutcome != "backup_failed" {
		t.Fatalf("backup_failed expected: %q", rep.WriteOutcome)
	}
}

// B1: same-inode append during the write is never reported Written.
func TestR70PostWriteContentVerified(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean70"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvW70\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kw70\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original70\n"
	path, _ := writeProbeCfg(t, content)
	prevHook := befGuard
	befGuard = func(stage string) {
		if stage == "post-write" {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
			if err == nil {
				_, _ = f.Write([]byte("CONCURRENT-EDIT"))
				_ = f.Close()
			}
		}
	}
	defer func() { befGuard = prevHook }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("same-inode edit must not be reported as Written: %+v", rep)
	}
	if rep.WriteOutcome != "unverified_write" {
		t.Fatalf("unverified_write expected: %q", rep.WriteOutcome)
	}
	if !strings.Contains(string(rd(path)), "CONCURRENT-EDIT") {
		t.Fatal("concurrent edit must be preserved")
	}
}

// B2: a large upstream-derived candidate refuses promptly with zero
// outbound requests.
func TestR70LargeCandidatePromptRefusal(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean70")))
	})
	huge := strings.Repeat("segment-", 30000) // ~240k path
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvH70\n          base-url: " + srv.URL + "/" + huge + "\n" +
		"          keys:\n            - api-key: \"kh70\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvF70\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"foreign70credential\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always", Providers: []string{"ProvH70"}}}
	start := time.Now()
	_, _ = p.runSync(ctxBG, syncOpts{})
	if time.Since(start) > 30*time.Second {
		t.Fatalf("large candidate unbounded: %v", time.Since(start))
	}
	if hits != 0 {
		t.Fatalf("large candidate must not dispatch, hits=%d", hits)
	}
	_ = url.PathEscape
}
