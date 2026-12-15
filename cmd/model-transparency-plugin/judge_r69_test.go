package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-69 regressions.

// A1: an encoded credential crossing the snippet clipping boundary is
// suppressed before clipping; no fragment survives.
func TestR69SnipBoundaryEncoded(t *testing.T) {
	key := "k69/secret69+x"
	enc := url.QueryEscape(key) // k69%2Fsecret69%2Bx
	// Place the encoded credential so clipping at 65536 splits it.
	filler := strings.Repeat("a", 65536-len(enc)/2)
	b := []byte(filler + enc + strings.Repeat("b", 100))
	out := redactSnip(ctxBG, b, key)
	if out != snipSuppressed {
		// If not suppressed, no 4+ char fragment of enc may appear.
		for k := 4; k <= len(enc); k++ {
			if strings.Contains(out, enc[:k]) && !strings.Contains(filler, enc[:k]) {
				t.Fatalf("credential fragment %q survived clipping: %q", enc[:k], out)
			}
		}
	}
	// Same through the report surface: upstream error body carrying the
	// encoded credential near the boundary must not leak fragments.
	srv := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, filler+enc)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov69\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + key + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	for _, surf := range []string{rep.Error, mustJSON(t, p.statusP())} {
		for k := 6; k <= len(enc); k += 4 {
			if strings.Contains(surf, enc[:k]) {
				t.Fatalf("credential fragment in report surface")
			}
		}
	}
}

// A2: a read failure after the expected prefix is rejected; a
// same-inode append during post-restore verification is unverified.
func TestR69RestoreReadFailureAndPostAppend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := []byte("config-version: 8\norig: keep69\n")
	partial := []byte("PARTIAL-69")
	if err := os.WriteFile(path, partial, 0o600); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(path, os.O_RDWR, 0o600)
	st, _ := f.Stat()
	id := fileIDHandle(f)
	_ = f.Close()
	if id == "" {
		t.Skip("no strong identity")
	}
	res := writeResult{opened: true, truncated: true, wrote: int64(len(partial)), prefix: partial, id: id, info: st}
	// Read failure AFTER the expected prefix: the +1 probe errors.
	prevRead := restoreReadAt
	restoreReadAt = func(fh *os.File, b []byte, off int64) (int, error) {
		if off >= res.wrote {
			return 0, errors.New("injected read failure after prefix")
		}
		return fh.ReadAt(b, off)
	}
	err := restoreOwned(path, orig, 0o600, res)
	restoreReadAt = prevRead
	if err == nil {
		t.Fatal("read failure after prefix must reject restore")
	}
	if string(rd(path)) != string(partial) {
		t.Fatal("rejected restore must not rewrite")
	}
	// Same-inode append during post-restore verification.
	prevHook := restoreVerifyHook
	restoreVerifyHook = func() {
		af, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if af != nil {
			_, _ = af.Write([]byte("LATE"))
			_ = af.Close()
		}
	}
	defer func() { restoreVerifyHook = prevHook }()
	if err := restoreOwned(path, orig, 0o600, res); !errors.Is(err, errWriteRestoreUnverified) {
		t.Fatalf("post-restore append must be unverified, got %v", err)
	}
	if !strings.Contains(string(rd(path)), "LATE") {
		t.Fatal("concurrent append must be preserved")
	}
}

// A3: backup removed/replaced during staging → live file untouched.
func TestR69BackupRevalidation(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean69"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvB69\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kb69\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original69\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	prevHook := befGuard
	dir := filepath.Dir(path)
	befGuard = func(stage string) {
		if stage == "post-final-hash" {
			matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
			for _, m := range matches {
				_ = os.Remove(m)
			}
		}
	}
	defer func() { befGuard = prevHook }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("write must not proceed without a verified backup: %+v", rep)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched when the backup vanished")
	}
}

// B1: dense overlapping matches stay bounded; a pre-cancelled run makes
// zero outbound requests.
func TestR69DenseBoundedAndCancel(t *testing.T) {
	dense := strings.Repeat("ab", 20000)
	keys := []string{"ab", "aab", "bab", "abab"}
	start := time.Now()
	_ = provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: "ab"}}, "/"+dense+"/models", keys, nil)
	if time.Since(start) > 20*time.Second {
		t.Fatalf("dense attribution unbounded: %v", time.Since(start))
	}
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean69")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvC69\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kc69\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	cctx, cancel := context.WithCancel(ctxBG)
	cancel()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p.runSync(cctx, syncOpts{})
	if hits != 0 {
		t.Fatalf("cancelled run made %d outbound requests", hits)
	}
}
