package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Round-23 regressions.

func provYAML(name, url, key string) string {
	return "        - name: " + name + "\n" +
		"          base-url: " + url + "\n" +
		"          keys:\n            - api-key: \"" + key + "\"\n" +
		"          models:\n" +
		"            - name: auto/model-a\n" +
		"              display-name: " + key + "\n"
}

func TestR23CancelledReportMaskedWithCurrentRun(t *testing.T) {
	// Provider A's Before value carries A's credential; provider B's fetch
	// cancels. The cancellation exit must mask with THIS run's set.
	credA := "r23credAcanary"
	ctx, cancel := context.WithCancel(ctxBG)
	defer cancel()
	var mu sync.Mutex
	calls := 0
	srv := nsrvT(t, func(w hw, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedA"}]}`)
			return
		}
		// Second provider: cancel the run mid-fetch.
		cancel()
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedB"}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		provYAML("ProvA", srv.URL, credA) +
		provYAML("ProvB", srv.URL, "r23credBcanary")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctx, syncOpts{})
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, credA) {
		t.Fatalf("cancelled run leaked the first provider credential: %q", surf)
	}
	// History (if written) must be clean too.
	if raw, err := os.ReadFile(path + histS); err == nil && strings.Contains(string(raw), credA) {
		t.Fatalf("history leaked the credential: %s", string(raw))
	}
}

// reportSurface flattens every diagnostic surface of a report.
func reportSurface(r *RunReport) string {
	if r == nil {
		return ""
	}
	out := r.Error + r.ConfigPath + r.Backup
	for _, pr := range r.Providers {
		out += pr.Name + pr.Endpoint + pr.Skipped + pr.UpstreamErr + strings.Join(pr.BareEntries, ",") + strings.Join(pr.Unmatched, ",")
		for _, ch := range pr.Changes {
			out += ch.Name + ch.Alias
			for _, f := range ch.Fields {
				out += fieldString(f.Before) + fieldString(f.After)
			}
		}
	}
	return out + strings.Join(r.Warnings, " ")
}

func TestR23OriginalKeyMaskedUnderOverride(t *testing.T) {
	secret := "r23originalsecret"
	var srvURL string
	srv := nsrvT(t, func(w hw, r *http.Request) {
		if got := r.Header.Get("Authorization"); !strings.Contains(got, "r23overridesecret") {
			t.Errorf("override key not used on the wire: %q", got)
		}
		wb(w, `{"data":[{"id":"auto/model-a","name":"Overridden"}]}`)
	})
	srvURL = srv.URL
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\n" +
		"api_keys:\n    ProvO: r23overridesecret\n" +
		"api-keys:\n    openai-compatibility:\n" +
		provYAML("ProvO", srvURL, secret)
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys: map[string]string{"ProvO": "r23overridesecret"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a write")
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, secret) {
		t.Fatalf("overridden original credential leaked: %q", surf)
	}
	if raw, err := os.ReadFile(path + histS); err == nil && strings.Contains(string(raw), secret) {
		t.Fatalf("history leaked the overridden original credential: %s", string(raw))
	}
}

func TestR23AggregateOverflowWithholds(t *testing.T) {
	// Two providers individually within limits, together exceeding the
	// run-wide masking cap: no write, no details, no history.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	aggURL := srv.URL
	big := strings.Repeat("k", 3000)
	var b strings.Builder
	b.WriteString("config-version: 8\napi-keys:\n    openai-compatibility:\n")
	for p := 0; p < 2; p++ {
		b.WriteString("        - name: Agg" + itoa23(p) + "\n")
		b.WriteString("          base-url: " + aggURL + "\n")
		b.WriteString("          keys:\n")
		for k := 0; k < 60; k++ {
			b.WriteString("            - api-key: \"" + big + itoa23(p) + "_" + itoa23(k) + "\"\n")
		}
		b.WriteString("          models:\n            - name: auto/model-a\n")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(b.String()), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("aggregate overflow must fail the run")
	}
	if rep == nil || !strings.Contains(rep.Error, "diagnostics withheld") {
		t.Fatalf("expected withheld diagnostics, got %+v", rep)
	}
	if rep.Written || rep.OK {
		t.Fatalf("overflow must not report success: %+v", rep)
	}
	if len(rep.Providers) != 0 {
		t.Fatalf("overflow must withhold provider details, got %d", len(rep.Providers))
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("overflow must not write the config")
	}
	if _, err := os.Stat(path + histS); err == nil {
		t.Fatal("overflow must not persist history")
	}
}

func itoa23(i int) string { return strconv.Itoa(i) }

func TestR23AmbiguousRootAliasRejected(t *testing.T) {
	canary := "r23aliascanary"
	cases := []struct{ name, body string }{
		{"quoted-merge-root", "defs:\n    c: &c " + canary + "\n\"<<\": {ignored: 1}\nproviders: [*c]\n"},
		{"config-path-alias", "defs:\n    p: &p " + canary + "\nconfig_path: *p\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig([]byte("config-version: 8\n" + tc.body))
			if err == nil {
				t.Fatalf("%s: must be rejected", tc.name)
			}
			noErrLeak(t, err, canary)
		})
	}
}

func TestR23MalformedDisabledScalars(t *testing.T) {
	values := []string{"ture", "1", "0", " ", "\"\""}
	for _, incDisabled := range []bool{false, true} {
		for _, val := range values {
			var hits int
			srv := nsrvT(t, func(w hw, r *http.Request) {
				hits++
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: BadBool\n          base-url: " + srv.URL + "\n" +
				"          disabled: " + val + "\n" +
				"          keys:\n            - api-key: \"k23\"\n" +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, IncludeDisabled: incDisabled}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			if hits != 0 {
				t.Fatalf("disabled=%q include=%v: must not contact upstream, hits=%d", val, incDisabled, hits)
			}
		}
	}
}

func TestR23CredentialEntryShapesSkip(t *testing.T) {
	cases := []struct{ name, creds string }{
		{"mapping-without-key", "          keys:\n            - proxy-url: \"http://u:p@127.0.0.1:9\"\n"},
		{"entry-only-bad-proxy", "          api-key-entries:\n            - proxy-url: \"   \"\n"},
		{"both-collections", "          keys:\n            - api-key: \"k1\"\n          api-key-entries:\n            - api-key: \"k2\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int
			srv := nsrvT(t, func(w hw, r *http.Request) {
				hits++
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: CredShape\n          base-url: " + srv.URL + "\n" +
				tc.creds +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			if hits != 0 {
				t.Fatalf("%s: must skip, hits=%d", tc.name, hits)
			}
		})
	}
}

func TestR23MergeSourceDuplicateKeys(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	// The merge source repeats `disabled`, and the provider also states
	// disabled:false explicitly: precedence is undefined.
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: DupInSource\n          base-url: " + srv.URL + "\n" +
		"          disabled: false\n" +
		"          <<: {disabled: true, disabled: false}\n" +
		"          keys:\n            - api-key: \"k23dup\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if hits != 0 {
		t.Fatalf("duplicate keys in a merge source must fail closed, hits=%d", hits)
	}
}

func TestR23DuplicateProviderNameUnsafe(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: DupName\n          name: DupName\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k23nm\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if hits != 0 {
		t.Fatalf("duplicate identity keys must not be contacted, hits=%d", hits)
	}
	_ = rep
}

func TestR23SnapshotImmutable(t *testing.T) {
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, `{"data":[{"id":"auto/model-a","name":"After23"}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n"+
		provYAML("Snap", srv.URL, "k23snap")), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if hits == 0 {
		t.Fatal("fixture never fetched")
	}
	// Mutate the returned report; the stored snapshot must not change.
	if len(rep.Providers) == 0 || len(rep.Providers[0].Changes) == 0 {
		t.Fatalf("expected provider changes: %+v", rep.Providers)
	}
	want := rep.Providers[0].Changes[0].Name
	rep.Providers[0].Changes[0].Name = "MUTATED"
	rep.Warnings = append(rep.Warnings, "MUTATED")
	if got := p.last.Providers[0].Changes[0].Name; got != want {
		t.Fatalf("stored snapshot mutated: got %q want %q", got, want)
	}
	for _, wr := range p.last.Warnings {
		if wr == "MUTATED" {
			t.Fatal("stored warnings slice shares backing storage")
		}
	}
}

func TestR23DocPathNamesMergeRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\ndefs:\n    b: &b {x: /v1/a}\nmodels_paths:\n    <<: *b\n"), 0o644))
	doc, errLoad := loadDoc(path)
	if errLoad != nil {
		return // parse-level rejection is also fail-closed
	}
	if err := docPathNames(doc); err == nil {
		t.Fatal("merge directive in models_paths must be rejected")
	}
}

func TestR23HeaderPolicyFailClosed(t *testing.T) {
	cases := []struct{ name, headers string }{
		{"duplicate-casing", "          headers:\n            Authorization: Bearer a\n            authorization: Bearer b\n"},
		{"merge", "          headers:\n            <<: {X: y}\n"},
		{"alias-value", "          headers:\n            Authorization: *hv\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int
			srv := nsrvT(t, func(w hw, r *http.Request) {
				hits++
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\n" +
				"defs:\n    hv: &hv \"Bearer anchor\"\n" +
				"api-keys:\n    openai-compatibility:\n" +
				"        - name: Hdr\n          base-url: " + srv.URL + "\n" +
				tc.headers +
				"          keys:\n            - api-key: \"k23h\"\n" +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			if hits != 0 {
				t.Fatalf("%s: ambiguous headers must skip, hits=%d", tc.name, hits)
			}
		})
	}
}

func TestR23FinalRevalidationCancellationBarrier(t *testing.T) {
	// Deterministic: cancel WHILE the final revalidation phase is held.
	var page int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		page++
		wb(w, `{"data":[{"id":"auto/m1","name":"A"},{"id":"auto/m2","name":"B"}]}`)
	})
	ctx, cancel := context.WithCancel(ctxBG)
	entered := make(chan struct{})
	release := make(chan struct{})
	finalRevalHook = func() {
		close(entered)
		<-release
	}
	defer func() { finalRevalHook = nil }()
	go func() {
		<-entered
		cancel()
		close(release)
	}()
	start := time.Now()
	models, errF := fetchPages(ctx, &http.Client{}, srv.URL+"/v1/models", "k23c", nil, newSens())
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("cancellation not bounded: %v", elapsed)
	}
	if errF == nil || !strings.Contains(errF.Error(), "context canceled") {
		t.Fatalf("want context.Canceled, got %v", errF)
	}
	if len(models) != 0 {
		t.Fatalf("cancelled revalidation must return no catalog, got %d", len(models))
	}
}
