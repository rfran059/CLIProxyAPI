package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func discPlugin(t *testing.T, config string) (*pluginState, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatalf("write %v", err)
	}
	return &pluginState{cfg: Config{
		ConfigPath:     path,
		Mode:           "missing",
		Fields:         append([]string(nil), allF...),
		TimeoutSeconds: 5,
		BackupKeep:     3,
	}, stop: make(chan struct{})}, path
}
func provFx(baseURL string) string {
	return fmt.Sprintf(`config-version: 8
api-keys:
    openai-compatibility:
        - name: Spark
          base-url: %s
          keys:
            - api-key: key-spark
          models:
            - name: spark-x2.6
`, baseURL)
}
func TestModelsPathFallsBackToModels(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			http.NotFound(w, r)
		case "/v2/models":
			wb(w, `{"data":[{"id":"spark-x2.6","name":"Spark X2.6","context_length":128000,"modalities":{"input":["text"]}}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	p, path := discPlugin(t, provFx(server.URL+"/v2"))
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v (%s)", err, report.Error)
	}
	if report.Providers[0].Endpoint != "/models" {
		t.Fatalf("expected got %q", report.Providers[0].Endpoint)
	}
	providers := readProv(t, path)
	model := firstMod(t, providers[0])
	if model["display-name"] != "Spark X2.6" || model["max-context-length"] != 128000 {
		t.Fatalf("metadata not %v", model)
	}
}
func TestModelsPathExplicitOverride(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path != "/custom/catalog" {
			http.NotFound(w, r)
			return
		}
		wb(w, `{"data":[{"id":"spark-x2.6","display_name":"Spark"}]}`)
	})
	p, path := discPlugin(t, provFx(server.URL))
	p.cfg.ModelsPaths = map[string]string{"Spark": "/custom/catalog"}
	report, err := rs(p, false)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if report.Providers[0].Endpoint != "/custom/catalog" {
		t.Fatalf("override not %q", report.Providers[0].Endpoint)
	}
	if got := firstMod(t, readProv(t, path)[0])["display-name"]; got != "Spark" {
		t.Fatalf("metadata not %v", got)
	}
}
func TestModelsPathDoesNotRetryServerErrors(t *testing.T) {
	var calls int
	server := nsrvT(t, func(w hw, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	})
	p, _ := discPlugin(t, provFx(server.URL))
	report, err := rs(p, false)
	if err == nil || report.OK {
		t.Fatalf("expected got %+v", report)
	}
	if calls != 1 {
		t.Fatalf("500 must not %d", calls)
	}
}
func TestModelsPathCandidates(t *testing.T) {
	cfg := Config{}
	got := cfg.pathCand("Any")
	if len(got) != 2 || got[0] != "/v1/models" || got[1] != "/models" {
		t.Fatalf("default %v", got)
	}
	cfg.ModelsPaths = map[string]string{"spark": "/v2/catalog"}
	if got := cfg.pathCand("Spark"); len(got) != 1 || got[0] != "/v2/catalog" {
		t.Fatalf("override %v", got)
	}
	cfg2 := Config{UpstreamModelsPath: "/custom/upstream"}
	if got := cfg2.pathCand("Any"); len(got) != 3 || got[0] != "/custom/upstream" || got[1] != "/v1/models" || got[2] != "/models" {
		t.Fatalf("fallback: %v", got)
	}
	cfg2.ModelsPaths = map[string]string{"Spark": "/v1/models?api_key=CANARY"}
	if got := cfg2.pathCand("spark"); len(got) != 1 || got[0] != "/v1/models?api_key=CANARY" {
		t.Fatalf("scoped %v", got)
	}
	cfg3 := Config{UpstreamModelsPath: "/v1/models"}
	if got := cfg3.pathCand("Any"); len(got) != 2 || got[0] != "/v1/models" || got[1] != "/models" {
		t.Fatalf("dedup of %v", got)
	}
}
