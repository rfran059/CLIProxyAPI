package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Round-54 regressions.

// A1: opaque Location and repeated distinct Location headers on an
// unfollowed 3xx are terminal; credential absent from diagnostics.
func TestR54OpaqueAndRepeatedLocationTerminal(t *testing.T) {
	for name, locs := range map[string][]string{
		"opaque":   {"mailto:r54loccred@example.com"},
		"repeated": {"http://h/a", "http://h/r54loccred"},
	} {
		cred := "r54loccred"
		srv := nsrvT(t, func(w hw, r *http.Request) {
			for _, l := range locs {
				w.Header().Add("Location", l)
			}
			w.WriteHeader(http.StatusMultipleChoices)
			_, _ = w.Write([]byte(`{"error":"x ` + cred + ` y"}`))
		})
		content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
			"        - name: Loc54\n          base-url: " + srv.URL + "\n" +
			"          keys:\n            - api-key: \"k54\"\n" +
			"          models:\n            - name: auto/model-a\n"
		path, _ := writeProbeCfg(t, content)
		p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
		rep, errRun := p.runSync(ctxBG, syncOpts{})
		if errRun == nil {
			t.Fatalf("%s: must fail terminally: %+v", name, rep)
		}
		if strings.Contains(rep.Error, cred) || strings.Contains(errRun.Error(), cred) {
			t.Fatalf("%s: diagnostic leaked Location credential: %q", name, rep.Error)
		}
		for _, pr := range rep.Providers {
			if strings.Contains(pr.UpstreamErr, cred) {
				t.Fatalf("%s: provider diagnostic leaked: %+v", name, pr)
			}
		}
	}
}

// A2: percent-encoded credential segment in endpoint survives
// redactU's allowlist but must be masked by redactUSec's
// credential-aware rendering (returned + stored).
func TestR54EncodedSegmentInUpstreamErr(t *testing.T) {
	cred := "r54encseg"
	encPath := "/v1/" + cred[:3] + "%37" + cred[4:] // encode one char
	srv := nsrvT(t, func(w hw, r *http.Request) {
		// Base URL itself carries the encoded segment so the
		// endpoint in errors contains it.
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Enc54\n          base-url: \"" + srv.URL + encPath + "\"\n" +
		"          keys:\n            - api-key: \"" + cred + "\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10, Fields: allF, Mode: "always"}}
	rep, _ := p.runSync(ctxBG, syncOpts{})
	joined := rep.Error
	for _, pr := range rep.Providers {
		joined += pr.UpstreamErr + pr.Endpoint
	}
	if strings.Contains(joined, cred) || strings.Contains(joined, cred[:3]+"%37") {
		t.Fatalf("encoded credential segment leaked in diagnostics: %q", joined)
	}
	p.mu.Lock()
	stored := p.last
	p.mu.Unlock()
	if stored != nil {
		s2 := stored.Error
		for _, pr := range stored.Providers {
			s2 += pr.UpstreamErr + pr.Endpoint
		}
		if strings.Contains(s2, cred) || strings.Contains(s2, cred[:3]+"%37") {
			t.Fatalf("stored diagnostic leaked encoded segment: %q", s2)
		}
	}
	// Direct unit: redactUSec masks decoded-segment matches.
	raw := "http://host/v1/" + cred[:3] + "%37" + cred[4:] + "/models"
	if got := redactUSec(raw, cred); strings.Contains(got, "%37") || strings.Contains(got, cred) {
		t.Fatalf("redactUSec must mask encoded segment: %q", got)
	}
}

// B: pagination redirect carrying plugin-generated cursor forward
// unchanged must retain valid models (cursor not harvested). Page 1
// returns model x54 with has_more; plugin requests page 2 with
// after=x54; server 302s to a URL repeating after=x54. Transport
// harvest must exclude the unchanged generated cursor so x54 is not
// scrubbed from results.
func TestR54PaginationCursorNotHarvested(t *testing.T) {
	cursorModel := "x54"
	var page2Hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		after := r.URL.Query().Get("after")
		if after == cursorModel && r.URL.Path == "/v1/models-final" {
			page2Hits++
			wb(w, `{"data":[],"has_more":false}`)
			return
		}
		if after == cursorModel {
			http.Redirect(w, r, "/v1/models-final?after="+cursorModel, http.StatusFound)
			return
		}
		wb(w, fmt.Sprintf(`{"data":[{"id":"%s","name":%q}],"has_more":true,"last_id":%q}`,
			cursorModel, "Cursor54 Display", cursorModel))
	})
	content := "config-version: 8\napi-keys:\n    openai-compatibility:\n" +
		"        - name: Page54\n          base-url: " + srv.URL + "\n" +
		"          keys:\n            - api-key: \"k54p\"\n" +
		"          models:\n            - name: " + cursorModel + "\n"
	path, _ := writeProbeCfg(t, content)
	p := &pluginState{cfg: Config{
		ConfigPath: path, BackupKeep: 10, Mode: "always",
		Fields: []string{"display-name"},
	}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if page2Hits == 0 {
		t.Fatalf("redirected page must be reached: err=%v rep=%+v", errRun, rep)
	}
	found := false
	for _, pr := range rep.Providers {
		if pr.Upstream >= 1 && pr.Matched >= 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("valid redirected models must be retained: %+v err=%v", rep, errRun)
	}
	live := string(rd(path))
	if !strings.Contains(live, "display-name: Cursor54 Display") {
		t.Fatalf("cursor-named model must survive with its metadata: %s\n%+v err=%v", live, rep, errRun)
	}
	if !rep.Written {
		t.Fatalf("retained model must be written: %+v", rep)
	}
}
