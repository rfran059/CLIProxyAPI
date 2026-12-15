package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestParseConfigRejectsUnscopedAPIKey(t *testing.T) {
	for _, raw := range []string{
		"api_key: sk-override\n",
		"api_key: sk-override\nproviders: [A, B]\n",
	} {
		if _, err := pc(raw); err == nil {
			t.Fatalf("%q: expected rejection of an unscoped api_key override", raw)
		}
	}
	cfg, err := pc("api_key: sk-override\nproviders: [A]\n")
	if err != nil {
		t.Fatalf("scoped api_key override must parse: %v", err)
	}
	if got := cfg.keyOverride("a"); got != "sk-override" {
		t.Fatalf("scoped key override must apply to provider a, got %q", got)
	}
}
func TestAPIKeyOverrideReachesOnlyItsProvider(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	serve := func(name string) *sxSrv {
		return nsrv(func(w hw, r *http.Request) {
			mu.Lock()
			seen[name] = hg(r, "Authorization")
			mu.Unlock()
			wb(w, `{"data":[{"id":"m-one","context_length":10}]}`)
		})
	}
	serverA, serverB := serve("A"), serve("B")
	defer serverA.Close()
	defer serverB.Close()
	fixture := ocHead2 +
		"    - name: A\n      base-url: " + serverA.URL + "\n      api-key-entries:\n        - api-key: key-a\n      models:\n        - name: m-one\n" +
		"    - name: B\n      base-url: " + serverB.URL + "\n      api-key-entries:\n        - api-key: key-b\n      models:\n        - name: m-one\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	cfg, err := pc("config_path: " + path + "\napi_keys:\n  A: override-a\n")
	mustNoErr(t, err)
	p := &pluginState{cfg: cfg, stop: make(chan struct{})}
	if _, err := rs(p, true); err != nil {
		t.Fatal(err)
	}
	if seen["A"] != "Bearer override-a" {
		t.Fatalf("provider A: %q", seen["A"])
	}
	if seen["B"] != "Bearer key-b" {
		t.Fatalf("provider B: %q", seen["B"])
	}
}
func TestMgmtRedactOverrides(t *testing.T) {
	raw := []byte("api_keys:\n  A: secret-a\napi_key: secret-legacy\nproviders: [A]\n")
	cfg, err := parseConfig(raw)
	mustNoErr(t, err)
	p := &pluginState{cfg: cfg, configYAML: raw}
	for name, payload := range map[string]any{"status": p.statusP(), "config": p.cfgPay()} {
		resp, _ := jsonResp(200, payload)
		if body := string(resp.Body); strings.Contains(body, "secret-") {
			t.Fatalf("%s payload a %s", name, body)
		}
	}
}
