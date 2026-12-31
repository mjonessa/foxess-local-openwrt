package siteclock

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// freshSample is one more clock reading after the readings, from an
// inverter clock off by off at that instant.
func freshSample(loc *time.Location, at, off time.Duration, now time.Time) Sample {
	sent := now.Add(at)
	return Sample{RTC: Wall(loc, sent.Add(off).Truncate(time.Second)), Sent: sent, Answered: sent.Add(31 * time.Millisecond)}
}

// TestTrackerRestoredReadings: readings kept across a restart are
// used once a fresh reading agrees with them, and not before.
func TestTrackerRestoredReadings(t *testing.T) {
	mel, _ := Zone("Australia/Melbourne")
	t0 := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	ss := synth(mel, t0, 24, ReadPeriod, 31*time.Millisecond, 2400*time.Millisecond, 3)
	tr := &Tracker{}
	tr.Restore(ss, t0.Add(24*ReadPeriod).Add(10*time.Minute))
	if _, ok := tr.Estimate(mel); ok {
		t.Fatal("restored readings are used before a fresh reading agrees")
	}
	off := 2400*time.Millisecond + time.Duration(1.8*float64(time.Second)*float64(t0.Add(24*ReadPeriod).Sub(t0).Hours())/24)
	tr.Add(freshSample(mel, 0, off, t0.Add(24*ReadPeriod).Add(10*time.Minute)))
	e, ok := tr.Estimate(mel)
	if !ok || e.Lo > off || e.Hi < off {
		t.Fatalf("estimate %+v %v, want an estimate covering %v", e, ok, off)
	}
}

// TestTrackerRestoredReadingsDropped: a fresh reading that disagrees
// with the restored ones (the clock was set while the app was down)
// drops them instead of letting them outvote it.
func TestTrackerRestoredReadingsDropped(t *testing.T) {
	mel, _ := Zone("Australia/Melbourne")
	t0 := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	tr := &Tracker{}
	tr.Restore(synth(mel, t0, 24, ReadPeriod, 31*time.Millisecond, 2400*time.Millisecond, 3), t0.Add(24*ReadPeriod).Add(10*time.Minute))
	tr.Add(freshSample(mel, 0, 5*time.Second, t0.Add(24*ReadPeriod).Add(10*time.Minute)))
	if _, ok := tr.Estimate(mel); ok {
		t.Fatal("restored readings outvoted a fresh reading from a moved clock")
	}
}

// TestTrackerRestoredReadingsTooOld: readings older than an hour are
// not restored at all.
func TestTrackerRestoredReadingsTooOld(t *testing.T) {
	mel, _ := Zone("Australia/Melbourne")
	t0 := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	tr := &Tracker{}
	tr.Restore(synth(mel, t0, 24, ReadPeriod, 31*time.Millisecond, 2400*time.Millisecond, 3), t0.Add(24*ReadPeriod).Add(2*time.Hour))
	if got := len(tr.Keep()); got != 0 {
		t.Fatalf("restored %d readings older than an hour", got)
	}
}

// TestTrackerWrittenDropsRestored: a clock write drops restored
// readings as well as the live ones.
func TestTrackerWrittenDropsRestored(t *testing.T) {
	mel, _ := Zone("Australia/Melbourne")
	t0 := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	tr := &Tracker{}
	tr.Restore(synth(mel, t0, 24, ReadPeriod, 31*time.Millisecond, 2400*time.Millisecond, 3), t0.Add(24*ReadPeriod).Add(10*time.Minute))
	tr.Written(t0.Add(24 * ReadPeriod))
	if got := len(tr.Keep()); got != 0 {
		t.Fatalf("a write kept %d restored readings", got)
	}
}

// TestSyncerRestoresLastWrite: the hourly limit and the run come back
// across a restart, and the lead is used.
func TestSyncerRestoresLastWrite(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 8*time.Second
	s := m.syncer(5 * time.Second)
	s.LoadLead = func() (Lead, bool) { return Lead{}, false }
	s.LoadLast = func() (LastWrite, bool, error) {
		return LastWrite{At: m.now.Add(-30 * time.Minute), Last: &Event{At: m.now.Add(-30 * time.Minute), Kind: EventCorrected, Summary: "set to 12:00:01"}, Lead: Lead{Dir: 1, Streak: 3}}, true, nil
	}
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("a second write %v within the hour of a restored write", m.writes)
	}
	m.now = m.now.Add(31 * time.Minute)
	s.Tick(context.Background())
	if len(m.writes) != 1 || (m.writes[0]+LeadFor(4, 5*time.Second)).Abs() > time.Millisecond {
		t.Fatalf("writes %v, want the 4th ahead in a row with its lead", m.writes)
	}
}

// TestSyncerLastWriteLoadErrorRetries: a store error loading the last
// write is not taken for "no write yet": no correction is tried and
// the load is retried.
func TestSyncerLastWriteLoadErrorRetries(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	s := m.syncer(30 * time.Second)
	calls := 0
	s.LoadLast = func() (LastWrite, bool, error) {
		calls++
		if calls == 1 {
			return LastWrite{}, false, errors.New("busy")
		}
		return LastWrite{At: m.now.Add(-time.Minute)}, true, nil
	}
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("corrected %v on a failed load", m.writes)
	}
	s.Tick(context.Background())
	if calls != 2 {
		t.Fatalf("LoadLast called %d times, want the load retried", calls)
	}
	if len(m.writes) != 0 {
		t.Fatalf("a second write %v within the hour of a restored write", m.writes)
	}
}

// TestSyncerSavesLastWrite: every write is kept, so the check and the
// hourly limit survive a restart.
func TestSyncerSavesLastWrite(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	s := m.syncer(30 * time.Second)
	var saved LastWrite
	savedOK := false
	s.SaveLast = func(l LastWrite) error { saved, savedOK = l, true; return nil }
	s.Tick(context.Background())
	if !savedOK || saved.At.IsZero() || saved.Last == nil {
		t.Fatalf("saved %+v %v, want the write kept", saved, savedOK)
	}
}

// TestSyncerFutureLastWriteIgnored: a kept time from the future (the
// host clock stepped back) is ignored, not held against.
func TestSyncerFutureLastWriteIgnored(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	s := m.syncer(30 * time.Second)
	s.LoadLast = func() (LastWrite, bool, error) {
		return LastWrite{At: m.now.Add(time.Hour)}, true, nil
	}
	s.Tick(context.Background())
	if len(m.writes) != 1 {
		t.Fatalf("writes %v, want the correction to go ahead", m.writes)
	}
}

// TestSyncerMeasuresLandingAfterRestart: a write whose landing was not
// measured yet when the app stopped is measured by the next process.
func TestSyncerMeasuresLandingAfterRestart(t *testing.T) {
	m := &inverterSim{rate: 3 * time.Second, oneWay: 50 * time.Millisecond, readRT: 40 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 6*time.Second
	var saved LastWrite
	s := m.syncer(5 * time.Second)
	s.SaveLast = func(l LastWrite) error { saved = l; return nil }
	s.Tick(context.Background())
	if len(m.writes) != 1 || s.Status().Landing != nil {
		t.Fatalf("writes %v landing %+v, want one write not measured yet", m.writes, s.Status().Landing)
	}

	s = m.syncer(5 * time.Second)
	s.LoadLast = func() (LastWrite, bool, error) { return saved, true, nil }
	s.SaveLast = func(l LastWrite) error { saved = l; return nil }
	m.now = m.now.Add(20 * time.Minute)
	s.Tick(context.Background())
	l := s.Status().Landing
	if l == nil || (l.Landed-l.Aimed- -30*time.Millisecond).Abs() > 2*time.Millisecond {
		t.Fatalf("landing %+v, want 30 ms behind its aim", l)
	}
	if saved.Aimed != nil || saved.Landing == nil {
		t.Fatalf("kept %+v, want the landing and no pending aim", saved)
	}
}

// TestSyncerLoadErrorHolds: corrections that wait on an unreadable
// store are a held state, so the check warns; it is audited once per
// outage and ends when the store can be read again.
func TestSyncerLoadErrorHolds(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	s := m.syncer(30 * time.Second)
	held := 0
	s.Audit = func(e Event) {
		if e.Kind == EventHeld {
			held++
		}
	}
	fail := errors.New("disk I/O error")
	s.LoadLast = func() (LastWrite, bool, error) { return LastWrite{}, false, fail }
	for range 3 {
		s.Tick(context.Background())
	}
	if st := s.Status(); !st.StoreUnread || !strings.Contains(st.Held, "disk I/O error") || held != 1 {
		t.Fatalf("status %+v, audited %d times; want held by the store, audited once", st, held)
	}
	fail = nil
	s.Tick(context.Background())
	if st := s.Status(); st.StoreUnread || st.Held != "" {
		t.Fatalf("status %+v, want the hold ended", st)
	}
}

// TestSyncerFailedWriteNotRestored: a write that failed as the app
// stopped still counts for the hourly limit, but its warning does not
// come back: with the clock in step nothing would clear it.
func TestSyncerFailedWriteNotRestored(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	at := m.now.Add(-time.Minute)
	s := m.syncer(30 * time.Second)
	s.LoadLast = func() (LastWrite, bool, error) {
		return LastWrite{At: at, Last: &Event{At: at, Kind: EventFailed, Err: "context canceled"}}, true, nil
	}
	s.Tick(context.Background())
	if st := s.Status(); st.Last != nil || len(m.writes) != 0 {
		t.Fatalf("last %+v writes %v, want no warning and no write within the hour", st.Last, m.writes)
	}
}

// TestSyncerRetriesFailedSave: the store could not take the last write (a
// full disk). It is saved once it can be, without waiting for the next
// correction: a restart before that would forget the hourly limit.
func TestSyncerRetriesFailedSave(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	s := m.syncer(30 * time.Second)
	fail := errors.New("disk full")
	calls := 0
	var saved LastWrite
	s.SaveLast = func(l LastWrite) error {
		calls++
		if fail == nil {
			saved = l
		}
		return fail
	}
	s.Tick(context.Background())
	if len(m.writes) != 1 || calls != 1 {
		t.Fatalf("%d writes, %d saves, want one of each", len(m.writes), calls)
	}
	m.now = m.now.Add(SyncEvery)
	s.Tick(context.Background())
	fail = nil
	m.now = m.now.Add(SyncEvery)
	s.Tick(context.Background())
	if saved.Last == nil || !saved.At.Equal(saved.Last.At) {
		t.Fatalf("saved %+v after the disk recovered, want the write", saved)
	}
	m.now = m.now.Add(SyncEvery)
	s.Tick(context.Background())
	if calls != 3 {
		t.Fatalf("%d saves, want no more once it is kept", calls)
	}
}
