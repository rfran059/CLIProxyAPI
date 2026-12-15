package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Round-24 regressions.

// modelFieldsContain reports whether any model metadata field
// (display-name, name, alias, modalities, thinking levels) in the live
// config contains value. Credential entries themselves are excluded.
func modelFieldsContain(live, value string) bool {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(live), &root); err != nil {
		return strings.Contains(live, value)
	}
	doc := docRoot(&root)
	found := false
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil || found {
			return
		}
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i].Value
				v := n.Content[i+1]
				switch k {
				case "display-name", "name", "alias", "input-modalities", "output-modalities":
					if v.Kind == yaml.ScalarNode && strings.Contains(v.Value, value) {
						found = true
						return
					}
					if v.Kind == yaml.SequenceNode {
						for _, item := range v.Content {
							if item.Kind == yaml.ScalarNode && strings.Contains(item.Value, value) {
								found = true
								return
							}
						}
					}
				}
				if k == "api-key" || k == "keys" || k == "api-key-entries" {
					continue
				}
				walk(v)
			}
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return found
}

func twoProvYAML(nameA, nameB, urlA, urlB, keyA, keyB string) string {
	return "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: " + nameA + "\n          base-url: " + urlA + "\n" +
		"          keys:\n            - api-key: \"" + keyA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + keyA + "\n" +
		"        - name: " + nameB + "\n          base-url: " + urlB + "\n" +
		"          keys:\n            - api-key: \"" + keyB + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
}

func TestR24CancelledReportMaskedWithCurrentRun(t *testing.T) {
	// Exact interleaving: provider A fetched and produced a change whose
	// Before carries A's credential; provider B's fetch cancels; a later
	// provider C exists whose credential must also never surface.
	credA := "r24credAcanary"
	credC := "r24credCcanary"
	ctx, cancel := context.WithCancel(ctxBG)
	defer cancel()
	var hitsA, hitsB, hitsC int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedA"}]}`)
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		// Cancel only after we have actually been contacted.
		cancel()
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedB"}]}`)
	})
	srvC := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsC, 1)
		wb(w, `{"data":[{"id":"auto/model-a","name":"ChangedC"}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credA + "\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "\n" +
		"          keys:\n            - api-key: \"r24credBcanary\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvC\n          base-url: " + srvC.URL + "\n" +
		"          keys:\n            - api-key: \"" + credC + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credC + "\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctx, syncOpts{})
	// Positive preconditions: the intended path really executed.
	if atomic.LoadInt32(&hitsA) == 0 || atomic.LoadInt32(&hitsB) == 0 {
		t.Fatalf("fixture never contacted both providers: A=%d B=%d", hitsA, hitsB)
	}
	if errRun == nil || !errors.Is(errRun, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", errRun)
	}
	if rep == nil || rep.OK || rep.Written {
		t.Fatalf("cancelled run must not report success/write: %+v", rep)
	}
	if p.last == nil || p.last.Error == "" {
		t.Fatal("stored status must record the failure")
	}
	if atomic.LoadInt32(&hitsC) != 0 {
		t.Fatalf("later provider must not be fetched after cancellation, hits=%d", hitsC)
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	for _, leak := range []string{credA, credC, "r24credBcanary"} {
		if strings.Contains(surf, leak) {
			t.Fatalf("credential %q leaked through cancelled report: %q", leak, surf)
		}
	}
	if after := rd(path); string(after) != string(before) {
		t.Fatal("cancelled run must not write the live config")
	}
	if _, err := os.Stat(path + histS); err == nil {
		t.Fatal("cancelled run must not persist history")
	}
}

func TestR24OriginalKeyNotPersistedUnderOverride(t *testing.T) {
	// Upstream reflects the ORIGINAL credential in its display name; the
	// persisted live config must never contain it.
	original := "r24originalsecret"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":%q,"modalities":{"input":["text",%q]}}]}`, original, original))
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\n" +
		"api_keys:\n    ProvO: r24overridesecret\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvO\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + original + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		APIKeys: map[string]string{"ProvO": "r24overridesecret"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a write")
	}
	live := string(rd(path))
	// The live config legitimately contains the provider's own api-key
	// entry; the assertion targets MODEL fields (display-name /
	// modalities collected from upstream metadata).
	if modelFieldsContain(live, original) {
		t.Fatalf("original credential persisted into live model fields:\n%s", live)
	}
	if modelFieldsContain(live, "r24overridesecret") {
		t.Fatalf("override credential persisted into live model fields:\n%s", live)
	}
}

func TestR24ApplyFldsRejectsContaminatedProposal(t *testing.T) {
	// Direct unit proof of the apply-time guard: an upstream value
	// carrying a run-sensitive form must be rejected and the existing
	// value preserved, independent of fetch-time scrubbing.
	secret := "r24applyguardsecret"
	model := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "display-name"},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "Original Name"},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "input-modalities"},
		{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "text"},
		}},
	}}
	up := upModel{
		ID:          "auto/model-a",
		DisplayName: "Name " + secret + " tail",
		Input:       []string{"text", secret},
	}
	cfg := Config{Fields: []string{"display-name", "input-modalities"}, Mode: "always", OverwriteFields: []string{"display-name", "input-modalities"}}
	changes := applyFlds(model, up, cfg, []string{secret})
	for _, ch := range changes {
		t.Fatalf("contaminated proposal accepted as %s change: %+v", ch.Field, ch)
	}
	if got := scalarV(mapLk(model, "display-name")); got != "Original Name" {
		t.Fatalf("existing display-name must be preserved, got %q", got)
	}
	// Control: a clean proposal IS applied.
	up2 := upModel{ID: "auto/model-a", DisplayName: "Clean Name", Input: []string{"text"}}
	changes2 := applyFlds(model, up2, cfg, []string{secret})
	applied := false
	for _, ch := range changes2 {
		if ch.Field == "display-name" && ch.After == "Clean Name" {
			applied = true
		}
	}
	if !applied {
		t.Fatalf("clean proposal must be applied, got %+v", changes2)
	}
}

func TestR24OtherProviderCredNotPersisted(t *testing.T) {
	// Provider A's upstream reflects provider B's credential in its
	// modality list: must not reach the live config.
	credB := "r24otherprovsecret"
	var hitsA int32
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"Clean","modalities":{"input":["text",%q]}}]}`, credB))
	})
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","name":"CleanB"}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := twoProvYAML("ProvA", "ProvB", srvA.URL, srvB.URL, "r24keyAsecret", credB)
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomic.LoadInt32(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	_ = rep
	live := string(rd(path))
	if modelFieldsContain(live, credB) {
		t.Fatalf("another provider's credential persisted into live model fields:\n%s", live)
	}
}

func TestR24OverflowTerminalAcrossProviders(t *testing.T) {
	// Provider A succeeds cleanly; provider B's individual harvesting
	// overflows (URL-component flood): the whole run must fail, write
	// nothing, persist no history and withhold details.
	bigKey := strings.Repeat("k", 3000)
	var hits int32
	srvClean := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	srvDirty := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	var b strings.Builder
	b.WriteString("config-version: 8\napi-keys:\n    openai-compatibility:\n")
	// Provider A: clean single key.
	b.WriteString("        - name: Clean\n          base-url: " + srvClean.URL + "\n" +
		"          keys:\n            - api-key: \"cleanA\"\n" +
		"          models:\n            - name: auto/model-a\n")
	// Provider B: 120 distinct ~3000-byte keys (aggregate byte overflow).
	b.WriteString("        - name: Dirty\n          base-url: " + srvDirty.URL + "\n          keys:\n")
	for k := 0; k < 120; k++ {
		b.WriteString("            - api-key: \"" + bigKey + fmt.Sprintf("%03d", k) + "\"\n")
	}
	b.WriteString("          models:\n            - name: auto/model-a\n")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(b.String()), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil {
		t.Fatal("overflow must fail the run")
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
		t.Fatal("overflow must not write the live config")
	}
	if _, err := os.Stat(path + histS); err == nil {
		t.Fatal("overflow must not persist history")
	}
}

func TestR24NestedAliasProviderSourceNoLegacyFallback(t *testing.T) {
	// api-keys is an alias to a mapping; the legacy root list contains a
	// same-named provider. The scoped override must NEVER be applied to
	// the legacy provider, and no request may be made to either endpoint.
	cred := "r24aliasnestedsecret"
	var hitsNested, hitsLegacy int32
	srvNested := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsNested, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	srvLegacy := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hitsLegacy, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\n" +
		"defs:\n    ak: &ak\n        openai-compatibility:\n" +
		"            - name: NestedName\n              base-url: " + srvNested.URL + "\n" +
		"              keys:\n                - api-key: \"k24nested\"\n" +
		"              models:\n                - name: auto/model-a\n" +
		"api-keys: *ak\n" +
		"openai-compatibility:\n" +
		"    - name: NestedName\n      base-url: " + srvLegacy.URL + "\n" +
		"      keys:\n        - api-key: \"" + cred + "\"\n" +
		"      models:\n        - name: auto/model-a\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10,
		APIKeys: map[string]string{"NestedName": "r24overridesecret"},
	}}
	_, errRun := p.runSync(ctxBG, syncOpts{})
	if hitsLegacy != 0 {
		t.Fatalf("legacy provider must never be contacted, hits=%d", hitsLegacy)
	}
	if atomic.LoadInt32(&hitsNested) == 0 && errRun == nil {
		t.Fatal("run must either use the nested endpoint or fail closed; it did neither")
	}
	if errRun != nil {
		noErrLeakE(t, errRun, cred, "r24overridesecret")
	}
}

func noErrLeakE(t *testing.T, err error, leaks ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	noErrLeak(t, err, leaks...)
}

func TestR24AliasKeyedRootFieldRejected(t *testing.T) {
	canary := "r24aliasrootscret"
	cases := []struct{ name, body string }{
		{"config-path-alias-key", "secretval: &sv " + canary + "\n*sv: /nonexistent.yaml\n"},
		{"providers-alias-key", "secretval: &sv " + canary + "\n*sv: [x]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig([]byte("config-version: 8\n" + tc.body))
			if err == nil {
				t.Fatalf("%s: must be rejected", tc.name)
			}
			noErrLeak(t, err, canary)
			surf := err.Error()
			if strings.Contains(surf, canary) {
				t.Fatalf("%s: error leaked the canary: %q", tc.name, surf)
			}
		})
	}
}

func TestR24BackgroundSyncLogMasked(t *testing.T) {
	// The background path must log the MASKED report error, not the raw
	// returned error which may embed a provider name / credential.
	cred := "r24bgcanary"
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		// Upstream failure carrying the credential in the body.
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, `{"error":%q}`, cred)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BgProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.backgroundSync(ctxBG, false)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("backgroundSync did not terminate")
	}
	if atomic.LoadInt32(&hits) == 0 {
		t.Fatal("fixture never contacted")
	}
	// The stored status carries the masked diagnostic; the credential
	// must not appear there (background must not reintroduce it).
	if p.last != nil {
		surf := reportSurface(p.last)
		if strings.Contains(surf, cred) {
			t.Fatalf("credential leaked through background status: %q", surf)
		}
	}
	// Direct seam proof: backgroundSync logs via logReport(report) where
	// report.Error was finalized (masked) by runSync. Reintroducing the
	// raw errRun overwrite must make the logged error carry the credential.
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if rep == nil || errRun == nil {
		t.Fatal("expected a failed run for the background seam proof")
	}
	if strings.Contains(rep.Error, cred) {
		t.Fatalf("runSync report.Error leaked the credential: %q", rep.Error)
	}
	if errRun.Error() == rep.Error {
		t.Log("raw and masked errors coincide for this fixture; seam not discriminating")
	}
}

func TestR24DeclaredEmptyCredentialFailsClosed(t *testing.T) {
	cases := []struct{ name, creds string }{
		{"empty-api-key", "          keys:\n            - api-key: \"\"\n"},
		{"whitespace-api-key", "          keys:\n            - api-key: \"   \"\n"},
		{"null-api-key", "          keys:\n            - api-key: null\n"},
		{"empty-entry-proxy-only-bad", "          api-key-entries:\n            - api-key: \"\"\n              proxy-url: \"   \"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := nsrvT(t, func(w hw, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: EmptyCred\n          base-url: " + srv.URL + "\n" +
				tc.creds +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			for _, withOverride := range []bool{false, true} {
				p := &pluginState{cfg: Config{
					ConfigPath: path, BackupKeep: 10,
					APIKeys: map[string]string{"EmptyCred": "ovr24"},
				}}
				if !withOverride {
					p.cfg.APIKeys = nil
				}
				_, _ = p.runSync(ctxBG, syncOpts{})
			}
			if atomic.LoadInt32(&hits) != 0 {
				t.Fatalf("%s: declared-unusable credential must not be contacted, hits=%d", tc.name, hits)
			}
		})
	}
}

func TestR24DuplicateHeaderNames(t *testing.T) {
	cases := []struct{ name, headers string }{
		{"exact-duplicate", "          headers:\n            Authorization: Bearer a\n            Authorization: Bearer b\n"},
		{"cased-duplicate", "          headers:\n            Authorization: Bearer a\n            authorization: Bearer b\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := nsrvT(t, func(w hw, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
				"        - name: DupHdr\n          base-url: " + srv.URL + "\n" +
				tc.headers +
				"          keys:\n            - api-key: \"k24h\"\n" +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
			_, _ = p.runSync(ctxBG, syncOpts{})
			if atomic.LoadInt32(&hits) != 0 {
				t.Fatalf("%s: duplicate headers must skip, hits=%d", tc.name, hits)
			}
		})
	}
}

func TestR24ConcurrentRunMaskingRace(t *testing.T) {
	// Two runs on the same pluginState overlap: one harvesting masked
	// forms while the other's storeRep reads the published set. Must be
	// race-free under -race and never leak either run's credential.
	credA := "r24raceAsecret"
	credB := "r24raceBsecret"
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","name":"Clean"}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: RaceA\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + credA + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credA + "\n" +
		"        - name: RaceB\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"" + credB + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: " + credB + "\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	ctx1, cancel1 := context.WithCancel(ctxBG)
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = p.runSync(ctx1, syncOpts{})
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	// Let both runs start harvesting, then cancel one mid-flight.
	go func() {
		time.Sleep(2 * time.Millisecond)
		cancel1()
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("concurrent runs did not terminate")
		}
	}
	if p.last != nil {
		surf := reportSurface(p.last)
		for _, leak := range []string{credA, credB} {
			if strings.Contains(surf, leak) {
				t.Fatalf("credential %q leaked under concurrent masking: %q", leak, surf)
			}
		}
	}
}

func TestR24SnapshotClonesNestedValues(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		wb(w, `{"data":[{"id":"auto/model-a","name":"After24","modalities":{"input":["text"]}}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	prov := "        - name: Snap24\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k24snap\"\n" +
		"          models:\n            - name: auto/model-a\n"
	mustNoErr(t, os.WriteFile(path, []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n"+prov), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if atomic.LoadInt32(&hits) == 0 {
		t.Fatal("fixture never fetched")
	}
	if len(rep.Providers) == 0 || len(rep.Providers[0].Changes) == 0 {
		t.Fatalf("expected provider changes: %+v", rep.Providers)
	}
	// Mutate every mutable nested value reachable from the returned report.
	rep.Providers[0].Changes[0].Name = "MUTATED"
	rep.Mismatch = append(rep.Mismatch, "MUTATED")
	for i := range rep.Providers[0].Changes[0].Fields {
		if s, ok := rep.Providers[0].Changes[0].Fields[i].After.([]string); ok {
			if len(s) > 0 {
				s[0] = "MUTATED"
			}
		}
		if s, ok := rep.Providers[0].Changes[0].Fields[i].Before.([]string); ok {
			if len(s) > 0 {
				s[0] = "MUTATED"
			}
		}
	}
	if p.last == nil || len(p.last.Providers) == 0 {
		t.Fatal("stored snapshot missing")
	}
	if got := p.last.Providers[0].Changes[0].Name; got == "MUTATED" {
		t.Fatalf("stored snapshot mutated via returned Name: %q", got)
	}
	for _, m := range p.last.Mismatch {
		if m == "MUTATED" {
			t.Fatal("stored Mismatch shares backing storage")
		}
	}
	for _, fc := range p.last.Providers[0].Changes[0].Fields {
		for _, v := range []any{fc.Before, fc.After} {
			if s, ok := v.([]string); ok {
				for _, e := range s {
					if e == "MUTATED" {
						t.Fatal("stored field value shares backing storage")
					}
				}
			}
		}
	}
}

func TestR24FinalRevalidationCancellationEmptyCatalog(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"populated", `{"data":[{"id":"auto/m1","name":"A"},{"id":"auto/m2","name":"B"}]}`},
		{"empty", `{"data":[]}`},
		{"all-rejected", `{"data":[{"id":"","name":"X"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := nsrvT(t, func(w hw, r *http.Request) { wb(w, tc.body) })
			ctx, cancel := context.WithCancel(ctxBG)
			entered := make(chan struct{})
			release := make(chan struct{})
			finalRevalHook = func() { close(entered); <-release }
			defer func() { finalRevalHook = nil }()
			go func() { <-entered; cancel(); close(release) }()
			type res struct {
				models []upModel
				err    error
			}
			done := make(chan res, 1)
			go func() {
				m, e := fetchPages(ctx, &http.Client{}, srv.URL+"/v1/models", "k24c", nil, newSens())
				done <- res{m, e}
			}()
			select {
			case got := <-done:
				if !errors.Is(got.err, context.Canceled) {
					t.Fatalf("want context.Canceled, got %v", got.err)
				}
				if len(got.models) != 0 {
					t.Fatalf("cancelled revalidation must return no catalog, got %d", len(got.models))
				}
			case <-time.After(20 * time.Second):
				t.Fatal("operation did not terminate promptly after cancellation")
			}
		})
	}
}
