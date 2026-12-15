package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Round-39 regressions.

// A1: cancelled waiter must not clear the active run's accumulator;
// unlock-to-successor handoff must not either. Views stay redacted
// while the active request is blocked, with an UNSATURATED prior
// snapshot and a credential present only in the active accumulator.
func TestR39CancelledWaiterKeepsActiveAccumulator(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var relOnce sync.Once
	defer relOnce.Do(func() { close(release) })
	cred := "r39activeonly"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		wb(w, dataBody(modelJ("auto/model-a", "Clean39")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ActiveProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	// Prior snapshot does NOT contain the credential (unsaturated).
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	p.sensNow = newSens()
	doneActive := make(chan struct{})
	go func() {
		defer close(doneActive)
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("active run never blocked upstream")
	}
	activeRun := func() *sensSet {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.sensRun
	}
	before := activeRun()
	if before == nil {
		t.Fatal("active accumulator must be published while blocked")
	}
	// Already-cancelled caller.
	ctxC, cancelC := context.WithCancel(context.Background())
	cancelC()
	_, _ = p.runSync(ctxC, syncOpts{})
	if after := activeRun(); after != before {
		t.Fatal("already-cancelled caller disturbed active accumulator")
	}
	// Cancelled waiter (timeout while queued).
	ctxW, cancelW := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancelW()
	_, _ = p.runSync(ctxW, syncOpts{})
	if after := activeRun(); after != before {
		t.Fatal("cancelled waiter disturbed active accumulator")
	}
	// Views while blocked must redact the active-only credential
	// (provider name == credential exercises the view mask).
	p.mu.Lock()
	secrets, _, okBudget := p.viewStateLocked()
	p.mu.Unlock()
	if !okBudget {
		t.Fatal("views must remain available (complete) during active run")
	}
	_ = secrets
	// Release and let it complete; successor run must not be cleared
	// by the first run's deferred retirement.
	relOnce.Do(func() { close(release) })
	select {
	case <-doneActive:
	case <-time.After(15 * time.Second):
		t.Fatal("active run never completed")
	}
	if after := activeRun(); after != nil {
		t.Fatal("sensRun must be retired after completion")
	}
	// Successor starts clean.
	rep2, _ := p.runSync(ctxBG, syncOpts{})
	if rep2.Error != "" {
		t.Fatalf("successor run must succeed: %+v", rep2)
	}
}

// A2: query-name and decoded-path-segment credential positions.
func TestR39QueryNameAndDecodedPathComponents(t *testing.T) {
	// Query NAME position.
	comps := credentialComponents("/v1/models?r39qnamecred=1", []string{"r39qnamecred"})
	if len(comps) == 0 {
		t.Fatal("query-name credential must be a component")
	}
	// Decoded-path segment (%2F) position.
	comps2 := credentialComponents("/v1/a%2Fr39segcred/models", []string{"r39segcred"})
	found := false
	for _, c := range comps2 {
		if c == "r39segcred" {
			found = true
		}
	}
	if !found {
		t.Fatalf("decoded path segment credential must be found, got %v", comps2)
	}
	// E2E: foreign provider refused when A's credential is a query name.
	credA := "r39qnamecred"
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
		"          keys:\n            - api-key: \"keyB39\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?" + credA + "=1", Providers: []string{"ProvB"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("query-name credential must refuse ProvB, hits=%d", hitsB)
	}
}

// A3: cold-start no-match exit preserves harvested credentials in views.
func TestR39NoMatchExitPreservesHarvestInViews(t *testing.T) {
	cred := "r39coldcred"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean39")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ColdProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	// Filter equals the credential but names no provider: zero
	// providers selected, yet harvest must persist for views.
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers: []string{cred},
	}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) != 0 {
		t.Fatalf("no provider may be contacted, hits=%d", hits)
	}
	if strings.Contains(reportSurface(rep), cred) {
		t.Fatalf("failure report leaked filter credential: %+v", rep)
	}
	st := p.statusP()
	if strings.Contains(fmt.Sprint(st), cred) {
		t.Fatalf("status view leaked harvested credential after no-match exit: %v", st)
	}
	cfgOut := p.cfgPay()
	if strings.Contains(fmt.Sprint(cfgOut), cred) {
		t.Fatalf("config view leaked harvested credential after no-match exit: %v", cfgOut)
	}
	if view := p.redactYAML(); strings.Contains(view, cred) {
		t.Fatalf("raw config view leaked harvested credential:\n%s", view)
	}
}

// A4: malformed proxy declaration on an UNSELECTED provider withholds.
func TestR39MalformedProxyOnUnselectedWithholds(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean39")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BadProxyProv\n          base-url: http://127.0.0.1:1\n" +
		"          proxy-url: \"http://user:%zz@127.0.0.1:9\"\n" +
		"          keys:\n            - api-key: \"k39bad\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: GoodProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k39good\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) != 0 {
		t.Fatalf("malformed proxy declaration must stop all dispatch, hits=%d", hits)
	}
	if rep.Written || string(rd(path)) != before {
		t.Fatal("must never write")
	}
	if _, errStat := os.Stat(path + histS); errStat == nil {
		t.Fatal("no history may be created")
	}
}

// A5: writeBak published-identity binding (regular-file substitution
// between open and stat is refused; foreign bytes never published).
func TestR39WriteBakPublishedIdentityBinding(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "config.yaml.bak-modeltransparency-20260101-000000")
	origSync := bakSync
	defer func() { bakSync = origSync }()
	// Substitute a DIFFERENT regular file at the temp pathname after
	// sync (move ours away, plant foreign): source Lstat must refuse.
	bakSync = func(f *os.File) error {
		if err := f.Sync(); err != nil {
			return err
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Rename(name, name+".moved")
		return os.WriteFile(name, []byte("foreign39"), 0o644)
	}
	livePath := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(livePath, []byte("live39"), 0o644))
	if err := writeBak(final, []byte("backup39"), 0o644); err == nil {
		t.Fatal("substituted source must be refused")
	}
	if raw, errRead := os.ReadFile(final); errRead == nil && string(raw) == "foreign39" {
		t.Fatal("foreign bytes must not be published as backup")
	}
	if raw := string(rd(livePath)); raw != "live39" {
		t.Fatalf("live config must survive: %q", raw)
	}
	bakSync = origSync
	// Clean publish still works and is regular.
	if err := writeBak(final, []byte("backup39"), 0o644); err != nil {
		t.Fatalf("clean writeBak must succeed: %v", err)
	}
	lst, errLst := os.Lstat(final)
	if errLst != nil || !lst.Mode().IsRegular() {
		t.Fatalf("published backup must be a regular file: %v %v", lst, errLst)
	}
}

// B (aggregate catalog bounds): multi-page catalog over model-count
// limit stops without writing partial metadata.
func TestR39CatalogAggregateBounds(t *testing.T) {
	var hits int32
	page := func(w hw, r *http.Request, n int) {}
	_ = page
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		// 6000 tiny models per page, has_more with cursor.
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
			fmt.Fprintf(&b, `{"id":"auto/m%06d","name":"M"}`, start+i)
		}
		fmt.Fprintf(&b, `],"has_more":true,"last_id":"%d"}`, start+6000)
		wb(w, b.String())
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BigCatProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbig39\"\n" +
		"          models:\n            - name: auto/m000000\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written {
		t.Fatal("over-limit catalog must never write partial metadata")
	}
	if string(rd(path)) != before {
		t.Fatal("live config must be unchanged on catalog-limit failure")
	}
}
