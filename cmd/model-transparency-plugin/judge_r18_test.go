package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Round-18 regressions.

func TestR18RestoreLengthProof(t *testing.T) {
	// Longer prefix-preserving save after settlement: restoreOwned must
	// refuse via handle-size proof; the intervening bytes survive.
	path, cfg, doc, newRaw := wCfgFx(t)
	orig := rd(path)
	real := writeIPReal
	longer := append(append([]byte(nil), newRaw[:10]...), []byte("EXTRA")...)
	restoreSrc := restoreIP
	defer func() { restoreIP = restoreSrc }()
	var saved writeResult
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, errW := real(dst, data[:10], mode)
		saved = res
		stubResult = res
		if errW != nil {
			return errW
		}
		if errS := os.WriteFile(dst, longer, mode); errS != nil {
			return errS
		}
		return errors.New("injected failure after longer save")
	})()
	_, err := writeAt(ctxBG, cfg, doc, newRaw)
	if err == nil {
		t.Fatal("writeAt must surface the injected failure")
	}
	if got := rd(path); string(got) != string(longer) {
		t.Fatalf("longer intervening save clobbered: %q", got)
	}
	// Direct restore: size proof refuses even with matching prefix.
	if errR := restoreSrc(path, orig, 0o644, saved); errR == nil {
		t.Fatal("restoreOwned must refuse longer same-prefix save")
	}
	if got := rd(path); string(got) != string(longer) {
		t.Fatalf("direct restore clobbered longer save: %q", got)
	}
	// Zero-byte provenance + nonempty intervening content: size!=0 refuses.
	path2, _, _, _ := wCfgFx(t)
	_ = path2
	res0 := writeResult{opened: true, truncated: true, wrote: 0, id: saved.id, info: saved.info}
	if errR := restoreSrc(path, orig, 0o644, res0); errR == nil {
		t.Fatal("restoreOwned must refuse nonempty file for zero-byte provenance")
	}
}

func TestR18DeepMergeUnresolvedSkips(t *testing.T) {
	// Anchor-free deep inline merge chain (>32 levels) hiding disabled:true.
	// Traversal exhausts → unresolved → provider skipped, zero requests.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, "x")
	})
	deep := "disabled: true"
	for i := 0; i < 40; i++ {
		deep = "<<: { " + deep + " }"
	}
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Deep\n" +
		"          base-url: " + srv.URL + "\n" +
		"          " + deep + "\n" +
		"          keys:\n            - api-key: \"key-18\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := t.TempDir() + "/config.yaml"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("deep merge lookup did not terminate")
	}
	if hits != 0 {
		t.Fatalf("unresolved disabled policy must skip provider, hits=%d", hits)
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("deep-merge case must leave config unchanged")
	}
	// Direct lookup: missing key in a cyclic graph reports unresolved.
	var cyc yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("&x\n<<: *x\n"), &cyc))
	_, unresolved := mapLkState(docRoot(&cyc), "absent-key")
	if !unresolved {
		t.Fatal("cyclic missing-key lookup must report unresolved")
	}
}

func TestR18SnipPlainBoundary(t *testing.T) {
	// Credential straddling the 64KiB plain-text cut, after leading
	// whitespace: no fragment of the credential may reach the snippet.
	secret := "boundaryAlphaSecret99"
	body := strings.Repeat(" ", 40000) + strings.Repeat("x", 25530) + secret + strings.Repeat("y", 5000)
	// secret starts at 40000+25530=65530, crosses 65536.
	if len(body) <= 65536 {
		t.Fatalf("fixture too short: %d", len(body))
	}
	got := redactSnip(ctxBG, []byte(body), secret)
	if got != snipSuppressed {
		t.Fatalf("boundary-straddling credential must suppress, got len=%d %q", len(got), got[:min(len(got), 80)])
	}
	if strings.Contains(got, secret) || strings.Contains(got, secret[:10]) {
		t.Fatal("credential fragment leaked through snip boundary")
	}
	// Control: same size, no boundary credential → plain path still applies
	// (suppressed only for JSON-like; plain oversized truncates safely when
	// no secret straddles — scrub must still remove interior secrets).
	body2 := strings.Repeat("z", 70000) + " " + secret
	got2 := redactSnip(ctxBG, []byte(body2), secret)
	if strings.Contains(got2, secret) {
		t.Fatalf("trailing credential survived plain scrub: %q", got2[:min(len(got2), 80)])
	}
}

func TestR18WhitespaceKeyEffectiveForm(t *testing.T) {
	// Quoted key with trailing whitespace: effective (trimmed) form is
	// what is sent AND harvested; reflected effective key scrubs.
	var gotAuth string
	var hits401 atomic.Int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if hits401.Add(1) == 1 {
			// Genuine 401: drain error path with reflected effective key.
			w.WriteHeader(401)
			wb(w, `{"error":"bad key wskey18alpha diag-marker-401"}`)
			return
		}
		// 200 leg: valid catalog reflecting the effective key in a
		// display name — scrub via harvesting must remove the model.
		wb(w, `{"data":[{"id":"auto/model-a","name":"wskey18alpha model"}]}`)
	})
	// Use 401 path via runSync: error surface must not contain the key.
	dir := t.TempDir()
	path := dir + "/config.yaml"
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\n"+
		"api-keys:\n    openai-compatibility:\n"+
		"        - name: WS\n"+
		"          base-url: "+srv.URL+"\n"+
		"          keys:\n            - api-key: \"wskey18alpha   \"\n"+
		"          models:\n            - name: auto/model-a\n"), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	_ = errRun
	if gotAuth != "Bearer wskey18alpha" {
		t.Fatalf("effective Authorization = %q, want trimmed", gotAuth)
	}
	surf := rep.Error
	for _, pr := range rep.Providers {
		surf += pr.Skipped + pr.UpstreamErr
	}
	if strings.Contains(surf, "wskey18alpha") {
		t.Fatalf("reflected effective key survived 401 path: %q", surf)
	}
	if !strings.Contains(surf, "diag-marker-401") {
		t.Fatalf("401 diagnostic marker must survive (nonsecret context): %q", surf)
	}
	// 200 catalog leg: reflection in a display name scrubs the model away.
	rep2, err2 := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, err2)
	if hits401.Load() < 2 {
		t.Fatalf("second (200) request never happened, hits=%d", hits401.Load())
	}
	if gotAuth != "Bearer wskey18alpha" {
		t.Fatalf("200-leg Authorization = %q, want trimmed effective key", gotAuth)
	}
	matched := false
	for _, pr := range rep2.Providers {
		if pr.Matched > 0 {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("200 catalog must match the configured model, rep=%+v", rep2)
	}
	surf2 := rep2.Error
	for _, pr := range rep2.Providers {
		surf2 += pr.Skipped + pr.UpstreamErr
	}
	if strings.Contains(surf2, "wskey18alpha") {
		t.Fatalf("reflected effective key survived 200 path: %q", surf2)
	}
	// Positive control: the 200 run reached the write path and applied a
	// clean display-name, while the reflected key is absent from every
	// model field. Structure is REQUIRED (not conditional).
	var root yaml.Node
	mustNoErr(t, yaml.Unmarshal(rd(path), &root))
	docN := docRoot(&root)
	provNode := mapLk(docN, "api-keys")
	if provNode == nil {
		t.Fatal("live config missing api-keys after 200 run")
	}
	oc := mapLk(provNode, "openai-compatibility")
	if oc == nil || oc.Kind != yaml.SequenceNode || len(oc.Content) == 0 {
		t.Fatal("live config missing provider after 200 run")
	}
	modelsNode := mapLk(oc.Content[0], "models")
	if modelsNode == nil || modelsNode.Kind != yaml.SequenceNode || len(modelsNode.Content) == 0 {
		t.Fatal("live config missing models after 200 run")
	}
	display := scalarV(mapLk(modelsNode.Content[0], "display-name"))
	if display == "" {
		t.Fatal("expected display-name applied from clean 200 catalog")
	}
	if strings.Contains(display, "wskey18alpha") {
		t.Fatalf("reflected key in applied display-name: %q", display)
	}
	nameFld := scalarV(mapLk(modelsNode.Content[0], "name"))
	if strings.Contains(nameFld, "wskey18alpha") {
		t.Fatalf("reflected key in model name field: %q", nameFld)
	}
}

func TestR18BaseFragmentAndAuthorityTable(t *testing.T) {
	bad := []struct{ base, path string }{
		{"https://api.example.com#", "/v1/models"},
		{"https://api.example.com?x=1", "/v1/models"},
		{"https://api.example.com/v1/user:pass@h", "/v1/models"},
		{"https://api.example.com", "/v1/https%3A%2F%2Fevil/models"},
		{"https://api.example.com", "/v1/https%3a//evil/models"},
	}
	for _, tc := range bad {
		if _, err := modelsURL(tc.base, tc.path); err == nil {
			t.Fatalf("modelsURL(%q,%q) must reject", tc.base, tc.path)
		}
	}
	good := []struct{ base, path string }{
		{"https://api.example.com", "/v1/models"},
		{"https://api.example.com/base", "/models"},
	}
	for _, tc := range good {
		if _, err := modelsURL(tc.base, tc.path); err != nil {
			t.Fatalf("modelsURL(%q,%q) must accept: %v", tc.base, tc.path, err)
		}
	}
}

func TestR18YAMLIntSemantics(t *testing.T) {
	cases := []struct {
		yaml string
		want int64
		ok   bool
	}{
		{"128000\n", 128000, true},
		{"128_000\n", 128000, true},
		{"0x20000\n", 131072, true},
		{"0o17\n", 15, true},
		{"017\n", 15, true},
		{"1.28e5\n", 128000, true},
		{"\"128000\"\n", 0, false},
		{"notanumber\n", 0, false},
		{"99999999999999999999999\n", 0, false},
	}
	for _, tc := range cases {
		var n yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte(tc.yaml), &n))
		got, ok := yamlIntValue(docRoot(&n))
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("yamlIntValue(%q) = %d,%v want %d,%v", tc.yaml, got, ok, tc.want, tc.ok)
		}
	}
}

func TestR18WriteDurabilitySeams(t *testing.T) {
	// bakSync failure aborts backup before any live write.
	path, cfg, doc, newRaw := wCfgFx(t)
	orig := rd(path)
	bakSyncSrc, bakCloseSrc := bakSync, bakClose
	bakSync = func(f *os.File) error { return errors.New("injected bak sync") }
	defer func() { bakSync = bakSyncSrc }()
	writeCalls := 0
	restoreIPSrc := restoreIP
	_ = restoreIPSrc
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		writeCalls++
		return nil
	})()
	_ = bakCloseSrc
	if _, err := writeAt(ctxBG, cfg, doc, newRaw); err == nil {
		t.Fatal("backup sync failure must abort")
	}
	if writeCalls != 0 {
		t.Fatalf("live write must not run after backup failure, calls=%d", writeCalls)
	}
	if got := rd(path); string(got) != string(orig) {
		t.Fatal("live file changed after backup sync failure")
	}
	bakSync = bakSyncSrc
	// bakClose failure also aborts.
	bakClose = func(f *os.File) error { _ = f.Close(); return errors.New("injected bak close") }
	defer func() { bakClose = bakCloseSrc }()
	if _, err := writeAt(ctxBG, cfg, doc, newRaw); err == nil {
		t.Fatal("backup close failure must abort")
	}
	bakClose = bakCloseSrc
	// dirSync failure (genuine) aborts; Windows errno-5 is tolerated.
	path2, cfg2, doc2, newRaw2 := wCfgFx(t)
	_ = path2
	dirSyncSrc := dirSync
	dirSync = func(f *os.File) error { return errors.New("injected dir sync") }
	defer func() { dirSync = dirSyncSrc }()
	if _, err := writeAt(ctxBG, cfg2, doc2, newRaw2); err == nil {
		t.Fatal("genuine dir sync failure must abort")
	}
	dirSync = dirSyncSrc
	// Pre-truncation cancellation at each guard stage: cancel fires from
	// the stage hook; writeAt must abort with context.Canceled, zero live
	// writes, live bytes unchanged.
	for _, stage := range []string{"post-backup", "post-staging", "post-final-hash"} {
		p3, cfg3, doc3, newRaw3 := wCfgFx(t)
		orig3 := rd(p3)
		befSrc := befGuard
		cctx, cancel := context.WithCancel(ctxBG)
		writeCalls3 := 0
		restoreSrc3 := restoreIP
		restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
			t.Errorf("restore must not run after cancellation at %s", stage)
			return nil
		}
		defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
			writeCalls3++
			return nil
		})()
		befGuard = func(s string) {
			if s == stage {
				cancel()
			}
		}
		_, errW3 := writeAt(cctx, cfg3, doc3, newRaw3)
		befGuard = befSrc
		restoreIP = restoreSrc3
		if !errors.Is(errW3, context.Canceled) {
			t.Fatalf("stage %s: want context.Canceled, got %v", stage, errW3)
		}
		if writeCalls3 != 0 {
			t.Fatalf("stage %s: live write ran after cancellation, calls=%d", stage, writeCalls3)
		}
		if got := rd(p3); string(got) != string(orig3) {
			t.Fatalf("stage %s: live bytes changed after cancellation", stage)
		}
	}
	// Cancelled context before write: live untouched, no backup write call.
	p4, cfg4, doc4, newRaw4 := wCfgFx(t)
	orig4 := rd(p4)
	cctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if _, err := writeAt(cctx, cfg4, doc4, newRaw4); err == nil {
		t.Fatal("cancelled ctx must abort write")
	}
	if got := rd(p4); string(got) != string(orig4) {
		t.Fatal("cancelled write changed live file")
	}
}
