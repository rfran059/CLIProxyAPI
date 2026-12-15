package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
)

const stepCatalog = `{"object":"list","data":[{"id":"step-5","object":"model","owned_by":"stepai","max_input_tokens":1024000,"max_output_tokens":64000,"enable_vision_input":true,"enable_reason":true,"supported_protocols":["chat","messages","responses"],"reasoning_effort_support_list":["low","medium","high","xhigh","max"]}]}`

func TestSyncStepFunMetadata(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path != "/step_plan/v1/models" {
			http.NotFound(w, r)
			return
		}
		wb(w, stepCatalog)
	})
	p, path := discPlugin(t, fmt.Sprintf(`config-version: 8
api-keys:
    openai-compatibility:
        - name: StepFun
          base-url: %s/step_plan/v1
          models:
            - name: step-5
              alias: step-5
              output-modalities: [text]
`, server.URL))
	p.cfg.Mode = "always"
	r, err := rs(p, false)
	if err != nil || !r.Written || len(r.Providers) != 1 || r.Providers[0].Matched != 1 || r.Providers[0].Endpoint != "/v1/models" {
		t.Fatalf("no StepFun write %+v %v", r, err)
	}
	model := firstMod(t, readProv(t, path)[0])
	if model["max-context-length"] != 1024000 || !reflect.DeepEqual(model["input-modalities"], []any{"text", "image"}) {
		t.Errorf("unexp %v", model)
	}
	thinking, _ := model["thinking"].(map[string]any)
	if !reflect.DeepEqual(thinking["levels"], []any{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("unexp %v", thinking)
	}
	if model["name"] != "step-5" || model["alias"] != "step-5" || model["display-name"] != nil || !reflect.DeepEqual(model["output-modalities"], []any{"text"}) {
		t.Errorf("existing or %v", model)
	}
	r, err = rs(p, false)
	if err != nil || r.Written || r.ChangedFields != 0 {
		t.Fatalf("second sync not no-op %+v %v", r, err)
	}
}
func TestStepFunVisionFallback(t *testing.T) {
	for _, tt := range []struct {
		name, fields  string
		input, output []string
	}{
		{"output only", `"enable_vision_input":true,"modalities":{"output":["text"]}`, []string{"text", "image"}, []string{"text"}},
		{"explicit input wins", `"enable_vision_input":true,"modalities":{"input":["audio"]}`, []string{"audio"}, nil},
		{"false does not invent text", `"enable_vision_input":false`, nil, nil},
		{"missing does not invent text", `"object":"model"`, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := parseUpM(json.RawMessage(`{"id":"example",` + tt.fields + `}`))
			if !slices.Equal(m.Input, tt.input) || !slices.Equal(m.Output, tt.output) {
				t.Errorf("input/output = %v/%v, want %v/%v", m.Input, m.Output, tt.input, tt.output)
			}
		})
	}
}
func TestStepFunReasoningFallback(t *testing.T) {
	for _, tt := range []struct {
		name, fields string
		levels       []string
	}{
		{"filter and normalize", `"enable_reason":true,"reasoning_effort_support_list":[" Low ","low","turbo","MAX"]`, []string{"low", "max"}},
		{"explicit ladder wins", `"enable_reason":true,"reasoning_levels":["medium"],"reasoning_effort_support_list":["max"]`, []string{"medium"}},
		{"explicit false wins", `"reasoning":false,"enable_reason":true,"reasoning_effort_support_list":["max"]`, nil},
		{"legacy false wins", `"supports_reasoning":false,"enable_reason":true,"reasoning_effort_support_list":["max"]`, nil},
		{"existing flags still use OR", `"reasoning":false,"supports_reasoning":true,"reasoning_levels":["high"],"enable_reason":false`, []string{"high"}},
		{"null is not a boolean declaration", `"reasoning":null,"enable_reason":true,"reasoning_effort_support_list":["max"]`, []string{"max"}},
		{"legacy single effort wins", `"only_reasoning":true,"reasoning_effort":"high","reasoning_effort_support_list":["low","max"]`, []string{"high"}},
		{"no support flag", `"reasoning_effort_support_list":["max"]`, nil},
		{"no valid levels", `"enable_reason":true,"reasoning_effort_support_list":["turbo"]`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := parseUpM(json.RawMessage(`{"id":"example",` + tt.fields + `}`))
			levels, _ := m.valueFor("thinking").([]string)
			if !reflect.DeepEqual(levels, tt.levels) {
				t.Errorf("thinking = %v %v", levels, tt.levels)
			}
		})
	}
}
