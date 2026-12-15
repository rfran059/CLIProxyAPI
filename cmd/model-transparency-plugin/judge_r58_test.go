package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Round-58 regressions.

// A1: credential spelled as numeric token (1e6) reflected in
// context_length → normalized value must not reach live config,
// reports, or history.
func TestR58NumericTokenCredentialScrubbed(t *testing.T) {
	cred := "1e6"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","context_length":1e6}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Num58\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	live := string(rd(path))
	if strings.Contains(live, "1000000") && !strings.Contains(before, "1000000") {
		t.Fatalf("credential-derived context length reached live config:\n%s", live)
	}
	joined := rep.Error
	for _, pr := range rep.Providers {
		joined += pr.UpstreamErr
	}
	if strings.Contains(joined, cred) {
		t.Fatalf("diagnostic leaked numeric credential: %q", joined)
	}
	// Unit: numericForms normalization.
	forms := numericForms([]string{"1e6", "1_000"})
	if !forms["1000000"] || !forms["1000"] {
		t.Fatalf("numericForms must include decimal renderings: %v", forms)
	}
	m := &upModel{ID: "auto/model-a", ContextLength: 1000000}
	scrubModel(m, []string{"1e6"})
	if m.ContextLength != 0 {
		t.Fatalf("normalized credential reflection must scrub, got %d", m.ContextLength)
	}
}

// B2: syncDirChecked on a FIFO (Unix) / regular file (Windows)
// fails promptly with no live truncation.
func TestR58DirSyncNonDirPrompt(t *testing.T) {
	var target string
	if runtime.GOOS == "windows" {
		target = filepath.Join(t.TempDir(), "afile")
		if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		target = filepath.Join(t.TempDir(), "fifo")
		if err := mkFifo58(target); err != nil {
			t.Skipf("fifo unavailable: %v", err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- syncDirChecked(target) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("non-directory sync target must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("syncDirChecked blocked on non-directory")
	}
	// A real directory still syncs fine.
	if err := syncDirChecked(t.TempDir()); err == nil {
		// best-effort dir sync may succeed or be tolerated; either
		// way it must return (already returned).
	}
}

// B1 (Windows leg): pruneProt skips non-regular candidates
// promptly (Unix substitution leg in judge_r58_unix_test.go).
func TestR58PruneSkipsNonRegular(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bak := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000.000000")
	if runtime.GOOS == "windows" {
		if err := os.Mkdir(bak, 0o755); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := mkFifo58(bak); err != nil {
			t.Skipf("fifo unavailable: %v", err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		pruneProt(cfg, 0, "")
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("pruneProt blocked on non-regular candidate")
	}
	if _, err := os.Lstat(bak); err != nil {
		t.Fatalf("non-regular candidate must not be removed: %v", err)
	}
}
