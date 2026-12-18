package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func parseModelForVisionTest(t *testing.T, raw string) upModel {
	t.Helper()
	var msg json.RawMessage = []byte(raw)
	return parseUpM(msg)
}

func TestVisionModalityPrecedenceAndFallbacks(t *testing.T) {
	t.Run("enable vision boolean does not mask richer architecture list", func(t *testing.T) {
		raw := `{
			"id":"arch-enable",
			"enable_vision_input": true,
			"architecture":{
				"input_modalities":["text","image","audio"],
				"output_modalities":["text"]
			}
		}`
		m := parseModelForVisionTest(t, raw)
		if got, want := m.Input, []string{"text", "image", "audio"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("input modalities = %v, want %v", got, want)
		}
		if got, want := m.Output, []string{"text"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("output modalities = %v, want %v", got, want)
		}
	})

	t.Run("explicit modalities beat architecture and booleans", func(t *testing.T) {
		raw := `{
			"id":"explicit-wins",
			"modalities":{"input":["text"],"output":["text"]},
			"enable_vision_input": true,
			"supports_vision": true,
			"architecture":{
				"input_modalities":["text","image","audio"],
				"output_modalities":["audio"]
			}
		}`
		m := parseModelForVisionTest(t, raw)
		if got, want := m.Input, []string{"text"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("input modalities = %v, want %v", got, want)
		}
		if got, want := m.Output, []string{"text"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("output modalities = %v, want %v", got, want)
		}
	})

	t.Run("vision boolean fallback", func(t *testing.T) {
		m := parseModelForVisionTest(t, `{"id":"bool-vision","supports_vision":true}`)
		if got, want := m.Input, []string{"text", "image"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("input modalities = %v, want %v", got, want)
		}
	})

	t.Run("absent and false vision metadata stay empty", func(t *testing.T) {
		for _, raw := range []string{
			`{"id":"commandcode-text","owned_by":"command-code","context_length":1000000}`,
			`{"id":"false-vision","supports_vision":false,"vision_enabled":false}`,
		} {
			m := parseModelForVisionTest(t, raw)
			if len(m.Input) != 0 {
				t.Fatalf("expected no inferred input modalities, got %v", m.Input)
			}
		}
	})
}

func TestVisionModalitiesReachSyncYAML(t *testing.T) {
	raw := `{
		"id":"arch-enable",
		"enable_vision_input": true,
		"architecture":{
			"input_modalities":["text","image","audio"],
			"output_modalities":["text"]
		}
	}`
	up := parseModelForVisionTest(t, raw)

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("name: arch-enable\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		t.Fatalf("unexpected YAML document: %+v", doc)
	}
	model := doc.Content[0]

	cfg := Config{
		Fields:          []string{"input-modalities", "output-modalities"},
		Mode:            "always",
		OverwriteFields: []string{"input-modalities", "output-modalities"},
	}
	changes := applyFlds(model, up, cfg)
	var sawInput, sawOutput bool
	for _, change := range changes {
		switch change.Field {
		case "input-modalities":
			sawInput = true
		case "output-modalities":
			sawOutput = true
		}
	}
	if !sawInput || !sawOutput {
		t.Fatalf("applyFlds changes = %+v, want input/output modality changes", changes)
	}

	var encoded bytes.Buffer
	enc := yaml.NewEncoder(&encoded)
	if err := enc.Encode(model); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	if err := yaml.Unmarshal(encoded.Bytes(), &got); err != nil {
		t.Fatalf("decode encoded model: %v\n%s", err, encoded.String())
	}
	if !reflect.DeepEqual(got["input-modalities"], []any{"text", "image", "audio"}) {
		t.Fatalf("synced input-modalities = %#v, YAML:\n%s", got["input-modalities"], encoded.String())
	}
	if !reflect.DeepEqual(got["output-modalities"], []any{"text"}) {
		t.Fatalf("synced output-modalities = %#v, YAML:\n%s", got["output-modalities"], encoded.String())
	}
	if strings.Contains(encoded.String(), "supports_vision") {
		t.Fatalf("provider-only vision boolean leaked into CPA config:\n%s", encoded.String())
	}
}

func TestVisionAbsentOrFalseDoesNotOverwriteExistingModalities(t *testing.T) {
	for _, raw := range []string{
		`{"id":"commandcode-text","object":"model","owned_by":"command-code","context_length":1000000,"supported_endpoints":["/chat/completions","/responses"]}`,
		`{"id":"commandcode-false","object":"model","owned_by":"command-code","context_length":1000000,"supported_endpoints":["/chat/completions","/responses"],"supports_vision":false,"vision_enabled":false}`,
	} {
		up := parseModelForVisionTest(t, raw)
		if len(up.Input) != 0 || len(up.Output) != 0 {
			t.Fatalf("expected no upstream modalities for %s, got input=%v output=%v", raw, up.Input, up.Output)
		}

		existing := `name: commandcode-text
input-modalities: [text, image]
output-modalities: [text]
`
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(existing), &doc); err != nil {
			t.Fatal(err)
		}
		model := doc.Content[0]
		cfg := Config{
			Fields:          []string{"input-modalities", "output-modalities"},
			Mode:            "always",
			OverwriteFields: []string{"input-modalities", "output-modalities"},
		}

		changes := applyFlds(model, up, cfg)
		for _, change := range changes {
			if change.Field == "input-modalities" || change.Field == "output-modalities" {
				t.Fatalf("absent/false vision metadata must not produce modality changes, got %+v from %s", change, raw)
			}
		}

		var encoded bytes.Buffer
		enc := yaml.NewEncoder(&encoded)
		if err := enc.Encode(model); err != nil {
			t.Fatal(err)
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}

		var got map[string]any
		if err := yaml.Unmarshal(encoded.Bytes(), &got); err != nil {
			t.Fatalf("decode model: %v\n%s", err, encoded.String())
		}
		if !reflect.DeepEqual(got["input-modalities"], []any{"text", "image"}) {
			t.Fatalf("existing input modalities were not preserved for %s: %#v\n%s", raw, got["input-modalities"], encoded.String())
		}
		if !reflect.DeepEqual(got["output-modalities"], []any{"text"}) {
			t.Fatalf("existing output modalities were not preserved for %s: %#v\n%s", raw, got["output-modalities"], encoded.String())
		}
	}
}
