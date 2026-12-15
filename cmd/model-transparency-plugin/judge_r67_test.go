package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-67 regressions.

// A1: percent-encoded FOREIGN short credential refused on initial
// request, redirect and pagination; clean and own-key controls pass.
func TestR67EncodedShortForeign(t *testing.T) {
	shortForeign := "zq"
	enc := url.PathEscape(shortForeign)
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		switch r.URL.Path {
		case "/v1/redir67":
			http.Redirect(w, r, "/v1/"+enc+"/models", http.StatusFound)
			return
		case "/v1/page67":
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", "</v1/page67?page=2&cred="+enc+">; rel=\"next\"")
			}
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean67")))
	})
	base := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA67\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kA67\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB67\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + shortForeign + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	for _, mp := range []string{"/v1/" + enc + "/models", "/v1/redir67", "/v1/page67"} {
		path, _ := writeProbeCfg(t, base)
		hits = nil
		p := &pluginState{cfg: Config{
			ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
			Providers:   []string{"ProvA67"},
			ModelsPaths: map[string]string{"ProvA67": mp},
		}}
		_, _ = p.runSync(ctxBG, syncOpts{})
		for _, h := range hits {
			if strings.Contains(h, enc) || strings.Contains(h, shortForeign) {
				t.Fatalf("encoded foreign short credential dispatched via %s: %s", mp, h)
			}
		}
	}
	// Own-key control: B alone may reach its own paths.
	path, _ := writeProbeCfg(t, base)
	hits = nil
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:   []string{"ProvB67"},
		ModelsPaths: map[string]string{"ProvB67": "/v1/models"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if len(hits) == 0 {
		t.Fatal("own-key control dispatched nothing")
	}
	// Clean-path control: A with no foreign embedding dispatches.
	path2, _ := writeProbeCfg(t, base)
	hits = nil
	p2 := &pluginState{cfg: Config{
		ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:   []string{"ProvA67"},
		ModelsPaths: map[string]string{"ProvA67": "/v1/models"},
	}}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	if len(hits) == 0 {
		t.Fatal("clean-path control dispatched nothing")
	}
}

// A2: one malformed escape elsewhere must not disable detection of
// a valid encoded credential in a persisted scalar.
func TestR67PartialDecodeDetection(t *testing.T) {
	key := "k6/5 sec+ret"
	encoded := "k6%2F5%20sec%2Bret"
	value := "Model " + encoded + " tail %zz" // malformed escape AFTER
	if scrubScalar(value, []string{key}) != "" {
		t.Fatal("valid encoded credential must be scrubbed despite malformed escape elsewhere")
	}
	if containsAnySecret("prefix %zz "+encoded, []string{key}) != true {
		t.Fatal("containsAnySecret must detect partial decode")
	}
	// Clean metadata survives.
	if scrubScalar("Model clean-name", []string{key}) != "Model clean-name" {
		t.Fatal("clean value must survive")
	}
	// End-to-end: upstream smuggles encoded key with trailing bad escape.
	srv := nsrvT(t, func(w hw, r *http.Request) {
		body := `{"data":[{"id":"auto/model-a","display_name":"` + encoded + ` %zz","max_context_length":1000}]}`
		w.Header().Set("Content-Type", "application/json")
		wb(w, body)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov67\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + key + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if strings.Contains(string(rd(path)), encoded) {
		t.Fatal("encoded credential persisted in config")
	}
	for _, s := range []string{rep.Error, rep.Backup} {
		if strings.Contains(s, encoded) || strings.Contains(s, key) {
			t.Fatalf("credential persisted in report: %q", s)
		}
	}
}

// A3: management views mask encoded credentials in provider names
// and path segments; clean controls stay visible.
func TestR67ManagementViewsEncoded(t *testing.T) {
	key := "mgmt67secret"
	enc := url.PathEscape(key)
	// maskViewName masks an embedded encoded spelling.
	if got := maskViewName("prov-"+enc+"-x", []string{key}); got != "***" {
		t.Fatalf("encoded name not masked: %q", got)
	}
	if got := maskViewName("cleanprovider", []string{key}); got == "***" {
		t.Fatalf("clean name must stay visible: %q", got)
	}
	// redactPathKnown masks a segment carrying the encoded spelling.
	red := redactPathKnown("/v1/"+enc+"/models", []string{key})
	if strings.Contains(red, enc) {
		t.Fatalf("encoded path segment not masked: %q", red)
	}
	clean := redactPathKnown("/v1/models", []string{key})
	if clean != "/v1/models" {
		t.Fatalf("clean path must stay visible: %q", clean)
	}
}

// B1: instrumented bound on work performed during suppression.
func TestR67BudgetInstrumented(t *testing.T) {
	keys := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		keys = append(keys, "b67"+strings.Repeat("y", i%9)+string(rune('a'+i%26)))
	}
	cand := "/" + strings.Repeat(strings.Join(keys, "-")+"-", 3) + "/models"
	done := make(chan bool, 1)
	go func() {
		done <- provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: keys[0]}}, cand, keys, nil)
	}()
	select {
	case owned := <-done:
		if owned {
			t.Fatal("adversarial attribution must refuse")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("attribution exceeded its work bound")
	}
}

// B2: appended extra bytes after restore are detected.
func TestR67RestoreExtraBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := []byte("config-version: 8\norig: keep67\n")
	partial := []byte("PARTIAL-67")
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
	prevClose := restoreCloseFn
	restoreCloseFn = func(fh *os.File) error {
		// Append EXTRA bytes to the same inode before close.
		af, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if af != nil {
			_, _ = af.Write([]byte("EXTRA"))
			_ = af.Close()
		}
		return fh.Close()
	}
	defer func() { restoreCloseFn = prevClose }()
	err := restoreOwned(path, orig, 0o600, res)
	if !errors.Is(err, errWriteRestoreUnverified) {
		t.Fatalf("restore_unverified expected, got: %v", err)
	}
}

// B3: restore_unverified is preserved through the run: typed error,
// stored outcome and operator-facing message.
func TestR67RestoreUnverifiedSurface(t *testing.T) {
	if got := writeOutcomeCode(errWriteRestoreUnverified); got != "restore_unverified" {
		t.Fatalf("outcome code: %q", got)
	}
	if sanitizeWriteError(errWriteRestoreUnverified) == "" ||
		strings.Contains(sanitizeWriteError(errWriteRestoreUnverified), "C:") {
		t.Fatalf("path-free recovery message expected: %q", sanitizeWriteError(errWriteRestoreUnverified))
	}
	typed := typedWriteError(ctxBG, errWriteRestoreUnverified)
	if !errors.Is(typed, errWriteRestoreUnverified) {
		t.Fatalf("typed error lost: %v", typed)
	}
}
