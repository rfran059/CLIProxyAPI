package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Round-44 regressions.

// A1: catalog-word credential still counts as bearing (positive match
// wins over routing exemption); ordinary catalog routes still work.
func TestR44CatalogWordCredentialCounts(t *testing.T) {
	// Unit: credential "models" and "v2" are known → components found.
	if comps := credentialComponents("/v1/models", []string{"models"}); len(comps) == 0 {
		t.Fatal("credential equal to catalog word 'models' must count")
	}
	if comps := credentialComponents("/v2/models", []string{"v2"}); len(comps) == 0 {
		t.Fatal("credential equal to version word 'v2' must count")
	}
	// Ordinary catalog routes with no such credential: no components.
	if comps := credentialComponents("/v1/models", []string{"somekey44"}); len(comps) != 0 {
		t.Fatalf("ordinary catalog route must not count: %v", comps)
	}
	// E2E: B's path containing A's catalog-word credential refused.
	var hitsB int32
	srvA := nsrvT(t, func(w hw, r *http.Request) { wb(w, dataBody(modelJ("auto/model-a", "CleanA"))) })
	srvB := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hitsB)
		wb(w, dataBody(modelJ("auto/model-a", "CleanB")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: ProvA\n          base-url: " + srvA.URL + "\n" +
		"          keys:\n            - api-key: \"models\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"        - name: ProvB\n          base-url: " + srvB.URL + "/models\"\n" +
		"          keys:\n            - api-key: \"keyB44\"\n" +
		"          models:\n            - name: auto/model-a\n"
	// Fix the stray quote fixture above (keep it simple and valid):
	content = strings.Replace(content, "/models\"\n", "/models\n", 1)
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hitsB) != 0 {
		t.Fatalf("B base path containing A's catalog-word credential must refuse, hits=%d", hitsB)
	}
}

// A2: malformed query refused pre-dispatch; structured raw-pair
// harvesting protects reflections from dropped pairs.
func TestR44MalformedQueryRefusedAndHarvested(t *testing.T) {
	if provOwnsCredentialPath(Config{}, "X", []provCred{{apiKey: "k"}}, "/v1/models?bad=%zz", []string{"k"}, nil) {
		t.Fatal("malformed query must not be owned")
	}
	if !provOwnsCredentialPath(Config{}, "X", []provCred{{apiKey: "k"}}, "/v1/models?ok=1", []string{"k"}, nil) {
		t.Fatal("valid query without credentials must be owned")
	}
	// Raw pair with malformed OTHER pair: structured component of the
	// well-formed pair still harvested.
	forms, _, _ := urlSecFlagEx("/v1/models?good=Bearer%20raw44cred&bad=%zz", "")
	has := false
	for _, f := range forms {
		if f == "raw44cred" {
			has = true
		}
	}
	if !has {
		t.Fatalf("structured component of raw pair must be harvested: %v", forms)
	}
	// E2E: malformed configured query → zero hits.
	var hits int32
	srv := nsrvT(t, func(w hw, r *http.Request) {
		atomicAdd(&hits)
		wb(w, dataBody(modelJ("auto/model-a", "Clean44")))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: BadQProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"kbadq44\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always",
		UpstreamModelsPath: "/v1/models?bad=%zz",
	}}
	_, _ = p.runSync(ctxBG, syncOpts{})
	if atomicLoad(&hits) != 0 {
		t.Fatalf("malformed query must never reach transport, hits=%d", hits)
	}
	// Redirect to malformed query is rejected by the barrier.
	srvR := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			http.Redirect(w, r, "/final?bad=%zz", http.StatusFound)
			return
		}
		wb(w, dataBody(modelJ("auto/model-a", "Clean44")))
	})
	content2 := strings.Replace(content, srv.URL, srvR.URL, 1)
	path2, _ := writeProbeCfg(t, content2)
	before2 := string(rd(path2))
	p2 := &pluginState{cfg: Config{ConfigPath: path2, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep2, _ := p2.runSync(ctxBG, syncOpts{})
	if rep2.Written || string(rd(path2)) != before2 {
		t.Fatalf("malformed redirect query must not authorize writes: %+v", rep2)
	}
}

// B1: strict pagination envelope.
func TestR44PaginationEnvelopeStrict(t *testing.T) {
	bad := map[string]string{
		"dup-has_more":      `{"data":[{"id":"a"}],"has_more":false,"has_more":true}`,
		"dup-last_id":       `{"data":[{"id":"a"}],"last_id":"x","last_id":"y"}`,
		"null-has_more":     `{"data":[{"id":"a"}],"has_more":null}`,
		"string-has_more":   `{"data":[{"id":"a"}],"has_more":"yes"}`,
		"has_more-nocursor": `{"data":[{"id":"a"}],"has_more":true}`,
		"null-cursor":       `{"data":[{"id":"a"}],"has_more":true,"last_id":null}`,
	}
	for name, body := range bad {
		if _, err := parseUpList(context.Background(), []byte(body), -1); err == nil {
			t.Fatalf("%s: must be rejected", name)
		}
	}
	good := `{"data":[{"id":"a"}],"has_more":false}`
	if _, err := parseUpList(context.Background(), []byte(good), -1); err != nil {
		t.Fatalf("valid envelope must pass: %v", err)
	}
	// E2E: null has_more catalog never writes.
	srv := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"data":[{"id":"auto/model-a","name":"Clean44","context_length":8192}],"has_more":null}`)
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: NullHMProv\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"knull44\"\n" +
		"          models:\n            - name: auto/model-a\n" +
		"              display-name: Original44\n"
	path, _ := writeProbeCfg(t, content)
	before := string(rd(path))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	if rep.Written || string(rd(path)) != before {
		t.Fatalf("null has_more must never write: %+v", rep)
	}
	fmt.Println("r44 done")
}
