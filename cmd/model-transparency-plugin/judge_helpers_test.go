// Shared test helpers for judge-round tests (dedupe; no assertions here).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func hasStr(list []string, want string) bool { return slices.Contains(list, want) }

// countTr is a counting RoundTripper for transport-level assertions.
type countTr struct {
	calls atomic.Int32
	fn    func(*http.Request) (*http.Response, error)
}

func (c *countTr) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return c.fn(req)
}

// byIDOf indexes models by ID to display name for exact-map assertions.
func byIDOf(models []upModel) map[string]string {
	out := map[string]string{}
	for _, m := range models {
		out[m.ID] = m.DisplayName
	}
	return out
}

// assertUnchanged requires the file at path to still equal before.
func assertUnchanged(t *testing.T, path, before string) {
	t.Helper()
	if after := string(mustRead(t, path)); after != before {
		t.Fatalf("file changed: before %q after %q", before, after)
	}
}

// runChildTest re-executes one test in a subprocess with env, requiring a
// clean pass. Returns the combined output.
func runChildTest(t *testing.T, testName string, env []string) string {
	t.Helper()
	exe, errExe := os.Executable()
	mustNoErr(t, errExe)
	ctx, cancel := context.WithTimeout(ctxBG, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.v", "-test.run", "^"+testName+"$")
	cmd.Env = env
	out, errRun := cmd.CombinedOutput()
	if errRun != nil {
		t.Fatalf("child %s must pass: err=%v out=%s", testName, errRun, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+testName) {
		t.Fatalf("child %s must confirm success: %s", testName, out)
	}
	return string(out)
}

// blankProxyEnv appends blanked proxy vars to env (subprocess fixtures:
// every proxy key cleared before the controlled one is appended).
func blankProxyEnv(env []string) []string {
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
		env = append(env, k+"=")
	}
	return env
}
func waitChan(t *testing.T, what string, ch <-chan struct{}, d time.Duration) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("%s did not %s", what, d)
	}
}
func capLog(t *testing.T, rep *RunReport) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	logReport(rep)
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	out := buf.String()
	if strings.TrimSpace(out) == "" {
		t.Fatal("logReport must produce output")
	}
	return out
}
func surf(t *testing.T, p *pluginState, rep *RunReport, path string) string {
	t.Helper()
	hist, _ := os.ReadFile(path + histS)
	return mustJSON(t, rep) + mustJSON(t, p.statusP()) + capLog(t, rep) + string(hist)
}
func noLeak(t *testing.T, p *pluginState, rep *RunReport, logText string, leaked ...string) {
	t.Helper()
	for name, surface := range map[string]string{"report": mustJSON(t, rep), "status": mustJSON(t, p.statusP()), "log": logText} {
		for _, leak := range leaked {
			if strings.Contains(surface, leak) {
				t.Fatalf("%s leaked %q", name, leak)
			}
		}
	}
}
func noSurf(t *testing.T, p *pluginState, rep *RunReport, path string, leaks ...string) {
	t.Helper()
	s := surf(t, p, rep, path)
	for _, leak := range leaks {
		if strings.Contains(s, leak) {
			t.Fatalf("%q leaked in surfaces: %s", leak, s[:min(200, len(s))])
		}
	}
}
func noErrLeak(t *testing.T, err error, leaks ...string) {
	t.Helper()
	for _, leak := range leaks {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("%q leaked in error: %s", leak, err.Error())
		}
	}
}
func noFileLeak(t *testing.T, path string, leaks ...string) {
	t.Helper()
	b := string(mustRead(t, path))
	for _, leak := range leaks {
		if strings.Contains(b, leak) {
			t.Fatalf("%q leaked in %s", leak, path)
		}
	}
}
func mustFail(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error but got nil")
	}
}
func authParts(rawURL string) (auth, host, port string) {
	auth = strings.TrimPrefix(rawURL, "http://")
	host, port, _ = strings.Cut(auth, ":")
	return auth, host, port
}
func wfx(t *testing.T, fx string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(fx), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
func parseCfg(t *testing.T, s string) Config {
	t.Helper()
	c, err := parseConfig([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func provBlock(name, baseURL, key string) string {
	return "        - name: " + name + "\n          base-url: " + baseURL + "\n          keys:\n            - api-key: " + key + "\n          models:\n            - name: auto/model-a\n              alias: model-a\n"
}
func sparkFx(baseURL, key, extra string) string {
	return "api-keys:\n    openai-compatibility:\n        - name: Spark\n          base-url: " + baseURL + "\n          keys:\n            - api-key: " + key + "\n" + extra + "          models:\n            - name: auto/model-a\n              alias: model-a\n"
}
func fxCfg(t *testing.T, path, extra string) Config {
	t.Helper()
	return parseCfg(t, "config_path: "+path+"\n"+extra)
}
func newPlCfg(path, mode string, provs []string, extra string) *pluginState {
	return &pluginState{cfg: Config{ConfigPath: path, Providers: provs, Mode: mode, Fields: allF, TimeoutSeconds: 5, BackupKeep: 3, UpstreamModelsPath: extra}, stop: make(chan struct{})}
}
func newPl(cfg Config) *pluginState                 { return &pluginState{cfg: cfg, stop: make(chan struct{})} }
func newPlYAML(cfg Config, raw []byte) *pluginState { return &pluginState{cfg: cfg, configYAML: raw} }
func assertGuard(t *testing.T, name, path string, original []byte, werr error, wantBak bool) {
	t.Helper()
	if !errors.Is(werr, context.Canceled) {
		t.Fatalf("%s guard: got %v", name, werr)
	}
	if got, _ := os.ReadFile(path); string(got) != string(original) {
		t.Fatalf("%s guard: live", name)
	}
	backups := bakG(path)
	if wantBak && len(backups) != 1 {
		t.Fatalf("%s guard: want %v", name, backups)
	}
	if !wantBak && len(backups) != 0 {
		t.Fatalf("%s guard: no %v", name, backups)
	}
}
func serve(t *testing.T, h http.HandlerFunc) *sxSrv {
	t.Helper()
	s := nsrv(func(w hw, r *http.Request) { h(w, r) })
	t.Cleanup(s.Close)
	return s
}
func wCfgFx(t *testing.T) (string, Config, *cfgDoc, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	orig := []byte(testYAML("missing"))
	if err := os.WriteFile(path, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := loadDoc(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, Config{ConfigPath: path, BackupKeep: 10}, doc, append(append([]byte(nil), orig...), "# next\n"...)
}
func modelJ(id, display string) string {
	if display == "" {
		return fmt.Sprintf(`{"id":%q}`, id)
	}
	return fmt.Sprintf(`{"id":%q,"display_name":%q}`, id, display)
}
func dataBody(models ...string) string { return `{"data":[` + strings.Join(models, ",") + `]}` }
func runSpark(t *testing.T, h http.HandlerFunc, headers, extra string, dry bool) (*RunReport, *pluginState, string) {
	t.Helper()
	srv := serve(t, h)
	path := wfx(t, sparkFx(srv.URL, "sk-probe9", headers))
	p := newPl(fxCfg(t, path, "providers: [Spark]\n"+extra))
	rep, _ := p.runSync(ctxBG, syncOpts{DryRun: dry})
	return rep, p, path
}
func runSparkOK(t *testing.T, h http.HandlerFunc, headers, extra string, dry bool) (*RunReport, *pluginState, string) {
	t.Helper()
	rep, p, path := runSpark(t, h, headers, extra, dry)
	if rep == nil || !rep.OK {
		t.Fatalf("runSync must succeed: report=%+v", rep)
	}
	if len(rep.Providers) != 1 {
		t.Fatalf("runSync must report one provider: %+v", rep)
	}
	if rep.Providers[0].UpstreamErr != "" || rep.Providers[0].Upstream == 0 || rep.Providers[0].Matched == 0 {
		t.Fatalf("runSync must match metadata: %+v", rep.Providers[0])
	}
	return rep, p, path
}

const r11pref = "config.yaml" + bakPref

const ocHead = "api-keys:\n    openai-compatibility:\n"
const ocHead2 = "api-keys:\n  openai-compatibility:\n"

func wf(t *testing.T, dir, name, data string) {
	t.Helper()
	mustNoErr(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644))
}
func mustStat(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("must keep %s: %v", path, err)
	}
}
func mustGant(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("must prune %s err=%v", path, err)
	}
}
func bakG(path string) []string { g, _ := filepath.Glob(path + bakPref + "*"); return g }
func stats(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		mustStat(t, filepath.Join(dir, n))
	}
}
func gants(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		mustGant(t, filepath.Join(dir, n))
	}
}

func h200(form string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		wb(w, dataBody(modelJ("auto/model-a", "Model "+form)))
	}
}

type hw = http.ResponseWriter
type hf = http.HandlerFunc
type sxSrv = httptest.Server

func nsrv(f func(hw, *http.Request)) *sxSrv { return httptest.NewServer(hf(f)) }

func nsrvT(t *testing.T, f func(hw, *http.Request)) *sxSrv {
	t.Helper()
	s := nsrv(f)
	t.Cleanup(s.Close)
	return s
}

const mstat = http.StatusUnauthorized

func wdet(w hw, code int, body string) { w.WriteHeader(code); _, _ = w.Write([]byte(body)) }

var ctxBG = context.Background()

func rs(p *pluginState, dry bool) (*RunReport, error) { return p.runSync(ctxBG, syncOpts{DryRun: dry}) }
func rsP(p *pluginState, dry bool, prov string) (*RunReport, error) {
	return p.runSync(ctxBG, syncOpts{DryRun: dry, Provider: prov})
}

var cfg5 = Config{TimeoutSeconds: 5}

func provLit(keys ...string) []provCred {
	out := make([]provCred, len(keys))
	for i, k := range keys {
		out[i] = provCred{apiKey: k}
	}
	return out
}
func fu(base string, creds []provCred, path string) ([]upModel, error) {
	return fetchU(ctxBG, cfg5, base, creds, nil, path)
}
func nf404(w hw)           { w.WriteHeader(http.StatusNotFound) }
func wb(w hw, body string) { _, _ = w.Write([]byte(body)) }
func okA(w hw)             { wb(w, dataBody(modelJ("auto/model-a", ""))) }
func hd(w hw, loc string)  { w.Header().Set("Location", loc); w.WriteHeader(http.StatusFound) }
func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func pc(raw string) (Config, error)            { return parseConfig([]byte(raw)) }
func hg(req *http.Request, name string) string { return req.Header.Get(name) }
func cfgPath(path string, keep int) Config     { return Config{ConfigPath: path, BackupKeep: keep} }
func newRawOf(orig []byte) []byte              { return append(append([]byte(nil), orig...), "# new\n"...) }
func wSetup(t *testing.T) (string, []byte, Config, *cfgDoc) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	original := []byte(testYAML("missing"))
	mustNoErr(t, os.WriteFile(path, original, 0o644))
	cfg := cfgPath(path, 10)
	doc, err := loadDoc(path)
	mustNoErr(t, err)
	return path, original, cfg, doc
}
func rd(path string) []byte { b, _ := os.ReadFile(path); return b }
func ld(t *testing.T, path string) *cfgDoc {
	t.Helper()
	doc, err := loadDoc(path)
	mustNoErr(t, err)
	return doc
}
