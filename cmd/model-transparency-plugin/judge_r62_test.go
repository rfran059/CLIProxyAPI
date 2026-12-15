package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-62 regressions.

// A1: override for an ABSENT provider is still a credential: a
// models path containing it must be refused for every present
// provider (attribution without ownership grant).
func TestR62AbsentProviderOverrideAttributed(t *testing.T) {
	ovrCred := "ghost62secret"
	var hits int
	var hitPaths []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		hitPaths = append(hitPaths, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean62")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Present62\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kpresent62\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys:            map[string]string{"Ghost62": ovrCred},
		UpstreamModelsPath: "/" + ovrCred + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, hp := range hitPaths {
		if strings.Contains(hp, ovrCred) {
			t.Fatalf("absent-provider override credential reached upstream: %s", hp)
		}
	}
}

// A2: independent occurrence of the shorter foreign credential in
// the same component (outside the longer credential's span) must
// still attribute and refuse.
func TestR62IndependentOccurrenceAttribution(t *testing.T) {
	short := "abc62short"
	long := "pre-" + short + "-post62long"
	var hitsB int
	var bPaths []string
	srvA := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean62"))) })
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		hitsB++
		bPaths = append(bPaths, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean62")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA62\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + long + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB62\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"" + short + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	// Component contains long (nested short inside it) PLUS an
	// independent short occurrence after a separator.
	comp := long + "-" + short
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/" + comp + "/models",
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	for _, bp := range bPaths {
		if strings.Contains(bp, comp) {
			t.Fatalf("B must never receive path with independent foreign occurrence: %s", bp)
		}
	}
	// A (owner of long) may fetch via clean fallback; assert no
	// credential path reached B. (A hits via fallback are fine.)
	_ = rep
	_ = hitsB
}

// A3: identical-bytes replacement between loadDoc and writeAt is
// refused (identity bound to loadDoc handle).
func TestR62LoadToWriteIdentityBinding(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean62"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Bind62\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbd62\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original62\n"
	path, _ := writeProbeCfg(t, content)
	origBytes := string(rd(path))
	replPath := filepath.Join(filepath.Dir(path), "ident62.yaml")
	if err := os.WriteFile(replPath, []byte(origBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	prevAfter := afterStage
	swap := func() {
		_ = os.Remove(path)
		_ = os.Link(replPath, path)
	}
	afterStage = swap
	defer func() { afterStage = prevAfter }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	done := make(chan *RunReport, 1)
	go func() {
		rep, _ := p.runSync(ctxBG, syncOpts{})
		done <- rep
	}()
	select {
	case rep := <-done:
		if rep.Written {
			t.Fatalf("identical replacement must not report success: %+v", rep)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("run blocked")
	}
	if string(rd(replPath)) != origBytes {
		t.Fatal("replacement file must be untouched")
	}
	if strings.Contains(string(rd(path)), "Clean62") {
		t.Fatal("live path must not receive the write")
	}
}

// B1: stable symlink config path is rejected before mutation.
func TestR62SymlinkConfigRejected(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.yaml")
	realBytes := "config-version: 8\n"
	if err := os.WriteFile(real, []byte(realBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := loadDoc(link); err == nil {
		t.Fatal("symlink config path must be rejected at load")
	}
	if string(rd(real)) != realBytes {
		t.Fatal("symlink target must be untouched")
	}
}
