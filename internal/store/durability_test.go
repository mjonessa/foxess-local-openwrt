package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foxesslocal/internal/frame"

	"github.com/nicois/prox/pkg/capture"
)

// fullDisk makes every write that needs a new page fail with a real
// SQLITE_FULL; room lets them through again.
func fullDisk(t *testing.T, s *Store) (room func()) {
	t.Helper()
	pragma := func(q string) {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	pragma("PRAGMA max_page_count = 1") // the least it can be: the current size
	return func() { pragma("PRAGMA max_page_count = 1000000") }
}

// bigAudit is an audit entry that needs pages of its own.
func bigAudit(s *Store, i int) {
	s.RecordAudit(testBase.Add(time.Duration(i)*time.Second), "k", strings.Repeat("x", 200_000))
}

// TestFullDiskKeepsRecords: what cannot be written waits and is written
// once there is room; Err reports the failure meanwhile, and the disk
// guard is told.
func TestFullDiskKeepsRecords(t *testing.T) {
	s := newTestStore(t)
	told := 0
	s.OnDiskFull(func() { told++ })
	room := fullDisk(t, s)
	for i := range 3 {
		bigAudit(s, i)
	}
	s.Flush() // returns although nothing can be written
	if s.Err() == nil || told == 0 {
		t.Fatalf("err %v, guard told %d times", s.Err(), told)
	}
	room()
	s.Flush()
	if err := s.Err(); err != nil {
		t.Fatalf("Err after a good write: %v", err)
	}
	if n := countRows(t, s, tableAuditEvents); n != 3 {
		t.Fatalf("%d audit rows, want all 3", n)
	}
}

// TestCloseOnFullDisk: Close ends, and says what went wrong.
func TestCloseOnFullDisk(t *testing.T) {
	s := newTestStore(t)
	fullDisk(t, s)
	bigAudit(s, 0)
	if err := s.Close(); err == nil {
		t.Fatal("Close reported no failure")
	}
}

// TestBadRowIsSkipped: a row the database refuses costs only itself, and
// a Flush after it returns.
func TestBadRowIsSkipped(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON telemetry WHEN NEW.sol < 0
		BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	for i := range 10 { // odd ones are refused
		s.RecordTelemetry("c1", testBase.Add(time.Duration(i)*time.Second), frame.Tele{Sol: int32(1 - 2*(i%2)), Soc: 50})
	}
	s.RecordAudit(testBase, "k", "after")
	s.Flush()
	if tele, audit := countRows(t, s, tableTelemetry), countRows(t, s, tableAuditEvents); tele != 5 || audit != 1 {
		t.Fatalf("%d samples and %d audit rows, want 5 and 1", tele, audit)
	}
	if s.Err() == nil {
		t.Fatal("a skipped row is not reported")
	}
	_ = s.Close()
}

// TestFullDiskBacklogIsBounded: a store that cannot write keeps taking
// records without growing for ever, and gives up audit entries last.
func TestFullDiskBacklogIsBounded(t *testing.T) {
	s := newTestStore(t)
	room := fullDisk(t, s)
	bigAudit(s, 0)
	for i := range maxPending + 3*dropSlack {
		s.RecordTelemetry("c1", testBase.Add(time.Duration(i)*time.Second), frame.Tele{Sol: 1, Soc: 50})
	}
	s.Flush()
	if n := s.held.Load(); n > maxPending {
		t.Fatalf("%d records held, cap %d", n, maxPending)
	}
	room()
	s.Flush()
	if tele, audit := countRows(t, s, tableTelemetry), countRows(t, s, tableAuditEvents); tele != maxPending-1 || audit != 1 {
		t.Fatalf("%d samples and %d audit rows, want %d and 1", tele, audit, maxPending-1)
	}
}

func TestDropOldest(t *testing.T) {
	a, x := auditItem{kind: "a"}, regItem{addr: 1}
	got := dropOldest([]writeItem{x, a, x, a, x}, 3)
	if want := []writeItem{a, a, x}; !slices.EqualFunc(got, want, func(p, q writeItem) bool {
		_, pa := p.(auditItem)
		_, qa := q.(auditItem)
		return pa == qa
	}) {
		t.Fatalf("kept %v", got)
	}
	if got := dropOldest([]writeItem{a, x, a}, 1); len(got) != 1 {
		t.Fatalf("kept %d, want 1", len(got))
	}
}

// TestEnergyAcrossBuckets: steady power adds up to the exact energy over
// several buckets whatever the sample spacing (5.3 s here: the poller
// waits 5 s after each round), and an outage adds at most maxSampleGap.
func TestEnergyAcrossBuckets(t *testing.T) {
	s := newTestStore(t)
	start := testBase.Truncate(time.Hour).Add(-2 * time.Hour)
	s.now = fixedClock(start.Add(time.Hour + time.Second))
	for d := time.Duration(0); d < time.Hour+10*time.Second; d += 5300 * time.Millisecond {
		if d > 20*time.Minute && d < 25*time.Minute {
			continue // an outage
		}
		seedTeleRow(t, s, start.Add(d), 3600, 0, 0, 0, 0, 50, 2)
	}
	if _, err := s.RollUp(); err != nil {
		t.Fatal(err)
	}
	got, err := s.HistoryBuckets(start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, b := range got {
		sum += b.SolWh
	}
	// 3600 W is 1 Wh a second: an hour less the outage's uncounted part
	if want := 3600 - 5*60 + 15; sum < want-8 || sum > want+8 {
		t.Fatalf("%d Wh, want about %d", sum, want)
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
	s.panicLate = false
	s.RecordAudit(testBase, "k", "v")
	s.RecordTelemetry("c", testBase, frame.Tele{Soc: 1})
	s.Flush() // returns at once
	if s.late.Load() < 1 {
		t.Fatalf("dropped after Close: got %d, want >= 1", s.late.Load())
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
