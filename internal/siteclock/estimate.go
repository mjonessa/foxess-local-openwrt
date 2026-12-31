package siteclock

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// Sub-second clock estimate (owner, 2026-12-04). One reading of the
// inverter's clock shows whole seconds, sampled somewhere between the
// request's send and its answer: alone, it bounds the clock's offset
// from the site's time to a window a second (plus the round trip) wide.
// Readings at different phases of the inverter's second narrow it
// together. A fixed period with a fractional step (a vernier) spreads
// them, but the inverter's own drift shifts the step and can bunch them
// at a few phases; so each read is aimed instead (NextRead): sent when
// the second is predicted to turn over at the middle of the bounds, its
// answer halves them. About 0.15 s in half an hour and the round trip
// (27–67 ms observed) in two hours, whatever the drift.

// Sample is one reading of the inverter's clock: what it showed, and
// when the request went out and its answer came back (gateway
// Result.SentAt / AnsweredAt).
type Sample struct {
	RTC      [6]int    `json:"rtc"`
	Sent     time.Time `json:"sent"`
	Answered time.Time `json:"answered"`
}

// ClockEstimate is the inverter clock's offset from the site's time at
// At (positive: the inverter is ahead), bounded by [Lo, Hi).
type ClockEstimate struct {
	At             time.Time
	Offset, Lo, Hi time.Duration
	// DriftPerDay is the fitted rate the offset grows by (DriftKnown:
	// enough readings over long enough to fit it).
	DriftPerDay time.Duration
	DriftKnown  bool
	// Used of Considered readings agree on [Lo, Hi); the rest disagree
	// with them (a stale or late answer).
	Used, Considered int
	// RoundTrip is the median read round trip (NextRead aims with it).
	RoundTrip time.Duration
}

// The estimate's bounds.
const (
	// maxRoundTrip: a slower answer says too little (and may be stale).
	maxRoundTrip = 2 * time.Second
	// window: the readings combined (newest first). The drift rate of a
	// crystal moves with its temperature: over a few hours it is close
	// to steady.
	window = 6 * time.Hour
	// maxDriftPerDay / rateStep: the drift rates tried — ±10 s a day
	// (±116 ppm, well past a clock crystal's), in steps that move the
	// offset by at most 5 ms over the window.
	maxDriftPerDay = 10 * time.Second
	rateStep       = 20 * time.Millisecond
	// rateKnown: the drift is reported known once the rates the
	// readings allow span at most this much a day.
	rateKnown = time.Second
)

// day is the drift rate's unit.
const day = 24 * time.Hour

// driftOver is how far a clock drifting perDay moves in d.
func driftOver(perDay, d time.Duration) time.Duration {
	return time.Duration(float64(perDay) * float64(d) / float64(day))
}

// half is half of d (a midpoint's offset).
func half(d time.Duration) time.Duration { return d >> 1 }

// bound is one reading's offset interval [lo, hi) at time t.
type bound struct {
	t          time.Time
	rt, lo, hi time.Duration
}

// medianRoundTrip is the readings' median round trip.
func medianRoundTrip(bs []bound) time.Duration {
	rts := make([]time.Duration, len(bs))
	for i, b := range bs {
		rts[i] = b.rt
	}
	slices.Sort(rts)
	return rts[len(rts)/2]
}

// EstimateOffset combines readings (oldest first) into the offset at
// the newest; false without a zone or two usable readings. The drift
// rate is not assumed: each rate in ±maxDriftPerDay is tried, and the
// bounds cover every rate at which the most readings agree — wide
// while the readings span too little time to tell the rates apart,
// narrowing as they do.
func EstimateOffset(loc *time.Location, ss []Sample) (ClockEstimate, bool) {
	bs := bounds(loc, ss)
	if len(bs) < 2 {
		return ClockEstimate{}, false
	}
	ref := bs[len(bs)-1].t
	bs = slices.DeleteFunc(bs, func(b bound) bool { return ref.Sub(b.t) > window })
	e := ClockEstimate{At: ref, Considered: len(bs), RoundTrip: medianRoundTrip(bs)}
	var rLo, rHi time.Duration
	shifted := make([]bound, len(bs))
	for r := -maxDriftPerDay; r <= maxDriftPerDay; r += rateStep {
		for i, b := range bs {
			d := driftOver(r, ref.Sub(b.t))
			shifted[i] = bound{t: b.t, lo: b.lo + d, hi: b.hi + d}
		}
		lo, hi, depth := consensus(shifted)
		switch {
		case depth > e.Used:
			e.Used, e.Lo, e.Hi, rLo, rHi = depth, lo, hi, r, r
		case depth == e.Used:
			e.Lo, e.Hi, rHi = min(e.Lo, lo), max(e.Hi, hi), r
		}
	}
	e.Offset = e.Lo + half(e.Hi-e.Lo)
	e.DriftPerDay = rLo + half(rHi-rLo)
	e.DriftKnown = rHi-rLo <= rateKnown && rLo > -maxDriftPerDay && rHi < maxDriftPerDay
	return e, true
}

// bounds is each usable reading's offset interval: the inverter showed
// `shown` at some t in [Sent, Answered], so shown ≤ t + off < shown +
// 1 s.
func bounds(loc *time.Location, ss []Sample) []bound {
	if loc == nil {
		return nil
	}
	var bs []bound
	for _, s := range ss {
		rt := s.Answered.Sub(s.Sent)
		if rt < 0 || rt > maxRoundTrip {
			continue
		}
		shown := time.Date(s.RTC[0], time.Month(s.RTC[1]), s.RTC[2], s.RTC[3], s.RTC[4], s.RTC[5], 0, loc)
		if Wall(loc, shown) != s.RTC {
			continue // not a date and time (or a wall time the zone skips)
		}
		bs = append(bs, bound{t: s.Sent.Add(half(rt)), rt: rt, lo: shown.Sub(s.Answered), hi: shown.Add(time.Second).Sub(s.Sent)})
	}
	return bs
}

// consensus is the first region where the most intervals overlap, and
// how many do there.
func consensus(bs []bound) (lo, hi time.Duration, depth int) {
	type edge struct {
		at    time.Duration
		delta int
	}
	es := make([]edge, 0, len(bs)+len(bs)) // a start and an end each
	for _, b := range bs {
		es = append(es, edge{b.lo, +1}, edge{b.hi, -1})
	}
	// half-open: at the same instant an interval ends before the next
	// begins
	slices.SortFunc(es, func(a, b edge) int {
		if c := cmp.Compare(a.at, b.at); c != 0 {
			return c
		}
		return cmp.Compare(a.delta, b.delta)
	})
	d := 0
	for i := range len(es) - 1 {
		d += es[i].delta
		if d > depth && es[i+1].at > es[i].at {
			depth, lo, hi = d, es[i].at, es[i+1].at
		}
	}
	return lo, hi, depth
}

// ReadPeriod is the clock read's nominal period (owner, 2026-12-04: on
// its own timer, as often as the settings round read it).
const ReadPeriod = 5 * time.Minute

// NextRead is when to send the next clock read, after the nominal time
// base: there, the inverter's second is predicted to turn over at the
// middle of the offset's bounds, so whether the reading shows the second
// before or after halves the bounds (a bisection). Without an estimate
// it is base plus a random fraction of a second (frac, in [0, 1)), so the
// first readings land at different phases.
func NextRead(e ClockEstimate, ok bool, base time.Time, frac float64) time.Time {
	if !ok {
		return base.Add(time.Duration(frac * float64(time.Second)))
	}
	// the offset at base, on the fitted drift
	m := e.Offset + driftOver(e.DriftPerDay, base.Sub(e.At))
	// the inverter reads t + m: its second turns over where that is whole
	next := base.Add(m).Truncate(time.Second).Add(time.Second).Add(-m)
	return next.Add(-half(e.RoundTrip)) // sampled about half a round trip after sending
}

// trackerCap bounds the readings kept: about two days at the clock
// read's period (5 min 0.618 s).
const trackerCap = 600

// Tracker keeps the clock readings since the last clock write. Safe for
// concurrent use. kept holds readings restored across a restart: they
// are used only once a fresh reading agrees with them.
type Tracker struct {
	mu   sync.Mutex
	ss   []Sample
	kept []Sample
}

// restoreAge bounds how old the newest restored reading may be:
// older readings say nothing about the clock now.
const restoreAge = time.Hour

// Add keeps one reading (the oldest goes past trackerCap).
func (t *Tracker) Add(s Sample) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ss = append(t.ss, s)
	if len(t.ss) > trackerCap {
		t.ss = slices.Delete(t.ss, 0, len(t.ss)-trackerCap)
	}
}

// Written drops the readings sent before a clock write at at: they
// describe the clock as it was.
func (t *Tracker) Written(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ss = slices.DeleteFunc(t.ss, func(s Sample) bool { return s.Sent.Before(at) })
	t.kept = nil
}

// Restore keeps readings from before a restart, unconfirmed: they
// join the live ones only when a fresh reading agrees with them (a
// clock set while the app was down makes them stale). Nothing older
// than restoreAge is restored.
func (t *Tracker) Restore(ss []Sample, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(ss) == 0 {
		return
	}
	newest := ss[len(ss)-1]
	if newest.Sent.After(now) || now.Sub(newest.Sent) > restoreAge {
		return
	}
	cut := newest.Sent.Add(-window)
	t.kept = slices.DeleteFunc(append([]Sample(nil), ss...), func(s Sample) bool { return s.Sent.Before(cut) })
}

// Keep is every reading worth keeping across a restart: the restored
// ones first, then the live ones.
func (t *Tracker) Keep() []Sample {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Sample, 0, len(t.kept)+len(t.ss))
	out = append(out, t.kept...)
	return append(out, t.ss...)
}

// agreesWithKept reports whether a fresh reading offset interval
// overlaps the restored readings estimate widened by the drift the
// clock could gain over the gap (either way).
func agreesWithKept(loc *time.Location, kept []Sample, fresh bound) bool {
	est, ok := EstimateOffset(loc, kept)
	if !ok {
		return false
	}
	gap := fresh.t.Sub(est.At)
	if gap < 0 {
		return false
	}
	slack := driftOver(maxDriftPerDay, gap)
	return fresh.lo <= est.Hi+slack && fresh.hi >= est.Lo-slack
}

// Samples is a copy of the readings kept, oldest first.
func (t *Tracker) Samples() []Sample {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.ss)
}

// Estimate is EstimateOffset over the readings kept. Restored
// readings join the live ones once a fresh reading agrees with
// them; a fresh reading that disagrees drops them.
func (t *Tracker) Estimate(loc *time.Location) (ClockEstimate, bool) {
	t.mu.Lock()
	if len(t.kept) > 0 {
		if bs := bounds(loc, t.ss); len(bs) > 0 {
			if agreesWithKept(loc, t.kept, bs[len(bs)-1]) {
				t.ss = append(append([]Sample(nil), t.kept...), t.ss...)
			}
			t.kept = nil
		} else {
			t.mu.Unlock()
			return ClockEstimate{}, false
		}
	}
	ss := slices.Clone(t.ss)
	t.mu.Unlock()
	return EstimateOffset(loc, ss)
}
