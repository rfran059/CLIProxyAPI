package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Editable plugin settings exposed through the dashboard (POST /config).
// Secrets and config_path are intentionally NOT editable here.
var editableSettingKeys = []string{
	"providers",
	"include_disabled",
	"mode",
	"fields",
	"overwrite_fields",
	"timeout_seconds",
	"backup_keep",
}

func editableConfigValues(cfg Config, secrets []string, visible bool) (map[string]any, bool) {
	providersReadOnly := !visible
	providers := []string{}
	if visible {
		for _, name := range cfg.Providers {
			masked := maskViewName(name, secrets)
			if masked != name {
				providersReadOnly = true
			}
			providers = append(providers, masked)
		}
	}
	if providersReadOnly {
		// Never expose masked placeholders or an empty editable list that is
		// indistinguishable from an intentionally unrestricted selection; the
		// explicit providers_read_only flag marks the state.
		providers = nil
	}
	fields := append([]string(nil), cfg.Fields...)
	if fields == nil {
		fields = []string{}
	}
	overwrite := append([]string(nil), cfg.OverwriteFields...)
	if overwrite == nil {
		overwrite = []string{}
	}
	return map[string]any{
		"providers":        providers,
		"include_disabled": cfg.IncludeDisabled,
		"mode":             cfg.Mode,
		"fields":           fields,
		"overwrite_fields": overwrite,
		"timeout_seconds":  cfg.TimeoutSeconds,
		"backup_keep":      cfg.BackupKeep,
	}, providersReadOnly
}

func updateTouchesProviders(raw []byte) bool {
	updates, err := decodeUpdateEnvelope(raw)
	if err != nil {
		return false
	}
	_, ok := updates["providers"]
	return ok
}

// providerScopeKey compares provider selections independent of order/casing.
func providerScopeKey(names []string) string {
	parts := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n != "" {
			parts = append(parts, foldName(n))
		}
	}
	sortStrings(parts)
	return strings.Join(parts, "\x00")
}

func sortStrings(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// pluginOverridePath returns where dashboard config overrides are persisted.
// It never touches the host CPA YAML; overrides are reapplied at plugin load.
func pluginOverridePath(cfg Config, pluginDir string) string {
	if p := strings.TrimSpace(cfg.ConfigPath); p != "" {
		return p + ".model-transparency-settings.json"
	}
	if d := strings.TrimSpace(pluginDir); d != "" {
		return filepath.Join(d, "model-transparency-settings.json")
	}
	return ""
}

func decodeUpdateEnvelope(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("trailing content")
	}
	if top == nil {
		return nil, errors.New("empty config update")
	}
	if inner, ok := top["config"]; ok && len(top) == 1 {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(inner, &nested); err != nil {
			return nil, err
		}
		if nested == nil {
			return nil, errors.New("empty config update")
		}
		return nested, nil
	}
	return top, nil
}

func applyConfigUpdate(cfg Config, raw []byte) (Config, map[string]any, error) {
	updates, err := decodeUpdateEnvelope(raw)
	if err != nil {
		return cfg, nil, fmt.Errorf("invalid config update")
	}
	if len(updates) == 0 {
		return cfg, nil, fmt.Errorf("no settings supplied")
	}
	allowed := map[string]bool{}
	for _, k := range editableSettingKeys {
		allowed[k] = true
	}
	for key := range updates {
		if !allowed[key] {
			return cfg, nil, fmt.Errorf("setting not editable: %s", key)
		}
	}
	out := cfg
	applied := map[string]any{}
	for key, rawVal := range updates {
		if strings.TrimSpace(string(rawVal)) == "null" {
			return cfg, nil, fmt.Errorf("%s must not be null", key)
		}
		switch key {
		case "mode":
			var v string
			if err := json.Unmarshal(rawVal, &v); err != nil {
				return cfg, nil, fmt.Errorf("mode must be a string")
			}
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "", "missing":
				v = "missing"
			case "always", "overwrite", "refresh":
				v = "always"
			default:
				return cfg, nil, fmt.Errorf("invalid mode: want missing or always")
			}
			out.Mode = v
			applied[key] = v
		case "fields", "overwrite_fields", "providers":
			var rawSeq []json.RawMessage
			if err := json.Unmarshal(rawVal, &rawSeq); err != nil {
				return cfg, nil, fmt.Errorf("%s must be an array of strings", key)
			}
			seq := make([]string, 0, len(rawSeq))
			for _, rawItem := range rawSeq {
				if strings.TrimSpace(string(rawItem)) == "null" {
					return cfg, nil, fmt.Errorf("%s entries must not be null", key)
				}
				var item string
				if err := json.Unmarshal(rawItem, &item); err != nil {
					return cfg, nil, fmt.Errorf("%s must be an array of strings", key)
				}
				seq = append(seq, item)
			}
			if key == "fields" || key == "overwrite_fields" {
				if key == "overwrite_fields" && len(seq) == 0 {
					out.OverwriteFields = nil
					applied[key] = []string{}
					continue
				}
				norm, errN := normalizeFields(seq)
				if errN != nil {
					return cfg, nil, errN
				}
				if key == "fields" {
					out.Fields = norm
					applied[key] = norm
				} else {
					out.OverwriteFields = norm
					applied[key] = norm
				}
				continue
			}
			trimmed := make([]string, 0, len(seq))
			seen := map[string]bool{}
			for _, p := range seq {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				fold := foldName(p)
				if seen[fold] {
					return cfg, nil, fmt.Errorf("providers: duplicate provider name")
				}
				seen[fold] = true
				trimmed = append(trimmed, p)
			}
			if len(trimmed) == 0 {
				trimmed = nil
			}
			out.Providers = trimmed
			if trimmed == nil {
				applied[key] = []string{}
			} else {
				applied[key] = trimmed
			}
		case "include_disabled":
			var v bool
			if err := json.Unmarshal(rawVal, &v); err != nil {
				return cfg, nil, fmt.Errorf("%s must be a boolean", key)
			}
			out.IncludeDisabled = v
			applied[key] = v
		case "timeout_seconds", "backup_keep":
			var v int
			if err := json.Unmarshal(rawVal, &v); err != nil {
				return cfg, nil, fmt.Errorf("%s must be an integer", key)
			}
			switch key {
			case "timeout_seconds":
				if v <= 0 {
					v = defaultTimeoutSec
				}
				if v > maxTimeoutSec {
					v = maxTimeoutSec
				}
				out.TimeoutSeconds = v
			case "backup_keep":
				if v <= 0 {
					v = defaultBackupKeep
				}
				out.BackupKeep = v
			}
			applied[key] = v
		}
	}
	// Credential scope is bound to the ORIGINAL validated configuration: a
	// legacy global api_key or credential-bearing upstream_models_path must
	// never be retargeted by replacing/expanding providers via settings.
	if _, changed := updates["providers"]; changed {
		hasGlobalCredential := strings.TrimSpace(cfg.APIKey) != "" ||
			pathCredKnown(cfg.UpstreamModelsPath, cfgCredForms(cfg))
		if hasGlobalCredential && providerScopeKey(cfg.Providers) != providerScopeKey(out.Providers) {
			return cfg, nil, fmt.Errorf("providers cannot be changed while a global api_key or credential-bearing upstream_models_path is configured")
		}
	}
	if strings.TrimSpace(out.APIKey) != "" && len(out.Providers) != 1 {
		return cfg, nil, fmt.Errorf("api_key must stay scoped to exactly one provider")
	}
	if pathCredKnown(out.UpstreamModelsPath, cfgCredForms(out)) && len(out.Providers) != 1 {
		return cfg, nil, fmt.Errorf("credential-bearing upstream_models_path must stay scoped to exactly one provider")
	}
	if len(out.OverwriteFields) > 0 {
		beforeFilter := append([]string(nil), out.OverwriteFields...)
		filtered := make([]string, 0, len(out.OverwriteFields))
		for _, field := range out.OverwriteFields {
			if out.hasField(field) {
				filtered = append(filtered, field)
			}
		}
		out.OverwriteFields = filtered
		_, overExplicit := updates["overwrite_fields"]
		_, fieldsChanged := updates["fields"]
		changedByFilter := len(filtered) != len(beforeFilter)
		if overExplicit || (fieldsChanged && changedByFilter) {
			applied["overwrite_fields"] = filtered
		}
	} else {
		out.OverwriteFields = nil
		// Only an explicit overwrite_fields: [] is persisted here; a fields-only
		// edit when effective overwrite was already empty must not create an
		// empty override that suppresses future host YAML overwrite settings.
	}
	return out, applied, nil
}

func loadPluginOverrides(cfg Config, pluginDir string) Config {
	path := pluginOverridePath(cfg, pluginDir)
	if path == "" {
		return cfg
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	updated, _, errApply := applyConfigUpdate(cfg, data)
	if errApply != nil {
		return cfg
	}
	return updated
}

func configMatchesLive(a, b Config) bool {
	return a.Mode == b.Mode && a.TimeoutSeconds == b.TimeoutSeconds &&
		a.BackupKeep == b.BackupKeep && a.IncludeDisabled == b.IncludeDisabled &&
		providerScopeKey(a.Providers) == providerScopeKey(b.Providers) &&
		strings.Join(a.Fields, ",") == strings.Join(b.Fields, ",") &&
		strings.Join(a.OverwriteFields, ",") == strings.Join(b.OverwriteFields, ",")
}

// savePluginOverrides validates the existing sidecar against the ORIGINAL host
// configuration, keeps only its normalized validated values, merges the new
// applied values, validates the final persisted payload against the host
// configuration and the intended live config BEFORE replacing the sidecar,
// writes it atomically, and returns the config a reload would reproduce.
// configSaveBarrier is a test-only hook placed at the start of sidecar I/O.
var configSaveBarrier func()

func savePluginOverrides(baseCfg Config, pluginDir string, expected Config, applied map[string]any) (Config, error) {
	if configSaveBarrier != nil {
		configSaveBarrier()
	}
	path := pluginOverridePath(baseCfg, pluginDir)
	if path == "" {
		return Config{}, fmt.Errorf("no writable config location for overrides")
	}
	merged := map[string]any{}
	data, errRead := os.ReadFile(path)
	if errRead != nil && !os.IsNotExist(errRead) {
		return Config{}, fmt.Errorf("cannot read existing settings file")
	}
	if errRead == nil {
		if _, existingApplied, errExisting := applyConfigUpdate(baseCfg, data); errExisting == nil {
			for k, v := range existingApplied {
				merged[k] = v
			}
		}
	}
	for k, v := range applied {
		merged[k] = v
	}
	payload, err := json.MarshalIndent(map[string]any{"config": merged}, "", "  ")
	if err != nil {
		return Config{}, err
	}
	reloaded, _, errValidate := applyConfigUpdate(baseCfg, payload)
	if errValidate != nil {
		return Config{}, fmt.Errorf("cannot persist settings that fail validation on reload")
	}
	if !configMatchesLive(reloaded, expected) {
		return Config{}, fmt.Errorf("persisted settings do not reproduce requested live settings")
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mt-settings-*.tmp")
	if err != nil {
		return Config{}, err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return Config{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return Config{}, err
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return Config{}, err
	}
	return reloaded, nil
}

func (p *pluginState) updateConfigP(req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	p.cfgUpdateMu.Lock()
	defer p.cfgUpdateMu.Unlock()
	p.mu.Lock()
	baseCfg := p.baseCfg
	pluginDir := p.pluginDir
	current := p.cfg
	secretsBefore, _, visibleBefore := p.viewStateLocked()
	_, providersReadOnlyBefore := editableConfigValues(current, secretsBefore, visibleBefore)
	p.mu.Unlock()
	if providersReadOnlyBefore && updateTouchesProviders(req.Body) {
		return jsonResp(400, map[string]any{"ok": false, "error": "provider selection is read-only while identities are redacted or the view is incomplete"})
	}
	updated, applied, err := applyConfigUpdate(current, req.Body)
	if err != nil {
		return jsonResp(400, map[string]any{"ok": false, "error": err.Error()})
	}
	// Sidecar reads/writes run WITHOUT p.mu so response interception and other
	// status readers are never blocked by stalled settings I/O.
	reloaded, err := savePluginOverrides(baseCfg, pluginDir, updated, applied)
	if err != nil {
		return jsonResp(500, map[string]any{"ok": false, "error": "could not persist settings"})
	}
	p.mu.Lock()
	p.cfg = reloaded
	p.interceptOn.Store(reloaded.InterceptResponses)
	view := p.viewCfgLocked()
	secrets, _, visible := p.viewStateLocked()
	editable, providersReadOnly := editableConfigValues(p.cfg, secrets, visible)
	p.mu.Unlock()
	return jsonResp(200, map[string]any{
		"ok":                  true,
		"config":              view,
		"editable":            editable,
		"providers_read_only": providersReadOnly,
		"capabilities": map[string]any{
			"management_api":       true,
			"response_interceptor": p.interceptOn.Load(),
		},
	})
}

func (p *pluginState) cfgPayEdit() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	secrets, _, visible := p.viewStateLocked()
	editable, providersReadOnly := editableConfigValues(p.cfg, secrets, visible)
	return map[string]any{
		"ok":                  true,
		"config":              p.viewCfgLocked(),
		"editable":            editable,
		"providers_read_only": providersReadOnly,
		"capabilities": map[string]any{
			"management_api":       true,
			"response_interceptor": p.interceptOn.Load(),
		},
		"raw_config_yaml": p.redactYAML(),
	}
}
