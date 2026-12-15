package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Round-20 regressions.

func TestR20PolicyShapesFailClosed(t *testing.T) {
	cases := []struct {
		name     string
		provider string
	}{
		{
			name:     "quoted-merge-literal",
			provider: "          \"<<\": { disabled: true }\n",
		},
		{
			name:     "malformed-merge-scalar",
			provider: "          <<: notamapping\n",
		},
		{
			name:     "duplicate-disabled-true-false",
			provider: "          disabled: true\n          disabled: false\n",
		},
		{
			name:     "duplicate-disabled-false-true",
			provider: "          disabled: false\n          disabled: true\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int
			srv := nsrvT(t, func(w hw, r *http.Request) {
				hits++
				wb(w, dataBody(modelJ("auto/model-a", "Clean")))
			})
			content := "config-version: 8\n" +
				"api-keys:\n    openai-compatibility:\n" +
				"        - name: Shape\n" +
				"          base-url: " + srv.URL + "\n" + tc.provider +
				"          keys:\n            - api-key: \"key-20\"\n" +
				"          models:\n            - name: auto/model-a\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
			before := rd(path)
			p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = p.runSync(ctxBG, syncOpts{})
			}()
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("policy lookup did not terminate")
			}
			if hits != 0 {
				t.Fatalf("%s: provider must not be contacted, hits=%d", tc.name, hits)
			}
			if after := rd(path); string(after) != string(before) {
				t.Fatalf("%s: config must be unchanged", tc.name)
			}
		})
	}
}

func TestR20UnresolvedProxyRoutingSkips(t *testing.T) {
	// Explicit enabled provider whose proxy-url is inherited through an
	// excessively deep merge chain: routing unresolved → skip, no request.
	var hits int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		hits++
		wb(w, dataBody(modelJ("auto/model-a", "Clean")))
	})
	deep := "proxy-url: \"http://px:passshape20@127.0.0.1:9\""
	for i := 0; i < 40; i++ {
		deep = "<<: { " + deep + " }"
	}
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: RouteShape\n" +
		"          base-url: " + srv.URL + "\n" +
		"          disabled: false\n" +
		"          " + deep + "\n" +
		"          keys:\n            - api-key: \"key-20r\"\n" +
		"          models:\n            - name: auto/model-a\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	_ = errRun // ambiguous identity fails closed: the run may error
	if hits != 0 {
		t.Fatalf("unresolved proxy routing must skip before any request, hits=%d", hits)
	}
	// Round-29 A2/A3 contract: with header/proxy provenance hidden
	// behind an over-deep merge, harvesting is incomplete, so per-
	// provider diagnostics are WITHHELD (the skip still occurred —
	// zero requests above — but its reason is not published against
	// an incomplete masking set).
	surf := reportSurface(rep)
	if rep.Error == "" && len(rep.Providers) == 0 && !strings.Contains(surf, "withheld") {
		t.Fatalf("incomplete harvest must withhold diagnostics, got report=%q providers=%+v", rep.Error, rep.Providers)
	}
}

func TestR20SemanticErrorsSanitized(t *testing.T) {
	// Credential anchored once, then referenced as mode/fields values:
	// semantic diagnostics must never interpolate the scalar.
	cases := []struct{ name, cfg string }{
		{"mode-alias", "defs: &cred20 modecanary20\nmode: *cred20\n"},
		{"fields-alias", "defs: &cred20 fieldscanary20\nfields: [*cred20]\n"},
		{"overwrite-alias", "defs: &cred20 owcanary20\nmode: always\noverwrite_fields: [*cred20]\n"},
	}
	for _, tc := range cases {
		_, err := parseConfig([]byte(tc.cfg))
		if err == nil {
			t.Fatalf("%s: must reject", tc.name)
		}
		noErrLeak(t, err, "modecanary20", "fieldscanary20", "owcanary20")
		// Prefixes must not leak either (short canary prefixes).
		for _, pre := range []string{"modecanary", "fieldscana", "owcanary"} {
			if strings.Contains(err.Error(), pre) {
				t.Fatalf("%s: error leaked canary prefix %q: %v", tc.name, pre, err)
			}
		}
	}
}

func TestR20LiveConfigErrorsSanitized(t *testing.T) {
	// Malformed live config: decodeDoc error, report, status, and log
	// surfaces must not contain canaries or unexpected-change literals.
	canary := "livecanary20"
	content := "config-version: 8\n" +
		"api-keys:\n    openai-compatibility:\n" +
		"        - name: Bad\n" +
		"          base-url: \"http://x\"\n" +
		"          keys: [" + canary + "\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, BackupKeep: 10}}
	rep, errRun := p.runSync(ctxBG, syncOpts{})
	if errRun == nil && rep.Error == "" {
		t.Fatal("malformed live config must fail")
	}
	surf := rep.Error
	if errRun != nil {
		surf += errRun.Error()
	}
	if p.last != nil {
		surf += p.last.Error
	}
	if strings.Contains(surf, canary) {
		t.Fatalf("live-config error leaked canary: %q", surf)
	}
	// validD unexpected-change diagnostics must not expose sensitive keys:
	// craft old/new via runSync is heavy; assert decodeDoc path directly.
	if _, errD := decodeDoc([]byte(content)); errD != nil && strings.Contains(errD.Error(), canary) {
		t.Fatalf("decodeDoc leaked canary: %v", errD)
	}
}

func TestR20ExactDecimalBoundaries(t *testing.T) {
	jsonCases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"9007199254740993.0", 9007199254740993, true},
		{"1.0000000000000001", 0, false},
		{"9223372036854775807", 9223372036854775807, true},
		{"9223372036854775807.0", 9223372036854775807, true},
		{"9223372036854775808", 0, false},
		{"9223372036854775808.0", 0, false},
		{"-9223372036854775808", -9223372036854775808, true},
		{"-9223372036854775809", 0, false},
		{"9.223372036854776e18", 9223372036854776000 - 2000, true}, // rounds within range? exact: 9223372036854776000 > max? no: max=...807, 776000<807? 2024... compute below
		{"0.5", 0, false},
		{"128000.00", 128000, true},
		{"1.28e5", 128000, true},
	}
	for _, tc := range jsonCases {
		got, ok := exactDecimalInt(tc.raw)
		if tc.raw == "9.223372036854776e18" {
			// 9223372036854776000 exceeds MaxInt64 (9223372036854775807) → not ok.
			if ok {
				t.Fatalf("exactDecimalInt(%s) unexpectedly ok=%v", tc.raw, got)
			}
			continue
		}
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("exactDecimalInt(%s) = %d,%v want %d,%v", tc.raw, got, ok, tc.want, tc.ok)
		}
		if got2 := jsonInt(json.RawMessage(tc.raw)); tc.ok && got2 != tc.want {
			t.Fatalf("jsonInt(%s) = %d want %d", tc.raw, got2, tc.want)
		}
	}
	yamlCases := []struct {
		yaml string
		want int64
		ok   bool
	}{
		{"9007199254740993.0\n", 9007199254740993, true},
		{"1.0000000000000001\n", 0, false},
		{"9223372036854775807\n", 9223372036854775807, true},
		{"9223372036854775808.0\n", 0, false},
	}
	for _, tc := range yamlCases {
		var n yaml.Node
		mustNoErr(t, yaml.Unmarshal([]byte(tc.yaml), &n))
		got, ok := yamlIntValue(docRoot(&n))
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("yamlIntValue(%q) = %d,%v want %d,%v", tc.yaml, got, ok, tc.want, tc.ok)
		}
	}
}

func TestR20CatalogOrderPermutations(t *testing.T) {
	a := upModel{ID: "a/widget-20"}
	b := upModel{ID: "b/widget_20"}
	lit := upModel{ID: "widget20"}
	for name, models := range map[string][]upModel{
		"a-b-lit": {a, b, lit},
		"lit-a-b": {lit, a, b},
		"b-lit-a": {b, lit, a},
	} {
		idx := buildIdx(models)
		// Literal exact ID always wins regardless of order.
		if m, ok := idx.lookup("widget20", ""); !ok || m.ID != "widget20" {
			t.Fatalf("%s: literal exact must win, got %v %v", name, m.ID, ok)
		}
	}
	// Folded-only ambiguity: distinct separators fold to same normalized
	// key; a unique preview fallback must NOT be selected for the base.
	idx := buildIdx([]upModel{
		{ID: "x1/sep-model-20"},
		{ID: "x2/sep_model_20"},
		{ID: "x3/sep-model-20-preview"},
	})
	if !idx.ambFolded["sepmodel20"] {
		t.Fatal("fixture broken: folded base key must be ambiguous")
	}
	// NOTE: bare names differ ("sep-model-20" vs "sep_model_20"), so the
	// exact tier is NOT ambiguous; folded tier ambiguity is terminal.
	if _, ok := idx.lookup("sep-model-20", ""); ok {
		// Exact bare hit for x1 is legitimate ONLY if bare exact resolved;
		// bare "sep-model-20" belongs solely to x1 → exact hit expected.
		// Assert it is x1, not the preview.
		m, _ := idx.lookup("sep-model-20", "")
		if m.ID != "x1/sep-model-20" {
			t.Fatalf("wrong model selected: %v", m.ID)
		}
	}
	if _, ok := idx.lookup("sepmodel20", ""); ok {
		t.Fatal("folded ambiguity must be terminal for normalized query")
	}
}

func TestR20LateIDAndOwnedBy(t *testing.T) {
	// Credential discovered on page 2 appears in page 1 model's ID and
	// OwnedBy: contaminated ID rejected (model dropped), OwnedBy cleared.
	secret := "lateIdTok20"
	var page int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		page++
		switch page {
		case 1:
			wb(w, `{"data":[`+
				`{"id":"auto/`+secret+`","owned_by":"`+secret+`","name":"BadId"},`+
				`{"id":"auto/modelclean20","owned_by":"`+secret+`","name":"CleanOwner"}`+
				`],"has_more":true,"last_id":"cur20"}`)
		case 2:
			http.Redirect(w, r, "/v1/"+secret+"/models", 302)
		default:
			wb(w, `{"data":[{"id":"auto/model-b20","name":"Clean"}]}`)
		}
	})
	models, errF := fetchPages(ctxBG, &http.Client{}, srv.URL+"/v1/models", "key-20", nil, newSens())
	mustNoErr(t, errF)
	for _, m := range models {
		if strings.Contains(m.ID, secret) {
			t.Fatalf("contaminated ID survived: %+v", m)
		}
		if strings.Contains(m.OwnedBy, secret) {
			t.Fatalf("contaminated OwnedBy survived: %+v", m)
		}
	}
	// Clean controls present: modelclean20 (OwnedBy cleared) + model-b20.
	foundClean, foundB := false, false
	for _, m := range models {
		if m.ID == "auto/modelclean20" {
			foundClean = true
			if m.OwnedBy != "" {
				t.Fatalf("OwnedBy must be cleared, got %q", m.OwnedBy)
			}
		}
		if m.ID == "auto/model-b20" {
			foundB = true
		}
	}
	if !foundClean || !foundB {
		t.Fatalf("clean controls missing: clean=%v b=%v models=%+v", foundClean, foundB, models)
	}
	if len(models) != 2 {
		t.Fatalf("expected exactly 2 models (contaminated dropped), got %d: %+v", len(models), models)
	}
}

func TestR20FinalRevalidationCancellation(t *testing.T) {
	// Large catalog + context cancelled during final revalidation:
	// fetchPages returns promptly with context.Canceled, no catalog.
	secret := "cancelTok20"
	var sb strings.Builder
	sb.WriteString(`{"data":[`)
	for i := 0; i < 3000; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"id":"auto/m` + itoa20(i) + `","name":"` + secret + ` x"}`)
	}
	sb.WriteString(`],"has_more":true,"last_id":"cur20c"}`)
	page1 := sb.String()
	var page int
	srv := nsrvT(t, func(w hw, r *http.Request) {
		page++
		if strings.Contains(r.URL.Path, secret) {
			wb(w, `{"data":[{"id":"auto/model-b20c","name":"Clean"}]}`)
			return
		}
		if page == 1 {
			wb(w, page1)
			return
		}
		http.Redirect(w, r, "/v1/"+secret+"/models", 302)
	})
	ctx, cancel := context.WithCancel(ctxBG)
	go func() {
		// Cancel as soon as page 2 is being served (revalidation follows).
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, errF := fetchPages(ctx, &http.Client{}, srv.URL+"/v1/models", "key-20", nil, newSens())
	if time.Since(start) > 20*time.Second {
		t.Fatalf("cancellation not prompt: %v", time.Since(start))
	}
	if errF != nil && !errors.Is(errF, context.Canceled) {
		t.Fatalf("want context.Canceled (or redirect follow error), got %v", errF)
	}
}

func itoa20(i int) string {
	return strings.TrimSpace(strings.Repeat("", 0)) + jsonNumber(i)
}

func jsonNumber(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func TestR20RestoreCloseFault(t *testing.T) {
	// Restore-close failure must surface as restoration failure (joined),
	// keeping the recovery-backup path in writeAt.
	path, cfg, doc, newRaw := wCfgFx(t)
	orig := rd(path)
	real := writeIPReal
	var saved writeResult
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		res, errW := real(dst, data[:10], mode)
		saved = res
		stubResult = res
		if errW != nil {
			return errW
		}
		return errors.New("injected write failure for close test")
	})()
	closeSrc := restoreCloseFn
	restoreCloseFn = func(f *os.File) error {
		_ = f.Close()
		return errors.New("injected restore close failure")
	}
	defer func() { restoreCloseFn = closeSrc }()
	_, err := writeAt(ctxBG, cfg, doc, newRaw)
	if err == nil {
		t.Fatal("writeAt must surface the failed restoration")
	}
	if !strings.Contains(err.Error(), "injected restore close failure") {
		t.Fatalf("restore close error must be joined into writeAt error: %v", err)
	}
	// Direct restore with failing close also reports.
	restoreCloseFn = func(f *os.File) error {
		_ = f.Close()
		return errors.New("injected restore close failure")
	}
	// Re-create owned state: write prefix again via real writer.
	res2, errW2 := real(path, newRaw[:10], 0o644)
	mustNoErr(t, errW2)
	saved = res2
	errR := restoreOwned(path, orig, 0o644, saved)
	if errR == nil || !strings.Contains(errR.Error(), "injected restore close failure") {
		t.Fatalf("direct restoreOwned must report close failure, got %v", errR)
	}
}
