package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const upBody = `{"object":"list","has_more":false,"data":[
 {"id":"auto/model-a","display_name":"Model A","context_length":1048576,"modalities":{"input":["text","image"],"output":["text"]},"reasoning":true,"reasoning_levels":["low","high","max"]},
 {"id":"auto/model-b","display_name":"Model B","context_length":1000000,"reasoning":true,"supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
 {"id":"auto/model-c","display_name":"Model C","context_length":200000,"reasoning":false}
]}`

func testYAML(mode string) string {
	return fmt.Sprintf(`config-version: 8
server:
    host: 127.0.0.1
    port: 18317
api-keys:
    openai-compatibility:
        - name: Magpie
          base-url: http://127.0.0.1:19001
          keys:
            - api-key: sk-test
          models:
            - name: auto/model-a
              alias: model-a
            - name: auto/model-b
              alias: model-b
              display-name: keep-me
              max-context-length: 123
              thinking:
                levels:
                    - low
            - name: auto/model-c
              alias: model-c
              thinking:
                levels:
                    - low
                    - medium
`)
}
func newTestPlug(t *testing.T, mode string, upstreamURL string) (*pluginState, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(testYAML(mode)), 0o644); err != nil {
		t.Fatalf("write %v", err)
	}
	cfg := Config{ConfigPath: path, Providers: []string{"Magpie"}, Mode: mode, TimeoutSeconds: 5, BackupKeep: 3}
	cfg.Fields = append([]string(nil), allF...)
	p := &pluginState{cfg: cfg, stop: make(chan struct{})}
	_ = upstreamURL
	return p, path
}
func TestParseUpstreamModel(t *testing.T) {
	raw := json.RawMessage(`{"id":"auto/x","display_name":"X","context_length":100,"modalities":{"input":["text","image"],"output":["text"]},"reasoning":true,"supported_reasoning_levels":[{"effort":"minimal"},{"effort":"high"}]}`)
	model := parseUpM(raw)
	if model.ID != "auto/x" || model.DisplayName != "X" || model.ContextLength != 100 {
		t.Fatalf("unexp %+v", model)
	}
	if !model.Reasoning || len(model.Levels) != 2 || model.Levels[1] != "high" {
		t.Fatalf("levels: %+v", model.Levels)
	}
	if len(model.Input) != 2 || model.Output[0] != "text" {
		t.Fatalf("modalities: %+v %+v", model.Input, model.Output)
	}
}
func TestApplyMissingKeepsExisting(t *testing.T) {
	var model yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("name: auto/model-b\nalias: model-b\ndisplay-name: keep-me\nmax-context-length: 123\nthinking:\n  levels:\n    - low\n"), &model))
	up := upModel{ID: "auto/model-b", DisplayName: "new-name", ContextLength: 999, Reasoning: true, Levels: []string{"low", "high"}}
	changes := applyFlds(docRoot(&model), up, Config{Mode: "missing", Fields: allF})
	if len(changes) != 0 {
		t.Fatalf("missing mode %+v", changes)
	}
}
func TestApplyAlwaysOverwrites(t *testing.T) {
	var model yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("name: auto/model-b\nalias: model-b\ndisplay-name: keep-me\nmax-context-length: 123\nthinking:\n  levels:\n    - low\n"), &model))
	up := upModel{ID: "auto/model-b", DisplayName: "new-name", ContextLength: 999, Reasoning: true, Levels: []string{"low", "high"}}
	changes := applyFlds(docRoot(&model), up, Config{Mode: "always", Fields: allF})
	if len(changes) != 3 {
		t.Fatalf("want 3 got %d %+v", len(changes), changes)
	}
	var out map[string]any
	encoded, err := yaml.Marshal(docRoot(&model))
	mustNoErr(t, err)
	mustNoErr(t, yaml.Unmarshal(encoded, &out))
	if out["display-name"] != "new-name" || out["max-context-length"] != 999 {
		t.Fatalf("unexp %v", out)
	}
}
func TestValidateRejectsUnexpectedChanges(t *testing.T) {
	oldRaw := []byte(testYAML("missing"))
	newRaw := []byte(strings.Replace(testYAML("missing"), "http://127.0.0.1:19001", "http://evil.example", 1))
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{0: true}); err == nil {
		t.Fatal("expected validation to reject an unexpected base-url change")
	}
}
func TestPathAllowedThinkingLevels(t *testing.T) {
	allowed := map[string]bool{"thinking": true, "display-name": true}
	providers := map[int]bool{0: true}
	cases := map[string]bool{
		// Round-30 contract: a whole-subtree thinking diff (parent
		// path) is NOT authorized by pathAllowed — pure additions are
		// admitted separately in validD via compositeAdditionOK only
		// when the subtree was absent and holds only `levels`.
		"api-keys.openai-compatibility.0.models.3.thinking":          false,
		"api-keys.openai-compatibility.0.models.3.thinking.levels.1": true,
		"api-keys.openai-compatibility.0.models.3.display-name":      true,
		"api-keys.openai-compatibility.0.models.3.name":              false,
		"api-keys.openai-compatibility.0.base-url":                   false,
		"api-keys.openai-compatibility.1.models.0.thinking":          false,
		// Legacy root is unauthorized when authBase=2 (api-keys is
		// authoritative): dual-root binding.
		"openai-compatibility.0.models.2.thinking.levels": false,
	}
	for path, want := range cases {
		if got := pathAllowed(diffPath(strings.Split(path, ".")), allowed, providers, 2); got != want {
			t.Errorf("pathAllowed(%q)=%v want %v", path, got, want)
		}
	}
}
func TestValidDiffModalitySwap(t *testing.T) {
	oldRaw := []byte(`config-version: 8
api-keys:
    openai-compatibility:
        - name: Magpie
          models:
            - name: auto/model-a
              alias: model-a
              input-modalities:
                - text
                - image
`)
	newRaw := bytes.Replace(oldRaw, []byte("- image"), []byte("- audio"), 1)
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("same-length %v", err)
	}
	oldOutRaw := []byte(`config-version: 8
api-keys:
    openai-compatibility:
        - name: Magpie
          models:
            - name: auto/model-a
              alias: model-a
              output-modalities:
                - text
                - image
`)
	newOutRaw := bytes.Replace(oldOutRaw, []byte("- image"), []byte("- audio"), 1)
	if err := validD(oldOutRaw, newOutRaw, Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("same-length %v", err)
	}
	if err := validD(oldRaw, newRaw, Config{Fields: []string{"display-name"}}, map[int]bool{0: true}); err == nil {
		t.Fatal("modality change must be rejected when the field is not allowed")
	}
	if err := validD(oldRaw, newRaw, Config{Fields: allF}, map[int]bool{1: true}); err == nil {
		t.Fatal("modality change must be rejected for a non-provider index")
	}
	if err := validD(oldOutRaw, newOutRaw, Config{Fields: []string{"display-name"}}, map[int]bool{0: true}); err == nil {
		t.Fatal("modality replacement must be rejected when the field is not allowed")
	}
	if err := validD(oldOutRaw, newOutRaw, Config{Fields: allF}, map[int]bool{1: true}); err == nil {
		t.Fatal("modality replacement must be rejected for a non-provider index")
	}
}
func TestRunSyncFillsAndIsIdempotent(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if hg(r, "Authorization") != "Bearer sk-test" {
			w.WriteHeader(mstat)
			return
		}
		wb(w, upBody)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fixture := strings.Replace(testYAML("missing"), "http://127.0.0.1:19001", server.URL, 1)
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	p := newPlCfg(path, "missing", []string{"Magpie"}, "")
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v (%s)", err, report.Error)
	}
	if !report.Written || report.ChangedFields == 0 {
		t.Fatalf("expected got %+v", report)
	}
	data, err := os.ReadFile(path)
	mustNoErr(t, err)
	var cfg map[string]any
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("written yaml %v", err)
	}
	models := cfg["api-keys"].(map[string]any)["openai-compatibility"].([]any)[0].(map[string]any)["models"].([]any)
	first := models[0].(map[string]any)
	if first["display-name"] != "Model A" || first["max-context-length"] != 1048576 {
		t.Fatalf("model-a not %v", first)
	}
	second := models[1].(map[string]any)
	if second["display-name"] != "keep-me" || second["max-context-length"] != 123 {
		t.Fatalf("model-b in %v", second)
	}
	levels := second["thinking"].(map[string]any)["levels"].([]any)
	if len(levels) != 1 || levels[0] != "low" {
		t.Fatalf("model-b in %v", levels)
	}
	if out, ok := first["output-modalities"].([]any); !ok || len(out) != 1 || out[0] != "text" {
		t.Fatalf("model-a not %v", first["output-modalities"])
	}
	report2, err := rs(p, false)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if report2.Written || report2.ChangedFields != 0 {
		t.Fatalf("expected got %+v", report2)
	}
}
func TestRunSyncUpstreamFailureLeavesFile(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fixture := strings.Replace(testYAML("missing"), "http://127.0.0.1:19001", server.URL, 1)
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	p := newPlCfg(path, "missing", []string{"Magpie"}, "")
	before := rd(path)
	report, err := rs(p, false)
	if err == nil || report == nil || report.OK {
		t.Fatalf("expected got %+v %v", report, err)
	}
	after := rd(path)
	if string(before) != string(after) {
		t.Fatalf("config changed for unconfigured provider: before %q after %q", before, after)
	}
}
func TestFetchPagination(t *testing.T) {
	var calls int32
	server := nsrvT(t, func(w hw, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			if r.URL.Query().Get("after") != "" {
				t.Errorf("first call %q", r.URL.RawQuery)
			}
			wb(w, `{"object":"list","has_more":true,"last_id":"auto/a","data":[{"id":"auto/a","display_name":"A"}]}`)
			return
		}
		if r.URL.Query().Get("after") != "auto/a" {
			t.Errorf("second call %q", r.URL.Query().Get("after"))
		}
		wb(w, `{"object":"list","has_more":false,"data":[{"id":"auto/b","display_name":"B"}]}`)
	})
	models, err := fetchU(ctxBG, Config{TimeoutSeconds: 5, UpstreamModelsPath: "/v1/models"}, server.URL, []provCred{{"sk-test", ""}}, nil, "/v1/models")
	mustNoErr(t, err)
	if len(models) != 2 || models[1].ID != "auto/b" {
		t.Fatalf("unexp %+v", models)
	}
}
func TestWriteConflictRejectsStaleDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(testYAML("missing")), 0o644))
	doc := ld(t, path)
	mustNoErr(t, os.WriteFile(path, []byte(testYAML("missing")+"# concurrent\n"), 0o644))
	if _, err := writeAt(ctxBG, docConfig(doc), doc, []byte("attacker")); err == nil {
		t.Fatal("expected a stale-document write conflict")
	}
}
func docConfig(doc *cfgDoc) Config {
	return Config{ConfigPath: doc.path, BackupKeep: 3}
}
func TestModelsURLJoinsBase(t *testing.T) {
	cases := map[[2]string]string{
		{"http://127.0.0.1:3425", "/v1/models"}: "http://127.0.0.1:3425/v1/models",
		{"http://host/v1", "/v1/models"}:        "http://host/v1/models",
		{"http://host/", "/v1/models"}:          "http://host/v1/models",
		{"http://host/base/", "/v1/models"}:     "http://host/base/v1/models",
	}
	for in, want := range cases {
		got, err := modelsURL(in[0], in[1])
		if err != nil {
			t.Fatalf("%v: %v", in, err)
		}
		if got != want {
			t.Errorf("modelsURL(%q)=%q want %q", in[0], got, want)
		}
	}
}
func TestProviderKeyReadsEntries(t *testing.T) {
	var node yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("name: p\nkeys:\n  - api-key: sk-one\n  - api-key: sk-two\n"), &node))
	if got := providerKey(docRoot(&node)); got != "sk-one" {
		t.Fatalf("providerKey=%q", got)
	}
}
func TestOverwriteFieldsOnly(t *testing.T) {
	var model yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("name: auto/model-b\nalias: model-b\ndisplay-name: keep-me\nthinking:\n  levels:\n    - low\n"), &model))
	up := upModel{ID: "auto/model-b", DisplayName: "upstream-name", Reasoning: true, Levels: []string{"low", "high"}}
	cfg := Config{Mode: "missing", Fields: allF, OverwriteFields: []string{"display-name"}}
	changes := applyFlds(docRoot(&model), up, cfg)
	if len(changes) != 1 || changes[0].Field != "display-name" {
		t.Fatalf("want only %+v", changes)
	}
	var out map[string]any
	encoded, _ := yaml.Marshal(docRoot(&model))
	mustNoErr(t, yaml.Unmarshal(encoded, &out))
	if out["display-name"] != "upstream-name" {
		t.Fatalf("not %v", out)
	}
	levels := out["thinking"].(map[string]any)["levels"].([]any)
	if len(levels) != 1 || levels[0] != "low" {
		t.Fatalf("thinking %v", levels)
	}
}
func TestAliasModelsListSkipped(t *testing.T) {
	fixture := `config-version: 8
api-keys:
    openai-compatibility:
        - name: Magpie
          base-url: http://127.0.0.1:19001
          keys:
            - api-key: sk-test
          models: &shared
            - name: auto/model-a
              alias: model-a
        - name: Other
          base-url: http://127.0.0.1:19002
          keys:
            - api-key: sk-other
          models: *shared
`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	server := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"A","context_length":10}]}`)
	})
	p := newPlCfg(path, "missing", []string{"Magpie"}, "/v1/models")
	_ = server
	text := strings.Replace(fixture, "http://127.0.0.1:19001", server.URL, 1)
	mustNoErr(t, os.WriteFile(path, []byte(text), 0o644))
	before := rd(path)
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if report.Written {
		t.Fatal("models must not be written when only aliases changed")
	}
	after := rd(path)
	if string(before) != string(after) {
		t.Fatalf("config changed on alias-only sync: before %q after %q", before, after)
	}
	if len(report.Providers) == 0 || !strings.Contains(report.Providers[0].Skipped, "aliases") {
		t.Fatalf("expected got %+v", report.Providers)
	}
}
func TestNonTargetProviderUntouched(t *testing.T) {
	fixture := `config-version: 8
api-keys:
    openai-compatibility:
        - name: Other
          base-url: http://127.0.0.1:19999
          keys:
            - api-key: sk-other
          models:
            - name: other-model
              alias: other
        - name: Magpie
          base-url: MOCK
          keys:
            - api-key: sk-test
          models:
            - name: auto/model-a
              alias: model-a
`
	server := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","display_name":"A","context_length":10}]}`)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(strings.Replace(fixture, "MOCK", server.URL, 1)), 0o644))
	p := newPlCfg(path, "missing", []string{"Magpie"}, "")
	if _, err := rs(p, false); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	raw := rd(path)
	mustNoErr(t, yaml.Unmarshal(raw, &cfg))
	providers := cfg["api-keys"].(map[string]any)["openai-compatibility"].([]any)
	other := providers[0].(map[string]any)["models"].([]any)[0].(map[string]any)
	if other["display-name"] != nil || other["max-context-length"] != nil {
		t.Fatalf("non-target %v", other)
	}
	magpie := providers[1].(map[string]any)["models"].([]any)[0].(map[string]any)
	if magpie["display-name"] != "A" {
		t.Fatalf("target not %v", magpie)
	}
}
func TestMalformedCtxLength(t *testing.T) {
	var model yaml.Node
	mustNoErr(t, yaml.Unmarshal([]byte("name: m\nalias: m\nmax-context-length: \"abc\"\n"), &model))
	up := upModel{ID: "m", ContextLength: 1234}
	cfg := Config{Mode: "missing", Fields: allF, OverwriteFields: []string{"max-context-length"}}
	changes := applyFlds(docRoot(&model), up, cfg)
	if len(changes) != 1 {
		t.Fatalf("want 1 got %+v", changes)
	}
	encoded, _ := yaml.Marshal(docRoot(&model))
	var out map[string]any
	mustNoErr(t, yaml.Unmarshal(encoded, &out))
	if out["max-context-length"] != 1234 {
		t.Fatalf("malformed %v", out["max-context-length"])
	}
}
func TestDuplicateUpstreamIDsFirstWins(t *testing.T) {
	models := []upModel{{ID: "x", DisplayName: "first"}, {ID: "x", DisplayName: "second"}}
	index := buildIdx(models)
	if got, _ := index.lookup("x", ""); got.DisplayName != "first" {
		t.Fatalf("first should %q", got.DisplayName)
	}
}
func TestPruneKeepsDeployBackup(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(config, []byte("x"), 0o644))
	deploy := filepath.Join(dir, "config.yaml"+bakPref+"manual-20260101-000000")
	mustNoErr(t, os.WriteFile(deploy, []byte("d"), 0o644))
	for i := 0; i < 8; i++ {
		name := filepath.Join(dir, fmt.Sprintf("config.yaml.bak-modeltransparency-202601%02d-000000", i+1))
		mustNoErr(t, os.WriteFile(name, []byte("s"), 0o644))
	}
	pruneBackups(config, 3)
	if _, err := os.Stat(deploy); err != nil {
		t.Fatal("deploy backups must survive pruning")
	}
	entries, _ := os.ReadDir(dir)
	syncCount := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "config.yaml.bak-modeltransparency-2026") {
			syncCount++
		}
	}
	if syncCount != 3 {
		t.Fatalf("want 3 sync %d", syncCount)
	}
}
func TestMultiDocumentConfigRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := testYAML("missing") + "---\nsecret: keep-me\n"
	mustNoErr(t, os.WriteFile(path, []byte(raw), 0o644))
	if _, err := loadDoc(path); err == nil {
		t.Fatal("config must be rejected when it contains multiple YAML documents")
	}
}
func TestDisabledTruthyValues(t *testing.T) {
	for _, value := range []string{"true", "yes", "Yes", "on", "ON", "True"} {
		var node yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte("disabled: "+value+"\n"), &node))
		if !isTruthy(mapLk(docRoot(&node), "disabled")) {
			t.Errorf("disabled: %s", value)
		}
	}
	for _, value := range []string{"false", "no", "off", ""} {
		var node yaml.Node
		source := "disabled: " + value + "\n"
		if value == "" {
			source = "disabled:\n"
		}
		mustNoErr(t, yaml.Unmarshal([]byte(source), &node))
		if isTruthy(mapLk(docRoot(&node), "disabled")) {
			t.Errorf("disabled: %s", value)
		}
	}
}
func TestItemAliasSkipsWrite(t *testing.T) {
	fixture := `config-version: 8
api-keys:
    openai-compatibility:
        - name: Magpie
          base-url: http://127.0.0.1:19999
          keys:
            - api-key: sk-test
          models:
            - &m
              name: auto/model-a
              alias: model-a
            - *m
`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	p := newPlCfg(path, "always", []string{"Magpie"}, "")
	before := rd(path)
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if report.Written {
		t.Fatal("provider must not be written when it has no upstream models")
	}
	after := rd(path)
	if string(before) != string(after) {
		t.Fatalf("file changed despite no write:\nbefore: %q\nafter:  %q", before, after)
	}
}
func TestSharedAnchorSkipped(t *testing.T) {
	fixture := `config-version: 8
api-keys:
    openai-compatibility:
        - name: Magpie
          base-url: http://127.0.0.1:19999
          keys:
            - api-key: sk-a
          models:
            - &shared
              name: auto/model-a
              alias: model-a
        - name: Magpie2
          base-url: http://127.0.0.1:19998
          keys:
            - api-key: sk-b
          models:
            - *shared
`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	p := newPlCfg(path, "always", []string{"Magpie", "Magpie2"}, "")
	before := rd(path)
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if report.Written {
		t.Fatal("shared item must not be written")
	}
	after := rd(path)
	if string(before) != string(after) {
		t.Fatalf("file changed despite a skipped shared item:\nbefore: %q\nafter:  %q", before, after)
	}
	for _, prov := range report.Providers {
		if !strings.Contains(prov.Skipped, "anchors") {
			t.Errorf("provider %s %q", prov.Name, prov.Skipped)
		}
	}
}
func bareNameY(upstreamURL string) string {
	return fmt.Sprintf(`config-version: 8
api-keys:
    openai-compatibility:
        - name: workbuddy
          base-url: %s
          keys:
            - api-key: sk-test
          models:
            - name: auto/model-c
            - name: model-d
            - name: auto/model-b
              alias: model-b
`, upstreamURL)
}
func TestSyncFillsBareNameEntries(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		wb(w, upBody)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(bareNameY(server.URL)), 0o644))
	p := newPlCfg(path, "missing", []string{"workbuddy"}, "")
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v error %q", err, report.Error)
	}
	if !report.Written {
		t.Fatalf("expected a %+v", report)
	}
	if len(report.Providers) != 1 {
		t.Fatalf("expected one %+v", report.Providers)
	}
	if got := report.Providers[0].BareEntries; len(got) != 2 || got[0] != "auto/model-c" || got[1] != "model-d" {
		t.Fatalf("bare entries %v", got)
	}
	if len(report.Warnings) == 0 || !strings.Contains(report.Warnings[0], "model-d") {
		t.Fatalf("expected a %v", report.Warnings)
	}
	data, err := os.ReadFile(path)
	mustNoErr(t, err)
	var cfg map[string]any
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("written yaml %v", err)
	}
	models := cfg["api-keys"].(map[string]any)["openai-compatibility"].([]any)[0].(map[string]any)["models"].([]any)
	matched := models[0].(map[string]any)
	if matched["alias"] != "auto/model-c" {
		t.Fatalf("alias not %v", matched)
	}
	if matched["display-name"] != "Model C" {
		t.Fatalf("matched bare %v", matched)
	}
	unmatched := models[1].(map[string]any)
	if unmatched["alias"] != "model-d" || unmatched["display-name"] != "model-d" {
		t.Fatalf("unmatched %v", unmatched)
	}
	aliasOnly := models[2].(map[string]any)
	if aliasOnly["alias"] != "model-b" || aliasOnly["display-name"] != "Model B" {
		t.Fatalf("entry with %v", aliasOnly)
	}
	if _, ok := aliasOnly["max-context-length"]; !ok {
		t.Fatalf("entry with %v", aliasOnly)
	}
	report2, err := rs(p, false)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if report2.Written || report2.ChangedFields != 0 {
		t.Fatalf("expected got %+v", report2)
	}
}
func TestValidAliasIsName(t *testing.T) {
	oldRaw := []byte(bareNameY("http://127.0.0.1:19001"))
	sameName := strings.Replace(string(oldRaw), "            - name: model-d\n", "            - name: model-d\n              alias: model-d\n", 1)
	if err := validD(oldRaw, []byte(sameName), Config{Fields: allF}, map[int]bool{0: true}); err != nil {
		t.Fatalf("alias equal %v", err)
	}
	renamed := strings.Replace(string(oldRaw), "            - name: model-d\n", "            - name: model-d\n              alias: something-else\n", 1)
	errRename := validD(oldRaw, []byte(renamed), Config{Fields: allF}, map[int]bool{0: true})
	if errRename == nil {
		t.Fatal("an alias change must be rejected")
	}
	if !strings.Contains(errRename.Error(), "alias") {
		t.Fatalf("expected the alias error: %v", errRename)
	}
}
