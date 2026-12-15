package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// Round-34 regressions.

// A (ownership equality): a bare models_paths value EQUAL to another
// provider's API key must refuse the non-owner; owner syncs.
func TestR34BareEqualForeignKeyRefused(t *testing.T) {
	credA := "r34barekeyA"
	var hitsA, hitsB int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, dataBody(modelJ("auto/model-a", "CleanA")))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB34\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		ModelsPaths: map[string]string{"ProvB": credA},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("B must never receive a path equal to A's key, hits=%d", hitsB)
	}
	// Owner control: A's own scoped path equal to its key syncs.
	p2 := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		ModelsPaths: map[string]string{"ProvA": credA},
		Providers:   []string{"ProvA"},
	}}
	_, _ = p2.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("owner A must sync with its own key path")
	}
}

// A (trailing-slash query + catalog-shaped query credential).
func TestR34TrailingSlashAndCatalogQueryCredential(t *testing.T) {
	credA := "models" // catalog-shaped, but A's actual credential
	var hitsB int32
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, dataBody(modelJ("auto/model-a", "CleanA")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB34q\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	for _, cand := range []string{
		"/v1/models?api_key=models/", // trailing slash after query value
		"/v1/models?api_key=models",
	} {
		atomic.StoreInt32(&hitsB, 0)
		comps := credentialComponents(cand, []string{credA})
		if len(comps) == 0 {
			t.Fatalf("candidate %q must yield credential components", cand)
		}
		p := &pluginState{cfg: Config{
			ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
			UpstreamModelsPath: cand,
		}}
		_, _ = p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hitsB) != 0 {
			t.Fatalf("B contacted with %q, hits=%d", cand, hitsB)
		}
	}
}

// A (shadowed scalar shorthand): inherited scalar entries harvested.
func TestR34ShadowedScalarShorthandHarvested(t *testing.T) {
	shadow := "r34scalarshadow"
	var hitsA int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, shadow))
	})
	content := "config-version: 8\n" +
		"defs:\n    base: &sbase34\n        keys: [\"" + shadow + "\"]\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA34\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original34\n" +
		"        - name: ProvShadow\n          <<: *sbase34\n          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            - api-key: \"explicit34\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{"ProvA"}, OverwriteFields: []string{"display-name"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a clean write (context-length)")
	}
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	live := string(rd(path))
	if strings.Contains(live, "R "+shadow+" E") {
		t.Fatalf("shadowed scalar credential persisted:\n%s", live)
	}
	if strings.Contains(reportSurface(rep)+reportSurface(p.last), shadow) {
		t.Fatal("shadowed scalar credential leaked into reports")
	}
	if strings.Contains(readHistJSON(t, path), shadow) {
		t.Fatal("shadowed scalar credential leaked into history")
	}
}

// A (snapshot lifecycle): rotating credentials across runs; overflow
// and incomplete recovery on the same instance.
func TestR34SnapshotLifecycleRecovery(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean34")))
	})
	mkContent := func(key string) string {
		return "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: RotProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"" + key + "\"\n" +
			"          models:\n            - name: auto/model-a\n"
	}
	path, _ := writeProbeCfg(t, mkContent("rotkey111"))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep1, _ := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, rep1err(rep1))
	// Rotate the credential in the document; second run must publish
	// the NEW set only (old form must not linger as 'foreign' noise,
	// and must be gone from the snapshot).
	mustNoErr(t, os.WriteFile(path, []byte(mkContent("rotkey222")), 0o644))
	rep2, _ := p.runSync(ctxBG, syncOpts{})
	if rep2.Error != "" {
		t.Fatalf("rotated run must be clean: %+v", rep2)
	}
	p.mu.Lock()
	forms := p.sensNow.list()
	p.mu.Unlock()
	has := func(s string) bool {
		for _, f := range forms {
			if f == s {
				return true
			}
		}
		return false
	}
	if !has("rotkey222") {
		t.Fatal("snapshot must contain the rotated credential")
	}
	if has("rotkey111") {
		t.Fatal("snapshot must drop the rotated-out credential (freshness)")
	}
	// Incomplete → valid recovery: poison with malformed collection,
	// then heal; the healed run must fetch, write (or no-op clean),
	// and agree across returned error / report / status.
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: RotProv\n          base-url: "+srv.URL+"\n          keys:\n            api-key: \"badshape\"\n          models:\n            - name: auto/model-a\n"), 0o644))
	repBad, _ := p.runSync(ctxBG, syncOpts{})
	if repBad.Error == "" {
		t.Fatal("malformed run must withhold (incomplete)")
	}
	mustNoErr(t, os.WriteFile(path, []byte(mkContent("rotkey222")), 0o644))
	rep3, err3 := p.runSync(ctxBG, syncOpts{})
	if err3 != nil || rep3.Error != "" {
		t.Fatalf("healed run must succeed cleanly: err=%v rep=%+v", err3, rep3)
	}
	if rep3.OK != true {
		t.Fatalf("healed report must be OK: %+v", rep3)
	}
	st := p.statusP()
	if errVal, _ := st["error"].(string); errVal != "" {
		t.Fatalf("stored status must agree after recovery: %v", st["error"])
	}
}

func rep1err(r *RunReport) error {
	if r != nil && r.Error != "" {
		return errors.New(r.Error)
	}
	return nil
}

// A (writeBak verification): changed temp pathname / wrong published
// contents fail closed; permissive mode never chmods the backup.
func TestR34WriteBakVerification(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000")
	origSync, origClose := bakSync, bakClose
	defer func() { bakSync, bakClose = origSync, origClose }()
	// Fault: sync rewrites the temp contents (simulating a changed
	// pathname/inode swap): verification by exact bytes must fail.
	bakSync = func(f *os.File) error {
		if err := f.Sync(); err != nil {
			return err
		}
		if err := f.Truncate(0); err != nil {
			return err
		}
		_, err := f.WriteAt([]byte("tampered"), 0)
		return err
	}
	if err := writeBak(final, []byte("original34"), 0o777); err == nil {
		t.Fatal("tampered backup must fail verification")
	}
	if _, errStat := os.Stat(final); !os.IsNotExist(errStat) {
		t.Fatalf("failed verification must remove the published file: %v", errStat)
	}
	bakSync = origSync
	// Clean publish: contents exact, permissions private (0600) even
	// when the source mode is permissive 0777.
	if err := writeBak(final, []byte("original34"), 0o777); err != nil {
		t.Fatalf("clean writeBak must succeed: %v", err)
	}
	info, errStat := os.Stat(final)
	if errStat != nil {
		t.Fatal(errStat)
	}
	if info.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows" {
		t.Fatalf("backup must stay private (0600), got %v", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(final)
	if string(raw) != "original34" {
		t.Fatalf("backup contents wrong: %q", string(raw))
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".bak-tmp-") {
			t.Fatalf("temp residue: %s", e.Name())
		}
	}
}

// B (redirect barrier): over-budget same-origin redirect chain is
// not followed after the barrier trips.
func TestR34RedirectOverflowBarrier(t *testing.T) {
	var hitsFinal int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		segs := make([]string, 0, 400)
		for i := 0; i < 400; i++ {
			segs = append(segs, fmt.Sprintf("rtok%04dXXXXXXXXXXXXXXXXXXXX", i))
		}
		w.Header().Set("Location", "/v1/"+strings.Join(segs, "/")+"/models")
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		atomicAdd(&hitsFinal)
		wb(w, dataBody(modelJ("auto/model-a", "Clean34")))
	})
	srv := nsrvT(t, func(w hw, r *http.Request) { mux.ServeHTTP(w, r) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: RedirProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kredir34\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatal("over-budget redirect must never write")
	}
	if atomicLoad(&hitsFinal) != 0 {
		t.Fatalf("redirected endpoint must receive zero requests, hits=%d", hitsFinal)
	}
}

// B (owner-scoped custom path): a provider-specific path whose
// segments are NOT declared credentials must sync normally.
func TestR34OwnerScopedCustomPathSyncs(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean34")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: OwnProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kown34\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		ModelsPaths: map[string]string{"OwnProv": "/tenant/catalog"},
		Providers:   []string{"OwnProv"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatalf("owner-scoped custom path must sync: %+v", rep)
	}
	if rep.Error != "" {
		t.Fatalf("owner-scoped run must be clean: %+v", rep)
	}
}
