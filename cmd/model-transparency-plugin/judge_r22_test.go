package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round-22 regressions.

func TestR22ReportAndHistoryMasked(t *testing.T) {
	// Existing display-name equals the provider's API key: the change's
	// Before value, the returned report, the stored report and the
	// persisted changelog must all be masked.
	secret := "f1livecanary22key"
	var srvURL string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","name":"NewName22","max_context_length":222}]}`)
	})
	srvURL = srv.URL
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: F1Prov\n" +
		"          base-url: " + srvURL + "\n" +
		"          keys:\n            - api-key: \"" + secret + "\"\n" +
		"          models:\n" +
		"            - name: auto/model-a\n" +
		"              display-name: " + secret + "\n" +
		"              max-context-length: 100\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a write so history is recorded")
	}
	surf := func(r *RunReport) string {
		if r == nil {
			return ""
		}
		out := r.Error
		for _, pr := range r.Providers {
			out += pr.Name + pr.Skipped + pr.UpstreamErr
			for _, ch := range pr.Changes {
				out += ch.Name + ch.Alias
				for _, f := range ch.Fields {
					out += fieldString(f.Before) + fieldString(f.After)
				}
			}
		}
		return out + strings.Join(r.Warnings, " ")
	}
	if strings.Contains(surf(rep), secret) {
		t.Fatalf("returned report leaked the credential in a field change: %q", surf(rep))
	}
	if strings.Contains(surf(p.last), secret) {
		t.Fatalf("stored report leaked the credential: %q", surf(p.last))
	}
	histPath := path + histS
	histRaw, errH := os.ReadFile(histPath)
	if errH != nil {
		t.Fatalf("history file not written: %v", errH)
	}
	if strings.Contains(string(histRaw), secret) {
		t.Fatalf("persisted changelog leaked the credential: %s", string(histRaw))
	}
	// The live config legitimately contains the key itself; assert the
	// change record survived with its credential-bearing side emptied.
	if !strings.Contains(string(histRaw), "NewName22") {
		t.Fatalf("history should retain the applied change, got %s", string(histRaw))
	}
}

func fieldString(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case []string:
		return strings.Join(typed, ",")
	default:
		return ""
	}
}

func TestR22ProvidersAliasRejectedAndMasked(t *testing.T) {
	canary := "f2provcanary22"
	// Alias in the providers list.
	content := "config-version: 8\n" +
		"defs:\n    c: &cred " + canary + "\n" +
		"providers: [*cred]\n"
	if _, err := parseConfig([]byte(content)); err == nil {
		t.Fatal("alias in providers must be rejected")
	} else {
		noErrLeak(t, err, canary)
	}
	// Alias inside an inline merge mapping under api_keys.
	content2 := "config-version: 8\n" +
		"defs:\n    base: &base {inner: 1}\n" +
		"api_keys:\n    prov: {<<: *base}\n"
	if _, err := parseConfig([]byte(content2)); err == nil {
		t.Fatal("alias inside a merge mapping must be rejected")
	}
	// Redacted views must mask credential-shaped provider names.
	cfg := Config{Providers: []string{"sk-live-" + canary}}
	if view := marshalView(cfg); strings.Contains(view, canary) {
		t.Fatalf("marshalView leaked the provider identity: %s", view)
	}
	if red := redactCfg(cfg); len(red.Providers) != 1 || strings.Contains(red.Providers[0], canary) {
		t.Fatalf("redactCfg leaked the provider identity: %+v", red.Providers)
	}
}

func TestR22MalformedCredentialEntriesSkip(t *testing.T) {
	// A scalar item inside api-key-entries is a malformed entry, not a
	// missing key: the provider must be skipped, never downgraded to a
	// keyless request.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: MalformedEntries\n" +
		"          base-url: " + srv.URL + "\n" +
		"          api-key-entries:\n            - \"notamapping\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if hits != 0 {
		t.Fatalf("malformed api-key-entries must skip, hits=%d", hits)
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("config must be unchanged")
	}
}

func TestR22IncludeDisabledDoesNotBypassUnresolved(t *testing.T) {
	// include_disabled authorizes KNOWN-disabled providers only; an
	// unresolved policy stays fail-closed.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: AmbiguousDisabled\n" +
		"          base-url: " + srv.URL + "\n" +
		"          disabled: [true]\n" +
		"          keys:\n            - api-key: \"key-22i\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, IncludeDisabled: true}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if hits != 0 {
		t.Fatalf("include_disabled must not authorize an unresolved policy, hits=%d", hits)
	}
	found := false
	for _, pr := range rep.Providers {
		if strings.Contains(pr.Skipped, "unresolved") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected an unresolved-policy skip, got %+v", rep.Providers)
	}
}

func TestR22NestedMergeSourcesValidated(t *testing.T) {
	cases := []struct{ name, merge string }{
		{"nested-malformed", "          <<: { <<: notamapping }\n"},
		{"nested-duplicate", "          <<: { <<: {a: 1}, <<: {b: 2} }\n"},
		{"nested-quoted", "          <<: { \"<<\": {disabled: true} }\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int
			srv := nsrvT(t, func(w hw, r *http.Request) {
				hits++
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\n" +
				"api-keys:\n    openai-compatibility:\n" +
				"        - name: NestedMerge\n" +
				"          base-url: " + srv.URL + "\n" +
				"          disabled: false\n" + tc.merge +
				"          keys:\n            - api-key: \"key-22n\"\n" +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
			_, errRun := p.runSync(ctxBG, syncOpts{})
			_ = errRun // ambiguous identity fails closed: the run may error
			if hits != 0 {
				t.Fatalf("%s: malformed nested merge must fail closed, hits=%d", tc.name, hits)
			}
		})
	}
}

func TestR22DocPathNamesFailsClosed(t *testing.T) {
	canary := "f5pathcanary22"
	cases := []struct{ name, body string }{
		{"sequence", "models_paths:\n    - a\n    - b\n"},
		{"alias-key", "defs:\n    k: &k " + canary + "\nmodels_paths:\n    *k: /v1/a\n"},
		{"duplicate", "models_paths:\n    Dup: /v1/a\n    Dup: /v1/b\n"},
		{"scalar", "models_paths: notamapping\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\n"+tc.body), 0o644))
			doc, errLoad := loadDoc(path)
			if errLoad != nil {
				// A parse-level rejection is also fail-closed.
				return
			}
			err := docPathNames(doc)
			if err == nil {
				t.Fatalf("%s: docPathNames must reject", tc.name)
			}
			noErrLeak(t, err, canary)
		})
	}
}

func TestR22DocPathNamesBlocksLiveFetch(t *testing.T) {
	// Sequence-valued models_paths in the LIVE document must stop the run
	// before any request, even though Config.ModelsPaths is empty.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"models_paths:\n    - /v1/a\n    - /v1/b\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: LiveSeq\n" +
		"          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"key-22d\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("sequence-valued models_paths must fail the run")
	}
	if hits != 0 {
		t.Fatalf("no request may be sent, hits=%d", hits)
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("config must be unchanged")
	}
}
