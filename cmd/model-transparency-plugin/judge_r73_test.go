package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-73 regressions.

func r73ProbeCfg(t *testing.T) (string, string) {
	t.Helper()
	srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "Clean73"))) })
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Prov73\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k73\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original73\n"
	path, _ := writeProbeCfg(t, content)
	return path, string(rd(path))
}

// A: backup removed during the FINAL live reread aborts with no backup
// claim and an untouched live file.
func TestR73BackupGoneDuringLiveReread(t *testing.T) {
	path, before := r73ProbeCfg(t)
	dir := filepath.Dir(path)
	prev := liveRecheckFn
	liveRecheckFn = func(f *os.File, buf []byte) (int, error) {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.bak-modeltransparency-*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		return io.ReadFull(io.NewSectionReader(f, 0, int64(len(buf))), buf)
	}
	defer func() { liveRecheckFn = prev }()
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

// B: cancellation during the final live reread → unchanged bytes, no
// write, no history.
func TestR73CancelDuringLiveReread(t *testing.T) {
	path, before := r73ProbeCfg(t)
	ctx, cancel := context.WithCancel(ctxBG)
	prev := liveRecheckFn
	liveRecheckFn = func(f *os.File, buf []byte) (int, error) {
		cancel()
		return io.ReadFull(io.NewSectionReader(f, 0, int64(len(buf))), buf)
	}
	defer func() { liveRecheckFn = prev }()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctx, syncOpts{})
	if rep.Written {
		t.Fatalf("cancelled run must not write: %+v", rep)
	}
	if string(rd(path)) != before {
		t.Fatal("live bytes must be unchanged")
	}
	if histData, errHist := os.ReadFile(path + ".model-transparency-history.json"); errHist == nil {
		if strings.Contains(string(histData), "Clean73") {
			t.Fatal("history must not record a cancelled write")
		}
	}
}

// B: same-inode append during the FINAL restore read is unverified.
func TestR73RestoreAppendDuringFinalRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := []byte("config-version: 8\norig: keep73\n")
	partial := []byte("PARTIAL-73")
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
	prev := restoreFinalReadFn
	restoreFinalReadFn = func(fh *os.File, b []byte) (int, error) {
		n, err := fh.ReadAt(b, 0)
		af, errA := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if errA == nil {
			_, _ = af.Write([]byte("LATE73"))
			_ = af.Close()
		}
		return n, err
	}
	defer func() { restoreFinalReadFn = prev }()
	err := restoreOwned(path, orig, 0o600, res)
	if err == nil {
		t.Fatal("same-inode append during final verification must be unverified")
	}
	if !strings.Contains(string(rd(path)), "LATE73") {
		t.Fatal("concurrent append must be preserved")
	}
}

// B: oversized Location and oversized pagination cursor refused before
// harvesting; destination never requested.
func TestR73OversizedLocationAndCursor(t *testing.T) {
	huge := strings.Repeat("h", maxAttribCandidate+10)
	var hits []string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits = append(hits, r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/v1/redir73") {
			w.Header().Set("Location", "/"+huge)
			w.WriteHeader(http.StatusFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/page73") {
			if r.URL.Query().Get("after") == "" {
				body := `{"data":[{"id":"auto/model-a"}],"has_more":true,"last_id":"` + huge + `"}`
				w.Header().Set("Content-Type", "application/json")
				wb(w, body)
				return
			}
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean73")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvR73\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kr73\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	for _, mp := range []string{"/v1/redir73", "/v1/page73"} {
		hits = nil
		p := &pluginState{cfg: Config{
			ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
			Providers:   []string{"ProvR73"},
			ModelsPaths: map[string]string{"ProvR73": mp},
		}}
		_, _ = p.runSync(ctxBG, syncOpts{})
		for _, h := range hits {
			if strings.Contains(h, huge[:30]) {
				t.Fatalf("oversized target fetched via %s", mp)
			}
		}
	}
}
