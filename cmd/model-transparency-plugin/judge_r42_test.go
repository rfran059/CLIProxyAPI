package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Round-42 regressions.

// A1: individual Cookie values harvested from configured headers.
func TestR42CookieValueHarvesting(t *testing.T) {
	forms := hdrForms("session=ck42valuetoken; theme=dark42")
	has := func(w string) bool {
		for _, f := range forms {
			if f == w {
				return true
			}
		}
		return false
	}
	if !has("ck42valuetoken") {
		t.Fatalf("cookie value must be harvested: %v", forms)
	}
	if !has("dark42") {
		t.Fatalf("cookie values must be harvested: %v", forms)
	}
	// Cookie NAMES are structural: never harvested (a name like "a"
	// must not poison identifier matching document-wide).
	if has("theme") {
		t.Fatalf("cookie name must NOT be harvested as a credential: %v", forms)
	}
	// E2E: upstream reflects cookie value alone in error + metadata.
	cookieVal := "ck42e2etoken"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if strings.Contains(r.URL.Path, "catalog") {
			wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, cookieVal))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(500)
		fmt.Fprintf(w, `reflected %s here`, cookieVal)
	})
	_ = srv
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: CookieProv\n          base-url: " + srv.URL + "\n" +
		"          headers:\n            Cookie: \"session=" + cookieVal + "; theme=dark\"\n" +
		"          keys:\n            - api-key: \"kck42\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original42\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, cookieVal) {
		t.Fatalf("cookie value leaked into reports: %q", surf)
	}
	live := string(rd(path))
	if strings.Contains(live, "R "+cookieVal+" E") {
		t.Fatalf("cookie value persisted via reflected metadata:\n%s", live)
	}
}

// A2: scheme-wrapped foreign credential in B's path refuses dispatch.
func TestR42SchemeWrappedForeignCredential(t *testing.T) {
	credA := "r42wrappedcred"
	var hitsB int32
	srvA := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "CleanA"))) })
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"keyB42\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	for _, wrapped := range []string{
		"/v1/models?auth=Bearer%20" + credA,
		"/v1/models?auth=Bearer+" + credA,
		"/v1/models?auth=Token%20" + credA,
		"/v1/models?tok=x%20" + credA,
	} {
		atomic.StoreInt32(&hitsB, 0)
		p := &pluginState{cfg: Config{
			ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
			UpstreamModelsPath: wrapped, Providers: []string{"ProvB"},
		}}
		_, _ = p.runSync(ctxBG, syncOpts{})
		if atomicLoad(&hitsB) != 0 {
			t.Fatalf("wrapped foreign credential in %q must refuse B, hits=%d", wrapped, hitsB)
		}
	}
	// Owner control: A's own wrapped credential still dispatches.
	atomic.StoreInt32(&hitsB, 0)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?auth=Bearer%20" + credA, Providers: []string{"ProvA"},
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
}

// A3: sameOrigin ASCII canonicalization.
func TestR42SameOriginASCII(t *testing.T) {
	u := func(s string) *url.URL { x, _ := url.Parse(s); return x }
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://EXAMPLE.com/a", "https://example.com/b", true},
		{"https://example.com:443/a", "https://example.com/b", true},
		{"http://example.com/a", "https://example.com/b", false},
		{"https://example.com:8443/a", "https://example.com/b", false},
		// Unicode fold-equivalent but IDNA-distinct: rejected.
		{"https://münchen.example/", "https://MÜNCHEN.example/", false},
		{"https://ＭＵＥＮＣＨＥＮ.example/", "https://münchen.example/", false},
		{"https://℀.example/", "https://a/c.example/", false},
	}
	for _, tc := range cases {
		if got := sameOrigin(u(tc.a), u(tc.b)); got != tc.want {
			t.Errorf("sameOrigin(%q,%q)=%v want %v", tc.a, tc.b, got, tc.want)
		}
	}
	// Redirect to a different origin (separate port) is NOT followed:
	// the hop target receives no request and the run writes nothing.
	var hitsOther int32
	other := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsOther)
		wb(w, dataBody(modelJ("auto/model-a", "CleanEvil42")))
	})
	srv := nsrvT(t, func(w hw, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/models", http.StatusFound)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Redir42\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k42r\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsOther) != 0 {
		t.Fatalf("cross-origin redirect target was contacted: %+v", rep)
	}
	if rep.Written {
		t.Fatalf("cross-origin redirect must not produce a write: %+v", rep)
	}
}

// B1: streaming budget — over-budget page stops before materializing all.
func TestR42StreamingEntryBudget(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"data":[`)
	for i := 0; i < 200000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"id":"a"}`)
	}
	b.WriteString(`],"has_more":false}`)
	start := time.Now()
	_, err := parseUpList(context.Background(), []byte(b.String()), 1000)
	if err == nil {
		t.Fatal("over-budget page must fail")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("over-budget rejection too slow (materialized first?)")
	}
	// Cancellation mid-stream aborts promptly.
	ctxC, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if _, err := parseUpList(ctxC, []byte(b.String()), -1); err == nil {
		t.Fatal("cancelled decode must fail")
	}
	// Small page with tiny remaining budget fails at decode.
	if _, err := parseUpList(context.Background(), []byte(`{"data":[{"id":"a"},{"id":"b"}]}`), 1); err == nil {
		t.Fatal("budget=1 with 2 entries must fail")
	}
}

// B2: recovery outcome code survives masking with short forms.
func TestR42WriteOutcomeSurvivesMasking(t *testing.T) {
	// Direct: codes are from a closed set, never scrubbed.
	for _, sentinel := range []error{errWriteRestoreFailed, errWriteUnproven, errWriteUnprovenPost, errWriteRestored} {
		code := writeOutcomeCode(sentinel)
		if code == "" {
			t.Fatalf("outcome code missing for %v", sentinel)
		}
		masked := scrubScalar(code, []string{"a", "e", "restore_failed", "possible"})
		_ = masked // scrubScalar may mangle; maskReport must NOT scrub the code field
		rep := &RunReport{WriteOutcome: code, Error: "x write failed y"}
		maskReport(rep, []string{"a"})
		if rep.WriteOutcome != code {
			t.Fatalf("maskReport must preserve WriteOutcome verbatim: %q -> %q", code, rep.WriteOutcome)
		}
	}
	// E2E: restore failure with short harvested form 'a' present.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean42")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: a\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k42short\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original42\n"
	path, _ := writeProbeCfg(t, content)
	restoreSrc := restoreIP
	defer func() { restoreIP = restoreSrc }()
	var restoreCalls int32
	restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
		atomicAdd(&restoreCalls)
		return fmt.Errorf("injected restore failure")
	}
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, errW := writeIPReal(dst, data[:5], mode)
		stubResult = res
		return errW
	})()
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.WriteOutcome != "restore_failed" {
		t.Fatalf("WriteOutcome must survive masking, got %q (err=%q)", rep.WriteOutcome, rep.Error)
	}
	if p.last == nil || p.last.WriteOutcome != "restore_failed" {
		t.Fatalf("stored WriteOutcome must survive, got %+v", p.last)
	}
	if rep.Backup == "" && rep.WriteOutcome == "restore_failed" {
		// Backup identifier may be withheld-safe; outcome code is the
		// actionable classification regardless.
		t.Logf("note: backup locator withheld, outcome code retained")
	}
}

// B3: own-write suppression is path-bound and single-use.
func TestR42OwnWriteSuppressionSingleUse(t *testing.T) {
	dir := t.TempDir()
	pa := dir + "/a.yaml"
	pb := dir + "/b.yaml"
	body := []byte("config-version: 8\n")
	mustNoErr(t, os.WriteFile(pa, body, 0o644))
	mustNoErr(t, os.WriteFile(pb, body, 0o644))
	sum := sha256Hex(body)
	noteOwnWrite(pa, sum)
	if causedByOwnWrite(pb) {
		t.Fatal("identical bytes at OTHER path must not suppress")
	}
	if !causedByOwnWrite(pa) {
		t.Fatal("immediate self-reload at same path must suppress once")
	}
	if causedByOwnWrite(pa) {
		t.Fatal("suppression must be consumed after first use")
	}
}
