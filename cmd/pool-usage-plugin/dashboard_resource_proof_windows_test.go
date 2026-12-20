//go:build cgo && windows

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

type dashboardProcessMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var (
	dashboardPSAPI                = syscall.NewLazyDLL("psapi.dll")
	dashboardGetProcessMemoryInfo = dashboardPSAPI.NewProc("GetProcessMemoryInfo")
)

func dashboardProcessMemory() (workingSet, peakWorkingSet uint64) {
	var pmc dashboardProcessMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	handle, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0
	}
	ok, _, _ := dashboardGetProcessMemoryInfo.Call(uintptr(handle), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if ok == 0 {
		return 0, 0
	}
	return uint64(pmc.WorkingSetSize), uint64(pmc.PeakWorkingSetSize)
}

type dashboardLatencySummary struct {
	MinMs float64 `json:"min_ms"`
	AvgMs float64 `json:"avg_ms"`
	P95Ms float64 `json:"p95_ms"`
	MaxMs float64 `json:"max_ms"`
}

type dashboardConcurrentResourceProof struct {
	ConfiguredKeys              int                     `json:"configured_keys"`
	BaselineEvents              int64                   `json:"baseline_events"`
	BaselineTokens              int64                   `json:"baseline_tokens"`
	WriterTargetCommits         int                     `json:"writer_target_commits"`
	WriterCommits               int                     `json:"writer_commits"`
	WriterErrors                int                     `json:"writer_errors"`
	WriterBusyTimeouts          int                     `json:"writer_busy_timeouts"`
	WriterFirstError            string                  `json:"writer_first_error,omitempty"`
	WriterCommitLatencyMs       dashboardLatencySummary `json:"writer_commit_latency_ms"`
	ConcurrentReaders           int                     `json:"concurrent_readers"`
	ReadersCompleted            int                     `json:"readers_completed"`
	ReadersFailed               int                     `json:"readers_failed"`
	ReaderDeadlineFallbacks     int                     `json:"reader_deadline_fallbacks"`
	ReaderMaxElapsedMs          float64                 `json:"reader_max_elapsed_ms"`
	ResponseCorrect             bool                    `json:"response_correct"`
	FinalReadElapsedMs          float64                 `json:"final_read_elapsed_ms"`
	FinalSummaryRequests        int64                   `json:"final_summary_requests"`
	FinalSummaryTokens          int64                   `json:"final_summary_tokens"`
	FinalEndpointRows           int                     `json:"final_endpoint_rows"`
	FinalEndpointTruncated      int                     `json:"final_endpoint_truncated"`
	BaselineWorkingSetBytes     uint64                  `json:"baseline_working_set_bytes"`
	PeakWorkingSetSampledBytes  uint64                  `json:"peak_working_set_sampled_bytes"`
	PeakWorkingSetLifetimeBytes uint64                  `json:"peak_working_set_lifetime_bytes"`
	PeakGoHeapAllocBytes        uint64                  `json:"peak_go_heap_alloc_bytes"`
	PeakGoHeapSysBytes          uint64                  `json:"peak_go_heap_sys_bytes"`
	PeakGoSysBytes              uint64                  `json:"peak_go_sys_bytes"`
	PeakGoroutines              int                     `json:"peak_goroutines"`
	MaxConcurrentSnapshots      int                     `json:"max_concurrent_snapshots"`
	SQLiteTempStoreReadback     int                     `json:"sqlite_temp_store_readback"`
	SQLiteTempStoreMode         string                  `json:"sqlite_temp_store_mode"`
	SQLiteCacheSizeReadback     int                     `json:"sqlite_cache_size_readback"`
	SQLiteTempCacheSizeReadback int                     `json:"sqlite_temp_cache_size_readback"`
	SQLiteBusyTimeoutReadback   int                     `json:"sqlite_busy_timeout_ms_readback"`
	SQLitePragmaSamples         int                     `json:"sqlite_pragma_readback_samples"`
	SlotFreeAfter               int                     `json:"snapshot_slots_free_after"`
	WriterClosed                bool                    `json:"writer_closed"`
	ReaderGoroutinesJoined      int                     `json:"reader_goroutines_joined"`
	CleanupOK                   bool                    `json:"cleanup_ok"`
}

// TestDashboardConcurrentSnapshotsResourceAndWriterProof is the standalone
// resource proof required for concurrent all-period dashboard reads plus a
// concurrent usage-event writer on a realistic 32k+ history fixture. It uses
// a temp SQLite DB and an in-test SQLite writer (never the live core/CPA) and
// records peak process/Go memory, writer latency/errors/busy timeouts, read
// deadline fallback counts, response correctness, and cleanup in a proof JSON
// log line.
func TestDashboardConcurrentSnapshotsResourceAndWriterProof(t *testing.T) {
	const configuredKeys = 32
	const blankProviders = 16
	const fillerProviders = 8
	const fillerAuthsPerProvider = 500
	const fillerEventsPerGroup = 8
	const writerTargets = 80
	const concurrentReaders = 4
	const baseEvents = blankProviders*10 + fillerProviders*fillerAuthsPerProvider*fillerEventsPerGroup
	const baseTokens = int64(blankProviders*10*150 + fillerProviders*fillerAuthsPerProvider*fillerEventsPerGroup*15)
	const writerTokens = int64(15)
	if dashboardHistoryTimeout != 3*time.Second {
		t.Fatalf("production history deadline changed: %s, want 3s", dashboardHistoryTimeout)
	}

	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, configuredKeys))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	setup, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	schema := `CREATE TABLE usage_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL,
		latency_ms INTEGER NOT NULL DEFAULT 0, ttft_ms INTEGER,
		failed INTEGER NOT NULL DEFAULT 0, canceled INTEGER NOT NULL DEFAULT 0,
		generate INTEGER NOT NULL DEFAULT 1, failure_status INTEGER NOT NULL DEFAULT 0,
		provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', auth_index TEXT NOT NULL DEFAULT '',
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		reasoning_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE model_prices (
		model TEXT PRIMARY KEY NOT NULL, prompt_per_1m REAL NOT NULL DEFAULT 0,
		completion_per_1m REAL NOT NULL DEFAULT 0, cache_read_per_1m REAL NOT NULL DEFAULT 0,
		cache_creation_per_1m REAL NOT NULL DEFAULT 0, prompt_configured INTEGER NOT NULL DEFAULT 0,
		completion_configured INTEGER NOT NULL DEFAULT 0, cache_read_configured INTEGER NOT NULL DEFAULT 0,
		cache_creation_configured INTEGER NOT NULL DEFAULT 0);`
	if _, err := setup.Exec(schema); err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	if _, err := setup.Exec(`CREATE INDEX idx_usage_events_timestamp ON usage_events(timestamp_ms DESC, id DESC);
		CREATE INDEX idx_usage_events_provider_nocase ON usage_events(provider COLLATE NOCASE, timestamp_ms DESC, id DESC);
		CREATE INDEX idx_usage_events_upstream ON usage_events(CASE WHEN TRIM(auth_index) != '' THEN 'auth:' || TRIM(auth_index) ELSE 'provider:' || TRIM(provider) END, timestamp_ms DESC, id DESC);`); err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	if _, err := setup.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m, prompt_configured, completion_configured, cache_read_configured, cache_creation_configured) VALUES ('model-priced', 2, 4, 0.5, 1, 1, 1, 1, 1)`); err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	ts := time.Now().Add(-time.Hour).UnixMilli()
	tx, err := setup.Begin()
	if err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, canceled, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,0,0,?,?,?,?,?,?)`)
	if err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	var inserted int64
	insert := func(provider, auth string, input, output int64) {
		if _, errExec := stmt.Exec(ts, provider, "model-priced", auth, input, output, input+output); errExec != nil {
			t.Fatal(errExec)
		}
		inserted++
	}
	blankAuths := []string{"", " ", "\t", "\n", "\v", "\f", "\r", " \t", "\n\r ", "\t \r"}
	for i := 0; i < blankProviders; i++ {
		eventProvider := fmt.Sprintf("concurrent-blank-%02d", i)
		for j := 0; j < 10; j++ {
			insert(eventProvider, blankAuths[(i+j)%len(blankAuths)], 100, 50)
		}
	}
	for p := 0; p < fillerProviders; p++ {
		fillProvider := fmt.Sprintf("external-fill-%03d", p)
		for a := 0; a < fillerAuthsPerProvider; a++ {
			fillAuth := fmt.Sprintf("fill-auth-%03d-%03d", p, a)
			for j := 0; j < fillerEventsPerGroup; j++ {
				insert(fillProvider, fillAuth, 10, 5)
			}
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if inserted != baseEvents {
		t.Fatalf("baseline inserted events = %d, want %d", inserted, baseEvents)
	}
	if _, err := setup.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}

	writer, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	if _, err := writer.Exec(`PRAGMA busy_timeout=1000`); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	writerConn, err := writer.Conn(context.Background())
	if err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	writerClosed := false
	closeWriter := func() {
		if writerClosed {
			return
		}
		writerClosed = true
		_ = writerConn.Close()
		_ = writer.Close()
	}
	defer closeWriter()

	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	origSnapshotHook := dashboardHistorySnapshotSetupHook
	t.Cleanup(func() { dashboardHistorySnapshotSetupHook = origSnapshotHook })
	var pragmaMu sync.Mutex
	pragmaSamples := 0
	pragmaObserved := [4]int{} // temp_store, cache_size, temp.cache_size, busy_timeout
	pragmaMismatch := ""
	dashboardHistorySnapshotSetupHook = func(ctx context.Context, tx *sql.Tx) error {
		var tempStore, cacheSize, tempCacheSize, busyTimeout int
		if err := tx.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `PRAGMA temp.cache_size`).Scan(&tempCacheSize); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
			return err
		}
		if tempStore != 1 || cacheSize != -dashboardHistoryCacheSizeKiB || tempCacheSize != -dashboardHistoryTempCacheSizeKiB || busyTimeout != 1000 {
			err := fmt.Errorf("effective snapshot PRAGMAs temp_store=%d cache_size=%d temp.cache_size=%d busy_timeout=%d, want FILE(1)/%d/%d/1000",
				tempStore, cacheSize, tempCacheSize, busyTimeout, -dashboardHistoryCacheSizeKiB, -dashboardHistoryTempCacheSizeKiB)
			pragmaMu.Lock()
			if pragmaMismatch == "" {
				pragmaMismatch = err.Error()
			}
			pragmaMu.Unlock()
			return err
		}
		pragmaMu.Lock()
		pragmaSamples++
		if pragmaSamples == 1 || pragmaObserved != [4]int{tempStore, cacheSize, tempCacheSize, busyTimeout} {
			if pragmaSamples == 1 {
				pragmaObserved = [4]int{tempStore, cacheSize, tempCacheSize, busyTimeout}
			} else if pragmaObserved != [4]int{tempStore, cacheSize, tempCacheSize, busyTimeout} && pragmaMismatch == "" {
				pragmaMismatch = fmt.Sprintf("snapshot PRAGMA readback changed: first=%v current=%v", pragmaObserved, [4]int{tempStore, cacheSize, tempCacheSize, busyTimeout})
			}
		}
		pragmaMu.Unlock()
		return nil
	}

	// Memory sampler covers fixture baseline -> concurrent readers/writer ->
	// final read. It records both Go heap and Windows working-set peaks.
	var memMu sync.Mutex
	var peakHeapAlloc, peakHeapSys, peakSys uint64
	peakGoroutines := 0
	peakSampledWorkingSet := uint64(0)
	sampleMemory := func() {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		workingSet, _ := dashboardProcessMemory()
		goroutines := runtime.NumGoroutine()
		memMu.Lock()
		if m.HeapAlloc > peakHeapAlloc {
			peakHeapAlloc = m.HeapAlloc
		}
		if m.HeapSys > peakHeapSys {
			peakHeapSys = m.HeapSys
		}
		if m.Sys > peakSys {
			peakSys = m.Sys
		}
		if goroutines > peakGoroutines {
			peakGoroutines = goroutines
		}
		if workingSet > peakSampledWorkingSet {
			peakSampledWorkingSet = workingSet
		}
		memMu.Unlock()
	}
	baselineWorkingSet, _ := dashboardProcessMemory()
	sampleMemory()
	samplerDone := make(chan struct{})
	samplerExited := make(chan struct{})
	go func() {
		defer close(samplerExited)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			sampleMemory()
			select {
			case <-samplerDone:
				return
			case <-ticker.C:
			}
		}
	}()

	type writerResult struct {
		commits   int
		errors    int
		busy      int
		firstErr  string
		latencies []time.Duration
	}
	writerReady := make(chan struct{})
	writerDone := make(chan writerResult, 1)
	go func() {
		res := writerResult{}
		for i := 0; i < writerTargets; i++ {
			ctxCommit, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			start := time.Now()
			_, errExec := writerConn.ExecContext(ctxCommit, `BEGIN IMMEDIATE`)
			if errExec == nil {
				_, errExec = writerConn.ExecContext(ctxCommit, `INSERT INTO usage_events (timestamp_ms, latency_ms, failed, canceled, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,0,0,?,?,?,?,?,?)`,
					time.Now().UnixMilli(), "writer-provider", "model-priced", "writer-auth", 10, 5, 15)
			}
			if errExec == nil {
				_, errExec = writerConn.ExecContext(ctxCommit, `COMMIT`)
			} else {
				_, _ = writerConn.ExecContext(context.Background(), `ROLLBACK`)
			}
			latency := time.Since(start)
			cancel()
			if errExec != nil {
				res.errors++
				lower := strings.ToLower(errExec.Error())
				if strings.Contains(lower, "locked") || strings.Contains(lower, "busy") {
					res.busy++
				}
				if res.firstErr == "" {
					res.firstErr = errExec.Error()
				}
			} else {
				res.commits++
				res.latencies = append(res.latencies, latency)
			}
			if i == 0 {
				close(writerReady)
			}
			time.Sleep(15 * time.Millisecond)
		}
		writerDone <- res
	}()

	type readerOutcome struct {
		elapsed      time.Duration
		status       int
		summary      *dashboardCount
		endpointRows int
		truncated    int
		unavailable  bool
		issues       []dashboardIssue
		err          string
	}
	readerStart := make(chan struct{})
	readerDone := make(chan readerOutcome, concurrentReaders)
	for i := 0; i < concurrentReaders; i++ {
		go func() {
			<-readerStart
			out := readerOutcome{}
			start := time.Now()
			resp := serveManagementRequest(dashboardRequest("all"))
			out.elapsed = time.Since(start)
			out.status = resp.StatusCode
			if resp.StatusCode != 200 {
				out.err = fmt.Sprintf("status=%d", resp.StatusCode)
				readerDone <- out
				return
			}
			var d dashboardData
			if err := json.Unmarshal(resp.Body, &d); err != nil {
				out.err = "decode: " + err.Error()
				readerDone <- out
				return
			}
			out.summary = d.Summary
			out.endpointRows = len(d.EndpointActivity)
			out.truncated = d.EndpointActivityTruncated
			out.unavailable = d.EndpointActivityUnavailable
			out.issues = d.Issues
			readerDone <- out
		}()
	}
	<-writerReady
	close(readerStart)
	outcomes := make([]readerOutcome, 0, concurrentReaders)
	for i := 0; i < concurrentReaders; i++ {
		outcomes = append(outcomes, <-readerDone)
	}
	wr := <-writerDone

	// Final read after the writer has committed every event proves all writes
	// were visible and the exact final summary/pricing remains correct.
	finalStart := time.Now()
	finalResp := serveManagementRequest(dashboardRequest("all"))
	finalElapsed := time.Since(finalStart)
	sampleMemory()
	close(samplerDone)
	<-samplerExited
	_, peakWorkingSetLifetime := dashboardProcessMemory()

	var finalD dashboardData
	finalErr := ""
	if finalResp.StatusCode != 200 {
		finalErr = fmt.Sprintf("status=%d", finalResp.StatusCode)
	} else if err := json.Unmarshal(finalResp.Body, &finalD); err != nil {
		finalErr = "decode: " + err.Error()
	}
	closeWriter()
	_, _ = dashboardProcessMemory()
	slotsFreeAfter := cap(dashboardHistorySnapshotSlots) - len(dashboardHistorySnapshotSlots)

	readerFailed := 0
	readerFallbacks := 0
	readerMaxElapsed := time.Duration(0)
	responseCorrect := true
	for _, out := range outcomes {
		if out.elapsed > readerMaxElapsed {
			readerMaxElapsed = out.elapsed
		}
		if out.err != "" || out.status != 200 {
			readerFailed++
			responseCorrect = false
			continue
		}
		if out.summary == nil || out.unavailable {
			readerFallbacks++
			responseCorrect = false
			continue
		}
		if out.endpointRows < configuredKeys || out.endpointRows > quotaMaxEndpointEntries || out.summary.Tokens != baseTokens+(out.summary.Requests-baseEvents)*writerTokens || out.summary.Requests < baseEvents || out.summary.Requests > baseEvents+int64(writerTargets) {
			responseCorrect = false
		}
		for _, issue := range out.issues {
			if strings.Contains(issue.Message, "unavailable") {
				responseCorrect = false
			}
		}
	}
	if finalErr != "" {
		finalErr = "final " + finalErr
	}
	finalCorrect := finalErr == "" && finalD.Summary != nil && finalD.Summary.Requests == baseEvents+writerTargets && finalD.Summary.Tokens == baseTokens+int64(writerTargets)*writerTokens &&
		len(finalD.EndpointActivity) == quotaMaxEndpointEntries && finalD.EndpointActivityTruncated == (blankProviders+1+fillerProviders*fillerAuthsPerProvider)-224 &&
		!finalD.EndpointActivityUnavailable
	if !finalCorrect {
		responseCorrect = false
	}
	if finalD.Summary != nil {
		for _, issue := range finalD.Issues {
			if strings.Contains(issue.Message, "unavailable") {
				responseCorrect = false
			}
		}
	}
	wire, _ := json.Marshal(finalD)
	if strings.Contains(string(wire), `"auth_index"`) || strings.Contains(string(wire), "writer-auth") {
		responseCorrect = false
	}

	latencies := append([]time.Duration(nil), wr.latencies...)
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	latency := dashboardLatencySummary{}
	if len(latencies) > 0 {
		var sum time.Duration
		for _, v := range latencies {
			sum += v
		}
		latency.MinMs = float64(latencies[0]) / float64(time.Millisecond)
		latency.AvgMs = float64(sum) / float64(len(latencies)) / float64(time.Millisecond)
		latency.MaxMs = float64(latencies[len(latencies)-1]) / float64(time.Millisecond)
		p95 := int(float64(len(latencies)-1) * 0.95)
		latency.P95Ms = float64(latencies[p95]) / float64(time.Millisecond)
	}
	memMu.Lock()
	proofPeakHeapAlloc := peakHeapAlloc
	proofPeakHeapSys := peakHeapSys
	proofPeakSys := peakSys
	proofPeakGoroutines := peakGoroutines
	proofPeakSampledWorkingSet := peakSampledWorkingSet
	memMu.Unlock()
	pragmaMu.Lock()
	proofPragmaSamples := pragmaSamples
	proofPragmaObserved := pragmaObserved
	proofPragmaMismatch := pragmaMismatch
	pragmaMu.Unlock()
	tempStoreModes := map[int]string{0: "DEFAULT", 1: "FILE", 2: "MEMORY"}
	proof := dashboardConcurrentResourceProof{
		ConfiguredKeys:              configuredKeys,
		BaselineEvents:              baseEvents,
		BaselineTokens:              baseTokens,
		WriterTargetCommits:         writerTargets,
		WriterCommits:               wr.commits,
		WriterErrors:                wr.errors,
		WriterBusyTimeouts:          wr.busy,
		WriterFirstError:            wr.firstErr,
		WriterCommitLatencyMs:       latency,
		ConcurrentReaders:           concurrentReaders,
		ReadersCompleted:            concurrentReaders - readerFailed - readerFallbacks,
		ReadersFailed:               readerFailed,
		ReaderDeadlineFallbacks:     readerFallbacks,
		ReaderMaxElapsedMs:          float64(readerMaxElapsed) / float64(time.Millisecond),
		ResponseCorrect:             responseCorrect,
		FinalReadElapsedMs:          float64(finalElapsed) / float64(time.Millisecond),
		FinalSummaryRequests:        finalSummaryRequests(finalD.Summary),
		FinalSummaryTokens:          finalSummaryTokens(finalD.Summary),
		FinalEndpointRows:           len(finalD.EndpointActivity),
		FinalEndpointTruncated:      finalD.EndpointActivityTruncated,
		BaselineWorkingSetBytes:     baselineWorkingSet,
		PeakWorkingSetSampledBytes:  proofPeakSampledWorkingSet,
		PeakWorkingSetLifetimeBytes: peakWorkingSetLifetime,
		PeakGoHeapAllocBytes:        proofPeakHeapAlloc,
		PeakGoHeapSysBytes:          proofPeakHeapSys,
		PeakGoSysBytes:              proofPeakSys,
		PeakGoroutines:              proofPeakGoroutines,
		MaxConcurrentSnapshots:      dashboardHistoryMaxConcurrentSnapshots,
		SQLiteTempStoreReadback:     proofPragmaObserved[0],
		SQLiteTempStoreMode:         tempStoreModes[proofPragmaObserved[0]],
		SQLiteCacheSizeReadback:     proofPragmaObserved[1],
		SQLiteTempCacheSizeReadback: proofPragmaObserved[2],
		SQLiteBusyTimeoutReadback:   proofPragmaObserved[3],
		SQLitePragmaSamples:         proofPragmaSamples,
		SlotFreeAfter:               slotsFreeAfter,
		WriterClosed:                writerClosed,
		ReaderGoroutinesJoined:      concurrentReaders,
		CleanupOK:                   slotsFreeAfter == cap(dashboardHistorySnapshotSlots) && writerClosed && wr.commits == writerTargets,
	}
	proofJSON, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("CONCURRENT_RESOURCE_PROOF %s", proofJSON)
	if proofPragmaMismatch != "" || proofPragmaSamples < concurrentReaders+1 || proof.SQLiteTempStoreReadback != 1 || proof.SQLiteTempStoreMode != "FILE" || proof.SQLiteCacheSizeReadback != -dashboardHistoryCacheSizeKiB || proof.SQLiteTempCacheSizeReadback != -dashboardHistoryTempCacheSizeKiB || proof.SQLiteBusyTimeoutReadback != 1000 {
		t.Fatalf("snapshot PRAGMA readback mismatch: error=%q samples=%d observed=%v proof=%+v", proofPragmaMismatch, proofPragmaSamples, proofPragmaObserved, proof)
	}
	if !responseCorrect || readerFailed != 0 || readerFallbacks != 0 || finalErr != "" {
		t.Fatalf("concurrent resource proof failed correctness: finalErr=%q failed=%d fallbacks=%d writers=%+v issues=%+v finalSummary=%+v finalUnavailable=%v", finalErr, readerFailed, readerFallbacks, proof, finalD.Issues, finalD.Summary, finalD.EndpointActivityUnavailable)
	}
	if wr.errors != 0 || wr.busy != 0 || wr.commits != writerTargets {
		t.Fatalf("writer responsiveness failed: commits=%d errors=%d busy=%d first=%q latencies=%+v", wr.commits, wr.errors, wr.busy, wr.firstErr, latency)
	}
	if !proof.CleanupOK || slotsFreeAfter != cap(dashboardHistorySnapshotSlots) {
		t.Fatalf("cleanup failed: slotsFree=%d cap=%d writerClosed=%v", slotsFreeAfter, cap(dashboardHistorySnapshotSlots), writerClosed)
	}
}

func finalSummaryRequests(summary *dashboardCount) int64 {
	if summary == nil {
		return 0
	}
	return summary.Requests
}

func finalSummaryTokens(summary *dashboardCount) int64 {
	if summary == nil {
		return 0
	}
	return summary.Tokens
}
