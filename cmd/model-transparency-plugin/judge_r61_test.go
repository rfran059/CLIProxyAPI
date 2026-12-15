package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-61 regressions.

// A1: plugin-level key override credential must not legitimize a
// foreign provider's base-url embedding it.
func TestR61KeyOverrideOwnership(t *testing.T) {
	ovrCred := "override61secret"
	var hitsA, hitsB int
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		hitsA++
		wb(w, dataBody(modelJ("auto/model-a", "Clean61")))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		hitsB++
		wb(w, dataBody(modelJ("auto/model-a", "Clean61")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA61\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"kA61\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB61\n          base-url: \"" + srvB.URL + "/v1/" + ovrCred + "\"\n" +
		"          keys:\n            - api-key: \"kB61\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys: map[string]string{"ProvA61": ovrCred},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if hitsB != 0 {
		t.Fatalf("B must refuse foreign override credential in base path, hits=%d", hitsB)
	}
	if hitsA == 0 {
		t.Fatal("override owner A control must sync")
	}
}

// A2: overlapping credentials — foreign credential CONTAINS the
// selected provider's shorter credential as substring; the longer
// credential-source form must still attribute and refuse B.
func TestR61OverlappingCredentialAttribution(t *testing.T) {
	short := "abc61"
	long := "xx" + short + "yy61long"
	var hitsA, hitsB int
	var bPaths []string
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		hitsA++
		wb(w, dataBody(modelJ("auto/model-a", "Clean61")))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		hitsB++
		bPaths = append(bPaths, r.URL.Path)
		wb(w, dataBody(modelJ("auto/model-a", "Clean61")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA61\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + long + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB61\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"" + short + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/" + long + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, bp := range bPaths {
		if strings.Contains(bp, long) {
			t.Fatalf("B must never receive the long foreign credential path: %s", bp)
		}
	}
	if hitsA == 0 {
		t.Fatal("owner A control must sync")
	}
	_ = hitsB
}

// A3a: same-content replacement before write open → identity
// mismatch refuses; neither file overwritten, no success.
func TestR61SameContentReplacementRefused(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean61"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Swap61\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kswap61\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original61\n"
	path, _ := writeProbeCfg(t, content)
	origBytes := string(rd(path))
	// Identical-content replacement file (different inode).
	replPath := filepath.Join(filepath.Dir(path), "samecontent61.yaml")
	if err := os.WriteFile(replPath, []byte(origBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	prevAfter := afterStage
	afterStage = func() {
		_ = os.Remove(path)
		_ = os.Link(replPath, path)
	}
	defer func() { afterStage = prevAfter }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("same-content replacement must not report success: %+v", rep)
	}
	if string(rd(replPath)) != origBytes {
		t.Fatalf("replacement file must be untouched:\n%s", rd(replPath))
	}
	if strings.Contains(string(rd(path)), "Clean61") {
		t.Fatal("replacement at live path must not receive the write")
	}
}
