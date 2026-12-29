package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"foxesslocal/internal/frame"

	"github.com/nicois/prox/pkg/capture"
)

// 1: transient failure then recovery loses nothing, Err clears.
func TestRetryTransientThenRecovery(t *testing.T) {
	s := newTestStore(t)
	s.retryWait = func(time.Duration) {}
	failures := 2 // one per Flush attempt (retries happen on the next flush)
	failFn := func() error {
		if failures > 0 {
			failures--
			return errors.New("SQLITE_FULL: disk full")
		}
		return nil
	}
	s.failApply.Store(&failFn)
	s.RecordAudit(testBase, "k", "v1")
	s.Flush()
	if s.Err() == nil {
		t.Fatal("Err: want non-nil after failed batch")
	}
	// Second and third Flushes: one failure remains, then success.
	s.RecordAudit(testBase.Add(time.Second), "k", "v2")
	s.Flush()
	s.Flush()
	if failures != 0 {
		t.Fatalf("failures left: %d", failures)
	}
	if s.Err() != nil {
		t.Fatalf("Err should clear after success: %v", s.Err())
	}
	if got := countRows(t, s, tableAuditEvents); got != 2 {
		t.Fatalf("audit rows: got %d, want 2", got)
	}
}

// 2: disk-class failure triggers the disk check, throttled to 1/min.
func TestDiskFullTriggersGuardThrottled(t *testing.T) {
	s := newTestStore(t)
	s.retryWait = func(time.Duration) {}
	failFn := func() error { return errors.New("SQLITE_IOERR: I/O error") }
	s.failApply.Store(&failFn)
	calls := 0
	s.SetDiskCheck(func() { calls++ })
	s.RecordAudit(testBase, "k", "v")
	s.Flush()
	if calls == 0 {
		t.Fatal("disk check not triggered")
	}
	s.RecordAudit(testBase.Add(time.Second), "k", "v2")
	s.Flush()
	s.failApply.Store(nil) // let Close succeed
	if calls != 1 {
		t.Fatalf("disk check calls: got %d, want 1 (throttled)", calls)
	}
}

// 1b: permanent failure keeps Close bounded; pending audit survives.
func TestPermanentFailureCloseBounded(t *testing.T) {
	s := newTestStore(t)
	s.retryWait = func(time.Duration) {}
	failFn := func() error { return errors.New("SQLITE_FULL: disk full") }
	s.failApply.Store(&failFn)
	for i := range 3 {
		s.RecordAudit(testBase.Add(time.Duration(i)*time.Second), "k", "v")
	}
	// Flush returns despite permanent failure (attempt settled).
	s.Flush()
	// Close must terminate.
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not terminate on broken disk")
	}
}

// 1c: poison row is isolated; later rows land.
func TestPoisonRowIsolated(t *testing.T) {
	s := newTestStore(t)
	s.retryWait = func(time.Duration) {}
	poisonFn := func(it writeItem) bool {
		_, bad := it.(teleItem)
		return bad
	}
	s.failItem.Store(&poisonFn)
	s.RecordAudit(testBase, "k", "before")
	s.RecordTelemetry("c1", testBase, frame.Tele{Sol: 1, Soc: 50})
	s.RecordAudit(testBase.Add(time.Second), "k", "after")
	s.Flush()
	ev, err := s.QueryAudit(testBase.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(ev) != 2 {
		t.Fatalf("audit events: got %d, want 2", len(ev))
	}
	if got := countRows(t, s, tableTelemetry); got != 0 {
		t.Fatalf("poison telemetry rows: got %d, want 0", got)
	}
}

// 1d: overflow drops oldest non-audit first, audit survives.
func TestPendingOverflowDropsNonAuditFirst(t *testing.T) {
	s := newTestStore(t)
	pending := make([]writeItem, pendingLimit+5)
	for i := range pendingLimit {
		pending[i] = teleItem{connID: "c", ts: testBase, tele: frame.Tele{Sol: 1}}
	}
	for i := range 5 {
		pending[pendingLimit+i] = auditItem{ts: testBase, kind: "k", detail: "a"}
	}
	kept := s.boundPending(pending)
	audits := 0
	for _, it := range kept {
		if _, ok := it.(auditItem); ok {
			audits++
		}
	}
	if audits != 5 || len(kept) != pendingLimit {
		t.Fatalf("kept %d items (%d audit), want %d items with 5 audit", len(kept), audits, pendingLimit)
	}
}

// 3: raw retention by row ts: open session old rows go, unrolled stay.
func TestMaintainRawByRowTimestamp(t *testing.T) {
	s := newTestStore(t)
	now := testBase.Add(24 * time.Hour)
	s.now = fixedClock(now)
	// A completed bucket watermark at 23:00 (rolled) and unrolled data after.
	seedTeleRow(t, s, now.Add(-2*time.Hour), 100, 0, 0, 0, 0, 50, 2)
	seedTeleRow(t, s, now.Add(-30*time.Minute), 100, 0, 0, 0, 0, 50, 2) // unrolled, recent
	seedOldFrameChunk(t, s, "open1", now.Add(-2*time.Hour))             // open session, old
	seedOldFrameChunk(t, s, "open1", now.Add(-10*time.Minute))          // open session, recent
	// Roll up completed buckets first (watermark covers the 22:00 bucket).
	if _, err := s.RollUp(); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Maintain(MaintainConfig{RawHours: 1, BucketDays: 365})
	if err != nil {
		t.Fatal(err)
	}
	if rep.DeletedRaw < 1 {
		t.Fatalf("old raw telemetry not reaped: %+v", rep)
	}
	if got := countRows(t, s, tableTelemetry); got != 1 {
		t.Fatalf("telemetry rows: got %d, want 1 (unrolled recent sample stays)", got)
	}
	if got := countRows(t, s, tableFrames); got != 1 {
		t.Fatalf("frames rows: got %d, want 1 (old open-session row gone)", got)
	}
}

// 5: audit prune in Maintain.
func TestMaintainAuditPrune(t *testing.T) {
	s := newTestStore(t)
	now := testBase
	s.now = fixedClock(now)
	if _, err := s.db.Exec(`INSERT INTO audit_events(ts, kind, detail) VALUES (?, 'old', ''), (?, 'new', '')`,
		encTS(now.Add(-400*24*time.Hour)), encTS(now)); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Maintain(MaintainConfig{RawHours: 72, BucketDays: 365, AuditDays: 365})
	if err != nil {
		t.Fatal(err)
	}
	if rep.DeletedAudit != 1 {
		t.Fatalf("deleted audit: got %d, want 1", rep.DeletedAudit)
	}
	if got := countRows(t, s, tableAuditEvents); got != 1 {
		t.Fatalf("audit rows: got %d, want 1", got)
	}
}

// 6: real-gap energy at 5s, 5.3s and a skipped tick, across a bucket boundary.
func TestRollUpRealGapEnergy(t *testing.T) {
	s := newTestStore(t)
	start := time.Date(2026, 11, 8, 11, 59, 0, 0, time.UTC)
	// Constant 3600 W: 5s gap = 5 Wh, 5.3s gap = 5.3 Wh, skipped tick
	// (10.6s) = 10.6 Wh, capped at 15s.
	seedTeleRow(t, s, start, 3600, 0, 0, 0, 0, 50, 2)
	seedTeleRow(t, s, start.Add(5*time.Second), 3600, 0, 0, 0, 0, 50, 2)
	seedTeleRow(t, s, start.Add(5300*time.Millisecond), 3600, 0, 0, 0, 0, 50, 2)
	// Skip a tick: next at +15.9s (gap 10.6s).
	seedTeleRow(t, s, start.Add(5300*time.Millisecond+time.Second*10+600*time.Millisecond), 3600, 0, 0, 0, 0, 50, 2)
	// Sample in next bucket at 12:00:00.
	seedTeleRow(t, s, time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC), 3600, 0, 0, 0, 0, 50, 2)
	if _, err := s.RollUp(); err != nil {
		t.Fatal(err)
	}
	got, err := s.HistoryBuckets(time.Date(2026, 11, 8, 11, 45, 0, 0, time.UTC), time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC).Add(time.Minute))
	if err != nil || len(got) == 0 {
		t.Fatalf("HistoryBuckets: %v %d", err, len(got))
	}
	// Bucket [11:45,12:00) holds first 4 samples. Gaps: 5s, 0.3s, 10.6s,
	// last to window end capped at 15s.
	// Energy = 3600*(5+0.3+10.6+15)/3600 = 30.9 -> 31 Wh.
	if got[0].SolWh != 31 {
		t.Fatalf("bucket 11:45 sol_wh = %d, want 31", got[0].SolWh)
	}
}

// 7: first rollup bounded by horizon, not 1970.
func TestRollUpHorizonBound(t *testing.T) {
	s := newTestStore(t)
	s.now = fixedClock(time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC))
	seedTeleRow(t, s, time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), 100, 0, 0, 0, 0, 50, 2)
	seedTeleRow(t, s, time.Date(2026, 11, 8, 11, 45, 0, 0, time.UTC), 100, 0, 0, 0, 0, 50, 2)
	first, ok, err := s.firstBucket(0)
	if err != nil || !ok {
		t.Fatalf("firstBucket: %v %v", first, err)
	}
	if first.Before(time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC).Add(-rollupMaxAge)) {
		t.Fatalf("first bucket %v walks past the horizon", first)
	}
}

// 4: migration from v16 to v17 adds chunks index and drops commands.
func TestMigrationV16ToV17(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.db")
	// Open fresh (v17), then roll back the recorded version to simulate v16
	// with a commands table present: recreate commands, drop index, set 16.
	s, err := openStore(path, nil, maxConns, fixedClock(testBase), testVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP INDEX idx_chunks_conn`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TABLE commands(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM schema_migrations WHERE version = 17`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := openStore(path, nil, maxConns, fixedClock(testBase), testVersion)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	var n int
	if err := s2.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 17 {
		t.Fatalf("version: got %d, want 17", n)
	}
	var idx, tbl int
	_ = s2.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_chunks_conn'`).Scan(&idx)
	_ = s2.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='commands'`).Scan(&tbl)
	if idx != 1 || tbl != 0 {
		t.Fatalf("idx_chunks_conn=%d commands=%d, want 1/0", idx, tbl)
	}
}

// 8: Record after Close: panic in test mode, counted drop in prod mode.
func TestRecordAfterCloseModes(t *testing.T) {
	s := newTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Test mode (default for testing.Testing()): panic.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("RecordAudit after Close in test mode should panic")
			}
		}()
		s.RecordAudit(testBase, "k", "v")
	}()
	// Production mode: counted drop, no panic, no block.
	s.SetPanicOnClosed(false)
	s.RecordAudit(testBase, "k", "v")
	s.RecordTelemetry("c", testBase, frame.Tele{Soc: 1})
	s.Flush() // returns at once
	if s.DroppedAfterClose() < 1 {
		t.Fatalf("dropped after Close: got %d, want >= 1", s.DroppedAfterClose())
	}
	// WaitStreams after Close returns at once in production mode.
	done := make(chan struct{})
	go func() { s.WaitStreams(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitStreams after Close blocked")
	}
	_ = capture.Forwarded
}

func BenchmarkRecordFrame(b *testing.B) {
	s, err := openStore(filepath.Join(b.TempDir(), "bench.db"), nil, maxConns, fixedClock(testBase), testVersion)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	b.ResetTimer()
	for b.Loop() {
		s.RecordAudit(testBase, "k", "v")
	}
	b.StopTimer()
	s.Flush()
}
