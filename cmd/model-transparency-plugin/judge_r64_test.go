package main

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-64 regressions.

// A4: redirect URL userinfo (which Go converts to Basic auth)
// must be rejected by the per-hop ownership policy.
func TestR64RedirectUserinfoRejected(t *testing.T) {
	var gotAuth []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if a := r.Header.Get("Authorization"); a != "" {
				gotAuth = append(gotAuth, a)
			}
		}
		if r.URL.Path == "/v1/redir" {
			w.Header().Set("Location", "http://u64:pass64secret@127.0.0.1:1/v1/models")
			w.WriteHeader(http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean64")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov64\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k64\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		ModelsPaths: map[string]string{"Prov64": "/v1/redir"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, a := range gotAuth {
		if strings.Contains(a, "pass64secret") || strings.Contains(a, "dTY0") {
			t.Fatalf("redirect userinfo credential dispatched: %q", a)
		}
	}
}

// B2: duplicate-name rows cannot borrow each other's URL-derived
// ownership through the per-hop policy.
func TestR64DuplicateRowProvenance(t *testing.T) {
	credB := "dup64secret"
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean64")))
	})
	// Row 1: clean base URL. Row 2 (same name): base URL embeds
	// B's credential. A redirect from row 1 toward the credential
	// path must not be authorized by row 2's URL forms.
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Dup64\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kdup64\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: Dup64\n          base-url: " + srv.URL + "/" + credB + "\n" +
		"          keys:\n            - api-key: \"kdup64b\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, h := range hits {
		if strings.Contains(h, credB) {
			t.Fatalf("duplicate-name row borrowed foreign URL ownership: %s", h)
		}
	}
}

// A2: escaped spelling of a foreign credential in a declared URL
// is filtered canonically (survives no filter, grants no
// ownership after decoding).
func TestR64CanonicalFilterEscapedForeign(t *testing.T) {
	foreign := "canon 64/secret"
	escaped := url.PathEscape(foreign) // %-spelling differs
	if escaped == foreign {
		t.Skip("no escaping difference")
	}
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean64")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA64\n          base-url: " + srv.URL + "/" + escaped + "\n" +
		"          keys:\n            - api-key: \"kA64\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB64\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + foreign + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvA64"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, h := range hits {
		if strings.Contains(h, escaped) || strings.Contains(h, foreign) {
			t.Fatalf("A dispatched to escaped foreign credential path: %s", h)
		}
	}
}

// A1/B1: Windows junction/symlink opens are refused at the handle,
// and pathname swap after open cannot redirect the write.
func TestR64ReparsePointOpenRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.yaml")
	if err := os.WriteFile(target, []byte("config-version: 8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.yaml")
	if err := os.Symlink(target, link); err != nil {
		// No symlink privilege: exercise the handle check with a
		// directory junction (also a reparse point).
		targetDir := filepath.Join(dir, "targetdir")
		_ = os.Mkdir(targetDir, 0o755)
		junction := filepath.Join(dir, "junction")
		outJ, _ := exec.Command("cmd", "/c", "mklink", "/J", junction, targetDir).CombinedOutput()
		if !strings.Contains(string(outJ), "Junction created") && !strings.Contains(string(outJ), "junction created") {
			t.Skipf("no reparse-point creation available: %v / %s", err, outJ)
		}
		if f, err := openNoBlockRead(junction); err == nil {
			_ = f.Close()
			t.Fatal("openNoBlockRead followed a junction")
		}
		return
	}
	if f, err := openNoBlockRead(link); err == nil {
		_ = f.Close()
		t.Fatal("openNoBlockRead followed a symlink")
	}
	if f, err := openNoBlockReadWrite(link, 0o600); err == nil {
		_ = f.Close()
		t.Fatal("openNoBlockReadWrite followed a symlink")
	}
	// Regular file still opens.
	f, err := openNoBlockRead(target)
	if err != nil {
		t.Fatalf("regular open failed: %v", err)
	}
	_ = f.Close()
}

// B3: bounded span work under adversarial repetition.
func TestR64SpanBudgetBounded(t *testing.T) {
	keys := []string{}
	for i := 0; i < 40; i++ {
		keys = append(keys, strings.Repeat("k", 3+i)+"64")
	}
	cand := "/" + strings.Repeat(strings.Join(keys, "-"), 60) + "/models"
	start := time.Now()
	_ = credentialComponents(cand, keys[:1], keys)
	if time.Since(start) > 15*time.Second {
		t.Fatalf("span attribution unbounded: %v", time.Since(start))
	}
	// Fail-closed: budget exhaustion refuses ownership.
	if provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: keys[0]}}, cand, keys[:1], keys) {
		t.Fatal("exhausted attribution must refuse ownership")
	}
}
