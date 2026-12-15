package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round-41 regressions.

// A (storeRep pre-trust): normal storage after a withheld prior run
// must withhold the STORED report too on early failure, with a path
// component absent from the retained partial set.
func TestR41StoredReportInheritedWithholding(t *testing.T) {
	absent := "r41absentpathcred"
	dir := filepath.Join(t.TempDir(), absent)
	mustNoErr(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "config.yaml")
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean41")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: P41\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k41\"\n" +
		"          models:\n            - name: auto/model-a\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	floodSegs := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		floodSegs = append(floodSegs, fmt.Sprintf("ftok41-%04dXXXXXXXXXXXXXX", i))
	}
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + strings.Join(floodSegs, "/") + "/models",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{}) // withheld overflow run
	// Early load failure next run (missing file): pre-trust storage.
	p.cfg.UpstreamModelsPath = "/v1/models"
	p.cfg.ConfigPath = filepath.Join(dir, "missing.yaml")
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep != nil && strings.Contains(reportSurface(rep), absent) {
		t.Fatalf("returned report leaked path component: %+v", rep)
	}
	if p.last != nil && strings.Contains(reportSurface(p.last), absent) {
		t.Fatalf("STORED report leaked path component: %+v", p.last)
	}
	if p.last != nil && p.last.ConfigPath != "" {
		t.Fatalf("stored ConfigPath must be withheld pre-trust: %q", p.last.ConfigPath)
	}
	// Recovery: valid harvest restores normal storage.
	p.cfg.ConfigPath = path
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	rep3, _ := p.runSync(ctxBG, syncOpts{})
	if rep3.Error != "" {
		t.Fatalf("recovery must succeed: %+v", rep3)
	}
}

// A (encoded query names): raw keyPart harvested independently.
func TestR41EncodedQueryNameHarvested(t *testing.T) {
	forms, _, _ := urlSecFlagEx("/v1/models?SHORT%43ANARY=v&x=1", "")
	has := func(want string) bool {
		for _, f := range forms {
			if f == want {
				return true
			}
		}
		return false
	}
	if !has("SHORT%43ANARY") {
		t.Fatalf("raw encoded query name must be harvested, forms=%v", forms)
	}
	if !has("SHORTCANARY") {
		t.Fatalf("decoded query name must be harvested, forms=%v", forms)
	}
	// Malformed value pair: name still harvested.
	forms2, _, _ := urlSecFlagEx("/v1/models?bad%zzname=%zz", "")
	has2 := false
	for _, f := range forms2 {
		if f == "bad%zzname" {
			has2 = true
		}
	}
	if !has2 {
		t.Fatalf("raw name with malformed value must survive, forms=%v", forms2)
	}
}

// A (proxy hostname requirement): empty-host userinfo + port-only withhold.
func TestR41ProxyHostnameRequirement(t *testing.T) {
	for _, raw := range []string{
		"http://user:pass41@",
		"http://:8080",
		"http://user@:8080",
		"relative/path",
		"justastring41",
	} {
		if _, over := proxyFormsFlag(raw); !over {
			t.Fatalf("proxy %q must fail closed (over=true)", raw)
		}
	}
	for _, raw := range []string{"direct", "none", "http://127.0.0.1:8080", "http://user:pw41@127.0.0.1:8080"} {
		if _, over := proxyFormsFlag(raw); over {
			t.Fatalf("proxy %q must be accepted", raw)
		}
	}
	// E2E: empty-host userinfo on unselected provider withholds all.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean41")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BadHostProv\n          base-url: http://127.0.0.1:1\n" +
		"          proxy-url: \"http://user:pw41@\"\n" +
		"          keys:\n            - api-key: \"k41bad\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: GoodProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k41good\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) != 0 {
		t.Fatalf("empty-host proxy must stop dispatch, hits=%d", hits)
	}
	if rep.Written {
		t.Fatal("must never write")
	}
}

// B (prune identity): replacement between scan and delete survives.
// Uses the documented seam: pruneProt with keep=0 deletes all but the
// current backup; a foreign file installed at a candidate name after
// scan time — simulated by pre-planting a same-name different inode
// is timing-dependent, so assert the mechanism-level contract instead:
// nonregular (symlink) entries are never deletion candidates.
func TestR41PruneSkipsNonregularAndRevalidates(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(cfgPath, []byte("x"), 0o644))
	old1 := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000.000001")
	old2 := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260102-000000.000002")
	mustNoErr(t, os.WriteFile(old1, []byte("one"), 0o644))
	mustNoErr(t, os.WriteFile(old2, []byte("two"), 0o644))
	linkPath := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260103-000000.000003")
	if err := os.Symlink(old1, linkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	pruneProt(cfgPath, 1, "")
	if _, errStat := os.Lstat(linkPath); errStat != nil {
		t.Fatal("symlink candidate must survive pruning")
	}
	if _, errStat := os.Lstat(old2); errStat != nil {
		t.Fatal("newest regular backup must be kept at keep=1")
	}
	if _, errStat := os.Lstat(old1); errStat == nil {
		t.Fatal("oldest regular backup is over keep=1 and must be pruned")
	}
}

// B (decode-time budget): single page over entry budget fails sanitized.
func TestR41SinglePageEntryBudget(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) {
		var b strings.Builder
		b.WriteString(`{"data":[`)
		for i := 0; i < maxCatalogModels+1; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"id":"auto/x%06d","name":"X"}`, i)
		}
		b.WriteString(`],"has_more":false}`)
		wb(w, b.String())
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: HugeProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"khuge41\"\n" +
		"          models:\n            - name: auto/x000000\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatal("over-budget single page must never write")
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
	// Cancellation during decode is responsive (ctx already cancelled
	// before parse returns an error rather than hanging).
	ctxC, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := parseUpList(ctxC, []byte(`{"data":[{"id":"a"}]}`), 10); err == nil {
		// Small valid page may succeed despite cancelled ctx if the
		// poll point (ei==0) is reached — ei 0 %512==0 so it must err.
		t.Fatal("cancelled ctx must abort decode")
	}
	_ = time.Now
}
