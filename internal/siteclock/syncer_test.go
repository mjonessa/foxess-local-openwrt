package siteclock

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// fakeSite scripts a Syncer's seams.
type fakeSite struct {
	zone    *time.Location
	rtc     [6]int
	readAt  time.Time
	read    bool
	synced  bool
	online  bool
	writes  [][6]int
	audits  []string
	log     bytes.Buffer
	failSet error
}

func (f *fakeSite) syncer(clock func() time.Time) *Syncer {
	return &Syncer{
		Zone:    func() *time.Location { return f.zone },
		Reading: func() ([6]int, time.Time, bool) { return f.rtc, f.readAt, f.read },
		HostSync: func() (bool, string) {
			if f.synced {
				return true, ""
			}
			return false, "no NTP yet"
		},
		Online: func() bool { return f.online },
		Set: func(_ context.Context, w [6]int) error {
			f.writes = append(f.writes, w)
			return f.failSet
		},
		Sleep:  func(context.Context, time.Duration) bool { return true }, // the clock does not move
		Audit:  func(e Event) { f.audits = append(f.audits, string(e.Kind)+": "+e.Summary) },
		Logger: slog.New(slog.NewTextHandler(&f.log, nil)),
		Clock:  clock,
	}
}

// show makes the inverter's clock read the site's wall time + off, now.
func (f *fakeSite) show(now time.Time, off time.Duration) {
	f.rtc, f.readAt, f.read = Wall(f.zone, now.Add(off)), now, true
}

// TestSyncerCorrects (owner, 2026-11-19, option b): drift and a missed
// daylight-saving change are corrected — the site's wall time from the
// host clock, the next whole second (TestSyncerAimsWrite) — once per
// reading, at most hourly, and only from a synchronised host clock with
// a session to write on.
func TestSyncerCorrects(t *testing.T) {
	now := time.Date(2026, 11, 19, 5, 17, 26, 0, time.UTC)
	f := &fakeSite{synced: true, online: true}
	f.zone, _ = Zone("Australia/Melbourne")
	s := f.syncer(func() time.Time { return now })

	f.show(now, 3*time.Minute) // drift
	s.Tick(context.Background())
	if len(f.writes) != 1 || f.writes[0] != Wall(f.zone, now.Add(time.Second)) {
		t.Fatalf("drift: writes %v", f.writes)
	}
	if len(f.audits) != 1 || !strings.Contains(f.audits[0], "3 min ahead") {
		t.Fatalf("audits %v", f.audits)
	}
	// the same (pre-write) reading again: no second write
	s.Tick(context.Background())
	if len(f.writes) != 1 {
		t.Fatalf("re-wrote on the old reading: %v", f.writes)
	}
	// a fresh reading still off, within the hour: no write
	now = now.Add(10 * time.Minute)
	f.show(now, 2*time.Minute)
	s.Tick(context.Background())
	if len(f.writes) != 1 {
		t.Fatalf("wrote twice within the hour: %v", f.writes)
	}
	// an hour on: a missed daylight-saving change (an hour behind)
	now = now.Add(time.Hour)
	f.show(now, -time.Hour)
	s.Tick(context.Background())
	if len(f.writes) != 2 {
		t.Fatalf("zone shift not corrected: %v", f.writes)
	}
}

// TestSyncerHolds: no zone, a stale reading, an unsynchronised host
// clock, no session, or an unexplained offset — no write. An
// unexplained offset is audited once, not every minute.
func TestSyncerHolds(t *testing.T) {
	now := time.Date(2026, 11, 19, 5, 17, 26, 0, time.UTC)
	mel, _ := Zone("Australia/Melbourne")
	for name, set := range map[string]func(f *fakeSite){
		"no zone":       func(f *fakeSite) { f.zone = nil },
		"stale reading": func(f *fakeSite) { f.readAt = now.Add(-Fresh - time.Minute) },
		"host unsynced": func(f *fakeSite) { f.synced = false },
		"no session":    func(f *fakeSite) { f.online = false },
		"in step":       func(f *fakeSite) { f.show(now, 3*time.Second) }, // under DefaultTolerance
		"11 h ahead":    func(f *fakeSite) { f.show(now, 11*time.Hour) },
	} {
		f := &fakeSite{zone: mel, synced: true, online: true}
		f.show(now, 3*time.Minute)
		set(f)
		s := f.syncer(func() time.Time { return now })
		s.Tick(context.Background())
		s.Tick(context.Background())
		if len(f.writes) != 0 {
			t.Errorf("%s: wrote %v", name, f.writes)
		}
		if name == "11 h ahead" && (len(f.audits) != 1 || !strings.Contains(f.audits[0], "not corrected automatically")) {
			t.Errorf("unexplained: audits %v", f.audits)
		}
	}
}

// TestSyncerRun: the loop ticks every minute until cancelled (virtual
// time, C-004).
func TestSyncerRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSite{synced: true, online: true}
		f.zone, _ = Zone("Australia/Melbourne")
		f.show(time.Now(), 3*time.Minute)
		s := f.syncer(time.Now)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { s.Run(ctx); close(done) }()
		time.Sleep(SyncEvery + time.Second)
		synctest.Wait()
		if len(f.writes) != 1 {
			t.Errorf("after one interval: %d writes", len(f.writes))
		}
		cancel()
		<-done
	})
}

// TestSyncerTolerance (owner, 2026-12-04): the cloud set the clock to
// the second every few hours; away from it, a difference from the
// tolerance up (default 5 s, the installer's site.clock_tolerance_s) is
// corrected as drift — not only from a minute up. A smaller one is left
// alone.
func TestSyncerTolerance(t *testing.T) {
	now := time.Date(2026, 12, 4, 1, 54, 45, 0, time.UTC)
	f := &fakeSite{synced: true, online: true}
	f.zone, _ = Zone("Australia/Melbourne")
	s := f.syncer(func() time.Time { return now })

	f.show(now, 4*time.Second) // under the default 5 s
	s.Tick(context.Background())
	if len(f.writes) != 0 {
		t.Fatalf("4 s: writes %v", f.writes)
	}
	now = now.Add(time.Minute)
	f.show(now, 52*time.Second) // what the inverter showed on 2026-12-04
	s.Tick(context.Background())
	if len(f.writes) != 1 || len(f.audits) != 1 || !strings.Contains(f.audits[0], "52 s ahead") {
		t.Fatalf("52 s: writes %v audits %v", f.writes, f.audits)
	}

	g := &fakeSite{synced: true, online: true, zone: f.zone}
	tol := 10 * time.Second
	sg := g.syncer(func() time.Time { return now })
	sg.Tolerance = func() time.Duration { return tol }
	g.show(now, -8*time.Second)
	sg.Tick(context.Background())
	if len(g.writes) != 0 {
		t.Fatalf("8 s behind, tolerance 10 s: writes %v", g.writes)
	}
	tol = 5 * time.Second // a changed setting applies at the next tick
	now = now.Add(time.Minute)
	g.show(now, -8*time.Second)
	sg.Tick(context.Background())
	if len(g.writes) != 1 {
		t.Fatalf("8 s behind, tolerance 5 s: writes %v", g.writes)
	}
}

// TestSyncerToleranceAtTheWholeSecond (Greptile, 2026-12-16): the
// judgement's drift bound is a whole minute, but the tolerance is
// settable to 60 s (site.clock_tolerance_s, 2–60): a clock 59.6 s
// behind reads
// as 60 s off on whole seconds — a drift verdict, which must still wait
// until the clock is certainly past the tolerance, like every other
// correction (D-036: a lead near the tolerance cannot trip one from
// the wrong side).
func TestSyncerToleranceAtTheWholeSecond(t *testing.T) {
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	f := &fakeSite{synced: true, online: true}
	f.zone, _ = Zone("Australia/Melbourne")
	s := f.syncer(func() time.Time { return now })
	tol := 60 * time.Second
	s.Tolerance = func() time.Duration { return tol }

	// Whole seconds read 60 s behind; the estimate says 59.6 s — inside.
	f.show(now, -59600*time.Millisecond)
	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{At: now, Offset: -59600 * time.Millisecond, Lo: -59700 * time.Millisecond, Hi: -59500 * time.Millisecond}, true
	}
	s.Tick(context.Background())
	if len(f.writes) != 0 {
		t.Fatalf("59.6 s behind, tolerance 60 s: wrote %v", f.writes)
	}

	// Without the estimate, whole seconds alone decide: the reading at
	// the tolerance does not correct; a second past it does.
	s.Estimate = nil
	now = now.Add(time.Minute)
	f.show(now, -59600*time.Millisecond)
	s.Tick(context.Background())
	if len(f.writes) != 0 {
		t.Fatalf("whole seconds at the tolerance: wrote %v", f.writes)
	}
	now = now.Add(time.Minute)
	f.show(now, -61200*time.Millisecond)
	s.Tick(context.Background())
	if len(f.writes) != 1 {
		t.Fatalf("61.2 s behind, tolerance 60 s: writes %v", f.writes)
	}
}

// TestSyncerSaysWhy (owner, 2026-12-04: "insufficient logging"): a
// sandbox that hid the host's NTP state held every correction without a
// word in the journal or Activity. A hold names its reason, is logged
// and audited once (not again as the offset moves), and shows in Status
// until it clears; a correction and a failed one are logged and
// audited, the latest kept in Status.
func TestSyncerSaysWhy(t *testing.T) {
	now := time.Date(2026, 12, 4, 2, 44, 48, 0, time.UTC)
	f := &fakeSite{online: true}
	f.zone, _ = Zone("Australia/Melbourne")
	s := f.syncer(func() time.Time { return now })
	tick := func(step, off time.Duration) Status {
		now = now.Add(step)
		f.show(now, off)
		s.Tick(context.Background())
		return s.Status()
	}
	start := now
	tick(0, 52*time.Second)
	sayHeld(t, f, tick(time.Minute, 53*time.Second), start)
	f.synced = true
	sayCorrected(t, f, tick(time.Minute, 52*time.Second), now)
	f.failSet = errors.New("refused: budget")
	sayFailed(t, f, tick(time.Hour, 9*time.Second))
}

func sayHeld(t *testing.T, f *fakeSite, st Status, start time.Time) {
	t.Helper()
	if !st.HostUnsynced || !strings.Contains(st.Held, "no NTP yet") || st.Last != nil || !st.Since.Equal(start) {
		t.Fatalf("held: %+v", st)
	}
	if !strings.Contains(st.Held, "53 s ahead") {
		t.Fatalf("held text not current: %q", st.Held)
	}
	if len(f.audits) != 1 || !strings.HasPrefix(f.audits[0], "held: ") || !strings.Contains(f.audits[0], "no NTP yet") {
		t.Fatalf("held audits %v", f.audits)
	}
	if n := strings.Count(f.log.String(), "level=WARN"); n != 1 || !strings.Contains(f.log.String(), "no NTP yet") {
		t.Fatalf("held logged %d times: %s", n, f.log.String())
	}
}

func sayCorrected(t *testing.T, f *fakeSite, st Status, now time.Time) {
	t.Helper()
	if st.Held != "" || st.HostUnsynced || st.Last == nil || st.Last.Kind != EventCorrected || !st.Last.At.Equal(now) {
		t.Fatalf("corrected: %+v", st)
	}
	if len(f.audits) != 2 || !strings.HasPrefix(f.audits[1], "corrected: ") || !strings.Contains(f.audits[1], "52 s ahead") {
		t.Fatalf("corrected audits %v", f.audits)
	}
	if !strings.Contains(f.log.String(), "corrections resume") || !strings.Contains(f.log.String(), `level=INFO msg="clock: corrected`) {
		t.Fatalf("corrected not logged: %s", f.log.String())
	}
}

func sayFailed(t *testing.T, f *fakeSite, st Status) {
	t.Helper()
	if st.Last == nil || st.Last.Kind != EventFailed || !strings.Contains(st.Last.Err, "budget") {
		t.Fatalf("failed: %+v", st.Last)
	}
	if !strings.HasPrefix(f.audits[len(f.audits)-1], "failed: ") || !strings.Contains(f.log.String(), "budget") {
		t.Fatalf("failure not said: %v %s", f.audits, f.log.String())
	}
}
