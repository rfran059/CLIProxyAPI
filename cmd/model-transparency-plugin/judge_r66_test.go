package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-66 regressions.

// A1: a short FOREIGN credential embedded in a path is unattributable
// and refuses dispatch; the clean-path control still dispatches.
func TestR66ShortForeignCredential(t *testing.T) {
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean66")))
	})
	short := "zq"
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA66\n          base-url: " + srv.URL + "/prefix" + short + "suffix\n" +
		"          keys:\n            - api-key: \"kA66\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB66\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + short + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvA66"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, h := range hits {
		if strings.Contains(h, short) {
			t.Fatalf("embedded short foreign credential dispatched: %s", h)
		}
	}
	// Clean-path control: same provider shape without the short key
	// dispatches.
	hits = nil
	clean := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA66\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kA66\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path2, _ := writeProbeCfg(t, clean)
	p2 := &pluginState{cfg: Config{ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	if len(hits) == 0 {
		t.Fatal("clean-path control dispatched nothing")
	}
}

// A2: URL-escaped spellings of an API key reach no persisted
// surface (config, changelog, history, report).
func TestR66EscapedCredentialNeverPersisted(t *testing.T) {
	key := "k6/5 sec+ret"
	escaped := "k6%2F5%20sec%2Bret"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		// Upstream tries to smuggle the escaped spelling into
		// model metadata.
		body := `{"data":[{"id":"auto/model-a","display_name":"Model ` + escaped + `","max_context_length":1000}]}`
		w.Header().Set("Content-Type", "application/json")
		wb(w, body)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov66\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + key + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	cfgText := string(rd(path))
	if strings.Contains(cfgText, escaped) {
		t.Fatalf("escaped credential spelling persisted in config")
	}
	// The raw key may appear only as the provider's own declared
	// api-key value, never in a model field.
	for _, line := range strings.Split(cfgText, "\n") {
		if strings.Contains(line, key) && !strings.Contains(line, "api-key:") {
			t.Fatalf("credential leaked outside its declaration: %q", line)
		}
	}
	for _, surface := range []string{rep.Error, rep.Backup} {
		if strings.Contains(surface, escaped) || strings.Contains(surface, key) {
			t.Fatalf("credential spelling persisted: %q", surface)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*history*"))
	for _, m := range matches {
		if strings.Contains(string(rd(m)), escaped) || strings.Contains(string(rd(m)), key) {
			t.Fatalf("credential spelling in history file %s", m)
		}
	}
	// Scrub helper contract: escaped spellings are rejected.
	if scrubScalar("x "+escaped+" y", []string{key}) != "" {
		t.Fatal("escaped spelling must be scrubbed")
	}
	if scrubScalar("clean value", []string{key}) != "clean value" {
		t.Fatal("clean value must survive")
	}
}

// B3: exact budget exhaustion on the final span and cancellation
// during scanning both refuse.
func TestR66BudgetEdgeAndCancel(t *testing.T) {
	// Huge known set with one repeated key: work exhausts.
	keys := make([]string, 0, 5000)
	for i := 0; i < 5000; i++ {
		keys = append(keys, "kk"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+strings.Repeat("q", i%5))
	}
	cand := "/" + strings.Repeat("kkxxaq-kkxq-", 400) + "/models"
	if provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: keys[0]}}, cand, keys, nil) {
		t.Fatal("exhausted attribution must refuse")
	}
	cctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if provOwnsCredentialPathCtx(cctx, Config{}, "X", []provCred{{apiKey: "k"}}, "/v1/models", []string{"k"}, nil) {
		t.Fatal("cancelled attribution must refuse")
	}
}

// B4: a final-handle read failure is typed reread, retains the
// backup and never truncates.
func TestR66FinalReadTyped(t *testing.T) {
	prevRead := readAllHandleFn
	readAllHandleFn = func(f *os.File) ([]byte, error) {
		return nil, errors.New("injected read failure")
	}
	defer func() { readAllHandleFn = prevRead }()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean66"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvR66\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kr66\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original66\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.WriteOutcome != "reread_failed" {
		t.Fatalf("typed reread outcome expected: %q", rep.WriteOutcome)
	}
	if string(rd(path)) != before {
		t.Fatal("read failure must not truncate")
	}
	if rep.Backup == "" {
		t.Fatal("backup must be retained")
	}
}

// B5: pathname replaced during restoration → restore_unverified
// with the backup retained by writeAt's mapping.
func TestR66RestorePathReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := []byte("config-version: 8\norig-content: keep66\n")
	partial := []byte("PARTIAL-WRITE")
	if err := os.WriteFile(path, partial, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	id := fileIDHandle(f)
	_ = f.Close()
	if id == "" {
		t.Skip("no strong file identity on this platform")
	}
	res := writeResult{opened: true, truncated: true, wrote: int64(len(partial)), prefix: partial, id: id, info: st}
	// Control: restoration succeeds and the live path holds orig.
	if err := restoreOwned(path, orig, 0o600, res); err != nil {
		t.Fatalf("control restore failed: %v", err)
	}
	if string(rd(path)) != string(orig) {
		t.Fatal("control restore content mismatch")
	}
	// Path replacement during restore.
	if err := os.WriteFile(path, partial, 0o600); err != nil {
		t.Fatal(err)
	}
	f2, _ := os.OpenFile(path, os.O_RDWR, 0o600)
	st2, _ := f2.Stat()
	id2 := fileIDHandle(f2)
	_ = f2.Close()
	res2 := writeResult{opened: true, truncated: true, wrote: int64(len(partial)), prefix: partial, id: id2, info: st2}
	detached := filepath.Join(dir, "detached66.yaml")
	prevClose := restoreCloseFn
	restoreCloseFn = func(fh *os.File) error {
		_ = os.Rename(path, detached)
		_ = os.WriteFile(path, []byte("config-version: 8\n"), 0o600)
		return fh.Close()
	}
	defer func() { restoreCloseFn = prevClose }()
	errRestore := restoreOwned(path, orig, 0o600, res2)
	if !errors.Is(errRestore, errWriteRestoreUnverified) {
		t.Fatalf("restore_unverified expected, got: %v", errRestore)
	}
	if got := writeOutcomeCode(errRestore); got != "restore_unverified" {
		t.Fatalf("outcome code: %q", got)
	}
}
