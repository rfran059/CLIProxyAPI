package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestR27ConfigEditableRedactsCredentialProviders(t *testing.T) {
	cred := "r27editablecredvalue"
	cfg := Config{
		APIKeys:        map[string]string{"PlainName": cred, "OtherName": "k2"},
		Providers:      []string{cred, "PlainName"},
		ModelsPaths:    map[string]string{cred: "/v1/x", "PlainName": "/v1/y"},
		Mode:           "missing",
		Fields:         []string{"display-name"},
		TimeoutSeconds: 10,
		BackupKeep:     10,
	}
	p := &pluginState{
		baseCfg:    cfg,
		cfg:        cfg,
		configYAML: []byte(""),
		pluginDir:  t.TempDir(),
		stop:       make(chan struct{}),
	}
	getRaw, errGet := json.Marshal(p.cfgPayEdit())
	if errGet != nil {
		t.Fatalf("marshal GET config: %v", errGet)
	}
	if strings.Contains(string(getRaw), cred) {
		t.Fatalf("GET /config leaked credential-bearing provider identity:\n%s", getRaw)
	}
	if !strings.Contains(string(getRaw), "\"***\"") {
		t.Fatalf("GET /config expected masked provider entry:\n%s", getRaw)
	}
	resp, errPost := p.updateConfigP(pluginapi.ManagementRequest{
		Method: "POST",
		Path:   "/model-transparency/config",
		Body:   []byte(`{"config":{"timeout_seconds":45}}`),
	})
	if errPost != nil {
		t.Fatalf("updateConfigP error: %v", errPost)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("POST /config status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if strings.Contains(string(resp.Body), cred) {
		t.Fatalf("POST /config leaked credential-bearing provider identity:\n%s", resp.Body)
	}
	if !strings.Contains(string(resp.Body), "\"***\"") {
		t.Fatalf("POST /config expected masked provider entry:\n%s", resp.Body)
	}
	var decoded map[string]any
	if err := json.Unmarshal(resp.Body, &decoded); err != nil {
		t.Fatalf("decode POST response: %v", err)
	}
	if decoded["providers_read_only"] != true {
		t.Fatalf("POST must expose explicit providers_read_only state: %#v", decoded)
	}
	edit, _ := decoded["editable"].(map[string]any)
	if edit["providers"] != nil {
		t.Fatalf("redacted provider selection must not be an editable list or placeholders: %#v", edit["providers"])
	}
	// Timeout-only save persisted the host selection; reload must keep the
	// provider selection internally while still redacting every response.
	reloaded := loadPluginOverrides(p.baseCfg, p.pluginDir)
	foundCred := false
	for _, name := range reloaded.Providers {
		if name == cred {
			foundCred = true
		}
	}
	if !foundCred {
		t.Fatalf("timeout-only save dropped host provider selection on reload: %#v", reloaded.Providers)
	}
	p2 := &pluginState{
		baseCfg:    p.baseCfg,
		cfg:        reloaded,
		configYAML: []byte(""),
		pluginDir:  p.pluginDir,
		stop:       make(chan struct{}),
	}
	reloadGET, errReload := json.Marshal(p2.cfgPayEdit())
	if errReload != nil {
		t.Fatalf("marshal reload GET: %v", errReload)
	}
	if strings.Contains(string(reloadGET), cred) {
		t.Fatalf("reload leaked credential provider identity: %s", reloadGET)
	}
	var reloadDecoded map[string]any
	if err := json.Unmarshal(reloadGET, &reloadDecoded); err != nil {
		t.Fatalf("decode reload GET: %v", err)
	}
	if reloadDecoded["providers_read_only"] != true {
		t.Fatalf("reload lost providers_read_only state: %#v", reloadDecoded)
	}
	// Provider updates are rejected while selection cannot be represented safely.
	rejected, errReject := p2.updateConfigP(pluginapi.ManagementRequest{
		Method: "POST",
		Path:   "/model-transparency/config",
		Body:   []byte(`{"config":{"providers":["PlainName"]}}`),
	})
	if errReject != nil {
		t.Fatalf("provider update error: %v", errReject)
	}
	if rejected.StatusCode != 400 || strings.Contains(string(rejected.Body), cred) {
		t.Fatalf("provider update must be rejected without leaking credential: status=%d body=%s", rejected.StatusCode, rejected.Body)
	}
	stillCred := false
	for _, name := range p2.cfg.Providers {
		if name == cred {
			stillCred = true
		}
	}
	if !stillCred {
		t.Fatalf("rejected provider update altered provider selection: %#v", p2.cfg.Providers)
	}
}
