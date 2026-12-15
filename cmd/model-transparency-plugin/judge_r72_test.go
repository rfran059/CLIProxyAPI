package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-72 regressions.

func r72ProbeCfg(t *testing.T) (string, string) {
	t.Helper()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean72"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov72\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k72\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original72\n"
	path, _ := writeProbeCfg(t, content)
	return path, string(rd(path))
}

// A1a: byte-identical REPLACEMENT (new inode) of the backup during the
// guard read aborts: identity, not just bytes, is required.
func TestR72BackupIdenticalReplacement(t *testing.T) {
	path, before := r72ProbeCfg(t)
	dir := filepath.Dir(path)
	prevRead := bakGuardReadFn
	bakGuardReadFn = func(f *os.File, want int64) ([]byte, error) {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
		for _, m := range matches {
			if data, err := os.ReadFile(m); err == nil {
				_ = os.Remove(m)
				_ = os.WriteFile(m, data, 0o600) // identical bytes, new inode
			}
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
		t.Fatalf("must not write on replaced backup: %+v", rep)
	}
	if rep.Backup != "" {
		t.Fatalf("must not claim backup: %q", rep.Backup)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched")
	}
}

// A1b: backup pathname naming the LIVE inode (hard link) aborts.
func TestR72BackupIsLiveInode(t *testing.T) {
	path, before := r72ProbeCfg(t)
	dir := filepath.Dir(path)
	prevHook := befGuard
	befGuard = func(stage string) {
		if stage == "post-backup" {
			matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
			for _, m := range matches {
				_ = os.Remove(m)
				_ = os.Link(path, m)
			}
		}
	}
	defer func() { befGuard = prevHook }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatalf("must not write when backup names the live inode: %+v", rep)
	}
	if rep.Backup != "" {
		t.Fatalf("must not claim backup: %q", rep.Backup)
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be untouched")
	}
}

// A2: a newer save to the live inode during the backup guard read is a
// conflict; the newer bytes stay intact.
func TestR72LiveEditDuringGuardRead(t *testing.T) {
	path, _ := r72ProbeCfg(t)
	prevRead := bakGuardReadFn
	bakGuardReadFn = func(f *os.File, want int64) ([]byte, error) {
		af, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = af.Write([]byte("# NEWER-SAVE"))
			_ = af.Close()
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
		t.Fatalf("must not overwrite a newer save: %+v", rep)
	}
	if !strings.Contains(string(rd(path)), "NEWER-SAVE") {
		t.Fatal("newer save must stay intact")
	}
}

// B1: pathname replaced during the FINAL restore read is unverified.
func TestR72RestoreReplaceDuringFinalRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := []byte("config-version: 8\norig: keep72\n")
	partial := []byte("PARTIAL-72")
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
	detached := filepath.Join(dir, "detached72.yaml")
	prevFinal := restoreFinalReadFn
	restoreFinalReadFn = func(fh *os.File, b []byte) (int, error) {
		n, err := fh.ReadAt(b, 0)
		_ = os.Rename(path, detached)
		_ = os.WriteFile(path, []byte("config-version: 8\n"), 0o600)
		return n, err
	}
	defer func() { restoreFinalReadFn = prevFinal }()
	err := restoreOwned(path, orig, 0o600, res)
	if !errors.Is(err, errWriteRestoreUnverified) {
		t.Fatalf("restore_unverified expected, got %v", err)
	}
}

// B2: oversized outbound URLs are refused before parsing/harvesting on
// the fetch path, and oversized redirect targets are never fetched.
func TestR72OversizedOutboundRefused(t *testing.T) {
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/v1/redir72") {
			w.Header().Set("Location", "/"+strings.Repeat("h", maxAttribCandidate+10))
			w.WriteHeader(http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean72")))
	})
	huge := strings.Repeat("s", maxAttribCandidate+10)
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvH72\n          base-url: " + srv.URL + "/" + huge + "\n" +
		"          keys:\n            - api-key: \"kh72\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvR72\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kr72\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:   []string{"ProvH72", "ProvR72"},
		ModelsPaths: map[string]string{"ProvR72": "/v1/redir72"},
	}}
	var charges int
	prevCharge := chargeProbe
	chargeProbe = func(n int) { charges += n }
	defer func() { chargeProbe = prevCharge }()
	_, _ = p.runSync(ctxBG, syncOpts{})
	for _, h := range hits {
		if strings.Contains(h, huge[:20]) || strings.Contains(h, strings.Repeat("h", 50)) {
			t.Fatalf("oversized destination fetched: %s", h[:40])
		}
	}
}
