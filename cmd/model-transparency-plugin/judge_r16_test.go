package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Round-16 regressions: opaque-base rejection, authority-shaped paths,
// top-level-string/BOM snip suppression, YAML alias/merge fail-closed,
// one identifier rule, proxy harvesting overflow, repeated-init retire,
// ownership legs (shorter independent save, unavailable identity).

func TestR16OpaqueBaseRejectedNoLeak(t *testing.T) {
	_, err := modelsURL("https:opaqueUser:opaquePassAlpha@host", "/v1/models")
	if err == nil {
		t.Fatal("opaque base must be rejected")
	}
	noErrLeak(t, err, "opaqueUser", "opaquePassAlpha", "opaque")
	if got := redactU("https:opaqueUser:opaquePassAlpha@host"); strings.Contains(got, "opaquePassAlpha") {
		t.Fatalf("redactU leaked opaque credential: %q", got)
	}
	if _, err2 := modelsURL("https://user:passAlpha@api.example.com", "/v1/models"); err2 == nil {
		t.Fatal("userinfo base must be rejected")
	}
	if _, err3 := modelsURL("ftp://api.example.com", "/v1/models"); err3 == nil {
		t.Fatal("ftp base must be rejected")
	}
}

func TestR16AuthorityShapedPathRejected(t *testing.T) {
	for _, p := range []string{
		"/v1/user16:pass16Alpha@host/models",
		"/https://evil.example/models",
		"/v1/%75ser16:pass16Alpha@host/models",
	} {
		if _, err := modelsURL("https://api.example.com", p); err == nil {
			t.Fatalf("authority-shaped path %q must be rejected", p)
		}
	}
	forms := urlSec("https://api.example.com/v1/u16user:u16passAlpha@h/models")
	if !hasStr(forms, "u16passAlpha") || !hasStr(forms, "u16user") {
		t.Fatalf("userinfo components not harvested separately: %v", forms)
	}
	snip := redactSnip(ctxBG, []byte(`{"e":"u16passAlpha"}`), forms...)
	if strings.Contains(snip, "u16passAlpha") {
		t.Fatalf("password-only reflection survived: %q", snip)
	}
}

func TestR16SnipTopLevelStringAndBOM(t *testing.T) {
	secret := "snipTopAlpha"
	big := `"` + strings.Repeat("x", 70000) + `\u0073nipTopAlpha"`
	if got := redactSnip(ctxBG, []byte(big), secret); got != snipSuppressed {
		t.Fatalf("oversized top-level string must suppress, got %q", got[:min(len(got), 60)])
	}
	bomBad := "\xef\xbb\xbf{\"e\":\"\\u0073nipTopAlpha\""
	if got := redactSnip(ctxBG, []byte(bomBad), secret); strings.Contains(got, "snipTopAlpha") || strings.Contains(got, "\\u0073") {
		t.Fatalf("BOM malformed JSON leaked: %q", got)
	}
	badStr := `"unterminated \u0073nipTopAlpha`
	if got := redactSnip(ctxBG, []byte(badStr), secret); strings.Contains(got, "snipTopAlpha") || strings.Contains(got, "\\u0073") {
		t.Fatalf("malformed top-level string leaked: %q", got)
	}
	// Whitespace BEFORE the BOM: normalization must still classify JSON-like.
	wsBom := "  \n	\xef\xbb\xbf{\"e\":\"\\u0073nipTopAlpha\""
	if got := redactSnip(ctxBG, []byte(wsBom), secret); strings.Contains(got, "snipTopAlpha") || strings.Contains(got, "\\u0073") {
		t.Fatalf("whitespace-before-BOM leaked: %q", got)
	}
	// Oversized whitespace-before-BOM too.
	wsBomBig := " \xef\xbb\xbf\"" + strings.Repeat("y", 70000) + `\u0073nipTopAlpha"`
	if got := redactSnip(ctxBG, []byte(wsBomBig), secret); strings.Contains(got, "snipTopAlpha") || strings.Contains(got, "\\u0073") {
		t.Fatalf("oversized whitespace-BOM leaked: %q", got[:min(len(got), 60)])
	}
}

func TestR16YAMLAliasMergeFailClosed(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	prov := func(extra string) string {
		return "api-keys:\n    openai-compatibility:\n" +
			"        - name: P\n" +
			"          base-url: " + srv.URL + "\n" + extra +
			"          keys:\n            - api-key: \"key-16\"\n" +
			"          models:\n            - name: auto/model-a\n"
	}
	runCase := func(name, content string) {
		mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
		before := rd(path)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
		rep, errRun := p.runSync(ctxBG, syncOpts{})
		mustNoErr(t, errRun)
		if hits != 0 {
			t.Fatalf("%s: provider must not be contacted, hits=%d", name, hits)
		}
		skipped := false
		for _, pr := range rep.Providers {
			if pr.Skipped != "" {
				skipped = true
			}
		}
		if !skipped {
			t.Fatalf("%s: expected a skipped provider report, got %+v", name, rep.Providers)
		}
		if after := rd(path); string(after) != string(before) {
			t.Fatalf("%s: config must be unchanged", name)
		}
	}
	// Alias-anchored disabled:true (a REAL alias reference).
	runCase("aliased-disabled",
		"config-version: 8\ndefs: &dis true\n"+
			prov("          disabled: *dis\n"))
	// Merge-key inherited disabled:true.
	runCase("merged-disabled",
		"config-version: 8\ndefs: &pdef\n    disabled: true\n"+
			prov("          <<: *pdef\n"))
	// y/Y boolean spellings (yaml.v3 bool semantics).
	runCase("disabled-y", prov("          disabled: y\n"))
	runCase("disabled-Y", prov("          disabled: Y\n"))
	// Cyclic self-merge: lookup must terminate promptly, zero requests.
	cyclic := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Cyc\n" +
		"          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"key-16\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"          <<: &selfref\n            <<: *selfref\n"
	cycDone := make(chan struct{})
	go func() {
		defer close(cycDone)
		mustNoErr(t, os.WriteFile(path, []byte(cyclic), 0o644))
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-cycDone:
	case <-time.After(20 * time.Second):
		t.Fatal("cyclic merge lookup did not terminate")
	}
	// Enabled control: a plain provider DOES fetch (harness sanity).
	control := prov("")
	mustNoErr(t, os.WriteFile(path, []byte(control), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if hits == 0 {
		t.Fatalf("enabled control must fetch, hits=0 rep=%+v", rep)
	}
}

func TestR16OneIdentifierRule(t *testing.T) {
	m := parseUpM(json.RawMessage(`{"name":"only-name"}`))
	if m.ID != "only-name" {
		t.Fatalf("name-only identifier = %q, want only-name", m.ID)
	}
	m2 := parseUpM(json.RawMessage(`{"id":"  ","name":"fallback-name"}`))
	if m2.ID != "fallback-name" {
		t.Fatalf("blank-id fallback = %q", m2.ID)
	}
	if _, err := parseUpList(context.Background(), []byte(`{"data":[{"name":"only-name"}]}`), -1); err != nil {
		t.Fatalf("name-only catalog must validate: %v", err)
	}
}

func TestR16ProxyOverflowTerminal(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("http://pxuser:pxpassAlpha@127.0.0.1:9")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&sb, "/seg%04d", i)
	}
	if _, over := proxyFormsFlag(sb.String()); !over {
		t.Fatal("proxyFormsFlag must report harvesting overflow")
	}
	// fetchAccum level: overflowing proxy first, usable direct cred second.
	// Required: terminal overflow, zero upstream requests, no models.
	var hits atomic.Int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits.Add(1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	creds := []provCred{
		{apiKey: "***", proxyURL: sb.String()},
		{apiKey: "***", proxyURL: "direct"},
	}
	models, errF := fetchAccum(ctxBG, Config{}, srv.URL, creds, nil, "/models", newSens())
	if !errors.Is(errF, errSensOverflow) {
		t.Fatalf("want terminal overflow, got err=%v models=%v", errF, models)
	}
	if len(models) != 0 {
		t.Fatalf("overflow must return no models, got %v", models)
	}
	if hits.Load() != 0 {
		t.Fatalf("direct credential must not be retried after overflow, hits=%d", hits.Load())
	}
	noErrLeak(t, errF, "pxpassAlpha", "goodkey16")
}

func TestR16OwnershipLegs(t *testing.T) {
	// (f) Same-identity shorter independent save: refused.
	path, cfg, doc, newRaw := wCfgFx(t)
	shorter := newRaw[:len(newRaw)/4]
	restoreSrc := restoreIP
	restoreCalls := 0
	restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
		restoreCalls++
		return restoreSrc(dst, orig, mode, res)
	}
	defer func() { restoreIP = restoreSrc }()
	real := writeIPReal
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, errW := real(dst, data[:len(data)/2], mode)
		stubResult = res
		if errW != nil {
			return errW
		}
		if errShort := os.WriteFile(dst, shorter, mode); errShort != nil {
			return errShort
		}
		return errors.New("injected failure after independent save")
	})()
	_, err := writeAt(ctxBG, cfg, doc, newRaw)
	if err == nil || !strings.Contains(err.Error(), "unproven") {
		t.Fatalf("shorter independent save must be refused, got: %v", err)
	}
	if restoreCalls != 0 {
		t.Fatalf("restore must not run for unproven ownership, calls=%d", restoreCalls)
	}
	if got := rd(path); string(got) != string(shorter) {
		t.Fatalf("independent save clobbered: %q", got)
	}
	// (g) Unavailable identity (empty id): refused even with exact bytes.
	_, cfg2, doc2, newRaw2 := wCfgFx(t)
	restoreCalls = 0
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, errW := real(dst, data[:5], mode)
		if errW != nil {
			return errW
		}
		res.id = "" // identity unavailable — provenance otherwise complete
		stubResult = res
		return errors.New("injected failure, no identity")
	})()
	_, err2 := writeAt(ctxBG, cfg2, doc2, newRaw2)
	if err2 == nil || !strings.Contains(err2.Error(), "unproven") {
		t.Fatalf("missing identity must be refused, got: %v", err2)
	}
	if restoreCalls != 0 {
		t.Fatalf("restore ran without identity evidence, calls=%d", restoreCalls)
	}
}
