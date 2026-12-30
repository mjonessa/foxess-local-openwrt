package siteclock

import (
	"context"
	"time"
)

// Leading the drift (owner, 2026-12-16: fewer clock writes). An
// inverter clock drifts mostly one way (the KH10 here: about +3.2 s a
// day, every correction for a fast clock). Set to the site's time, it
// crosses only half the band the tolerance allows before the next
// correction; set the other way, by up to the whole tolerance, it
// crosses all of it, and corrections come up to twice as far apart
// without the clock ever being further off. The lead grows with each
// correction the same way in a row and starts again after one the
// other way, so a clock whose drift turns is not pushed further out.

// Lead is the run of drift corrections the same way: Dir +1 for a fast
// clock, −1 for a slow one, Streak how many in a row. Kept across
// restarts (Syncer.LoadLead / SaveLead).
type Lead struct {
	Dir    int `json:"dir"`
	Streak int `json:"streak"`
}

const (
	// leadMargin: the lead stays this far inside the tolerance, so
	// where a write lands (about a second without aiming) cannot trip a
	// correction from the other side.
	leadMargin = time.Second
	// maxStreak bounds the count kept (the lead is at its cap long
	// before).
	maxStreak = 64
	// aimSlack: a write is aimed no sooner than this after the decision
	// (the gateway's own handling).
	aimSlack = 250 * time.Millisecond
	// landingWidth: a landing is measured once the estimate's bounds
	// are this narrow.
	landingWidth = 100 * time.Millisecond
)

// LeadFor is how far against the drift a correction sets the clock
// after streak corrections the same way in a row: 1 − 2^−(streak−1) of
// the tolerance (none on the first, then ½, ¾, ⅞ …), at most the
// tolerance less leadMargin.
func LeadFor(streak int, tol time.Duration) time.Duration {
	if streak < 2 {
		return 0
	}
	lead := tol - tol>>(streak-1) // a shift past 63 is 0

	if limit := tol - leadMargin; lead > limit {
		lead = limit
	}
	return max(lead, 0)
}

// next is the run after a drift correction for a clock off by off.
func (l Lead) next(off time.Duration) Lead {
	dir := 1
	if off < 0 {
		dir = -1
	}
	if dir != l.Dir {
		return Lead{Dir: dir, Streak: 1}
	}
	return Lead{Dir: dir, Streak: min(l.Streak+1, maxStreak)}
}

// Landing is where a write left the clock against where it was aimed,
// measured from the readings after it.
type Landing struct {
	At     time.Time     `json:"at"`     // when it was aimed to land
	Aimed  time.Duration `json:"aimed"`  // the clock's offset there
	Landed time.Duration `json:"landed"` // the clock's offset there
}

// aim plans one write: the clock is to show site time + target at a
// moment it turns over to a whole second (the RTC starts that second
// when it is written — hypothesis, measured by Landing), landing oneWay
// after it is sent. It returns when to send, when it lands, and the
// wall time to write.
func aim(zone *time.Location, now time.Time, target, oneWay time.Duration) (send, land time.Time, wall [6]int) {
	earliest := now.Add(aimSlack + oneWay).Add(target)
	shown := earliest.Truncate(time.Second)
	if shown.Before(earliest) {
		shown = shown.Add(time.Second)
	}
	land = shown.Add(-target)
	// The written value is the wall time at the landing plus the target,
	// added as wall time; the landing keeps its sub-second part, which
	// cancels against the target, so the value written is a whole second.
	// Shifting the instant by the target instead would take the zone
	// offset at the wrong side of a daylight-saving change (an hour off
	// across it).
	wl := land.In(zone)
	naive := time.Date(wl.Year(), wl.Month(), wl.Day(), wl.Hour(), wl.Minute(), wl.Second(), wl.Nanosecond(), time.UTC)
	return land.Add(-oneWay), land, Wall(time.UTC, naive.Add(target))
}

// sleep waits d (Syncer.Sleep, else a timer); false when ctx ended.
func (s *Syncer) sleep(ctx context.Context, d time.Duration) bool {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// estimate is the sub-second estimate from the readings after the last
// write, if there is a fresh one.
func (s *Syncer) estimate(now time.Time) (ClockEstimate, bool) {
	if s.Estimate == nil {
		return ClockEstimate{}, false
	}
	e, ok := s.Estimate()
	if !ok || !e.At.After(s.lastWrite) || now.Sub(e.At) > Fresh {
		return ClockEstimate{}, false
	}
	return e, true
}

// measureLanding compares the last aimed write with the estimate once
// it is narrow and its drift known: the offset at the landing moment,
// taken back along the drift.
func (s *Syncer) measureLanding(e ClockEstimate) {
	s.mu.Lock()
	a := s.aimed
	s.mu.Unlock()
	if a == nil || !e.DriftKnown || e.Hi-e.Lo > landingWidth || !e.At.After(a.At) {
		return
	}
	landed := e.Offset - driftOver(e.DriftPerDay, e.At.Sub(a.At))
	l := Landing{At: a.At, Aimed: a.Aimed, Landed: landed}
	s.mu.Lock()
	s.aimed, s.status.Landing = nil, &l
	s.mu.Unlock()
	s.keepLast()
	s.logger().Info("clock: write landed", "aimed_s", a.Aimed.Seconds(), "landed_s", landed.Seconds(),
		"error_ms", float64(landed-a.Aimed)/float64(time.Millisecond))
}

// LastWrite is the last clock write, kept across restarts: when it
// was, what it did and where it landed, and the run of corrections
// the same way (the fallback when the run alone cannot be read).
type LastWrite struct {
	At      time.Time `json:"at"`
	Last    *Event    `json:"last,omitempty"`
	Landing *Landing  `json:"landing,omitempty"`
	// Aimed is the write's aim while its landing is not measured yet.
	Aimed *Landing `json:"aimed,omitempty"`
	Lead  Lead     `json:"lead"`
}

// loadClockState reads the kept state once. A failed read is not
// taken for no state: corrections are held, and the load is retried
// next tick, until it succeeds.
func (s *Syncer) loadClockState() bool {
	if s.clockLoaded {
		return true
	}
	var lw LastWrite
	if s.LoadLast != nil {
		var ok bool
		var err error
		if lw, ok, err = s.LoadLast(); err != nil {
			s.mu.Lock()
			s.status.StoreUnread = true
			s.mu.Unlock()
			s.hold("the last clock write could not be read from the store: "+err.Error(), "store", false)
			return false
		}
		if ok {
			s.restoreLast(lw)
		}
	}
	s.clockLoaded = true
	s.release()
	s.loadLead(lw.Lead)
	return true
}

// restoreLast brings back the last write, unless its time is in
// the future (the host clock stepped back): then it is ignored. Of a
// failed write only the time comes back, for the hourly limit: it may
// have failed because the app was stopping, and nothing would clear
// the warning until the next correction.
func (s *Syncer) restoreLast(lw LastWrite) {
	if lw.At.After(s.Clock()) {
		return
	}
	s.mu.Lock()
	s.lastWrite, s.aimed = lw.At, lw.Aimed
	if lw.Last != nil && lw.Last.Kind != EventFailed {
		l := *lw.Last
		s.status.Last = &l
	}
	if lw.Landing != nil {
		l := *lw.Landing
		s.status.Landing = &l
	}
	s.mu.Unlock()
}

// keepLast records the last write for the next start.
func (s *Syncer) keepLast() {
	if s.SaveLast == nil {
		return
	}
	s.mu.Lock()
	if s.lastWrite.IsZero() {
		s.mu.Unlock()
		return
	}
	lw := LastWrite{At: s.lastWrite, Aimed: s.aimed, Lead: s.status.Lead}
	if s.status.Last != nil {
		l := *s.status.Last
		lw.Last = &l
	}
	if s.status.Landing != nil {
		l := *s.status.Landing
		lw.Landing = &l
	}
	s.mu.Unlock()
	err := s.SaveLast(lw)
	if err != nil && !s.lastUnsaved { // logged once, not every tick
		s.logger().Warn("clock: the last write was not kept; trying again", "err", err)
	}
	s.lastUnsaved = err != nil
}

// loadLead reads the kept run once, falling back to the run kept
// with the last write when the run alone cannot be read.
func (s *Syncer) loadLead(fallback Lead) {
	if s.leadLoaded {
		return
	}
	s.leadLoaded = true
	if s.LoadLead == nil {
		return
	}
	if l, ok := s.LoadLead(); ok {
		s.mu.Lock()
		s.status.Lead = l
		s.mu.Unlock()
		return
	}
	if fallback.Streak > 0 {
		s.mu.Lock()
		s.status.Lead = fallback
		s.mu.Unlock()
	}
}
