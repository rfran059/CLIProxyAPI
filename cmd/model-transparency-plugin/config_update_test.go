package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func mtMgmtConfigReq(t *testing.T, method, body string) pluginapi.ManagementRequest {
	t.Helper()
	return pluginapi.ManagementRequest{
		Method: method,
		Path:   "/v0/management/model-transparency/config",
		Body:   []byte(body),
	}
}

func TestConfigEditEndpointPersistsOverridesAndApplies(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostYAML := []byte("config_path: " + cfgPath + "\nmode: missing\n")
	p, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	update := `{"config":{"mode":"always","fields":["display-name","thinking"],"overwrite_fields":["display-name"],"providers":["P1"],"include_disabled":true,"timeout_seconds":45,"backup_keep":3}}`
	resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", update))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("update status=%d body=%s", resp.StatusCode, resp.Body)
	}
	p.mu.Lock()
	got := p.cfg
	p.mu.Unlock()
	if got.Mode != "always" || len(got.Fields) != 2 || got.Fields[0] != "display-name" || len(got.OverwriteFields) != 1 || len(got.Providers) != 1 || got.Providers[0] != "P1" ||
		!got.IncludeDisabled || !got.SyncOnStart || got.TimeoutSeconds != 45 || got.BackupKeep != 3 {
		t.Fatalf("runtime config not updated: %+v", got)
	}
	overridePath := pluginOverridePath(got, dir)
	data, err := os.ReadFile(overridePath)
	mustNoErr(t, err)
	if len(data) == 0 {
		t.Fatal("override settings file must be written")
	}
	// Restart: build from original host YAML (which still says mode: missing);
	// persisted overrides must be reapplied.
	p2, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	p2.mu.Lock()
	reloaded := p2.cfg
	p2.mu.Unlock()
	if reloaded.Mode != "always" || reloaded.TimeoutSeconds != 45 || reloaded.SyncOnStart != got.SyncOnStart || reloaded.ConfigPath != cfgPath {
		t.Fatalf("overrides not reapplied on load: %+v", reloaded)
	}
	// GET /config exposes editable values and never raw secrets.
	getResp, err := p2.HandleManagement(context.Background(), mtMgmtConfigReq(t, "GET", ""))
	mustNoErr(t, err)
	var pay struct {
		OK       bool           `json:"ok"`
		Editable map[string]any `json:"editable"`
	}
	mustNoErr(t, json.Unmarshal(getResp.Body, &pay))
	if !pay.OK || pay.Editable["mode"] != "always" || pay.Editable["timeout_seconds"].(float64) != 45 {
		t.Fatalf("editable payload = %v", pay.Editable)
	}
	if _, hasSecrets := pay.Editable["config_path"]; hasSecrets {
		t.Fatal("config_path must not be editable")
	}
}

func TestConfigEditRejectsInvalidUpdates(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostYAML := []byte("config_path: " + cfgPath + "\nmode: missing\n")
	p, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	for _, body := range []string{
		`{"config":{"config_path":"/etc/passwd"}}`,
		`{"config":{"api_keys":{"P":"secret"}}}`,
		`{"config":{"mode":"bogus"}}`,
		`{"config":{"intercept_responses":true}}`,
		`{"config":{"sync_on_start":false}}`,
		`{"config":{"interval_minutes":5}}`,
		`{"config":{"dry_run_on_start":true}}`,
		`{"config":{"fields":["not-a-field"]}}`,
		`{"config":{"providers":"not-an-array"}}`,
		`not json`,
	} {
		resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", body))
		mustNoErr(t, err)
		if resp.StatusCode != 400 {
			t.Fatalf("body %s: status=%d want 400", body, resp.StatusCode)
		}
	}
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()
	if cfg.Mode != "missing" || cfg.InterceptResponses {
		t.Fatalf("invalid updates changed config: %+v", cfg)
	}
	if _, err := os.Stat(pluginOverridePath(cfg, dir)); !os.IsNotExist(err) {
		t.Fatalf("invalid updates must not create override file: %v", err)
	}
}

func TestProviderScopeUsesFoldIdentity(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	// Unicode dotted capital I and ASCII i lowercase alike in simple ToLower
	// but are distinct under the plugin's foldName identity used for selection.
	hostYAML := []byte("config_path: " + cfgPath + "\nproviders: [\"\u0130\"]\napi_key: legacy-secret\n")
	p, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"providers":["i"]}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 400 {
		t.Fatalf("fold-distinct provider replacement must be rejected: status=%d body=%s", resp.StatusCode, resp.Body)
	}
	// Sidecar tampering with the same pair must also be ignored at load.
	sidecar := pluginOverridePath(p.cfg, dir)
	mustNoErr(t, os.WriteFile(sidecar, []byte(`{"config":{"providers":["i"]}}`), 0o600))
	p2, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	if len(p2.cfg.Providers) != 1 || p2.cfg.Providers[0] != "\u0130" {
		t.Fatalf("fold-distinct sidecar provider must be ignored: %+v", p2.cfg.Providers)
	}
}

func TestRejectedSidecarReplacedOnSaveAndOverwriteRemovalPersists(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostYAML := []byte("config_path: " + cfgPath + "\nfields: [display-name, thinking]\noverwrite_fields: [display-name]\nmode: missing\n")
	p, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	sidecar := pluginOverridePath(p.cfg, dir)
	// Pre-existing sidecar contains forbidden lifecycle key: save must replace
	// it with validated overrides so the edit survives restart.
	mustNoErr(t, os.WriteFile(sidecar, []byte(`{"config":{"intercept_responses":true,"timeout_seconds":50}}`), 0o600))
	resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"timeout_seconds":44}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("save over rejected sidecar status=%d body=%s", resp.StatusCode, resp.Body)
	}
	data, err := os.ReadFile(sidecar)
	mustNoErr(t, err)
	if string(data) == "" || strings.Contains(string(data), "intercept_responses") || !strings.Contains(string(data), "44") {
		t.Fatalf("rejected sidecar must be replaced by validated overrides, got %s", data)
	}
	p2, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	if p2.cfg.TimeoutSeconds != 44 || p2.cfg.InterceptResponses {
		t.Fatalf("reload after replacement sidecar: %+v", p2.cfg)
	}
	// Removing an overwrite-enabled field from fields must persist the implicit
	// removal of overwrite_fields; re-adding the field must not restore it.
	resp, err = p2.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"fields":["thinking"]}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("fields removal status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if len(p2.cfg.OverwriteFields) != 0 {
		t.Fatalf("live overwrite_fields should be empty after removing field: %+v", p2.cfg.OverwriteFields)
	}
	p3, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	if len(p3.cfg.OverwriteFields) != 0 {
		t.Fatalf("restart must keep implicit overwrite_fields removal: %+v", p3.cfg.OverwriteFields)
	}
	resp, err = p3.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"fields":["display-name","thinking"]}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("re-add field status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if len(p3.cfg.OverwriteFields) != 0 {
		t.Fatalf("re-added field must not regain overwrite policy silently: %+v", p3.cfg.OverwriteFields)
	}
	p4, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	if len(p4.cfg.OverwriteFields) != 0 {
		t.Fatalf("restart after re-add must match live overwrite policy: live=%v reload=%v", p3.cfg.OverwriteFields, p4.cfg.OverwriteFields)
	}
}

func TestSidecarNarrowedHostFieldsReexpandKeepsNormalizedOverwrite(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostWide := []byte("config_path: " + cfgPath + "\nfields: [display-name, thinking]\nmode: missing\n")
	pWide, err := buildPlug(hostWide, dir)
	mustNoErr(t, err)
	resp, err := pWide.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"overwrite_fields":["display-name","thinking"]}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("initial overwrite save status=%d body=%s", resp.StatusCode, resp.Body)
	}
	// Narrow host YAML fields so thinking overwrite is filtered out on load.
	hostNarrow := []byte("config_path: " + cfgPath + "\nfields: [display-name]\nmode: missing\n")
	p, err := buildPlug(hostNarrow, dir)
	mustNoErr(t, err)
	if strings.Join(p.cfg.OverwriteFields, ",") != "display-name" {
		t.Fatalf("narrowed host load should filter overwrite_fields to display-name, got %v", p.cfg.OverwriteFields)
	}
	// Re-expand fields through the dashboard without re-enabling overwrite for
	// thinking; save must persist normalized retained overrides and match reload.
	resp, err = p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"fields":["display-name","thinking"]}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("re-expand fields save status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if strings.Join(p.cfg.Fields, ",") != "display-name,thinking" || strings.Join(p.cfg.OverwriteFields, ",") != "display-name" {
		t.Fatalf("live after re-expand: fields=%v overwrite=%v", p.cfg.Fields, p.cfg.OverwriteFields)
	}
	p2, err := buildPlug(hostNarrow, dir)
	mustNoErr(t, err)
	if strings.Join(p2.cfg.Fields, ",") != "display-name,thinking" || strings.Join(p2.cfg.OverwriteFields, ",") != "display-name" {
		t.Fatalf("reload after re-expand must reproduce live settings: fields=%v overwrite=%v", p2.cfg.Fields, p2.cfg.OverwriteFields)
	}
	data, err := os.ReadFile(pluginOverridePath(p.baseCfg, dir))
	mustNoErr(t, err)
	if strings.Contains(string(data), `"thinking"`) && strings.Contains(string(data), `"overwrite_fields"`) {
		// overwrite_fields must not retain thinking (fields list may contain it)
		var parsed struct {
			Config struct {
				Overwrite []string `json:"overwrite_fields"`
				Fields    []string `json:"fields"`
			} `json:"config"`
		}
		mustNoErr(t, json.Unmarshal(data, &parsed))
		for _, f := range parsed.Config.Overwrite {
			if f == "thinking" {
				t.Fatalf("normalized sidecar overwrite_fields must not contain thinking: %s", data)
			}
		}
	}
}

func TestSidecarRaceAndReadErrorLeaveBytesUnchanged(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostYAML := []byte("config_path: " + cfgPath + "\ntimeout_seconds: 20\nmode: missing\n")
	p, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"timeout_seconds":44}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("baseline save status=%d body=%s", resp.StatusCode, resp.Body)
	}
	sidecar := pluginOverridePath(p.baseCfg, dir)
	// Change an unrelated sidecar value after startup.
	mustNoErr(t, os.WriteFile(sidecar, []byte(`{"config":{"timeout_seconds":60}}`), 0o600))
	beforeBytes, err := os.ReadFile(sidecar)
	mustNoErr(t, err)
	// Save whose merged payload would reload as timeout=60 while intended live
	// timeout is 44: must be rejected BEFORE replacing the sidecar.
	resp, err = p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"mode":"always"}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 500 {
		t.Fatalf("stale sidecar merge must fail 500, status=%d body=%s", resp.StatusCode, resp.Body)
	}
	afterBytes, err := os.ReadFile(sidecar)
	mustNoErr(t, err)
	if string(afterBytes) != string(beforeBytes) {
		t.Fatalf("rejected save must leave sidecar bytes unchanged: before=%s after=%s", beforeBytes, afterBytes)
	}
	p.mu.Lock()
	live := p.cfg
	p.mu.Unlock()
	if live.Mode != "missing" || live.TimeoutSeconds != 44 {
		t.Fatalf("rejected save changed live settings: %+v", live)
	}
	// Read error other than missing file (sidecar path is a directory) must be
	// reported as failure, not treated as absent or overwritten.
	mustNoErr(t, os.Remove(sidecar))
	mustNoErr(t, os.Mkdir(sidecar, 0o700))
	resp, err = p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"timeout_seconds":50}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 500 {
		t.Fatalf("sidecar read error must fail 500, status=%d", resp.StatusCode)
	}
	p.mu.Lock()
	live = p.cfg
	p.mu.Unlock()
	if live.TimeoutSeconds != 44 {
		t.Fatalf("read error changed live settings: %+v", live)
	}
	info, err := os.Stat(sidecar)
	mustNoErr(t, err)
	if !info.IsDir() {
		t.Fatal("sidecar read error path must not be replaced")
	}
	_ = os.Remove(sidecar)
}

func TestFieldsOnlyEditDoesNotPersistEmptyOverwriteOverride(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostV1 := []byte("config_path: " + cfgPath + "\nfields: [display-name]\nmode: missing\n")
	p, err := buildPlug(hostV1, dir)
	mustNoErr(t, err)
	resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"fields":["display-name","thinking"]}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("fields-only save status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if len(p.cfg.OverwriteFields) != 0 {
		t.Fatalf("no overwrite policy should remain live: %+v", p.cfg.OverwriteFields)
	}
	data, err := os.ReadFile(pluginOverridePath(p.baseCfg, dir))
	mustNoErr(t, err)
	var persisted map[string]any
	mustNoErr(t, json.Unmarshal(data, &persisted))
	cfgMap, _ := persisted["config"].(map[string]any)
	if _, has := cfgMap["overwrite_fields"]; has {
		t.Fatalf("fields-only edit must not persist empty overwrite_fields override: %s", data)
	}
	// Host YAML later adds a compatible overwrite_fields; it must take effect.
	hostV2 := []byte("config_path: " + cfgPath + "\nfields: [display-name]\noverwrite_fields: [display-name]\nmode: missing\n")
	p2, err := buildPlug(hostV2, dir)
	mustNoErr(t, err)
	if strings.Join(p2.cfg.OverwriteFields, ",") != "display-name" {
		t.Fatalf("host overwrite_fields must take effect after fields-only edit: %+v", p2.cfg.OverwriteFields)
	}
	if strings.Join(p2.cfg.Fields, ",") != "display-name,thinking" {
		t.Fatalf("persisted fields override should still apply: %+v", p2.cfg.Fields)
	}
}

func TestConfigEditCredentialScopeNullsAndSidecarSafety(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hostYAML := []byte("config_path: " + cfgPath + "\nproviders: [P1]\napi_key: legacy-secret\nmode: missing\ntimeout_seconds: 20\n")
	p, err := buildPlug(hostYAML, dir)
	mustNoErr(t, err)
	// First valid save establishes a sidecar baseline.
	resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", `{"config":{"timeout_seconds":44}}`))
	mustNoErr(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("valid save status=%d body=%s", resp.StatusCode, resp.Body)
	}
	sidecar := pluginOverridePath(p.cfg, dir)
	baseBytes, err := os.ReadFile(sidecar)
	mustNoErr(t, err)
	// Legacy global api_key must not be retargeted by replacing/expanding providers.
	for _, body := range []string{
		`{"config":{"providers":["P2"]}}`,
		`{"config":{"providers":["P1","P2"]}}`,
		`{"config":{"providers":[]}}`,
	} {
		resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", body))
		mustNoErr(t, err)
		if resp.StatusCode != 400 {
			t.Fatalf("%s: status=%d want 400", body, resp.StatusCode)
		}
	}
	// Null values / null list elements are rejected, never coerced to defaults.
	for _, body := range []string{
		`{"config":{"mode":null}}`,
		`{"config":{"timeout_seconds":null}}`,
		`{"config":{"backup_keep":null}}`,
		`{"config":{"include_disabled":null}}`,
		`{"config":{"fields":null}}`,
		`{"config":{"fields":[null]}}`,
		`{"config":{"providers":null}}`,
		`{"config":{"providers":["P1",null]}}`,
	} {
		resp, err := p.HandleManagement(context.Background(), mtMgmtConfigReq(t, "POST", body))
		mustNoErr(t, err)
		if resp.StatusCode != 400 {
			t.Fatalf("%s: status=%d want 400", body, resp.StatusCode)
		}
	}
	p.mu.Lock()
	cfgNow := p.cfg
	p.mu.Unlock()
	if len(cfgNow.Providers) != 1 || cfgNow.Providers[0] != "P1" || cfgNow.APIKey != "legacy-secret" || cfgNow.TimeoutSeconds != 44 || cfgNow.Mode != "missing" {
		t.Fatalf("invalid updates changed effective config: %+v", cfgNow)
	}
	afterBytes, err := os.ReadFile(sidecar)
	mustNoErr(t, err)
	if string(afterBytes) != string(baseBytes) {
		t.Fatal("rejected updates must leave sidecar bytes unchanged")
	}
	// Sidecar tampering: provider retarget or lifecycle/safety keys must be
	// ignored at load (fail closed to host YAML safety settings).
	for _, content := range []string{
		`{"config":{"providers":["P2"]}}`,
		`{"config":{"intercept_responses":true,"sync_on_start":true,"interval_minutes":5}}`,
	} {
		mustNoErr(t, os.WriteFile(sidecar, []byte(content), 0o600))
		p2, err := buildPlug(hostYAML, dir)
		mustNoErr(t, err)
		if len(p2.cfg.Providers) != 1 || p2.cfg.Providers[0] != "P1" || p2.cfg.InterceptResponses || !p2.cfg.SyncOnStart || p2.cfg.IntervalMinutes != 0 {
			t.Fatalf("unsafe sidecar %s must be ignored, got %+v", content, p2.cfg)
		}
	}
}
