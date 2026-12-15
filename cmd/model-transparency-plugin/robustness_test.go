package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runtimeGOOSRobust() string { return runtime.GOOS }

func syncFx(t *testing.T, upstream string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fixture := strings.Replace(testYAML("missing"), "http://127.0.0.1:19001", upstream, 1)
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	return path
}
func upstreamServer(t *testing.T) *sxSrv {
	t.Helper()
	server := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, upBody)
	})
	t.Cleanup(server.Close)
	return server
}
func TestCancelAroundFetch(t *testing.T) {
	body := []byte(upBody)
	ctx, cancel := context.WithCancel(ctxBG)
	server := nsrvT(t, func(w hw, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
		if flusher != nil {
			flusher.Flush()
		}
		cancel()
		time.Sleep(150 * time.Millisecond)
	})
	defer cancel()
	path := syncFx(t, server.URL)
	original := rd(path)
	p := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 5, BackupKeep: 3}, stop: make(chan struct{})}
	report, err := p.runSync(ctx, syncOpts{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancel got %v %+v", err, report)
	}
	if report == nil {
		t.Fatal("cancelled run must still return a stored report")
	}
	if report.OK {
		t.Fatal("cancelled operation must not report OK")
	}
	if report.Written {
		t.Fatal("cancelled operation must not report a write")
	}
	p.mu.Lock()
	last := p.last
	p.mu.Unlock()
	if last == nil || last.OK {
		t.Fatalf("stored must %+v", last)
	}
	got := rd(path)
	if !bytes.Equal(got, original) {
		t.Fatal("config changed after cancelled sync")
	}
	if backups := bakG(path); len(backups) != 0 {
		t.Fatalf("cancelled %v", backups)
	}
}
func TestWriteAtomicCancelNoTrunc(t *testing.T) {
	path, original, cfg, doc := wSetup(t)
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	_, werr := writeAt(ctx, cfg, doc, newRawOf(doc.raw))
	if !errors.Is(werr, context.Canceled) {
		t.Fatalf("expected got %v", werr)
	}
	got := rd(path)
	if !bytes.Equal(got, original) {
		t.Fatal("cancelled operation must return an error")
	}
}
func TestWriteAtomicFailKeepsNewer(t *testing.T) {
	path, original, cfg, doc := wSetup(t)
	adminEdit := append(append([]byte(nil), original...), "# admin edit\n"...)
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		if writeErr := os.WriteFile(dst, adminEdit, mode); writeErr != nil {
			return writeErr
		}
		return errors.New("injected failure after admin edit")
	})()
	newRaw := newRawOf(original)
	_, werr := writeAt(ctxBG, cfg, doc, newRaw)
	mustFail(t, werr)
	if !strings.Contains(werr.Error(), "possible truncation") {
		t.Fatalf("expected the post-truncation ownership refusal: %s", werr.Error())
	}
	got := rd(path)
	if !bytes.Equal(got, adminEdit) {
		t.Fatalf("admin edit = %q", got[:min(len(got), 60)])
	}
}
func TestWriteAtomicNoClobber(t *testing.T) {
	path, original, cfg, doc := wSetup(t)
	adminEdit := append(append([]byte(nil), original...), "# admin newer save\n"...)
	real := writeIP
	calls := 0
	defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
		calls++
		if calls == 1 {
			if writeErr := os.WriteFile(dst, adminEdit, mode); writeErr != nil {
				return writeErr
			}
			return errors.New("injected first write failure")
		}
		return real(dst, data, mode)
	})()
	newRaw := newRawOf(original)
	_, werr := writeAt(ctxBG, cfg, doc, newRaw)
	mustFail(t, werr)
	if calls != 1 {
		t.Fatalf("initial in-place writer must be attempted exactly once (no clobbering retry), calls=%d", calls)
	}
	got := rd(path)
	if !bytes.Equal(got, adminEdit) {
		t.Fatalf("newer admin save clobbered: got %q want %q", got, adminEdit)
	}
	backups := bakG(path)
	// Typed-outcome contract (round 30): path-free category in the
	// error; the preserved backup is identified via report.Backup.
	if len(backups) != 1 || !strings.Contains(werr.Error(), "possible truncation") {
		t.Fatalf("error must carry the typed ownership category:\nerror:   %s\nbackups: %v", werr.Error(), backups)
	}
}
func TestRunSyncSerializes(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var entries atomic.Int32
	server := nsrvT(t, func(w hw, r *http.Request) {
		n := entries.Add(1)
		if n == 1 {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		wb(w, upBody)
	})
	path := syncFx(t, server.URL)
	cfgFor := func() Config {
		return Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 10, BackupKeep: 3}
	}
	p1 := &pluginState{cfg: cfgFor(), stop: make(chan struct{})}
	p2 := &pluginState{cfg: cfgFor(), stop: make(chan struct{})}
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		_, _ = p1.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first sync must enter the upstream handler")
	}
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		_, _ = rs(p2, false)
	}()
	select {
	case <-done2:
		t.Fatal("second sync ran while first in flight")
	default:
	}
	time.Sleep(150 * time.Millisecond)
	if n := entries.Load(); n != 1 {
		t.Fatalf("second sync started while first in flight (%d)", n)
	}
	close(release)
	<-done1
	<-done2
	if _, err := loadDoc(path); err != nil {
		t.Fatalf("final config %v", err)
	}
}
func TestFailedWriteIsRecordedInStatus(t *testing.T) {
	if runtimeGOOSRobust() == "windows" {
		t.Skip("chmod read-only directory does not deny writes on Windows; see TestFailedWriteRecordedInStatusDeterministic")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores")
	}
	path := syncFx(t, upstreamServer(t).URL)
	dir := filepath.Dir(path)
	mustNoErr(t, os.Chmod(dir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	p := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 5, BackupKeep: 3}}
	if _, err := rs(p, false); err == nil {
		t.Fatal("sync from a read-only directory must fail")
	}
	p.mu.Lock()
	last := p.last
	p.mu.Unlock()
	if last == nil || last.Error == "" || last.OK || last.Written {
		t.Fatalf("failed run %+v", last)
	}
}
func TestBackupsWithinOneSecondDoNotCollide(t *testing.T) {
	path, original, cfg, _ := wSetup(t)
	for i, next := range []string{"# first\n", "# second\n"} {
		doc := ld(t, path)
		if _, err := writeAt(ctxBG, cfg, doc, append(append([]byte(nil), doc.raw...), next...)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	backups := bakG(path)
	if len(backups) != 2 {
		t.Fatalf("want 2 got %v", backups)
	}
	found := false
	for _, b := range backups {
		if raw, _ := os.ReadFile(b); string(raw) == string(original) {
			found = true
		}
	}
	if !found {
		t.Fatal("the original content must survive in a backup")
	}
}
func TestWriteAtomicBackupErrFast(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, strings.Repeat("c", 240)+".yaml")
	original := []byte(testYAML("missing"))
	mustNoErr(t, os.WriteFile(path, original, 0o644))
	cfg := cfgPath(path, 10)
	doc := ld(t, path)
	done := make(chan error, 1)
	go func() {
		_, werr := writeAt(ctxBG, cfg, doc, newRawOf(doc.raw))
		done <- werr
	}()
	select {
	case werr := <-done:
		if werr == nil {
			t.Fatal("expected an error but got nil")
		}
		if !strings.Contains(werr.Error(), "write backup") {
			t.Fatalf("error must name the backup-write failure: %s", werr.Error())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("backup write must not block for more than 5s")
	}
	got, readErr := os.ReadFile(path)
	mustNoErr(t, readErr)
	if !bytes.Equal(got, original) {
		t.Fatalf("live config changed after backup-write failure: got %q want %q", got, original)
	}
}
func TestWriteAtomicRestoresOrig(t *testing.T) {
	original := []byte(testYAML("missing"))
	newRaw := append(append([]byte(nil), original...), []byte("# new\n")...)
	setup := func(t *testing.T) (Config, *cfgDoc, string) {
		t.Helper()
		p2, _, c2, d2 := wSetup(t)
		return c2, d2, p2
	}
	t.Run("restore succeeds", func(t *testing.T) {
		cfg, doc, path := setup(t)
		real := writeIPReal
		restoreSrc := restoreIP
		var resSeen writeResult
		defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
			res, errPart := real(dst, data[:10], mode)
			if errPart != nil {
				return errPart
			}
			stubResult = res
			return errors.New("injected first write failure")
		})()
		restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
			resSeen = res
			return restoreSrc(dst, orig, mode, res)
		}
		defer func() { restoreIP = restoreSrc }()
		if _, err := writeAt(ctxBG, cfg, doc, newRaw); err == nil {
			t.Fatal("writeAt must surface the injected in-place failure")
		}
		if resSeen.id == "" || resSeen.wrote != 10 {
			t.Fatalf("restore must be attempted with real provenance, got %+v", resSeen)
		}
		got, err := os.ReadFile(path)
		mustNoErr(t, err)
		if !bytes.Equal(got, original) {
			t.Fatalf("live config not restored after failed write: got %q len %d want %d", got[:min(len(got), 40)], len(got), len(original))
		}
	})
	t.Run("restore fails name backup", func(t *testing.T) {
		cfg, doc, path := setup(t)
		real := writeIPReal
		restoreSrc := restoreIP
		restoreCalls := 0
		defer stubWriteIP(func(dst string, data []byte, mode os.FileMode) error {
			res, errPart := real(dst, data[:10], mode)
			if errPart != nil {
				return errPart
			}
			stubResult = res
			return errors.New("injected first write failure")
		})()
		restoreIP = func(dst string, orig []byte, mode os.FileMode, res writeResult) error {
			restoreCalls++
			return errors.New("injected restore failure")
		}
		defer func() { restoreIP = restoreSrc }()
		_, err := writeAt(ctxBG, cfg, doc, newRaw)
		if err == nil {
			t.Fatal("expected a writeAt error")
		}
		if restoreCalls != 1 {
			t.Fatalf("restore must be attempted exactly once, calls=%d", restoreCalls)
		}
		backups := bakG(path)
		if len(backups) != 1 {
			t.Fatalf("want exactly one preserved backup, got %v", backups)
		}
		// Typed-outcome contract (round 30): the returned error carries
		// the path-free restore-failed category; the preserved backup
		// is identified by the report's Backup field, not embedded
		// (with its possibly credential-bearing directory) in errors.
		if !strings.Contains(err.Error(), "restore failed") {
			t.Fatalf("error must carry the typed restore-failed category:\nerror:  %s\nbackup: %s", err.Error(), backups[0])
		}
	})
}
func TestRunSyncCancelledFetchDoesNotWrite(t *testing.T) {
	first := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, upBody)
	})
	entered := make(chan struct{}, 1)
	second := nsrvT(t, func(w hw, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fixture := "config-version: 8\n" +
		"api-keys:\n" +
		"    openai-compatibility:\n" +
		"        - name: First\n" +
		"          base-url: " + first.URL + "\n" +
		"          keys:\n" +
		"            - api-key: sk-test\n" +
		"          models:\n" +
		"            - name: auto/model-a\n" +
		"              alias: model-a\n" +
		"        - name: Second\n" +
		"          base-url: " + second.URL + "\n" +
		"          keys:\n" +
		"            - api-key: sk-test\n" +
		"          models:\n" +
		"            - name: auto/model-a\n" +
		"              alias: model-a\n"
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	p := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 5, BackupKeep: 3}, stop: make(chan struct{})}
	ctx, cancel := context.WithCancel(ctxBG)
	defer cancel()
	go func() {
		<-entered
		cancel()
	}()
	report, err := p.runSync(ctx, syncOpts{})
	if err == nil {
		t.Fatalf("expected got %v", report.Written)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected got %v", err)
	}
	if report.Written {
		t.Fatal("cancelled operation must return an error")
	}
	got, readErr := os.ReadFile(path)
	mustNoErr(t, readErr)
	if !bytes.Equal(got, []byte(fixture)) {
		t.Fatalf("config changed after cancellation: got %q want %q", got, fixture)
	}
	if backups := bakG(path); len(backups) != 0 {
		t.Fatalf("cancelled sync must not leave backups, got %v", backups)
	}
}
func TestFetchDoErrorRedactsRawURL(t *testing.T) {
	server := nsrvT(t, func(w hw, r *http.Request) {})
	url := server.URL
	server.Close()
	hostPort := strings.TrimPrefix(url, "http://")
	port := hostPort[strings.LastIndex(hostPort, ":")+1:]
	apiKey := "sk-doerrorsecret123456"
	_, err := fu(url, []provCred{{apiKey, "direct"}}, "/v1/models")
	mustFail(t, err)
	msg := err.Error()
	if !strings.Contains(msg, "GET http://***/v1/models") {
		t.Fatalf("error prefix %s", msg)
	}
	for _, leaked := range []string{"127.0.0.1", port, apiKey} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("error leaks %q %s", leaked, msg)
		}
	}
}
func TestFetchHTTPErrorRedactsHeaderValues(t *testing.T) {
	headerValue := "tenant-1-secret-value"
	apiKey := "sk-headersecret123456"
	server := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(mstat)
		wb(w, `{"error":"bad auth `+r.Header.Get("X-Custom-Auth")+` for key `+hg(r, "Authorization")+`"}`)
	})
	_, err := fetchU(ctxBG, cfg5, server.URL, []provCred{{apiKey, "direct"}},
		map[string]string{"X-Custom-Auth": headerValue}, "/v1/models")
	mustFail(t, err)
	msg := err.Error()
	for _, leaked := range []string{headerValue, apiKey} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("error leaks %s", msg)
		}
	}
	if !strings.Contains(msg, "HTTP 401") {
		t.Fatalf("error lost %s", msg)
	}
}
func TestRedactSnippetShortSecretAndBoundary(t *testing.T) {
	if out := redactSnip(ctxBG, []byte("denied: short1 rejected"), "short1"); strings.Contains(out, "short1") {
		t.Fatalf("short secret %q", out)
	}
	if out := redactSnip(ctxBG, []byte("plain body"), ""); out != "plain body" {
		t.Fatalf("empty secret %q", out)
	}
	secret := "SECRETKEY123"
	body := strings.Repeat("word ", 39) + secret + " tail"
	out := redactSnip(ctxBG, []byte(body), secret)
	if strings.Contains(out, secret) {
		t.Fatalf("boundary %q", out)
	}
	for i := 0; i+4 <= len(secret); i++ {
		if strings.Contains(out, secret[i:i+4]) {
			t.Fatalf("secret %q the %q", secret[i:i+4], out)
		}
	}
}
func TestUpstreamErrorRedactsCredentials(t *testing.T) {
	key := "sk-" + strings.Repeat("A", 28)
	hexToken := strings.Repeat("0123456789abcdef", 2)
	server := nsrvT(t, func(w hw, r *http.Request) {
		w.WriteHeader(mstat)
		_, _ = w.Write([]byte(`{"error":"invalid key ` + key + `","got":"` + hg(r, "Authorization") +
			`","token":"` + hexToken + `"}`))
	})
	_, err := fu(server.URL, []provCred{{key, ""}}, "/v1/models")
	mustFail(t, err)
	msg := err.Error()
	for _, secret := range []string{key, strings.TrimPrefix(key, "sk-"), hexToken} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaks %s", msg)
		}
	}
	if !strings.Contains(msg, "HTTP 401") || !strings.Contains(msg, "invalid key") {
		t.Fatalf("error lost %s", msg)
	}
}
func TestStoreReportSnapshot(t *testing.T) {
	p := &pluginState{}
	report := &RunReport{Error: "first"}
	p.storeRep(report)
	report.Error = "second"
	p.mu.Lock()
	stored := p.last
	p.mu.Unlock()
	if stored == nil {
		t.Fatal("nothing stored after storeRep")
	}
	if stored.Error != "first" {
		t.Fatalf("stored report must be the first snapshot, got %q", stored.Error)
	}
	if stored == report {
		t.Fatal("storeRep must store a copy, not the caller's pointer")
	}
}
func TestNoticeClaimMatches(t *testing.T) {
	notice, err := os.ReadFile("NOTICE")
	mustNoErr(t, err)
	if !strings.Contains(string(notice), "is ported") {
		return
	}
	for _, src := range []string{"abi.go", "main.go", "sync.go", "config.go", "names.go", "history.go"} {
		raw, readErr := os.ReadFile(src)
		mustNoErr(t, readErr)
		if strings.Contains(string(raw), "ResponseIntercept") {
			return
		}
	}
	t.Fatal("no production file may reference ResponseIntercept before the merge")
}
func TestOwnWriteSkipsStartupSync(t *testing.T) {
	defer func(previous time.Duration) { startD = previous }(startD)
	startD = 10 * time.Millisecond
	var hits atomic.Int32
	countUp := nsrvT(t, func(w hw, req *http.Request) {
		hits.Add(1)
		wb(w, upBody)
	})
	path := syncFx(t, countUp.URL)
	first := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 5, BackupKeep: 3}}
	report, err := first.runSync(ctxBG, syncOpts{})
	if err != nil || !report.Written {
		t.Fatalf("setup sync: written=%v err=%v", report.Written, err)
	}
	before := bakG(path)
	hitsBef := hits.Load()
	skipSeen := capStdout(t, func(release func()) {
		ownPlug, errBuild := buildPlug([]byte("sync_on_start: true\nmode: always\ntimeout_seconds: 5\nconfig_path: "+path+"\n"), "")
		mustNoErr(t, errBuild)
		ownPlug.startBg()
	}, "startup sync skipped: config reload was caused by the plugin's own write")
	_ = skipSeen
	if got := hits.Load(); got != hitsBef {
		t.Fatalf("own-write %d 0", got-hitsBef)
	}
	stopBg()
	after := bakG(path)
	if len(after) != len(before) {
		t.Fatalf("startup sync %d %d", len(before), len(after))
	}
	if got := hits.Load(); got != hitsBef {
		t.Fatalf("own-write %d", got-hitsBef)
	}
	doc := ld(t, path)
	panelEdit := append([]byte(nil), doc.raw...)
	panelEdit = append(panelEdit[:len(panelEdit)-1], []byte("  # panel edit\n"+string(doc.raw[len(doc.raw)-1:]))...)
	panelEdit = bytes.Replace(panelEdit, []byte("display-name: Model A"), []byte("display-name: renamed"), 1)
	mustNoErr(t, os.WriteFile(path, panelEdit, 0o644))
	panelPlugin, errBuild := buildPlug([]byte("sync_on_start: true\nmode: always\ntimeout_seconds: 5\nconfig_path: "+path+"\n"), "")
	mustNoErr(t, errBuild)
	externalBefore := hits.Load()
	panelPlugin.startBg()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if after2 := bakG(path); len(after2) > len(after) {
			stopBg()
			if got := hits.Load() - externalBefore; got != 1 {
				t.Fatalf("startup sync %d", got)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	stopBg()
	t.Fatal("startup sync must run exactly once")
}
func capStdout(t *testing.T, start func(release func()), want string) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		tmp := make([]byte, 4096)
		for {
			n, readErr := r.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
				if strings.Contains(buf.String(), want) {
					done <- buf.String()
					return
				}
			}
			if readErr != nil {
				done <- buf.String()
				return
			}
		}
	}()
	start(func() {})
	select {
	case out := <-done:
		_ = w.Close()
		os.Stdout = old
		if !strings.Contains(out, want) {
			t.Fatalf("startup %q %q", want, out)
		}
		return out
	case <-time.After(5 * time.Second):
		_ = w.Close()
		os.Stdout = old
		t.Fatalf("timed out %q", want)
		return ""
	}
}
func TestRewriteKeepsIndent(t *testing.T) {
	for _, spaces := range []int{2, 4} {
		path := syncFx(t, upstreamServer(t).URL)
		original, err := os.ReadFile(path)
		mustNoErr(t, err)
		rewritten := bytes.ReplaceAll(original, []byte("    "), bytes.Repeat([]byte(" "), spaces))
		mustNoErr(t, os.WriteFile(path, rewritten, 0o644))
		p := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 5, BackupKeep: 3}}
		if _, err := rs(p, false); err != nil {
			t.Fatalf("%d spaces: %v", spaces, err)
		}
		out := rd(path)
		if got := detectInd(out); got != spaces {
			t.Fatalf("%d -space file %d", spaces, got)
		}
	}
}
func TestFetchUsesHeadersFallbackKeyAndProxy(t *testing.T) {
	proxy := nsrvT(t, func(w hw, r *http.Request) {
		if got := hg(r, "Authorization"); got == "Bearer sk-first" {
			w.WriteHeader(mstat)
			return
		}
		if r.Header.Get("X-Upstream-Auth") != "tenant-1" {
			t.Errorf("header not %v", r.Header)
		}
		if got := hg(r, "Authorization"); got != "Bearer sk-second" {
			t.Errorf("= %q , want", got)
		}
		wb(w, `{"object":"list","data":[{"id":"m","display_name":"M","context_length":1}]}`)
	})
	calls := 0
	upstream := nsrvT(t, func(w hw, r *http.Request) {
		calls++
		w.WriteHeader(mstat)
	})
	models, err := fetchU(ctxBG, cfg5,
		upstream.URL, []provCred{{"sk-first", proxy.URL}, {"sk-second", proxy.URL}}, map[string]string{"X-Upstream-Auth": "tenant-1"}, "/v1/models")
	mustNoErr(t, err)
	if len(models) != 1 || models[0].DisplayName != "M" {
		t.Fatalf("got %+v", models)
	}
	if calls != 0 {
		t.Fatalf("request the %d", calls)
	}
}
func TestDirectBypassesProxy(t *testing.T) {
	upstream := nsrvT(t, func(w hw, r *http.Request) {
		wb(w, `{"object":"list","data":[{"id":"m","name":"M"}]}`)
	})
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	for _, keyword := range []string{"direct", "none", "DIRECT", " none "} {
		models, err := fetchU(ctxBG, cfg5,
			upstream.URL, []provCred{{"sk", keyword}}, nil, "/v1/models")
		if err != nil {
			t.Fatalf("%q: %v", keyword, err)
		}
		if len(models) != 1 || models[0].ID != "m" {
			t.Fatalf("%q: got %+v", keyword, models)
		}
	}
}
func TestUnusableProxyURLFailsLoudly(t *testing.T) {
	for _, bad := range []string{"direct2", "http://", "socks5://"} {
		if _, err := httpCli(cfg5, bad); err == nil {
			t.Fatalf("%q : expected", bad)
		} else if !strings.Contains(err.Error(), "proxy-url") {
			t.Fatalf("%q : %v", bad, err)
		}
	}
}
func TestFetchCrossOriginRedirectRefused(t *testing.T) {
	var bHits atomic.Int32
	backend := nsrvT(t, func(w hw, r *http.Request) {
		bHits.Add(1)
		wb(w, `{"object":"list","data":[{"id":"m","display_name":"M"}]}`)
	})
	origin := nsrvT(t, func(w hw, r *http.Request) {
		hd(w, backend.URL+"/v1/models")
	})
	_, err := fetchU(ctxBG, cfg5, origin.URL,
		[]provCred{{"sk-secret", "direct"}}, map[string]string{"X-Custom-Auth": "tenant-secret"}, "/v1/models")
	if err == nil {
		t.Fatal("expected an error but got nil")
	}
	if bHits.Load() != 0 {
		t.Fatalf("redirect target must not be contacted: hits=%d", bHits.Load())
	}
	if !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("error must report the HTTP 302 refusal: %s", err.Error())
	}
	var finalAuth, finalCustom string
	sameOrigin := nsrvT(t, func(w hw, r *http.Request) {
		if r.URL.Path == "/v1/models-final" {
			finalAuth = hg(r, "Authorization")
			finalCustom = r.Header.Get("X-Custom-Auth")
			wb(w, `{"object":"list","data":[{"id":"m","display_name":"M"}]}`)
			return
		}
		hd(w, "/v1/models-final")
	})
	models, err := fetchU(ctxBG, cfg5, sameOrigin.URL,
		[]provCred{{"sk-secret", "direct"}}, map[string]string{"X-Custom-Auth": "tenant-secret"}, "/v1/models")
	if err != nil {
		t.Fatalf("same-origin %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("same-origin %+v", models)
	}
	if finalAuth != "Bearer sk-secret" || finalCustom != "tenant-secret" {
		t.Fatalf("redirect dropped headers auth=%q custom=%q", finalAuth, finalCustom)
	}
}
func TestFetchConstructNoLeak(t *testing.T) {
	got := redactU("http://user:pass@host:8080/v1/models?api_key=QUERYSECRET&after=x#frag")
	if got != "http://***/v1/models" {
		t.Fatalf("redactU %q , %q", got, "http://***/v1/models")
	}
	for _, leaked := range []string{"pass", "QUERYSECRET", "after=x", "frag"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redactU %q : %q", leaked, got)
		}
	}
	_, err := fetchU(ctxBG, cfg5,
		"http://canaryuser:CANARYPASS987@host/%zz", []provCred{{"sk", "direct"}}, nil, "/v1/models")
	if err == nil {
		t.Fatal("expected an error for an invalid base URL")
	}
	if err.Error() != "invalid provider base-url" {
		t.Fatalf("modelsURL must reject the invalid base URL: %s", err.Error())
	}
	for _, leaked := range []string{"CANARYBASE", "CANARYPASS987", "canaryuser"} {
		noErrLeak(t, err, leaked)
	}
	if _, err := httpCli(cfg5, "http://proxyuser:CANARYPASS987@%zz"); err == nil || err.Error() != "proxy-url: invalid URL" {
		t.Fatalf("proxy parse %v", err)
	}
	if _, err := httpCli(cfg5, "CANARYPROXY-noscheme"); err == nil || err.Error() != "proxy-url: no host:port" {
		t.Fatalf("proxy error %v", err)
	}
	rt := &countTr{fn: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("transport reached unexp")
	}}
	client := &http.Client{Transport: rt}
	_, err = fetchPg(ctxBG, client,
		"http://canaryuser:CANARYPASS987@127.0.0.1/%zz/models?api_key=CANARYQUERY", "", nil)
	if err == nil {
		t.Fatal("expected an error for an invalid request URL")
	}
	if !strings.Contains(err.Error(), "invalid request URL") {
		t.Fatalf("error must report the invalid request URL: %s", err.Error())
	}
	for _, leaked := range []string{"CANARYBASE", "CANARYPASS987", "CANARYQUERY", "canaryuser"} {
		noErrLeak(t, err, leaked)
	}
	if n := rt.calls.Load(); n != 0 {
		t.Fatalf("transport must not be contacted for an invalid URL, calls=%d", n)
	}
}

// TestFailedWriteRecordedInStatusDeterministic exercises the same
// management contract without chmod: an injected pre-open write
// failure must leave live bytes unchanged, report Written=false,
// and record the failure classification in stored status. Runs on
// every platform (incl. Windows, where chmod is ineffective).
func TestFailedWriteRecordedInStatusDeterministic(t *testing.T) {
	path := syncFx(t, upstreamServer(t).URL)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stubWriteIPResult(func(dst string, data []byte, mode os.FileMode) error {
		return errors.New("injected write failure (deterministic)")
	}, writeResult{})()
	p := &pluginState{cfg: Config{ConfigPath: path, Mode: "missing", Fields: allF, TimeoutSeconds: 5, BackupKeep: 3}}
	rep, _ := rs(p, false)
	if rep.Written {
		t.Fatal("failed write must not report Written")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("failed write must leave live config unchanged (pre-open failure)")
	}
	p.mu.Lock()
	last := p.last
	p.mu.Unlock()
	if last == nil {
		t.Fatal("failed run must be stored")
	}
	if last.Written || last.OK {
		t.Fatalf("stored status must record failure: %+v", last)
	}
	if rep.WriteOutcome != "unproven_preopen" {
		t.Fatalf("returned outcome must be unproven_preopen: %q err=%q", rep.WriteOutcome, rep.Error)
	}
	if last.WriteOutcome != "unproven_preopen" {
		t.Fatalf("stored outcome must be unproven_preopen: %q err=%q", last.WriteOutcome, last.Error)
	}
}
