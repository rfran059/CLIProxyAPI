//go:build cgo

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNegotiatedPluginSchemaVersion(t *testing.T) {
	for _, testCase := range []struct {
		name string
		host uint32
		want uint32
	}{
		{name: "unset host schema", host: 0, want: 8},
		{name: "older host", host: 7, want: 7},
		{name: "schema 8 host", host: 8, want: 8},
		{name: "current host", host: 11, want: 8},
		{name: "future host", host: 12, want: 8},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := negotiatedPluginSchemaVersion(testCase.host); got != testCase.want {
				t.Fatalf("= %d , want %d %d", testCase.host, got, testCase.want)
			}
		})
	}
}
func TestRegisterSchema(t *testing.T) {
	request, errM := json.Marshal(abiLCReq{
		ConfigYAML:    []byte("sync_on_start: false\n"),
		SchemaVersion: 11,
	})
	mustNoErr(t, errM)
	raw, errRegister := handleReg(request)
	mustNoErr(t, errRegister)
	defer ModelTransparencyPluginShutdown()
	var envelope abiEnvelope
	if errD := json.Unmarshal(raw, &envelope); errD != nil {
		t.Fatal(errD)
	}
	if !envelope.OK {
		t.Fatalf("failed: %+v", envelope.Error)
	}
	var registration abiRegistration
	if errD := json.Unmarshal(envelope.Result, &registration); errD != nil {
		t.Fatal(errD)
	}
	if registration.SchemaVersion != 8 {
		t.Fatalf("schema = %d ,", registration.SchemaVersion)
	}
}
func TestShutdownStopsBackgroundLoop(t *testing.T) {
	p, err := buildPlug([]byte("sync_on_start: false\ninterval_minutes: 5\nconfig_path: /nonexistent\n"), "")
	mustNoErr(t, err)
	p.startBg()
	activeBg.Lock()
	stop := activeBg.stop
	activeBg.Unlock()
	if stop == nil {
		t.Fatal("background scheduler must stop")
	}
	ModelTransparencyPluginShutdown()
	select {
	case <-stop:
	default:
		t.Fatal("shutdown did not stop the background scheduler")
	}
}
func TestShutdownCancelsSync(t *testing.T) {
	released := make(chan struct{})
	cancelled := make(chan struct{})
	server := nsrvT(t, func(w hw, r *http.Request) {
		close(released)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(10 * time.Second):
		}
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fixture := ocHead2 + "    - name: Slow\n      base-url: " + server.URL + "\n      models:\n        - name: m-one\n"
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	defer func(previous time.Duration) { startD = previous }(startD)
	startD = 10 * time.Millisecond
	p, err := buildPlug([]byte("sync_on_start: true\ntimeout_seconds: 30\nconfig_path: "+path+"\n"), "")
	mustNoErr(t, err)
	p.startBg()
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("startup sync must run exactly once")
	}
	ModelTransparencyPluginShutdown()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown must stop the scheduler")
	}
	raw := rd(path)
	if !strings.Contains(string(raw), "name: m-one") {
		t.Fatalf("config %s", raw)
	}
}

// Scheduled polling must use the configured interval and perform a fetch on a
// ticker event even when startup sync is disabled.
func TestScheduledPollRunsAfterStartup(t *testing.T) {
	var hits int32
	server := nsrvT(t, func(w hw, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		wb(w, dataBody(modelJ("auto/model-a", "Sched")))
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fixture := ocHead2 + "    - name: SchedProv\n      base-url: " + server.URL + "\n      models:\n        - name: auto/model-a\n"
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	previousTicker := newBgTicker
	t.Cleanup(func() {
		stopBg()
		newBgTicker = previousTicker
	})
	intervalSeen := make(chan time.Duration, 1)
	ticks := make(chan time.Time, 1)
	newBgTicker = func(d time.Duration) (<-chan time.Time, func()) {
		intervalSeen <- d
		return ticks, func() {}
	}
	p, err := buildPlug([]byte("sync_on_start: false\ninterval_minutes: 60\nconfig_path: "+path+"\n"), "")
	mustNoErr(t, err)
	p.startBg()
	select {
	case interval := <-intervalSeen:
		if interval != 60*time.Minute {
			t.Fatalf("scheduler interval = %v, want 60m", interval)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not create a ticker")
	}
	ticks <- time.Now()
	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&hits) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&hits); got == 0 {
		t.Fatal("scheduled tick did not trigger a sync request")
	}
}
