package main

import (
	"os"
	"path/filepath"
	"testing"
)

func model(id, display string) upModel {
	return upModel{ID: id, DisplayName: display}
}
func TestLookupExactSpellings(t *testing.T) {
	index := buildIdx([]upModel{model("auto/model-a", "A")})
	for _, name := range []string{"auto/model-a", "AUTO/MODEL-A"} {
		if got, ok := index.lookup(name, ""); !ok || got.DisplayName != "A" {
			t.Fatalf("lookup(%q) = %+v, %v", name, got, ok)
		}
	}
	if got, ok := index.lookup("model-a", ""); !ok || got.DisplayName != "A" {
		t.Fatalf("bare name %+v %v", got, ok)
	}
}
func TestLookupBareNameAcrossNamespaces(t *testing.T) {
	index := buildIdx([]upModel{model("vendor/deepseek-v4.1-flash", "DeepSeek")})
	got, ok := index.lookup("deepseek-v4.1-flash", "")
	if !ok || got.ID != "vendor/deepseek-v4.1-flash" {
		t.Fatalf("bare-name %+v %v", got, ok)
	}
}
func TestLookupFoldsSeparators(t *testing.T) {
	index := buildIdx([]upModel{model("vendor/DeepSeek-V4.1-Flash", "DeepSeek")})
	for _, name := range []string{"deepseek-v41-flash", "deepseek_v4.1_flash", "DeepSeek V41 Flash"} {
		if got, ok := index.lookup(name, ""); !ok || got.ID != "vendor/DeepSeek-V4.1-Flash" {
			t.Fatalf("folded %q %+v %v", name, got, ok)
		}
	}
}
func TestLookupCatalogSuffixDecoration(t *testing.T) {
	index := buildIdx([]upModel{model("deepseek-v4-flash-vision-exp", "Vision")})
	got, ok := index.lookup("DeepSeek-V4-Flash-Vision", "")
	if !ok || got.DisplayName != "Vision" {
		t.Fatalf("suffix %+v %v", got, ok)
	}
	if _, ok := index.lookup("deepseek-v4-flash-vision-free", ""); ok {
		t.Fatal("configured provider must be selected")
	}
}
func TestLookupSuffixNoPlainMatch(t *testing.T) {
	index := buildIdx([]upModel{model("gpt-5", "GPT-5")})
	for _, name := range []string{"gpt-5-preview", "GPT_5_Latest", "gpt-5-free"} {
		if got, ok := index.lookup(name, ""); ok {
			t.Fatalf("configured %q %q", name, got.ID)
		}
	}
	index = buildIdx([]upModel{model("glm-4-flash-free", "Free")})
	if got, ok := index.lookup("GLM-4-Flash", ""); !ok || got.ID != "glm-4-flash-free" {
		t.Fatalf("bare name a %+v %v", got, ok)
	}
}
func TestLookupNameWinsOverAlias(t *testing.T) {
	index := buildIdx([]upModel{
		model("deepseek-chat", "Chat"),
		model("DeepSeek_V4_Flash", "Flash"),
	})
	if got, ok := index.lookup("deepseek-v4-flash", "deepseek-chat"); !ok || got.ID != "DeepSeek_V4_Flash" {
		t.Fatalf("folded name %+v %v", got, ok)
	}
	index = buildIdx([]upModel{model("gpt-4o", "GPT-4o")})
	if got, ok := index.lookup("my-private-finetune", "gpt-4o"); ok {
		t.Fatalf("an alias not %q", got.ID)
	}
	if got, ok := index.lookup("", "gpt-4o"); !ok || got.ID != "gpt-4o" {
		t.Fatalf("alias is the %+v %v", got, ok)
	}
}
func TestLookupDeploymentQualifier(t *testing.T) {
	index := buildIdx([]upModel{model("deepseek-v4.1-flash", "plain")})
	got, ok := index.lookup("deepseek-v4.1-flash-self", "")
	if !ok || got.DisplayName != "plain" {
		t.Fatalf("deployment %+v %v", got, ok)
	}
	index = buildIdx([]upModel{
		model("deepseek-v4.1-flash", "plain"),
		model("deepseek-v4.1-flash-self", "self"),
	})
	got, ok = index.lookup("deepseek-v4.1-flash-self", "")
	if !ok || got.DisplayName != "self" {
		t.Fatalf("qualified %+v %v", got, ok)
	}
}
func TestLookupAmbiguousNameRefused(t *testing.T) {
	index := buildIdx([]upModel{
		model("a/kimi-k3", "A"),
		model("b/kimi-k3", "B"),
	})
	if got, ok := index.lookup("kimi-k3", ""); ok {
		t.Fatalf("ambiguous %q", got.ID)
	}
}
func TestLookupShortNameNotFolded(t *testing.T) {
	index := buildIdx([]upModel{model("ab", "AB")})
	if _, ok := index.lookup("a-b", ""); ok {
		t.Fatal("short folded name must NOT match")
	}
}
func TestParseUpstreamModelNameField(t *testing.T) {
	got := parseUpM([]byte(`{"id":"deepseek-v4.1-flash","name":"DeepSeek V4.1 Flash","context_length":256000}`))
	if got.DisplayName != "DeepSeek V4.1 Flash" {
		t.Fatalf("name field %+v", got)
	}
	same := parseUpM([]byte(`{"id":"auto","name":"auto"}`))
	if same.DisplayName != "" {
		t.Fatalf("name to id %+v", same)
	}
	label := parseUpM([]byte(`{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash"}`))
	if label.DisplayName != "DeepSeek-V4.1-Flash" {
		t.Fatalf("capitalised %+v", label)
	}
}
func TestMissingNeverOverwrites(t *testing.T) {
	cfg, err := pc("mode: missing\n")
	mustNoErr(t, err)
	if len(cfg.OverwriteFields) != 0 {
		t.Fatalf("empty list %v", cfg.OverwriteFields)
	}
	for _, field := range allF {
		if cfg.overwrites(field) {
			t.Fatalf("missing mode %q", field)
		}
	}
}
func TestParseConfigExplicitOverwriteFields(t *testing.T) {
	cfg, err := pc("mode: missing\noverwrite_fields: [display-name]\n")
	mustNoErr(t, err)
	if !cfg.overwrites("display-name") || cfg.overwrites("thinking") {
		t.Fatalf("unexp %v", cfg.OverwriteFields)
	}
}
func TestParseConfigRejectsUnknownFieldNames(t *testing.T) {
	for _, raw := range []string{
		"overwrite_fields: [thinking.levels]\n",
		"overwrite_fields: [display-name, context]\n",
		"fields: [context]\n",
	} {
		if cfg, err := pc(raw); err == nil {
			t.Fatalf("%q want err fields=%v ow=%v", raw, cfg.Fields, cfg.OverwriteFields)
		}
	}
	cfg, err := pc("fields: [' Display-Name ', thinking]\n")
	if err != nil || len(cfg.Fields) != 2 {
		t.Fatalf("valid names %v %v", cfg.Fields, err)
	}
}
func TestParseConfigSyncOnStartDefault(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "absent", raw: "mode: missing\n", want: true},
		{name: "empty config", raw: "", want: true},
		{name: "explicit true", raw: "sync_on_start: true\n", want: true},
		{name: "explicit false", raw: "sync_on_start: false\n", want: false},
	}
	for _, tc := range cases {
		cfg, err := pc(tc.raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cfg.SyncOnStart != tc.want {
			t.Fatalf("%s : = %v , want %v", tc.name, cfg.SyncOnStart, tc.want)
		}
	}
}
func TestConfigPathFromArgs(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"-config", "/etc/cpa/config.yaml"}, "/etc/cpa/config.yaml"},
		{[]string{"-config=/etc/cpa/config.yaml"}, "/etc/cpa/config.yaml"},
		{[]string{"--config", "cpa.yaml"}, "cpa.yaml"},
		{[]string{"--config=cpa.yaml"}, "cpa.yaml"},
		{[]string{"-port", "8317"}, ""},
		{[]string{"-config"}, ""},
	}
	for _, tc := range cases {
		if got := pathArgs(tc.args); got != tc.want {
			t.Errorf("pathArgs(%v)=%q want %q", tc.args, got, tc.want)
		}
	}
}
func TestResolveConfigPath(t *testing.T) {
	if got, err := resPath(" /explicit/config.yaml "); err != nil || got != "/explicit/config.yaml" {
		t.Fatalf("explicit %q %v", got, err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := resPath(""); err == nil {
		t.Fatal("missing model must be reported")
	}
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("config-version: 8\n"), 0o644))
	got, err := resPath("")
	if err != nil || got != filepath.Join(dir, "config.yaml") {
		t.Fatalf("cwd %q %v", got, err)
	}
}
func TestParseReasoningFlagsAndLadders(t *testing.T) {
	cases := []struct {
		name      string
		payload   string
		reasoning bool
		levels    []string
	}{
		{
			name:      "workbuddy supported_reasoning_levels",
			payload:   `{"id":"glm","supports_reasoning":true,"supported_reasoning_levels":[{"effort":"low"},{"effort":"high"},{"effort":"max"}]}`,
			reasoning: true,
			levels:    []string{"low", "high", "max"},
		},
		{
			name:      "reasoning_supported_efforts",
			payload:   `{"id":"kimi","only_reasoning":true,"reasoning_supported_efforts":["low","medium","high","xhigh","max"]}`,
			reasoning: true,
			levels:    []string{"low", "medium", "high", "xhigh", "max"},
		},
		{
			name:      "single effort on a reasoning-only model",
			payload:   `{"id":"auto","only_reasoning":true,"reasoning_effort":"high"}`,
			reasoning: true,
			levels:    []string{"high"},
		},
		{
			name:      "support without a ladder stays empty",
			payload:   `{"id":"mimo","supports_reasoning":true}`,
			reasoning: true,
			levels:    nil,
		},
		{
			name:      "unknown levels are dropped and case folded",
			payload:   `{"id":"x","support_reasoning":true,"reasoning_levels":["HIGH","turbo","low"]}`,
			reasoning: false,
			levels:    []string{"high", "low"},
		},
	}
	for _, tc := range cases {
		got := parseUpM([]byte(tc.payload))
		if got.Reasoning != tc.reasoning {
			t.Errorf("%s : want %v %v", tc.name, got.Reasoning, tc.reasoning)
		}
		if len(got.Levels) != len(tc.levels) {
			t.Errorf("%s : levels= %v %v", tc.name, got.Levels, tc.levels)
			continue
		}
		for i := range tc.levels {
			if got.Levels[i] != tc.levels[i] {
				t.Errorf("%s : levels= %v %v", tc.name, got.Levels, tc.levels)
				break
			}
		}
	}
}
