package main

import (
	"net/http"
	"strings"
	"testing"
)

// Real-world upstream /v1/models shapes beyond CPA's own catalog:
// OpenRouter-style nested architecture and supported_parameters.

func TestUpstreamOpenRouterShapeParse(t *testing.T) {
	raw := []byte(`{"id":"anthropic/claude-sonnet-4","name":"Anthropic: Claude Sonnet 4","context_length":200000,
		"architecture":{"modality":"text+image->text","input_modalities":["text","image"],"output_modalities":["text"]},
		"supported_parameters":["temperature","reasoning","include_reasoning"]}`)
	m := parseUpM(raw)
	if m.DisplayName != "Anthropic: Claude Sonnet 4" {
		t.Fatalf("display name: %q", m.DisplayName)
	}
	if m.ContextLength != 200000 {
		t.Fatalf("context length: %d", m.ContextLength)
	}
	if strings.Join(m.Input, ",") != "text,image" || strings.Join(m.Output, ",") != "text" {
		t.Fatalf("modalities: in=%v out=%v", m.Input, m.Output)
	}
	if !m.Reasoning {
		t.Fatal("supported_parameters reasoning must set Reasoning")
	}
}

func TestUpstreamArchModalityStringOnly(t *testing.T) {
	m := parseUpM([]byte(`{"id":"g/a","architecture":{"modality":"text+image->text"}}`))
	if strings.Join(m.Input, ",") != "text,image" || strings.Join(m.Output, ",") != "text" {
		t.Fatalf("modality string parse: in=%v out=%v", m.Input, m.Output)
	}
	// Top-level modalities win over architecture when both are present.
	m2 := parseUpM([]byte(`{"id":"g/b","modalities":{"input":["text"],"output":["audio"]},"architecture":{"input_modalities":["text","image"],"output_modalities":["text"]}}`))
	if strings.Join(m2.Input, ",") != "text" || strings.Join(m2.Output, ",") != "audio" {
		t.Fatalf("top-level modalities must win: in=%v out=%v", m2.Input, m2.Output)
	}
	// Explicit top-level reasoning:false beats supported_parameters.
	m3 := parseUpM([]byte(`{"id":"g/c","reasoning":false,"supported_parameters":["reasoning"]}`))
	if m3.Reasoning {
		t.Fatal("explicit reasoning:false must not be overridden by supported_parameters")
	}
}

func TestUpstreamShapeEdgeCases(t *testing.T) {
	// supported_parameters: case and whitespace variants.
	for _, p := range []string{" Reasoning ", "INCLUDE_REASONING", "reasoning"} {
		m := parseUpM([]byte(`{"id":"g/x","supported_parameters":["temperature",` + `"` + p + `"]}`))
		if !m.Reasoning {
			t.Fatalf("supported_parameters entry %q must set Reasoning", p)
		}
	}
	// architecture present but not an object must be ignored safely.
	for _, raw := range []string{
		`{"id":"g/y","architecture":"openrouter"}`,
		`{"id":"g/y","architecture":null}`,
	} {
		m := parseUpM([]byte(raw))
		if m.ID != "g/y" || len(m.Input) != 0 || len(m.Output) != 0 {
			t.Fatalf("non-object architecture must be ignored: %+v", m)
		}
	}
	// input_modalities present, output_modalities absent: the summary
	// string fills only the output side.
	m := parseUpM([]byte(`{"id":"g/z","architecture":{"input_modalities":["text","image"],"modality":"text->text+audio"}}`))
	if strings.Join(m.Input, ",") != "text,image" {
		t.Fatalf("array input must win: %v", m.Input)
	}
	if strings.Join(m.Output, ",") != "text,audio" {
		t.Fatalf("modality string must fill missing output: %v", m.Output)
	}
}

func TestSyncOpenRouterShapeEndToEnd(t *testing.T) {
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"anthropic/claude-sonnet-4","name":"Anthropic: Claude Sonnet 4","context_length":200000,
			"architecture":{"modality":"text+image->text","input_modalities":["text","image"],"output_modalities":["text"]},
			"supported_parameters":["temperature","reasoning"]}]}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Gate\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kworld\"\n" +
		"          models:\n            - name: anthropic/claude-sonnet-4\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "missing"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if !rep.Written {
		t.Fatalf("openrouter-shaped metadata must be written: %+v", rep)
	}
	live := string(rd(path))
	for _, want := range []string{
		"Anthropic: Claude Sonnet 4",
		"max-context-length: 200000",
		"input-modalities:",
		"- image",
		"output-modalities:",
		"- text",
	} {
		if !strings.Contains(live, want) {
			t.Fatalf("missing %q in synced config:\n%s", want, live)
		}
	}
}
