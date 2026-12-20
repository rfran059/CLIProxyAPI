//go:build cgo

package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// TestDashboardHistoryQueueWaitIsDeadlineAwareAndDegrades proves the global
// snapshot semaphore never blocks a queued dashboard indefinitely: when all
// snapshot slots are busy, a deadline-bound request returns quickly and the
// existing degraded response preserves configured endpoint rows and warnings.
func TestDashboardHistoryQueueWaitIsDeadlineAwareAndDegrades(t *testing.T) {
	const configuredKeys = 3
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, configuredKeys))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	t.Cleanup(func() { _ = db.Close() })
	insertUsageEvent(t, db, "openai-compatible-bulk", "some-auth", 100, 50)
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	origFactory := dashboardHistoryContextFactory
	t.Cleanup(func() { dashboardHistoryContextFactory = origFactory })
	const wait = 90 * time.Millisecond
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), wait)
	}

	drainSlots := func() {
		for {
			select {
			case <-dashboardHistorySnapshotSlots:
			default:
				return
			}
		}
	}
	drainSlots()
	defer drainSlots()
	for i := 0; i < cap(dashboardHistorySnapshotSlots); i++ {
		dashboardHistorySnapshotSlots <- struct{}{}
	}
	start := time.Now()
	resp := serveManagementRequest(dashboardRequest("all"))
	elapsed := time.Since(start)
	if elapsed > wait*4 {
		t.Fatalf("queued dashboard wait took %s, want deadline-aware return near %s", elapsed, wait)
	}
	drainSlots()
	if len(dashboardHistorySnapshotSlots) != 0 {
		t.Fatalf("snapshot slots not released after queued fallback: used=%d cap=%d", len(dashboardHistorySnapshotSlots), cap(dashboardHistorySnapshotSlots))
	}
	if resp.StatusCode != 200 {
		t.Fatalf("degraded status = %d, want 200", resp.StatusCode)
	}
	var d dashboardData
	if err := json.Unmarshal(resp.Body, &d); err != nil {
		t.Fatalf("decode degraded dashboard: %v", err)
	}
	if d.Summary != nil || !d.EndpointActivityUnavailable {
		t.Fatalf("queued fallback summary=%v endpoint_unavailable=%v, want nil/true", d.Summary != nil, d.EndpointActivityUnavailable)
	}
	if len(d.EndpointActivity) != configuredKeys {
		t.Fatalf("configured endpoint rows preserved = %d, want %d", len(d.EndpointActivity), configuredKeys)
	}
	body := string(resp.Body)
	if !strings.Contains(body, "request history is unavailable") || !strings.Contains(body, "Endpoint activity is unavailable") {
		t.Fatalf("queued fallback missing existing unavailable warnings: %s", body)
	}

	// Direct semaphore acquisition returns context.DeadlineExceeded, not a
	// blocking wait, while all slots remain occupied.
	for i := 0; i < cap(dashboardHistorySnapshotSlots); i++ {
		dashboardHistorySnapshotSlots <- struct{}{}
	}
	defer drainSlots()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	start = time.Now()
	release, err := dashboardAcquireHistorySnapshotSlot(ctx)
	if release != nil {
		t.Fatalf("acquire unexpectedly returned release func while slots were full")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > wait*4 {
		t.Fatalf("acquire deadline wait took %s, want near %s", elapsed, wait)
	}
}

// TestDashboardHistorySnapshotSetupCancellationAfterSlotAcquired proves
// cancellation interrupts the actual production snapshot setup ExecContext
// path after a global slot has been acquired. A deterministic database/sql
// driver interceptor wraps the real read-only connection and blocks only the
// production PRAGMA temp_store setup execution; it receives the request
// context through database/sql's context-aware ExecContext path and waits on
// ctx.Done before returning ctx.Err. The test verifies the production setup
// query and deadline were really in flight, then verifies bounded return,
// slot release, configured endpoint rows, and the existing degraded warnings.
//
// If production used tx.Exec (a background context) instead of ExecContext,
// the interceptor would never observe cancellation and this test would fail
// rather than passing on a synthetic post-PRAGMA hook error. The interceptor
// is test-only; production opens go-sqlite3 directly.
func TestDashboardHistorySnapshotSetupCancellationAfterSlotAcquired(t *testing.T) {
	const configuredKeys = 4
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, configuredKeys))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	db := dashboardTestOpenDB(t, dbPath)
	t.Cleanup(func() { _ = db.Close() })
	insertUsageEvent(t, db, "openai-compatible-bulk", "some-auth", 100, 50)
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	origFactory, origHook, origOpen := dashboardHistoryContextFactory, dashboardHistorySnapshotSetupHook, dashboardHistorySnapshotOpen
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardHistorySnapshotSetupHook = origHook
		dashboardHistorySnapshotOpen = origOpen
	})
	dashboardHistorySnapshotSetupHook = nil
	drainSlots := func() {
		for {
			select {
			case <-dashboardHistorySnapshotSlots:
			default:
				return
			}
		}
	}
	drainSlots()
	defer drainSlots()
	const wait = 200 * time.Millisecond
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), wait)
	}
	type interceptedSetup struct {
		query       string
		hasDeadline bool
		remaining   time.Duration
	}
	intercepted := make(chan interceptedSetup, 1)
	driverName := fmt.Sprintf("pooled-usage-snapshot-setup-intercept-%d", dashboardHistoryBoundDriverSeq.Add(1))
	sql.Register(driverName, &snapshotInterceptDriver{
		base: &sqlite3.SQLiteDriver{},
		intercept: func(ctx context.Context, query string) bool {
			if !strings.Contains(query, "PRAGMA temp_store=") {
				return false
			}
			deadline, hasDeadline := ctx.Deadline()
			remaining := time.Duration(0)
			if hasDeadline {
				remaining = time.Until(deadline)
			}
			select {
			case intercepted <- interceptedSetup{query: query, hasDeadline: hasDeadline, remaining: remaining}:
			default:
			}
			return true
		},
	})
	dashboardHistorySnapshotOpen = func(dsn string) (*sql.DB, error) {
		return sql.Open(driverName, dsn)
	}
	type responseResult struct {
		status int
		body   []byte
	}
	done := make(chan responseResult, 1)
	start := time.Now()
	go func() {
		resp := serveManagementRequest(dashboardRequest("all"))
		done <- responseResult{status: resp.StatusCode, body: append([]byte(nil), resp.Body...)}
	}()
	var setup interceptedSetup
	select {
	case setup = <-intercepted:
	case <-time.After(wait * 4):
		t.Fatal("production snapshot setup ExecContext was not intercepted after slot acquisition")
	}
	if !setup.hasDeadline || setup.remaining <= 0 {
		t.Fatalf("in-flight setup ExecContext had no live history deadline: has_deadline=%v remaining=%s query=%q", setup.hasDeadline, setup.remaining, setup.query)
	}
	if !strings.Contains(setup.query, "PRAGMA temp_store=FILE") || !strings.Contains(setup.query, "PRAGMA cache_size=-") || !strings.Contains(setup.query, "PRAGMA temp.cache_size=-") {
		t.Fatalf("intercepted setup query = %q, want production bounded PRAGMA setup execution", setup.query)
	}
	if used := len(dashboardHistorySnapshotSlots); used != 1 {
		t.Fatalf("in-flight setup ExecContext entered with used slots=%d, want 1 (slot acquired, setup blocked)", used)
	}
	var result responseResult
	select {
	case result = <-done:
	case <-time.After(wait * 4):
		t.Fatal("dashboard handler did not return promptly when in-flight setup context expired")
	}
	elapsed := time.Since(start)
	const schedulingTolerance = 50 * time.Millisecond
	if elapsed > wait+schedulingTolerance {
		t.Fatalf("post-acquisition setup cancellation returned in %s, want deadline-aware return within %s (budget %s + tolerance %s)", elapsed, wait+schedulingTolerance, wait, schedulingTolerance)
	}
	if used := len(dashboardHistorySnapshotSlots); used != 0 {
		t.Fatalf("snapshot slot not released after setup cancellation: used=%d", used)
	}
	if result.status != 200 {
		t.Fatalf("degraded status = %d, want 200", result.status)
	}
	var d dashboardData
	if err := json.Unmarshal(result.body, &d); err != nil {
		t.Fatalf("decode degraded dashboard: %v", err)
	}
	if d.Summary != nil || !d.EndpointActivityUnavailable {
		t.Fatalf("setup-cancel fallback summary=%v endpoint_unavailable=%v, want nil/true", d.Summary != nil, d.EndpointActivityUnavailable)
	}
	if len(d.EndpointActivity) != configuredKeys {
		t.Fatalf("configured endpoint rows preserved = %d, want %d", len(d.EndpointActivity), configuredKeys)
	}
	body := string(result.body)
	if !strings.Contains(body, "request history is unavailable") || !strings.Contains(body, "Endpoint activity is unavailable") {
		t.Fatalf("setup-cancel fallback missing existing unavailable warnings: %s", body)
	}
	t.Logf("SETUP_CANCEL_PROOF query=%q deadline_remaining_at_intercept=%s elapsed=%s budget=%s tolerance=%s slot_free=true rows=%d", setup.query, setup.remaining, elapsed, wait, schedulingTolerance, len(d.EndpointActivity))
}

// TestDashboardHistoryBusyWaitRespectsHistoryDeadline proves a blocked
// snapshot read cannot exceed the remaining shared history budget under real
// SQLite writer contention. A test-only setup hook coordinates contention only
// after the production snapshot opened and dashboardInitializeHistorySnapshot
// ran: it reads back the effective setup PRAGMA busy_timeout (bounded to
// min(1000ms, remaining history budget)) on the real snapshot transaction,
// records the remaining context deadline, then takes an exclusive writer lock
// on a separate connection. The production bounds query then encounters that
// real writer lock. Production disables SQLite's native per-query busy wait
// (which can multiply internal lock attempts past a short deadline) and relies
// on immediate SQLITE_BUSY through the existing degraded path, so the blocked
// read returns within the remaining budget plus a narrow scheduling tolerance.
// The test asserts the observed setup busy timeout is the reduced value rather
// than 1000ms, checks bounded return, slot release, degraded summary/endpoint
// warnings, and preserved configured rows.
func TestDashboardHistoryBusyWaitRespectsHistoryDeadline(t *testing.T) {
	const configuredKeys = 2
	root := t.TempDir()
	authDir := filepath.Join(root, "oauth")
	cfgPath := dashboardTestConfigPath(t, root, dashboardBulkEndpointConfigYAML(authDir, configuredKeys))
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	setup := dashboardTestOpenDB(t, dbPath)
	if _, err := setup.Exec(`INSERT INTO usage_events (timestamp_ms, latency_ms, failed, canceled, provider, model, auth_index, input_tokens, output_tokens, total_tokens) VALUES (?,0,0,0,?,?,?,?,?,?)`,
		time.Now().Add(-time.Minute).UnixMilli(), "openai-compatible-bulk", "model-priced", "some-auth", 100, 50, 150); err != nil {
		_ = setup.Close()
		t.Fatal(err)
	}
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	locker, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	locker.SetMaxOpenConns(1)
	lockerConn, err := locker.Conn(context.Background())
	if err != nil {
		_ = locker.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = lockerConn.ExecContext(context.Background(), `ROLLBACK`)
		_ = lockerConn.Close()
		_ = locker.Close()
	})
	dashboardRealConfigState(t, cfgPath, func(context.Context, quotaConfig) []poolUsageWindow {
		return []poolUsageWindow{}
	})
	origFactory, origHook := dashboardHistoryContextFactory, dashboardHistorySnapshotSetupHook
	t.Cleanup(func() {
		dashboardHistoryContextFactory = origFactory
		dashboardHistorySnapshotSetupHook = origHook
	})
	drainSlots := func() {
		for {
			select {
			case <-dashboardHistorySnapshotSlots:
			default:
				return
			}
		}
	}
	drainSlots()
	defer drainSlots()
	const wait = 200 * time.Millisecond
	dashboardHistoryContextFactory = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), wait)
	}
	var observedBusyTimeout int
	var observedRemaining time.Duration
	var lockElapsed time.Duration
	var lockAcquired bool
	var hookErr error
	hookEntered := make(chan struct{}, 1)
	dashboardHistorySnapshotSetupHook = func(ctx context.Context, tx *sql.Tx) error {
		deadline, hasDeadline := ctx.Deadline()
		if !hasDeadline {
			hookErr = fmt.Errorf("snapshot setup hook received context without deadline")
			return hookErr
		}
		observedRemaining = time.Until(deadline)
		if errQuery := tx.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&observedBusyTimeout); errQuery != nil {
			hookErr = fmt.Errorf("read effective snapshot busy_timeout: %w", errQuery)
			return hookErr
		}
		lockStarted := time.Now()
		if _, errLock := lockerConn.ExecContext(ctx, `BEGIN EXCLUSIVE`); errLock != nil {
			hookErr = fmt.Errorf("acquire exclusive writer lock after snapshot setup: %w", errLock)
			return hookErr
		}
		lockElapsed = time.Since(lockStarted)
		lockAcquired = true
		select {
		case hookEntered <- struct{}{}:
		default:
		}
		return nil
	}
	start := time.Now()
	resp := serveManagementRequest(dashboardRequest("all"))
	elapsed := time.Since(start)
	if hookErr != nil {
		t.Fatalf("busy test setup coordination failed: %v", hookErr)
	}
	if !lockAcquired {
		t.Fatal("exclusive writer lock was not acquired after snapshot opened and busy handler installed")
	}
	select {
	case <-hookEntered:
	default:
		t.Fatal("snapshot setup coordination hook did not run")
	}
	waitMs := int(wait / time.Millisecond)
	if observedBusyTimeout <= 0 || observedBusyTimeout >= dashboardHistoryBusyTimeoutMs || observedBusyTimeout > waitMs {
		t.Fatalf("effective busy_timeout = %dms, want reduced min(1000ms, remaining %s) within (0,%dms] and below 1000ms", observedBusyTimeout, wait, waitMs)
	}
	if observedRemaining <= 0 || time.Duration(observedBusyTimeout)*time.Millisecond > observedRemaining+5*time.Millisecond || observedBusyTimeout < waitMs-80 {
		t.Fatalf("effective busy_timeout = %dms does not reflect remaining history budget %s (observed_remaining=%s)", observedBusyTimeout, wait, observedRemaining)
	}
	const schedulingTolerance = 50 * time.Millisecond
	if elapsed > wait+schedulingTolerance {
		t.Fatalf("blocked snapshot read returned in %s, want reduced busy deadline within %s (budget %s + tolerance %s, effective setup busy_timeout=%dms)", elapsed, wait+schedulingTolerance, wait, schedulingTolerance, observedBusyTimeout)
	}
	if used := len(dashboardHistorySnapshotSlots); used != 0 {
		t.Fatalf("snapshot slot not released after busy deadline: used=%d", used)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("degraded status = %d, want 200", resp.StatusCode)
	}
	var d dashboardData
	if err := json.Unmarshal(resp.Body, &d); err != nil {
		t.Fatalf("decode degraded dashboard: %v", err)
	}
	if d.Summary != nil || !d.EndpointActivityUnavailable || len(d.EndpointActivity) != configuredKeys {
		t.Fatalf("busy fallback summary=%v endpoint_unavailable=%v rows=%d, want nil/true/%d", d.Summary != nil, d.EndpointActivityUnavailable, len(d.EndpointActivity), configuredKeys)
	}
	body := string(resp.Body)
	if !strings.Contains(body, "request history is unavailable") || !strings.Contains(body, "Endpoint activity is unavailable") {
		t.Fatalf("busy fallback missing existing unavailable warnings: %s", body)
	}
	t.Logf("BUSY_DEADLINE_PROOF elapsed=%s configured_budget=%s remaining_at_setup=%s setup_busy_timeout_ms=%d lock_acquire=%s scheduling_tolerance=%s history_budget=%s lock_acquired=true slot_free=true rows=%d", elapsed, wait, observedRemaining, observedBusyTimeout, lockElapsed, schedulingTolerance, dashboardHistoryTimeout, len(d.EndpointActivity))
}

// TestDashboardHistorySnapshotInitializePRAGMAReadback runs the production
// snapshot initializer on a real read-only connection/transaction and reads
// back the effective SQLite settings instead of trusting code constants.
func TestDashboardHistorySnapshotInitializePRAGMAReadback(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "usage-records", "usage.db")
	setup := dashboardTestOpenDB(t, dbPath)
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	origHook := dashboardHistorySnapshotSetupHook
	t.Cleanup(func() { dashboardHistorySnapshotSetupHook = origHook })
	dashboardHistorySnapshotSetupHook = nil
	db, err := sql.Open("sqlite3", dashboardHistorySnapshotDSN(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), dashboardHistoryTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := dashboardInitializeHistorySnapshot(ctx, tx); err != nil {
		t.Fatalf("initialize snapshot: %v", err)
	}
	var tempStore, cacheSize, tempCacheSize, busyTimeout int
	if err := tx.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA temp.cache_size`).Scan(&tempCacheSize); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if tempStore != 1 || cacheSize != -dashboardHistoryCacheSizeKiB || tempCacheSize != -dashboardHistoryTempCacheSizeKiB || busyTimeout != 1000 {
		t.Fatalf("effective snapshot PRAGMAs = temp_store:%d cache_size:%d temp.cache_size:%d busy_timeout:%d, want FILE(1)/%d/%d/1000",
			tempStore, cacheSize, tempCacheSize, busyTimeout, -dashboardHistoryCacheSizeKiB, -dashboardHistoryTempCacheSizeKiB)
	}
	t.Logf("PRAGMA_READBACK_PROOF temp_store=%d cache_size=%d temp_cache_size=%d busy_timeout=%d", tempStore, cacheSize, tempCacheSize, busyTimeout)
}

// snapshotInterceptDriver is a test-only database/sql wrapper around the real
// go-sqlite3 driver. It forwards every driver operation to the real SQLite
// connection and optionally intercepts a specific context-aware ExecContext
// call so a test can deterministically hold the actual production setup
// execution in flight until its history context expires. It is never
// installed in production.
var dashboardHistoryBoundDriverSeq atomic.Uint64

type snapshotInterceptDriver struct {
	base      *sqlite3.SQLiteDriver
	intercept func(ctx context.Context, query string) bool
}

func (d *snapshotInterceptDriver) Open(dsn string) (driver.Conn, error) {
	raw, err := d.base.Open(dsn)
	if err != nil {
		return nil, err
	}
	realConn, ok := raw.(*sqlite3.SQLiteConn)
	if !ok {
		_ = raw.Close()
		return nil, fmt.Errorf("snapshot interceptor expected *sqlite3.SQLiteConn, got %T", raw)
	}
	return &snapshotInterceptConn{conn: realConn, intercept: d.intercept}, nil
}

type snapshotInterceptConn struct {
	conn      *sqlite3.SQLiteConn
	intercept func(ctx context.Context, query string) bool
}

func (c *snapshotInterceptConn) Prepare(query string) (driver.Stmt, error) {
	return c.conn.Prepare(query)
}

func (c *snapshotInterceptConn) Close() error {
	return c.conn.Close()
}

func (c *snapshotInterceptConn) Begin() (driver.Tx, error) {
	return c.conn.Begin()
}

func (c *snapshotInterceptConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.conn.PrepareContext(ctx, query)
}

func (c *snapshotInterceptConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.conn.BeginTx(ctx, opts)
}

func (c *snapshotInterceptConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.intercept != nil && c.intercept(ctx, query) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.conn.ExecContext(ctx, query, args)
}

func (c *snapshotInterceptConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.conn.QueryContext(ctx, query, args)
}
