package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-68 regressions.

// A1: a known credential whose encoded spelling spans several visible
// segments is masked wholly in both config views and the endpoint
// report; clean paths stay visible.
func TestR68MultiSegmentCredentialMasked(t *testing.T) {
	cred := "ms68/secret68"
	enc := url.PathEscape(cred) // ms68%2Fsecret68
	pathVal := "/v1/" + enc + "/models"
	cfg := Config{
		ConfigPath:         "/tmp/view68/config.yaml",
		BackupKeep:         10,
		APIKeys:            map[string]string{"P68": cred},
		UpstreamModelsPath: pathVal,
		ModelsPaths:        map[string]string{"P68": pathVal},
	}
	p := &pluginState{cfg: cfg, configYAML: []byte("api_keys:\n    P68: " + cred + "\n")}
	out := mustJSON(t, p.statusP())
	cfgOut := mustJSON(t, p.cfgPay())
	for _, surf := range []string{out, cfgOut, p.redactYAML()} {
		if strings.Contains(surf, enc) || strings.Contains(surf, cred) || strings.Contains(surf, "secret68") {
			t.Fatalf("multi-segment credential leaked into views:\n%s", surf)
		}
	}
	// Endpoint report surface.
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if strings.Contains(r.URL.Path, "secret68") {
			t.Errorf("credential path dispatched")
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean68")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P68\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"own68key\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	pRun := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: pathVal,
		APIKeys:            map[string]string{"Gone68": cred},
	}}
	rep, _ := pRun.runSync(ctxBG, syncOpts{})
	for _, pr := range rep.Providers {
		if strings.Contains(pr.Endpoint, enc) || strings.Contains(pr.Endpoint, "secret68") {
			t.Fatalf("endpoint report leaked credential: %q", pr.Endpoint)
		}
	}
	// Clean control visible.
	if got := redactPathKnown("/v1/models", []string{cred}); got != "/v1/models" {
		t.Fatalf("clean path must stay visible: %q", got)
	}
}

// A2: append to the same inode between snapshot and restore read is
// refused; pathname replacement during verification is unverified.
func TestR68RestoreInterleaving(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := []byte("config-version: 8\norig: keep68\n")
	partial := []byte("PARTIAL-68")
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
	// Append extra bytes to the SAME inode after the size snapshot.
	prevHook := restorePreReadFn
	restorePreReadFn = func() {
		af, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if af != nil {
			_, _ = af.Write([]byte("CONCURRENT-EDIT"))
			_ = af.Close()
		}
	}
	defer func() { restorePreReadFn = prevHook }()
	err := restoreOwned(path, orig, 0o600, res)
	if err == nil {
		t.Fatal("restore must refuse when the inode gained trailing data")
	}
	if !strings.Contains(string(rd(path)), "CONCURRENT-EDIT") {
		t.Fatal("concurrent edit must be preserved")
	}
	restorePreReadFn = prevHook
	// Pathname replacement during verification: verification opens the
	// path; swap before the final recheck via restoreVerifyHook.
	if err := os.WriteFile(path, partial, 0o600); err != nil {
		t.Fatal(err)
	}
	f2, _ := os.OpenFile(path, os.O_RDWR, 0o600)
	st2, _ := f2.Stat()
	id2 := fileIDHandle(f2)
	_ = f2.Close()
	res2 := writeResult{opened: true, truncated: true, wrote: int64(len(partial)), prefix: partial, id: id2, info: st2}
	detached := filepath.Join(dir, "detached68.yaml")
	prevHook2 := restoreVerifyHook
	restoreVerifyHook = func() {
		_ = os.Rename(path, detached)
		_ = os.WriteFile(path, []byte("config-version: 8\n"), 0o600)
	}
	defer func() { restoreVerifyHook = prevHook2 }()
	if err := restoreOwned(path, orig, 0o600, res2); !errors.Is(err, errWriteRestoreUnverified) {
		t.Fatalf("restore_unverified expected, got %v", err)
	}
}

// B1: the short-credential pass shares the ctx-aware budget and
// honours cancellation.
func TestR68ShortPassBudget(t *testing.T) {
	short := "zq"
	// Many own long forms + one foreign short key: adversarial size.
	forms := make([]string, 0, 2000)
	for i := 0; i < 2000; i++ {
		forms = append(forms, "longform"+strings.Repeat("a", i%13)+string(rune('a'+i%26)))
	}
	forms = append(forms, short)
	cand := "/" + strings.Repeat("axzq-", 500) + "/models"
	done := make(chan bool, 1)
	go func() {
		done <- provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: forms[0]}}, cand, forms, nil)
	}()
	select {
	case owned := <-done:
		if owned {
			t.Fatal("adversarial short pass must refuse")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("short pass unbounded")
	}
	cctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if provOwnsCredentialPathCtx(cctx, Config{}, "X", []provCred{{apiKey: "k"}}, "/v1/models", []string{"k"}, nil) {
		t.Fatal("cancelled run must refuse")
	}
}
