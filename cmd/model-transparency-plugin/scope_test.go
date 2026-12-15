package main

import (
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mockGw(t *testing.T, key, body string, status int) *sxSrv {
	t.Helper()
	server := nsrv(func(w hw, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if key != "" && hg(r, "Authorization") != "Bearer "+key {
			w.WriteHeader(mstat)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			wb(w, `{"error":"boom"}`)
			return
		}
		wb(w, body)
	})
	t.Cleanup(server.Close)
	return server
}

type scopeFx struct {
	path      string
	one       *sxSrv
	two       *sxSrv
	disabled  *sxSrv
	rawConfig string
}

func newScopeFx(t *testing.T, twoStatus int) *scopeFx {
	t.Helper()
	one := mockGw(t, "key-one", `{"data":[{"id":"auto/model-a","display_name":"Model A","context_length":111}]}`, 0)
	two := mockGw(t, "key-two", `{"data":[{"id":"plain-model","name":"Plain Model","context_length":222}]}`, twoStatus)
	disabled := mockGw(t, "key-three", `{"data":[{"id":"off-model","display_name":"Off","context_length":333}]}`, 0)
	fixture := fmt.Sprintf(`config-version: 8
api-keys:
    openai-compatibility:
        - name: Gateway One
          base-url: %s
          keys:
            - api-key: key-one
          models:
            - name: auto/model-a
        - name: Gateway Two
          base-url: %s
          keys:
            - api-key: key-two
          models:
            - name: plain-model
        - name: Disabled Gateway
          base-url: %s
          disabled: true
          keys:
            - api-key: key-three
          models:
            - name: off-model
`, one.URL, two.URL, disabled.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write %v", err)
	}
	return &scopeFx{path: path, one: one, two: two, disabled: disabled, rawConfig: fixture}
}
func (f *scopeFx) plugin() *pluginState {
	return &pluginState{cfg: Config{
		ConfigPath:     f.path,
		Mode:           "missing",
		Fields:         append([]string(nil), allF...),
		TimeoutSeconds: 5,
		BackupKeep:     3,
	}, stop: make(chan struct{})}
}
func readProv(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	mustNoErr(t, err)
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("written yaml %v", err)
	}
	list := cfg["api-keys"].(map[string]any)["openai-compatibility"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		out = append(out, item.(map[string]any))
	}
	return out
}
func firstMod(t *testing.T, provider map[string]any) map[string]any {
	t.Helper()
	models, ok := provider["models"].([]any)
	if !ok || len(models) == 0 {
		t.Fatalf("provider has %v", provider["name"])
	}
	return models[0].(map[string]any)
}
func TestAllProvidersSyncedWithoutFilter(t *testing.T) {
	f := newScopeFx(t, 0)
	report, err := f.plugin().runSync(ctxBG, syncOpts{})
	if err != nil {
		t.Fatalf("sync: %v (%s)", err, report.Error)
	}
	if !report.Written {
		t.Fatal("expected a completed write but got none")
	}
	if len(report.Providers) != 3 {
		t.Fatalf("want 3 got %d %+v", len(report.Providers), report.Providers)
	}
	providers := readProv(t, f.path)
	if got := firstMod(t, providers[0])["display-name"]; got != "Model A" {
		t.Fatalf("gateway one %v", got)
	}
	if got := firstMod(t, providers[1])["display-name"]; got != "Plain Model" {
		t.Fatalf("gateway two %v", got)
	}
	if got := firstMod(t, providers[2])["display-name"]; got != nil {
		t.Fatalf("disabled not %v", got)
	}
	for _, provider := range report.Providers {
		if provider.Skipped != "" && !strings.Contains(provider.Skipped, "disabled") {
			t.Fatalf("unexp %+v", provider)
		}
	}
}
func TestProviderNameFilterStillWorks(t *testing.T) {
	f := newScopeFx(t, 0)
	p := f.plugin()
	p.cfg.Providers = []string{"gateway two"}
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(report.Providers) != 1 || report.Providers[0].Name != "Gateway Two" {
		t.Fatalf("filter not %+v", report.Providers)
	}
	providers := readProv(t, f.path)
	if got := firstMod(t, providers[0])["display-name"]; got != nil {
		t.Fatalf("provider was %v", got)
	}
	if got := firstMod(t, providers[1])["display-name"]; got != "Plain Model" {
		t.Fatalf("selected not %v", got)
	}
}
func TestIncludeDisabledOptIn(t *testing.T) {
	f := newScopeFx(t, 0)
	p := f.plugin()
	p.cfg.IncludeDisabled = true
	if _, err := rs(p, false); err != nil {
		t.Fatalf("sync: %v", err)
	}
	providers := readProv(t, f.path)
	if got := firstMod(t, providers[2])["display-name"]; got != "Off" {
		t.Fatalf("must sync %v", got)
	}
}
func TestPartialUpstreamFailureIsIsolated(t *testing.T) {
	f := newScopeFx(t, http.StatusServiceUnavailable)
	report, err := f.plugin().runSync(ctxBG, syncOpts{})
	if err != nil {
		t.Fatalf("partial must %v %s", err, report.Error)
	}
	if !report.OK || !report.Written {
		t.Fatalf("expected %+v", report)
	}
	joined := strings.Join(report.Warnings, " ")
	if !strings.Contains(joined, "Gateway Two") {
		t.Fatalf("failure not %v", report.Warnings)
	}
	providers := readProv(t, f.path)
	if got := firstMod(t, providers[0])["display-name"]; got != "Model A" {
		t.Fatalf("healthy not %v", got)
	}
	if got := firstMod(t, providers[1])["display-name"]; got != nil {
		t.Fatalf("failed provider must not gain a display-name: %v", got)
	}
	if report.Providers[1].UpstreamErr == "" {
		t.Fatal("failed provider must carry an upstream error")
	}
}
func TestAllUpstreamsFailingWritesNothing(t *testing.T) {
	one := mockGw(t, "key-one", "", http.StatusInternalServerError)
	two := mockGw(t, "key-two", "", http.StatusBadGateway)
	fixture := fmt.Sprintf(`config-version: 8
api-keys:
    openai-compatibility:
        - name: A
          base-url: %s
          models:
            - name: m1
        - name: B
          base-url: %s
          models:
            - name: m2
`, one.URL, two.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	before := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: append([]string(nil), allF...), TimeoutSeconds: 5, BackupKeep: 3}, stop: make(chan struct{})}
	report, err := rs(p, false)
	if err == nil || report.OK {
		t.Fatalf("expected got %+v %v", report, err)
	}
	after := rd(path)
	if string(before) != string(after) {
		t.Fatalf("config changed on rejected selection: before %q after %q", before, after)
	}
}
func TestReportCarriesNoAddress(t *testing.T) {
	f := newScopeFx(t, 0)
	report, err := f.plugin().runSync(ctxBG, syncOpts{DryRun: true})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	blob, errM := json.Marshal(report)
	mustNoErr(t, errM)
	text := string(blob)
	for _, secret := range []string{"127.0.0.1", "base_url", "http://"} {
		if strings.Contains(text, secret) {
			t.Fatalf("report leaks %q %s", secret, text)
		}
	}
	if !strings.Contains(text, "Gateway One") {
		t.Fatalf("report still %s", text)
	}
}
