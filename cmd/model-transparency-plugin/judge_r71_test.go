package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-71 regressions.

func r71ProbeCfg(t *testing.T) (string, string) {
	t.Helper()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean71"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov71\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k71\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original71\n"
	path, _ := writeProbeCfg(t, content)
	return path, string(rd(path))
}

// A1a: backup already gone before the initial verification → no
// retained-backup claim, live file untouched.
func TestR71BackupGoneBeforeVerify(t *testing.T) {
	path, before := r71ProbeCfg(t)
	dir := filepath.Dir(path)
	prevHook := befGuard
	befGuard = func(stage string) {
		if stage == "post-backup" {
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
		t.Fatalf("must not write: %+v", rep)
	}
	if rep.Backup != "" {
		t.Fatalf("must not claim backup: %q", rep.Backup)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched")
	}
}

// A1b: backup removed DURING the carried-handle read → abort before
// truncation, no retained-backup claim.
func TestR71BackupGoneDuringGuardRead(t *testing.T) {
	path, before := r71ProbeCfg(t)
	dir := filepath.Dir(path)
	prevRead := bakGuardReadFn
	bakGuardReadFn = func(f *os.File, want int64) ([]byte, error) {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		buf := make([]byte, want)
		n, err := io.ReadFull(f, buf)
		if err == io.ErrUnexpectedEOF || err == io.EOF {
			err = nil
		}
		return buf[:n], err
	}
	defer func() { bakGuardReadFn = prevRead }()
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

// B1: cancellation observed at the backup/mutation boundary → no
// truncation, no history.
func TestR71CancelAtBackupBoundary(t *testing.T) {
	path, before := r71ProbeCfg(t)
	ctx, cancel := context.WithCancel(ctxBG)
	prevRead := bakGuardReadFn
	bakGuardReadFn = func(f *os.File, want int64) ([]byte, error) {
		cancel()
		buf := make([]byte, want)
		n, err := io.ReadFull(f, buf)
		if err == io.ErrUnexpectedEOF || err == io.EOF {
			err = nil
		}
		return buf[:n], err
	}
	defer func() { bakGuardReadFn = prevRead }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctx, syncOpts{})
	if rep.Written {
		t.Fatalf("cancelled run must not write: %+v", rep)
	}
	if errRun == nil && !strings.Contains(rep.Error, "cancel") {
		t.Fatalf("cancelled status expected: %+v err=%v", rep, errRun)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched after cancellation")
	}
}

// B2: pathname replaced during post-write verification → unverified
// write with typed error, no history of the write.
func TestR71PostWriteReplaced(t *testing.T) {
	path, _ := r71ProbeCfg(t)
	prevPost := postHook
	postHook = func() {
		_ = os.Rename(path, path+".detached71")
		_ = os.WriteFile(path, []byte("config-version: 8\n"), 0o600)
	}
	defer func() { postHook = prevPost }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("replacement must not be reported Written: %+v", rep)
	}
	if !errors.Is(errRun, errWriteUnverifiedContent) {
		t.Fatalf("typed unverified error expected, got %v", errRun)
	}
	if rep.WriteOutcome != "unverified_write" {
		t.Fatalf("unverified_write outcome expected: %q", rep.WriteOutcome)
	}
	histPath := path + ".model-transparency-history.json"
	if histData, errHist := os.ReadFile(histPath); errHist == nil {
		if strings.Contains(string(histData), "Clean71") {
			t.Fatal("history must not record the unverified write")
		}
	}
}

// B3: refusal happens BEFORE an unaffordable scan (instrumented).
func TestR71RefusedBeforeScan(t *testing.T) {
	var scans int
	var charges int
	prevScan, prevCharge := scanProbe, chargeProbe
	scanProbe = func() { scans++ }
	chargeProbe = func(n int) { charges += n }
	defer func() { scanProbe, chargeProbe = prevScan, prevCharge }()
	// Candidate below the size cap but above the budget: the first
	// scan is unaffordable and must be rejected before running.
	cand := "/" + strings.Repeat("a", 210000) + "/kkk/models"
	if provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: "kkk"}}, cand, []string{"kkk"}, nil) {
		t.Fatal("oversized candidate must refuse")
	}
	if scans != 0 {
		t.Fatalf("no scan may run when unaffordable, ran %d", scans)
	}
	// Over the hard cap: refused before any parsing/charging.
	charges = 0
	over := "/" + strings.Repeat("a", maxAttribCandidate+10)
	if provOwnsCredentialPathCtx(ctxBG, Config{}, "X", []provCred{{apiKey: "k"}}, over, []string{"k"}, nil) {
		t.Fatal("over-cap candidate must refuse")
	}
	if charges != 0 {
		t.Fatalf("over-cap candidate must not be processed: %d charges", charges)
	}
}
