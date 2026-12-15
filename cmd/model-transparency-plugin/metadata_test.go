package main

import (
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"reflect"
	"strings"
	"testing"
)

func TestMetadataIdentityFields(t *testing.T) {
	meta := (&pluginState{}).metadata()
	if meta.Name != "Model Transparency" {
		t.Fatalf("metadata = %q", meta.Name)
	}
	if meta.Version != plugVer {
		t.Fatalf("metadata = %q %q", meta.Version, plugVer)
	}
	if meta.Author != "local" {
		t.Fatalf("metadata = %q", meta.Author)
	}
	if meta.GitHubRepository != "local/unpublished" {
		t.Fatalf("metadata = %q", meta.GitHubRepository)
	}
	if meta.Logo != "" {
		t.Fatalf("metadata = %q", meta.Logo)
	}
}
func TestPluginVersionDefault(t *testing.T) {
	if plugVer != "0.1.0" {
		t.Fatalf("= %q , want", plugVer)
	}
}
func TestConfigFieldsCoverConfigKeys(t *testing.T) {
	meta := (&pluginState{}).metadata()
	advertised := make(map[string]pluginapi.ConfigField, len(meta.ConfigFields))
	for _, field := range meta.ConfigFields {
		if strings.TrimSpace(field.Name) == "" {
			t.Fatal("must contain an expected value")
		}
		if strings.TrimSpace(field.Description) == "" {
			t.Fatalf("ConfigField %q", field.Name)
		}
		if _, exists := advertised[field.Name]; exists {
			t.Fatalf("ConfigField %q", field.Name)
		}
		advertised[field.Name] = field
	}
	declared := make(map[string]bool)
	configType := reflect.TypeOf(Config{})
	for i := 0; i < configType.NumField(); i++ {
		tag := configType.Field(i).Tag.Get("yaml")
		key := strings.Split(tag, ",")[0]
		if key == "" || key == "-" {
			continue
		}
		declared[key] = true
		if _, ok := advertised[key]; !ok {
			t.Errorf("Config key %q", key)
		}
	}
	for name := range advertised {
		if !declared[name] {
			t.Errorf("ConfigField %q", name)
		}
	}
}
func TestConfigFieldDefaultsMatchParser(t *testing.T) {
	meta := (&pluginState{}).metadata()
	cfg, err := parseConfig(nil)
	if err != nil {
		t.Fatalf("%v", err)
	}
	want := map[string]any{
		"mode":                 cfg.Mode,
		"timeout_seconds":      cfg.TimeoutSeconds,
		"backup_keep":          cfg.BackupKeep,
		"sync_on_start":        cfg.SyncOnStart,
		"dry_run_on_start":     cfg.DryRunOnStart,
		"interval_minutes":     cfg.IntervalMinutes,
		"fields":               cfg.Fields,
		"overwrite_fields":     []string{},
		"models_paths":         map[string]string{},
		"upstream_models_path": cfg.UpstreamModelsPath,
	}
	for _, field := range meta.ConfigFields {
		expected, checked := want[field.Name]
		if !checked {
			continue
		}
		if !reflect.DeepEqual(field.Default, expected) {
			t.Errorf("ConfigField %q %#v %#v", field.Name, field.Default, expected)
		}
	}
	for _, field := range meta.ConfigFields {
		if field.Type != pluginapi.ConfigFieldTypeEnum {
			continue
		}
		if len(field.EnumValues) == 0 {
			t.Fatalf("enum %q has no", field.Name)
		}
		defaultValue, _ := field.Default.(string)
		found := false
		for _, candidate := range field.EnumValues {
			if candidate == defaultValue {
				found = true
			}
		}
		if !found {
			t.Fatalf("enum %q %q is of %v", field.Name, defaultValue, field.EnumValues)
		}
	}
}
