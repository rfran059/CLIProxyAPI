package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-74 regressions.

// B1: backup removed from inside the FINAL backup read → live file
// untouched, no retained-backup claim.
func TestR74BackupGoneDuringFinalBackupRead(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean74"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov74\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k74\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original74\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	dir := filepath.Dir(path)
	prev := bakGuardReadFn
	calls := 0
	bakGuardReadFn = func(f *os.File, want int64) ([]byte, error) {
		calls++
		if calls == 2 { // the mutation-boundary read
			matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
			for _, m := range matches {
				_ = os.Remove(m)
			}
		}
		buf := make([]byte, want)
		n, err := io.ReadFull(f, buf)
		if err == io.ErrUnexpectedEOF || err == io.EOF {
			err = nil
		}
		return buf[:n], err
	}
	defer func() { bakGuardReadFn = prev }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("must not write: %+v", rep)
	}
	if rep.Backup != "" {
		t.Fatalf("must not claim backup: %q", rep.Backup)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched")
	}
}

// B2: whitespace-padded oversized cursor → refused, no request.
func TestR74OversizedPaddedCursorRefused(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		if r.URL.Query().Get("after") == "" {
			padded := strings.Repeat(" ", maxCursorLen) + "c74"
			body := `{"data":[{"id":"auto/model-a"}],"has_more":true,"last_id":"` + padded + `"}`
			w.Header().Set("Content-Type", "application/json")
			wb(w, body)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean74")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvP74\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kp74\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:   []string{"ProvP74"},
		ModelsPaths: map[string]string{"ProvP74": "/v1/page74"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if hits > 1 {
		t.Fatalf("oversized raw cursor must not be requested, hits=%d", hits)
	}
	if rep.Written {
		t.Fatalf("run must fail closed: %+v", rep)
	}
}

// B3: the exempt "after" key must not enter the secret set: a benign
// paginated model id containing "after" is not scrubbed.
func TestR74ExemptCursorKeyNotSecret(t *testing.T) {
	var page2 int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Query().Get("after") == "" {
			body := `{"data":[{"id":"auto/model-a"}],"has_more":true,"last_id":"cur74"}`
			w.Header().Set("Content-Type", "application/json")
			wb(w, body)
			return
		}
		page2++
		wb(w, dataBody(modelJ("auto/model-after-a", "Draft after review")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA74\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"ka74\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"            - name: auto/model-after-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:   []string{"ProvA74"},
		ModelsPaths: map[string]string{"ProvA74": "/v1/page74b"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if !rep.Written {
		t.Fatalf("paginated run should write: %+v", rep)
	}
	after := string(rd(path))
	if page2 == 0 {
		t.Fatalf("page 2 was not requested: %+v", rep)
	}
	if !strings.Contains(after, "model-after-a") || !strings.Contains(after, "Draft after review") {
		t.Fatalf("benign 'after' content must not be scrubbed: %s", after)
	}
}
