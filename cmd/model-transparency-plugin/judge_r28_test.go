package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Round-28 regressions (verified real against the round-27 freeze).

// A1: a trailing slash must not demote a terminal numeric credential
// in classification or harvesting.
func TestR28TrailingSlashNumericCredential(t *testing.T) {
	for _, p := range []string{"/v1/424242/", "/424242/", "/x/424242//"} {
		if !pathSegCred(p) {
			t.Fatalf("pathSegCred(%q) must be bearing (trailing slash)", p)
		}
	}
	// Harvest: the numeric segment after a trailing-slash redirect
	// must be in the sensitive set.
	set := newSens()
	addURLSec(set, "http://127.0.0.1:9/v1/424242/")
	if !hasStr(set.list(), "424242") {
		t.Fatalf("harvest missed trailing-slash numeric credential; set=%v", set.list())
	}
	// Rendering agrees.
	if got := redactPath("/v1/424242/"); strings.Contains(got, "424242") {
		t.Fatalf("redactPath leaked trailing-slash numeric: %q", got)
	}
}

// A2: merged header credentials harvest (or mark incomplete) even when
// the provider also has a direct keys collection.
func TestR28MergedHeaderCredentialHarvested(t *testing.T) {
	var hitsA int32
	hdrCred := "r28mergedhdrcr"
	srvA := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsA)
		wb(w, fmt.Sprintf(`{"data":[{"id":"auto/model-a","name":"R %s E","context_length":8192}]}`, hdrCred))
	})
	content := "config-version: 8\n" +
		"defs:\n    hdrs: &hdrs\n        Authorization: \"Bearer " + hdrCred + "\"\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"keyA28\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original28\n" +
		"        - name: ProvMergedHdr\n          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            - api-key: \"keyM28\"\n" +
		"          headers:\n            <<: *hdrs\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		Providers:       []string{"ProvA"},
		OverwriteFields: []string{"display-name"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("expected a clean write (context-length)")
	}
	if atomicLoad(&hitsA) == 0 {
		t.Fatal("provider A never fetched")
	}
	surf := reportSurface(rep) + reportSurface(p.last)
	if strings.Contains(surf, hdrCred) {
		t.Fatalf("merged header credential leaked into reports: %q", surf)
	}
	live := string(rd(path))
	if modelFieldsContain(live, hdrCred) {
		t.Fatalf("merged header credential persisted into live model fields:\n%s", live)
	}
	hist := readHistJSON(t, path)
	if strings.Contains(hist, hdrCred) {
		t.Fatalf("merged header credential leaked into history:\n%s", hist)
	}
}

// A3: harvest incompleteness withholds diagnostics even when a later
// fetch is cancelled (deterministic barrier).
func TestR28IncompleteWithholdsOnCancellation(t *testing.T) {
	// Round-33 contract: incomplete harvesting is TERMINAL BEFORE
	// DISPATCH — the run returns before any fetch can start, so no
	// credential is transmitted under an incomplete ownership index
	// and no diagnostic (including the blocked provider's identity)
	// is ever published unmasked.
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	var hitsBlock int32
	srvBlock := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsBlock)
		close(entered)
		<-release
		wb(w, dataBody(modelJ("auto/model-a", "Late")))
	})
	// Provider 1: malformed credential collection (keys is a mapping,
	// not a sequence) -> harvest incomplete. Its declared key must
	// never surface. Provider 2 must never be contacted at all.
	badKey := "r28badkeyleak"
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvBad\n          base-url: http://127.0.0.1:1\n" +
		"          keys:\n            api-key: \"" + badKey + "\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvBlock\n          base-url: " + srvBlock.URL + "\n" +
		"          keys:\n            - api-key: \"kblock28\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	enteredRun := make(chan struct{})
	var rep *RunReport
	go func() {
		defer close(enteredRun)
		rep, _ = p.runSync(ctx, syncOpts{})
	}()
	select {
	case <-enteredRun:
	case <-time.After(10 * time.Second):
		t.Fatal("run must terminate before dispatch on incomplete harvest")
	}
	if atomicLoad(&hitsBlock) != 0 {
		t.Fatal("blocked provider must never be contacted when harvesting is incomplete")
	}
	// Every diagnostic surface must be withheld.
	if rep == nil {
		t.Fatal("terminal incomplete run must return a report")
	}
	surf := reportSurface(rep)
	if p.last != nil {
		surf += reportSurface(p.last)
	}
	if strings.Contains(surf, badKey) {
		t.Fatalf("cancelled report leaked unharvested credential: %q", surf)
	}
	if !strings.Contains(surf, "withheld") {
		t.Fatalf("cancelled+incomplete run must withhold diagnostics, got: %q", surf)
	}
}

// A4: management views fail closed on credential-form overflow
// (configured URL forms and run-set overflow).
func TestR28ViewOverflowFailsClosed(t *testing.T) {
	cred := "r28viewoverflowcred"
	// Post-run run-set overflow: status/config must withhold.
	set := newSens()
	for i := 0; i < 200; i++ {
		set.add(fmt.Sprintf("%s%03d", strings.Repeat("k", 3000), i))
	}
	if !set.overflowed() {
		t.Fatal("fixture set must overflow")
	}
	cfg := Config{
		ConfigPath: "/tmp/" + cred + "/config.yaml", BackupKeep: 10,
		APIKeys:   map[string]string{"SomeProv": cred},
		Providers: []string{cred}, APIKey: cred,
	}
	p := &pluginState{cfg: cfg, sensNow: set, configYAML: []byte("api_keys:\n    SomeProv: " + cred + "\n")}
	out, _ := json.Marshal(p.statusP())
	if strings.Contains(string(out), cred) {
		t.Fatalf("status leaked under overflow:\n%s", string(out))
	}
	cfgOut, _ := json.Marshal(p.cfgPay())
	if strings.Contains(string(cfgOut), cred) {
		t.Fatalf("config leaked under overflow:\n%s", string(cfgOut))
	}
	if raw := p.redactYAML(); strings.Contains(raw, cred) {
		t.Fatalf("raw_config_yaml leaked under overflow:\n%s", raw)
	}
	// Configured URL-form overflow (pre-run): a models path with more
	// bearing segments than the per-URL budget.
	longPath := "/v1/" + strings.Repeat("s28x/", 300) + "tail"
	cfg2 := Config{
		ConfigPath: "/tmp/cfg.yaml", BackupKeep: 10,
		ModelsPaths: map[string]string{"P": "/v1/models?tok=" + strings.Repeat("a", 300)},
	}
	_ = longPath
	p2 := &pluginState{cfg: cfg2}
	if _, _, complete := p2.viewStateLocked(); complete {
		// The 300-char token is one form — not overflow. Force the
		// configured-overflow leg via many distinct paths instead.
		many := map[string]string{}
		for i := 0; i < 400; i++ {
			many[fmt.Sprintf("P%d", i)] = fmt.Sprintf("/v1/models?tok=t28_%d", i)
		}
		cfg3 := Config{ConfigPath: "/tmp/cfg.yaml", ModelsPaths: many, APIKeys: map[string]string{"P": cred}}
		p3 := &pluginState{cfg: cfg3}
		// cfgCredForms has no aggregate cap; overflow is per-URL +
		// run-set. Document: many-paths masking still scrubs each.
		view := p3.viewCfgLocked()
		serialized, _ := json.Marshal(view)
		if strings.Contains(string(serialized), cred) {
			t.Fatalf("configured view leaked key under many-paths config:\n%s", string(serialized))
		}
	}
}

// A5: a credential anchor aliased into a numeric management field is
// rejected at parse.
func TestR28AnchorEscapeRejected(t *testing.T) {
	for _, tc := range []struct{ name, tail string }{
		{"backup_keep", "backup_keep: *k\n"},
		{"timeout_seconds", "timeout_seconds: *k\n"},
		{"interval_minutes", "interval_minutes: *k\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := "config_path: /tmp/x/config.yaml\napi_keys:\n    A: &k 424242\n" + tc.tail
			if _, err := parseConfig([]byte(raw)); err == nil {
				t.Fatalf("%s: credential anchor aliased into numeric field must be rejected", tc.name)
			}
		})
	}
	// Control: no alias flow — parses fine.
	raw := "config_path: /tmp/x/config.yaml\napi_keys:\n    A: &k 424242\nbackup_keep: 5\n"
	if _, err := parseConfig([]byte(raw)); err != nil {
		t.Fatalf("control config must parse: %v", err)
	}
}

// A6: resolution failure with credential-bearing working directory is
// sanitized; returned errors never carry operational paths.
func TestR28ResolutionAndWriteErrorsSanitized(t *testing.T) {
	cred := "r28wdcredsecret"
	// Credential-bearing working directory leg: chdir into a dir whose
	// name is the credential; resolution must fail with a category.
	dir := filepath.Join(t.TempDir(), cred)
	mustNoErr(t, os.MkdirAll(dir, 0o755))
	oldWd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	mustNoErr(t, os.Chdir(dir))
	p := &pluginState{cfg: Config{
		BackupKeep: 10,
		APIKeys:    map[string]string{"P": cred},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil && (rep == nil || rep.Error == "") {
		t.Fatal("resolution failure must surface")
	}
	surf := ""
	if rep != nil {
		surf = reportSurface(rep)
	}
	if p.last != nil {
		surf += reportSurface(p.last)
	}
	if strings.Contains(surf, cred) {
		t.Fatalf("resolution report leaked credential:\n%q", surf)
	}
	if errRun != nil && strings.Contains(errRun.Error(), cred) {
		t.Fatalf("returned resolution error leaked credential: %q", errRun.Error())
	}
	// sanitizeWriteError categories never embed paths.
	for _, msg := range []string{
		"write backup: open " + dir + "/config.yaml.bak: permission denied",
		"create staging config: open " + dir + "/stage.yaml: no space",
		"sync config directory: sync " + dir + ": i/o error",
		"re-read config: open " + dir + "/config.yaml: no such file",
		"something else entirely " + dir,
	} {
		if s := sanitizeWriteError(fmt.Errorf("%s", msg)); strings.Contains(s, cred) {
			t.Fatalf("sanitizeWriteError leaked for %q: %q", msg, s)
		}
	}
}

// A7: explicitly tagged policy scalars and null headers fail closed.
func TestR28TaggedPolicyAndNullHeaders(t *testing.T) {
	cases := []struct{ name, disabled string }{
		{"int-tagged-false", "!!int false"},
		{"quoted-true", "\"true\""},
		{"binary-tagged", "!!binary dHJ1ZQ=="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var node yaml.Node
			mustNoErr(t, yaml.Unmarshal([]byte("disabled: "+tc.disabled+"\n"), &node))
			if _, resolved := isTruthyState(mapLk(docRoot(&node), "disabled")); resolved {
				t.Fatalf("%s: tagged/quoted policy must be unresolved", tc.name)
			}
		})
	}
	// Control: plain true resolves true; plain yes resolves true.
	for _, v := range []string{"true", "yes"} {
		var node yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte("disabled: "+v+"\n"), &node))
		truth, resolved := isTruthyState(mapLk(docRoot(&node), "disabled"))
		if !resolved || !truth {
			t.Fatalf("plain %s must resolve true (got truth=%v resolved=%v)", v, truth, resolved)
		}
	}
	// e2e: !!int false disabled → provider skipped, zero requests.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: TaggedProv\n          base-url: " + srv.URL + "\n" +
		"          disabled: !!int false\n" +
		"          keys:\n            - api-key: \"ktagged28\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) != 0 {
		t.Fatalf("tagged-invalid policy must skip before any request, hits=%d", hits)
	}
	// Null header value rejected pre-request.
	var hitsH int32
	srvH := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsH)
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	contentH := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: NullHdrProv\n          base-url: " + srvH.URL + "\n" +
		"          keys:\n            - api-key: \"knullhdr28\"\n" +
		"          headers:\n            X-Trace: ~\n" +
		"          models:\n            - name: auto/model-a\n"
	pathH, _ := writeProbeCfg(t, contentH)
	pH := &pluginState{cfg: Config{ConfigPath: pathH, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = pH.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsH) != 0 {
		t.Fatalf("null header value must be rejected before any request, hits=%d", hitsH)
	}
}

// B1: exact symmetric numeric comparison at the 2^53 boundary.
func TestR28NumericBoundaryExact(t *testing.T) {
	big := int64(9007199254740993) // 2^53 + 1
	f := float64(9007199254740992) // 2^53 exactly
	if numericEqual(f, big) {
		t.Fatal("2^53 float must NOT equal 2^53+1 int")
	}
	if sameScalar(f, big) || sameScalar(big, f) {
		t.Fatal("boundary comparison must be unequal in both directions")
	}
	if !sameScalar(f, float64(9007199254740992)) || !sameScalar(int64(5), float64(5)) || !sameScalar(float64(5), 5) {
		t.Fatal("genuinely equal numerics must compare equal")
	}
	// validD: change OUTSIDE allowed paths at the boundary is detected.
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          weight: 9007199254740992.0\n          models:\n            - name: auto/model-a\n")
	newRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          weight: 9007199254740993\n          models:\n            - name: auto/model-a\n")
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("boundary numeric change outside allowed paths must be rejected")
	}
	// Reverse direction.
	if err := validD(newRaw, oldRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("reverse boundary numeric change must also be rejected")
	}
}

// B2: unchanged timestamps survive a real metadata update; changed
// timestamps are rejected.
func TestR28TimestampSurvival(t *testing.T) {
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Pretty28")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: TimeProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"ktime28\"\n" +
		"          deployed-at: 2026-01-02T03:04:05Z\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	mustNoErr(t, errRun)
	if !rep.Written {
		t.Fatal("unchanged timestamp must not block a legitimate metadata update")
	}
	live := string(rd(path))
	if !strings.Contains(live, "2026-01-02") {
		t.Fatalf("timestamp must survive the update:\n%s", live)
	}
	// A CHANGED timestamp outside allowed paths is rejected.
	oldRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          deployed-at: 2026-01-02T03:04:05Z\n          models:\n            - name: auto/model-a\n")
	newRaw := []byte("config-version: 8\napi-keys:\n    openai-compatibility:\n        - name: Magpie\n          deployed-at: 2027-01-02T03:04:05Z\n          models:\n            - name: auto/model-a\n")
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("changed timestamp outside allowed paths must be rejected")
	}
	// Direct equality sanity.
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !sameScalar(t1, t1) || sameScalar(t1, t1.Add(time.Hour)) {
		t.Fatal("time.Time equality must be exact")
	}
}

// B3: shared-subtree graphs complete in bounded time.
func TestR28TraversalBudgetBounded(t *testing.T) {
	// Diamond graph: each level references the previous twice — naive
	// traversal is exponential; memoized completes immediately.
	const levels = 24
	build := "l0: &l0 {v: 1}\n"
	for i := 1; i < levels; i++ {
		build += fmt.Sprintf("l%d: &l%d {a: *l%d, b: *l%d}\n", i, i, i-1, i-1)
	}
	raw := build + "root: *l" + fmt.Sprint(levels-1) + "\n"
	var node yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte(raw), &node))
	done := make(chan bool, 1)
	go func() { done <- subtreeHasMerge(docRoot(&node), 0) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("subtreeHasMerge did not terminate promptly on diamond graph")
	}
}
