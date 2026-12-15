package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Round-40 regressions.

// A1: foreign credential in provider B's BASE-URL path refuses dispatch.
func TestR40BasePathForeignCredentialRefused(t *testing.T) {
	credA := "r40basecred"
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
		"        - name: ProvB\n          base-url: \"" + srvB.URL + "/v1/" + credA + "\"\n" +
		"          keys:\n            - api-key: \"keyB40\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("B must refuse foreign credential in base path, hits=%d", hitsB)
	}
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("owner A control must sync")
	}
}

// A2: query-name credential harvested for redaction (reflected name masked).
func TestR40QueryNameHarvestedForRedaction(t *testing.T) {
	nameCred := "r40qnameharv"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, nameCred))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: QProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kq40\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original40\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?" + nameCred + "=x",
		Providers:          []string{"QProv"}, OverwriteFields: []string{"display-name"},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) == 0 {
		t.Fatal("provider never fetched (query-name path must still dispatch for owner)")
	}
	if strings.Contains(reportSurface(rep)+reportSurface(p.last), nameCred) {
		t.Fatal("query-name credential leaked into reports")
	}
	live := string(rd(path))
	if strings.Contains(live, "R "+nameCred+" E") {
		t.Fatalf("query-name credential persisted via reflection:\n%s", live)
	}
}

// A3: hostless/opaque proxy declarations on unselected provider withhold.
func TestR40HostlessProxyDeclarationsWithhold(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean40")))
	})
	cases := map[string]string{
		"hostless": "proxy-url: \"relative/path-no-host\"\n",
		"opaque":   "proxy-url: \"justastring40\"\n",
	}
	for name, decl := range cases {
		content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: BadProv\n          base-url: http://127.0.0.1:1\n          " + decl +
			"          keys:\n            - api-key: \"kbad40\"\n" +
			"          models:\n            - name: auto/model-a\n" +
			"        - name: GoodProv\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"kgood40\"\n" +
			"          models:\n            - name: auto/model-a\n"
		path, _ := writeProbeCfg(t, content)
		before := string(rd(path))
		atomic.StoreInt32(&hits, 0)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
		rep, _ := p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hits) != 0 {
			t.Fatalf("%s: must stop dispatch, hits=%d", name, hits)
		}
		if rep.Written || string(rd(path)) != before {
			t.Fatalf("%s: must never write", name)
		}
	}
	// direct/none keywords remain valid (no withholding).
	for _, kw := range []string{"direct", "none"} {
		content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: KwProv\n          base-url: " + srv.URL + "\n" +
			"          proxy-url: \"" + kw + "\"\n" +
			"          keys:\n            - api-key: \"kkw40\"\n" +
			"          models:\n            - name: auto/model-a\n"
		path, _ := writeProbeCfg(t, content)
		atomic.StoreInt32(&hits, 0)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
		rep, _ := p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hits) == 0 {
			t.Fatalf("%s keyword must remain usable: %+v", kw, rep)
		}
	}
}

// A6: prior withheld run + early load failure keeps inherited withholding
// on returned/stored reports; fresh-harvest success recovers.
func TestR40InheritedWithholdingOnEarlyFailure(t *testing.T) {
	cred := "r40earlycred"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean40")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Early40Prov\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	dir := filepath.Join(t.TempDir(), "r40miss-"+cred)
	mustNoErr(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	floodSegs := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		floodSegs = append(floodSegs, fmt.Sprintf("etok40-%04dXXXXXXXXXXXXXXXX", i))
	}
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/" + strings.Join(floodSegs, "/") + "/models",
	}}
	rep1, _ := p.runSync(ctxBG, syncOpts{})
	if rep1.Error == "" {
		t.Fatal("flooded run must withhold")
	}
	// Break the config (load failure on next run BEFORE harvest):
	// classification must honor inherited withholding, and the
	// sensitive directory component must not surface.
	mustNoErr(t, os.WriteFile(path, []byte("not: [valid\n"), 0o644))
	p.cfg.UpstreamModelsPath = "/v1/models"
	rep2, _ := p.runSync(ctxBG, syncOpts{})
	surf := reportSurface(rep2) + reportSurface(p.last)
	if strings.Contains(surf, cred) {
		t.Fatalf("early failure after withheld run leaked sensitive path component:\n%q", surf)
	}
	if rep2.ConfigPath != "" || (p.last != nil && p.last.ConfigPath != "") {
		t.Fatalf("inherited withholding must clear ConfigPath on early failure: ret=%q stored=%q", rep2.ConfigPath, p.last.ConfigPath)
	}
	// Recovery: valid config + clean harvest succeeds with views live.
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	rep3, _ := p.runSync(ctxBG, syncOpts{})
	if rep3.Error != "" {
		t.Fatalf("fresh-harvest recovery must succeed: %+v", rep3)
	}
	if atomicLoad(&hits) == 0 {
		t.Fatal("recovery run must fetch")
	}
	_ = context.Background
}

// B: duplicate-heavy catalog stops at aggregate ENTRY limit (no write).
func TestR40DuplicateHeavyCatalogStops(t *testing.T) {
	var hitsPages int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsPages)
		after := r.URL.Query().Get("after")
		start := 0
		if after != "" {
			fmt.Sscanf(after, "%d", &start)
		}
		var b strings.Builder
		b.WriteString(`{"data":[`)
		for i := 0; i < 6000; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`{"id":"auto/dup","name":"D"}`)
		}
		fmt.Fprintf(&b, `],"has_more":true,"last_id":"%d"}`, start+6000)
		wb(w, b.String())
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: DupProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kdup40\"\n" +
		"          models:\n            - name: auto/dup\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatal("duplicate-heavy catalog over entry limit must never write")
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged")
	}
	if atomicLoad(&hitsPages) == 0 {
		t.Fatal("server never hit (fixture broken)")
	}
}
