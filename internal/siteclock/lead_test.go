package siteclock

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestLeadFor (owner, 2026-12-16): the lead is 1 − 2^−(n−1) of the
// tolerance after n corrections the same way in a row — none on the
// first, half on the second, ¾, ⅞… — and never closer than leadMargin
// to the tolerance, so a lead cannot trip a correction from the other
// side by itself.
func TestLeadFor(t *testing.T) {
	s := time.Second
	for _, c := range []struct {
		streak   int
		tol, out time.Duration
	}{
		{0, 30 * s, 0},
		{1, 30 * s, 0},
		{2, 30 * s, 15 * s},
		{3, 30 * s, 22500 * time.Millisecond},
		{4, 30 * s, 26250 * time.Millisecond},
		{5, 30 * s, 28125 * time.Millisecond},
		{6, 30 * s, 29 * s}, // 29.06 s, capped at tol − leadMargin
		{1000, 30 * s, 29 * s},
		{2, 5 * s, 2500 * time.Millisecond},
		{3, 2 * s, 1 * s}, // 1.5 s, capped
		{3, 1 * s, 0},
	} {
		if got := LeadFor(c.streak, c.tol); got != c.out {
			t.Errorf("LeadFor(%d, %v) = %v, want %v", c.streak, c.tol, got, c.out)
		}
	}
}

// inverterSim is an inverter clock that drifts rate a day from base at
// setAt, read every few minutes; a write lands oneWay after it is sent
// and restarts the clock's second there (hypothesis: the RTC's
// sub-second count restarts when its seconds are written).
type inverterSim struct {
	zone   *time.Location
	now    time.Time
	base   time.Duration // the offset at setAt
	setAt  time.Time
	rate   time.Duration // drift a day
	oneWay time.Duration
	readRT time.Duration // the reads' round trip (0: twice oneWay)

	sleeps  []time.Duration
	writes  []time.Duration // the offset each write left
	failSet error
}

func (m *inverterSim) off(t time.Time) time.Duration {
	return m.base + driftOver(m.rate, t.Sub(m.setAt))
}

func (m *inverterSim) syncer(tol time.Duration) *Syncer {
	return &Syncer{
		Zone:     func() *time.Location { return m.zone },
		Reading:  func() ([6]int, time.Time, bool) { return Wall(m.zone, m.now.Add(m.off(m.now))), m.now, true },
		HostSync: func() (bool, string) { return true, "" },
		Online:   func() bool { return true },
		Set: func(_ context.Context, w [6]int) error {
			if m.failSet != nil {
				return m.failSet
			}
			landed := m.now.Add(m.oneWay)
			shown := time.Date(w[0], time.Month(w[1]), w[2], w[3], w[4], w[5], 0, m.zone)
			m.base, m.setAt = shown.Sub(landed), landed
			m.writes = append(m.writes, m.base)
			return nil
		},
		Estimate: func() (ClockEstimate, bool) {
			if m.now.Sub(m.setAt) < 10*time.Minute {
				return ClockEstimate{}, false // too few readings since the write
			}
			o, rt := m.off(m.now), m.readRT
			if rt == 0 {
				rt = 2 * m.oneWay
			}
			return ClockEstimate{
				At: m.now, Offset: o, Lo: o - 10*time.Millisecond, Hi: o + 10*time.Millisecond,
				DriftPerDay: m.rate, DriftKnown: true, Used: 12, Considered: 12, RoundTrip: rt,
			}, true
		},
		Sleep: func(_ context.Context, d time.Duration) bool {
			m.sleeps = append(m.sleeps, d)
			m.now = m.now.Add(d)
			return true
		},
		Audit:     func(Event) {},
		Logger:    slog.New(slog.DiscardHandler),
		Clock:     func() time.Time { return m.now },
		Tolerance: func() time.Duration { return tol },
	}
}

// run ticks every SyncEvery for d; the largest |offset| seen.
func (m *inverterSim) run(s *Syncer, d time.Duration) time.Duration {
	var worst time.Duration
	for end := m.now.Add(d); m.now.Before(end); m.now = m.now.Add(SyncEvery) {
		s.Tick(context.Background())
		worst = max(worst, m.off(m.now).Abs())
	}
	return worst
}

// TestSyncerLeadsDrift (owner, 2026-12-16: "fewer clock writes"; "if it
// is consistently fast, eventually get close to setting it back almost
// a full minute" for a 30 s tolerance): each correction the same way as
// the last sets the clock further the other way, towards the whole
// tolerance, so it drifts across the band instead of half of it. The
// clock never goes past the tolerance; a correction the other way
// starts again from no lead.
func TestSyncerLeadsDrift(t *testing.T) {
	m := &inverterSim{rate: 3220 * time.Millisecond, oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	m.setAt = m.now
	tol := 30 * time.Second
	s := m.syncer(tol)

	if worst := m.run(s, 90*day); worst > tol+100*time.Millisecond {
		t.Errorf("the clock went %v off, past the tolerance %v", worst, tol)
	}
	if len(m.writes) < 5 {
		t.Fatalf("writes %v", m.writes)
	}
	for i, got := range m.writes {
		if want := -LeadFor(i+1, tol); (got - want).Abs() > time.Millisecond {
			t.Errorf("write %d left the clock %v off, want %v", i+1, got, want)
		}
	}
	// at the full lead the band is crossed in about (2·tol − 1 s)/rate
	if n := len(m.writes); n > 6 {
		t.Errorf("%d writes in 90 days at 3.22 s a day (want ≤ 6; 10 without a lead)", n)
	}

	// the drift turns: the next correction is from behind, with no lead
	n := len(m.writes)
	m.rate = -2 * time.Second
	m.run(s, 30*day)
	if len(m.writes) <= n || m.writes[n].Abs() > time.Millisecond {
		t.Fatalf("after the drift turned: writes %v", m.writes[n:])
	}
	if len(m.writes) > n+1 && (m.writes[n+1]-LeadFor(2, tol)).Abs() > time.Millisecond {
		t.Errorf("the second correction from behind left %v, want +%v", m.writes[n+1], LeadFor(2, tol))
	}
}

// TestSyncerAimsWrite (owner, 2026-12-16: for sites with a tolerance of
// a few seconds): the write is sent so the inverter takes it as its
// second turns over — the target second lands on a whole second, half
// the reads' round trip after sending — so the clock is not left up to
// a second behind its aim.
func TestSyncerAimsWrite(t *testing.T) {
	for _, c := range []struct {
		name      string
		lead      Lead
		off       time.Duration // the offset that trips the correction
		wantLeft  time.Duration
		wantSleep time.Duration
	}{
		// 12:00:00.300: the earliest landing is .300 + aimSlack + 20 ms
		// = .570, so the write lands at 12:00:01.000, sent 20 ms earlier
		{"no lead", Lead{}, 5500 * time.Millisecond, 0, 680 * time.Millisecond},
		// 2.5 s behind: it shows a whole second at 12:00:01.500
		{"second ahead in a row", Lead{Dir: 1, Streak: 1}, 5500 * time.Millisecond, -2500 * time.Millisecond, 1180 * time.Millisecond},
	} {
		m := &inverterSim{oneWay: 20 * time.Millisecond}
		m.zone, _ = Zone("Australia/Melbourne")
		m.now = time.Date(2026, 12, 16, 1, 0, 0, 300_000_000, time.UTC)
		m.setAt, m.base = m.now.Add(-2*time.Hour), c.off
		s := m.syncer(5 * time.Second)
		s.LoadLead = func() (Lead, bool) { return c.lead, true }
		s.Tick(context.Background())
		if len(m.writes) != 1 || (m.writes[0]-c.wantLeft).Abs() > time.Microsecond {
			t.Errorf("%s: left %v, want %v", c.name, m.writes, c.wantLeft)
		}
		if len(m.sleeps) != 1 || m.sleeps[0] != c.wantSleep {
			t.Errorf("%s: slept %v, want %v", c.name, m.sleeps, c.wantSleep)
		}
	}
}

// TestSyncerLeadKept: the run of corrections survives a restart (an
// upgrade must not start the lead again), and a write that failed does
// not count.
func TestSyncerLeadKept(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	tol := 30 * time.Second
	s := m.syncer(tol)
	var saved []Lead
	s.LoadLead = func() (Lead, bool) { return Lead{Dir: 1, Streak: 3}, true }
	s.SaveLead = func(l Lead) error { saved = append(saved, l); return nil }

	m.failSet = errors.New("refused: budget")
	s.Tick(context.Background())
	if len(saved) != 0 {
		t.Fatalf("a failed write saved %v", saved)
	}
	m.failSet = nil
	m.now = m.now.Add(time.Hour)
	s.Tick(context.Background())
	if len(saved) != 1 || saved[0] != (Lead{Dir: 1, Streak: 4}) {
		t.Fatalf("saved %v, want the 4th ahead in a row", saved)
	}
	if want := -LeadFor(4, tol); len(m.writes) != 1 || (m.writes[0]-want).Abs() > time.Microsecond {
		t.Fatalf("left %v, want %v", m.writes, want)
	}
	if st := s.Status(); st.Last == nil || !strings.Contains(st.Last.Summary, "26.2 s behind, leading the drift (4th correction ahead in a row)") {
		t.Fatalf("summary does not say the lead: %+v", st.Last)
	}
}

// TestSyncerJudgesOnEstimate: with the sub-second estimate, a
// correction needs the clock certainly past the tolerance — a whole
// second reading at the edge (a lead of tol − 1 s shows −tol half the
// time) does not trip one.
func TestSyncerJudgesOnEstimate(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 500_000_000, time.UTC)
	m.setAt = m.now.Add(-2 * time.Hour)
	s := m.syncer(5 * time.Second)

	m.base = -4600 * time.Millisecond // the reading shows 5 s behind
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("−4.6 s, tolerance 5 s: wrote %v", m.writes)
	}
	m.base = -5050 * time.Millisecond
	s.Tick(context.Background())
	if len(m.writes) != 1 {
		t.Fatalf("−5.05 s: writes %v", m.writes)
	}
}

// TestSyncerMeasuresLanding: once the estimate after a write is narrow
// and its drift known, where the write landed is measured against its
// aim — logged, and kept in Status.
func TestSyncerMeasuresLanding(t *testing.T) {
	m := &inverterSim{rate: 3 * time.Second, oneWay: 50 * time.Millisecond, readRT: 40 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 6*time.Second
	s := m.syncer(5 * time.Second) // the write takes 30 ms longer than the reads' half round trip
	m.run(s, 3*time.Hour)
	st := s.Status()
	if len(m.writes) != 1 || st.Landing == nil {
		t.Fatalf("writes %v landing %+v", m.writes, st.Landing)
	}
	if e := st.Landing.Landed - st.Landing.Aimed; (e - -30*time.Millisecond).Abs() > 2*time.Millisecond {
		t.Errorf("landed %v from its aim, want −30 ms", e)
	}
}

// TestSyncerFailedWriteClearsTheAim (Greptile P2, 2026-12-16): a failed
// correction may still have reached the inverter - its echo was lost,
// not necessarily the write. The readings since would then describe the
// new setting, and the old aim would measure them as a landing error.
// The pending aim and the paired landing are cleared whenever a write
// may have reached the inverter.
func TestSyncerFailedWriteClearsTheAim(t *testing.T) {
	m := &inverterSim{rate: 0, oneWay: 50 * time.Millisecond, readRT: 40 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 8*time.Second

	s := m.syncer(5 * time.Second)
	// No estimate yet: the first correction lands with its aim pending,
	// unmeasured.
	s.Estimate = func() (ClockEstimate, bool) { return ClockEstimate{}, false }

	s.Tick(context.Background())
	if len(m.writes) != 1 {
		t.Fatalf("writes %v, want one", m.writes)
	}

	// An hour later the clock is off again, and this write's echo is
	// lost - but the write may have reached the inverter.
	m.now = m.now.Add(time.Hour)
	m.base = 8 * time.Second
	m.failSet = errors.New("the echo was lost")
	s.Tick(context.Background())
	if k := s.Status().Last.Kind; k != EventFailed {
		t.Fatalf("last event %v, want failed", k)
	}

	// The readings now describe the new setting: 30 s out, far from the
	// old aim. A precise estimate must not pair them with it.
	m.now = m.now.Add(time.Minute)
	m.base = 30 * time.Second
	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{
			At: m.now, Offset: 30 * time.Second,
			Lo: 30*time.Second - 10*time.Millisecond, Hi: 30*time.Second + 10*time.Millisecond,
			DriftPerDay: 0, DriftKnown: true, Used: 12, Considered: 12, RoundTrip: 40 * time.Millisecond,
		}, true
	}
	s.Tick(context.Background())

	if l := s.Status().Landing; l != nil {
		t.Errorf("the old aim measured the new setting as a landing: %+v", *l)
	}
}

// TestSyncerBusyExhaustionKeepsTheAim: a correction that met a busy
// poll on every attempt sent nothing - the previous write's pending
// aim stays valid and still measures its landing. The failure-path
// clear must not reach this return.
func TestSyncerBusyExhaustionKeepsTheAim(t *testing.T) {
	m := &inverterSim{rate: 0, oneWay: 50 * time.Millisecond, readRT: 40 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 8*time.Second

	s := m.syncer(5 * time.Second)
	s.Estimate = func() (ClockEstimate, bool) { return ClockEstimate{}, false }

	s.Tick(context.Background()) // the first correction lands, aim pending
	if len(m.writes) != 1 {
		t.Fatalf("writes %v, want one", m.writes)
	}

	// The next correction meets a busy poll on every attempt: nothing
	// reaches the wire.
	m.now = m.now.Add(time.Hour)
	m.base = 8 * time.Second
	m.failSet = ErrSlotBusy
	s.Tick(context.Background())

	// The readings are still the old write's world: its aim must still
	// measure its landing.
	m.now = m.now.Add(time.Minute)
	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{
			At: m.now, Offset: 8 * time.Second,
			Lo: 8*time.Second - 10*time.Millisecond, Hi: 8*time.Second + 10*time.Millisecond,
			DriftPerDay: 0, DriftKnown: true, Used: 12, Considered: 12, RoundTrip: 40 * time.Millisecond,
		}, true
	}
	s.Tick(context.Background())

	if s.Status().Landing == nil {
		t.Fatal("the busy attempts cost the previous write its landing measurement")
	}
}

// TestSyncerLandingBelongsToLastWrite (Greptile, 2026-12-16): a new
// write invalidates the previous write landing measurement, so Status
// never pairs an old landing with a newer last write — the Clock
// keeping check reports a landing against the write it measures.
func TestSyncerLandingBelongsToLastWrite(t *testing.T) {
	m := &inverterSim{rate: 3 * time.Second, oneWay: 50 * time.Millisecond, readRT: 40 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 6*time.Second
	s := m.syncer(5 * time.Second)
	m.run(s, 3*time.Hour)
	if s.Status().Landing == nil {
		t.Fatal("no landing measured for the first write")
	}
	// The clock drifts past the tolerance again: a second write begins.
	m.base += 6 * time.Second
	s.Tick(context.Background())
	if len(m.writes) != 2 {
		t.Fatalf("writes %v, want two", m.writes)
	}
	if st := s.Status(); st.Last == nil || st.Last.Kind != EventCorrected {
		t.Fatalf("last event %+v", st.Last)
	} else if st.Landing != nil {
		t.Errorf("a landing from the first write survived the second: %+v", st.Landing)
	}
	// Once the readings are in, the second write landing is measured.
	m.run(s, 30*time.Minute)
	if s.Status().Landing == nil {
		t.Error("no landing measured for the second write")
	}
}

// TestSyncerWholeSecondsCertain: without an estimate (the reads failed
// since the write), a whole-second reading is a second either way of
// the truth, so it trips a correction only a second past the tolerance:
// a lead of tolerance − 1 s reading as the tolerance does not reset the
// run with a correction from the wrong side.
func TestSyncerWholeSecondsCertain(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 500_000_000, time.UTC)
	m.setAt = m.now.Add(-2 * time.Hour)
	s := m.syncer(30 * time.Second)
	s.Estimate = nil
	m.base = -29600 * time.Millisecond // the reading shows 30 s behind
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("−29.6 s on whole seconds, tolerance 30 s: wrote %v", m.writes)
	}
	m.base = -31600 * time.Millisecond // shows 32 s behind: certainly past
	s.Tick(context.Background())
	if len(m.writes) != 1 {
		t.Fatalf("−31.6 s: writes %v", m.writes)
	}
}

// TestAimAcrossDaylightSaving (Greptile, 2026-12-16): the written value
// is the wall time at the landing plus the target, added as wall time.
// Shifting the instant by the target instead uses the zone offset at
// the wrong side of a daylight-saving change: Melbourne fell back from
// 03:00 AEDT to 02:00 AEST at 2027-04-04, and a 4 s negative lead
// aimed to land just after the change wrote 02:59:57 — an hour behind
// its aim — instead of 01:59:57.
func TestAimAcrossDaylightSaving(t *testing.T) {
	zone, err := Zone("Australia/Melbourne")
	if err != nil {
		t.Fatal(err)
	}
	switchAt := time.Date(2027, 4, 3, 16, 0, 0, 0, time.UTC) // 03:00 AEDT → 02:00 AEST
	now := switchAt.Add(-200 * time.Millisecond)
	target, oneWay := -4*time.Second, 20*time.Millisecond

	send, land, wall := aim(zone, now, target, oneWay)

	// The timing is unchanged: the earliest landing is now + aimSlack +
	// oneWay + target = 15:59:56.070, so the target second is 15:59:57
	// and the write lands at 16:00:01, sent oneWay earlier.
	if want := switchAt.Add(time.Second); !land.Equal(want) {
		t.Errorf("land %v, want %v", land, want)
	}
	if want := switchAt.Add(time.Second - oneWay); !send.Equal(want) {
		t.Errorf("send %v, want %v", send, want)
	}
	// At the landing the site reads 02:00:01 AEST; the clock is to show
	// 4 s behind it: 01:59:57 — not the instant shifted by the target
	// (02:59:57 on the old offset).
	if want := [6]int{2027, 4, 4, 1, 59, 57}; wall != want {
		t.Errorf("wall %v, want %v", wall, want)
	}
}

// TestSyncerRetriesABusySlot (Greptile, 2026-12-16): the gateway holds
// one slot; a clock write refused because a poll read holds it is stale
// by now — sending it anyway would land it seconds late, outside the
// tolerance it was aimed within. The syncer re-aims from a fresh now
// and retries until the slot is free.
func TestSyncerRetriesABusySlot(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	s := m.syncer(5 * time.Second)
	var attempts int
	var walls [][6]int
	inner := s.Set
	s.Set = func(ctx context.Context, w [6]int) error {
		attempts++
		walls = append(walls, w)
		if attempts <= 2 {
			return fmt.Errorf("submit: %w", ErrSlotBusy)
		}
		return inner(ctx, w)
	}
	s.Tick(context.Background())
	if attempts != 3 {
		t.Fatalf("attempts %d, want 3: two refusals, then the write", attempts)
	}
	if len(m.writes) != 1 {
		t.Fatalf("writes %v, want the third attempt to land", m.writes)
	}
	// re-aimed, not resent: the retry waits moved the clock, so each
	// attempt aimed at a later second
	if walls[0] == walls[1] || walls[1] == walls[2] {
		t.Errorf("the retries reused a stale aim: %v", walls)
	}
}

// TestSyncerRejectsADisagreeingEstimate (Greptile, 2026-12-16): across a
// repeated daylight-saving hour the estimate can resolve the ambiguous
// wall time to the wrong occurrence, an hour off from a correct clock.
// An estimate disagreeing with the reading by a minute or more is
// rejected: the reading is judged alone, and nothing is written.
func TestSyncerRejectsADisagreeingEstimate(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt = m.now.Add(-2 * time.Hour)
	s := m.syncer(5 * time.Second)

	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{
			At: m.now, Offset: -time.Hour,
			Lo: -time.Hour - 10*time.Millisecond, Hi: -time.Hour + 10*time.Millisecond,
			DriftPerDay: m.rate, DriftKnown: true, Used: 12, Considered: 12,
			RoundTrip: 80 * time.Millisecond,
		}, true
	}
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("the correct clock was corrected: %v", m.writes)
	}
	if st := s.Status(); st.Last != nil {
		t.Errorf("a correction was recorded: %+v", *st.Last)
	}

	// An estimate that agrees with the reading is still trusted: 8 s
	// behind is past the tolerance, and the correction goes out.
	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{
			At: m.now, Offset: -8 * time.Second,
			Lo: -8*time.Second - 10*time.Millisecond, Hi: -8*time.Second + 10*time.Millisecond,
			DriftPerDay: m.rate, DriftKnown: true, Used: 12, Considered: 12,
			RoundTrip: 80 * time.Millisecond,
		}, true
	}
	s.Tick(context.Background())
	if len(m.writes) == 0 {
		t.Error("an agreeing estimate past the tolerance was not corrected")
	}
}

// TestSyncerAWrongHourEstimateCannotForceACorrection (Greptile P2,
// 2026-12-16): the agreement check used to run only on the in-step
// path - a drift reading went straight to the tolerance gate, which
// trusted the estimate's bounds. Across a repeated daylight-saving
// hour those bounds can resolve the wall time to the wrong occurrence,
// an hour off: with a 60 s tolerance, a clock a whole minute out read
// as certainly past the tolerance and was corrected inside it.
func TestSyncerAWrongHourEstimateCannotForceACorrection(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt = m.now.Add(-2 * time.Hour)
	m.base = 60 * time.Second // a whole minute out: Drift, not InStep
	s := m.syncer(60 * time.Second)

	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{
			At: m.now, Offset: 60*time.Second - time.Hour,
			Lo:          60*time.Second - time.Hour - 10*time.Millisecond,
			Hi:          60*time.Second - time.Hour + 10*time.Millisecond,
			DriftPerDay: m.rate, DriftKnown: true, Used: 12, Considered: 12,
			RoundTrip: 80 * time.Millisecond,
		}, true
	}
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("the clock was corrected inside its tolerance: %v", m.writes)
	}
}

// TestSyncerDisagreeingEstimateDoesNotMeasureALanding: the same
// wrong-hour estimate must not measure the pending aim either - the
// landing would report an error an hour wide.
func TestSyncerDisagreeingEstimateDoesNotMeasureALanding(t *testing.T) {
	m := &inverterSim{rate: 0, oneWay: 50 * time.Millisecond, readRT: 40 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 8*time.Second

	s := m.syncer(5 * time.Second)
	s.Estimate = func() (ClockEstimate, bool) { return ClockEstimate{}, false }

	s.Tick(context.Background()) // the first correction lands, aim pending
	if len(m.writes) != 1 {
		t.Fatalf("writes %v, want one", m.writes)
	}

	m.now = m.now.Add(time.Minute)
	s.Estimate = func() (ClockEstimate, bool) {
		return ClockEstimate{
			At: m.now, Offset: 8*time.Second - time.Hour,
			Lo:          8*time.Second - time.Hour - 10*time.Millisecond,
			Hi:          8*time.Second - time.Hour + 10*time.Millisecond,
			DriftPerDay: 0, DriftKnown: true, Used: 12, Considered: 12,
			RoundTrip: 40 * time.Millisecond,
		}, true
	}
	s.Tick(context.Background())

	if l := s.Status().Landing; l != nil {
		t.Errorf("a disagreeing estimate measured a landing: %+v", *l)
	}
}

// TestSyncerBusyDoesNotConsumeTheHour (Greptile, 2026-12-16): when every
// attempt meets a busy poll, nothing reached the wire, so the hourly
// gap is not consumed: the next tick tries again — a settings round can
// outlast the retries.
func TestSyncerBusyDoesNotConsumeTheHour(t *testing.T) {
	m := &inverterSim{oneWay: 20 * time.Millisecond}
	m.zone, _ = Zone("Australia/Melbourne")
	m.now = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	m.setAt, m.base = m.now.Add(-2*time.Hour), 31*time.Second
	s := m.syncer(5 * time.Second)
	inner := s.Set
	s.Set = func(context.Context, [6]int) error { return fmt.Errorf("submit: %w", ErrSlotBusy) }
	s.Tick(context.Background())
	if len(m.writes) != 0 {
		t.Fatalf("writes %v, want none", m.writes)
	}
	if st := s.Status(); st.Last != nil {
		t.Fatalf("a refused correction recorded %+v", st.Last)
	}
	// The next tick, a minute later, tries again: the hour has not
	// passed, and nothing was sent.
	m.now = m.now.Add(time.Minute)
	s.Set = inner
	s.Tick(context.Background())
	if len(m.writes) != 1 {
		t.Fatalf("the next tick did not retry: writes %v", m.writes)
	}
}
