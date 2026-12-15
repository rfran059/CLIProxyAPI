package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func runtimeGOOS56() string { return runtime.GOOS }

// Round-56 regressions.

// promptReturn runs fn and fails if it does not return within 10s.
func promptReturn56(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("operation blocked (nonblocking open failed)")
	}
}

// readRegularFile on a non-regular path returns promptly.
func TestR56ReadRegularFilePrompt(t *testing.T) {
	if runtimeGOOS56() == "windows" {
		dir := t.TempDir()
		promptReturn56(t, func() {
			if _, err := readRegularFile(dir); err == nil {
				t.Error("directory must be rejected")
			}
		})
		return
	}
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := mkFifo56(fifo); err != nil {
		t.Skipf("fifo unavailable: %v", err)
	}
	promptReturn56(t, func() {
		if _, err := readRegularFile(fifo); err == nil {
			t.Error("FIFO must be rejected")
		}
		// loadDoc likewise (replacement-before-open shape).
		if _, err := loadDoc(fifo); err == nil {
			t.Error("loadDoc FIFO must be rejected")
		}
	})
}

// writeIPReal on a non-regular target: prompt rejection, nothing
// truncated/written.
func TestR56WriteNonRegularPrompt(t *testing.T) {
	if runtimeGOOS56() == "windows" {
		dir := t.TempDir()
		promptReturn56(t, func() {
			if _, err := writeIPReal(dir, []byte("x"), 0o600); err == nil {
				t.Error("directory write target must be rejected")
			}
		})
		return
	}
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := mkFifo56(fifo); err != nil {
		t.Skipf("fifo unavailable: %v", err)
	}
	promptReturn56(t, func() {
		res, err := writeIPReal(fifo, []byte("payload56"), 0o600)
		if err == nil {
			t.Error("FIFO write target must be rejected")
		}
		if res.truncated {
			t.Error("non-regular target must never be truncated")
		}
	})
	// Sync lock remains acquirable after the failed run.
	done := make(chan struct{})
	go func() {
		defer close(done)
		p := &pluginState{cfg: Config{ConfigPath: fifo, BackupKeep: 10, Fields: allF, Mode: "always"}}
		_, _ = p.runSync(ctxBG, syncOpts{})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("sync lock not acquirable after FIFO rejection")
	}
}

// causedByOwnWrite with replaced non-regular file: prompt false.
func TestR56OwnWriteCheckPrompt(t *testing.T) {
	dir := t.TempDir()
	var target string
	if runtimeGOOS56() == "windows" {
		target = dir // directory stands in for non-regular
		noteOwnWrite(target, "deadbeef")
	} else {
		target = filepath.Join(dir, "fifo")
		if err := mkFifo56(target); err != nil {
			t.Skipf("fifo unavailable: %v", err)
		}
		noteOwnWrite(target, "deadbeef")
	}
	var got bool
	promptReturn56(t, func() { got = causedByOwnWrite(target) })
	if got {
		t.Fatal("non-regular own-write check must be false")
	}
	_ = os.Args
}

// History sidecar non-regular: prompt error, no stall.
func TestR56HistoryNonRegularPrompt(t *testing.T) {
	dir := t.TempDir()
	var target string
	if runtimeGOOS56() == "windows" {
		target = dir
	} else {
		target = filepath.Join(dir, "fifo")
		if err := mkFifo56(target); err != nil {
			t.Skipf("fifo unavailable: %v", err)
		}
	}
	promptReturn56(t, func() {
		if _, err := readHistory(target); err == nil {
			t.Error("non-regular history sidecar must error")
		}
	})
	if !strings.Contains("x", "x") {
		t.Fatal("unreachable")
	}
}
