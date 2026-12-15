package main

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Round-55 regressions.

// A1: encoded allowlisted credential segment + neighboring
// segment requiring masking → neither form in diagnostics.
func TestR55EncodedAllowlistedSegmentMasked(t *testing.T) {
	// Credential whose decoded form is a catalog word ("models"),
	// percent-encoded in the endpoint; neighbor segment "zzz999"
	// forces heuristic masking in the same path.
	cred := "models"
	raw := "http://host/v1/%6dodels/zzz999"
	got := redactUSec(raw, cred)
	if strings.Contains(got, "%6dodels") || strings.Contains(got, "%256dodels") {
		t.Fatalf("encoded credential forms must not survive: %q", got)
	}
	if strings.Contains(got, "zzz999") {
		t.Fatalf("neighbor segment must be masked: %q", got)
	}
	// Through a failing upstream: returned + stored diagnostics.
	srv := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Enc55\n          base-url: \"" + srv.URL + "/v1/%6dodels/zzz999\"\n" +
		"          keys:\n            - api-key: \"models\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	joined := rep.Error
	for _, pr := range rep.Providers {
		joined += pr.UpstreamErr + pr.Endpoint
	}
	if strings.Contains(joined, "%6dodels") || strings.Contains(joined, "%256d") {
		t.Fatalf("encoded credential leaked in returned diagnostics: %q", joined)
	}
	p.mu.Lock()
	stored := p.last
	p.mu.Unlock()
	if stored != nil {
		s2 := stored.Error
		for _, pr := range stored.Providers {
			s2 += pr.UpstreamErr
		}
		if strings.Contains(s2, "%6dodels") {
			t.Fatalf("stored diagnostic leaked: %q", s2)
		}
	}
}

// B1: ambiguous cursor occurrences harvest; equivalent key
// encoding with single occurrence still exempts (page1→page2).
func TestR55CursorExemptionAmbiguity(t *testing.T) {
	// Direct harvester checks.
	set := newSens()
	forms, _, _ := urlSecFlagEx("/v1/models?after=x55&after=x55", "x55")
	accumSec(set, forms...)
	if !scrubberHas(set.list(), "x55") {
		t.Fatalf("repeated cursor occurrences must be harvested: %v", forms)
	}
	set2 := newSens()
	forms2, _, _ := urlSecFlagEx("/v1/models?%61fter=x55", "x55")
	accumSec(set2, forms2...)
	if scrubberHas(set2.list(), "x55") {
		t.Fatalf("single encoded-key occurrence must exempt: %v", forms2)
	}
	set3 := newSens()
	forms3, _, _ := urlSecFlagEx("/v1/models?after=x55&after=other55", "x55")
	accumSec(set3, forms3...)
	if !scrubberHas(set3.list(), "x55") {
		t.Fatalf("conflicting cursor occurrences must harvest: %v", forms3)
	}
	// Page1→page2 flow with encoded key in redirect Location.
	cursorModel := "x55"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		after := r.URL.Query().Get("after")
		if after == cursorModel && r.URL.Path == "/v1/models-final" {
			wb(w, `{"data":[],"has_more":false}`)
			return
		}
		if after == cursorModel {
			http.Redirect(w, r, "/v1/models-final?%61fter="+cursorModel, http.StatusFound)
			return
		}
		wb(w, fmt.Sprintf(`{"data":[{"id":"%s","name":%q}],"has_more":true,"last_id":%q}`,
			cursorModel, "Cursor55 Display", cursorModel))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Page55\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k55p\"\n" +
		"          models:\n            - name: " + cursorModel + "\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Mode: "always",
		Fields: []string{"display-name"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	found := false
	for _, pr := range rep.Providers {
		if pr.Upstream >= 1 && pr.Matched >= 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("encoded-key cursor redirect must retain models: %+v err=%v", rep, errRun)
	}
	live := string(rd(path))
	if !strings.Contains(live, "display-name: Cursor55 Display") {
		t.Fatalf("encoded-key cursor redirect must keep model metadata: %s\n%+v err=%v", live, rep, errRun)
	}
	if !rep.Written {
		t.Fatalf("retained model must be written: %+v", rep)
	}
}

// B2: non-regular config path rejected promptly (no blocking read).
// Unix-only FIFO check via syscall is platform-specific; on Windows
// a directory path exercises the same guard.
func TestR55NonRegularConfigRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		p := &pluginState{cfg: Config{ConfigPath: t.TempDir(), BackupKeep: 10, Fields: allF, Mode: "always"}}
		done := make(chan error, 1)
		go func() {
			_, errRun := p.runSync(ctxBG, syncOpts{})
			done <- errRun
		}()
		select {
		case errRun := <-done:
			if errRun == nil {
				t.Fatal("directory config path must be rejected")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("non-regular config read blocked")
		}
		return
	}
	// Unix: FIFO must be rejected without blocking.
	dir := t.TempDir()
	fifo := dir + "/config.yaml"
	if err := mkFifo55(fifo); err != nil {
		t.Skipf("cannot create fifo: %v", err)
	}
	p := &pluginState{cfg: Config{ConfigPath: fifo, BackupKeep: 10, Fields: allF, Mode: "always"}}
	done := make(chan error, 1)
	go func() {
		_, errRun := p.runSync(ctxBG, syncOpts{})
		done <- errRun
	}()
	select {
	case errRun := <-done:
		if errRun == nil {
			t.Fatal("FIFO config path must be rejected")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("FIFO config read blocked")
	}
	_ = os.Args
}
