package siteclock

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// The correction cadence.
const (
	// SyncEvery: how often the latest reading is judged.
	SyncEvery = time.Minute
	// minGap: at most one automatic write per hour.
	minGap = time.Hour
	// A clock write refused because the gateway's slot is busy (a poll
	// read in flight) is re-aimed and retried this many times, this far
	// apart: the poller reads every 5 s, so the waits cover an exchange.
	busyRetries    = 2
	busyRetryDelay = 2500 * time.Millisecond
	// DefaultTolerance: a smaller difference is left alone (owner,
	// 2026-12-04: the cloud set the clock to the second every few hours).
	DefaultTolerance = 5 * time.Second
	// estimateAgreement: an estimate further from the reading than this
	// is rejected in its favour — across a repeated daylight-saving
	// hour the bounds can resolve the wall time to the wrong
	// occurrence, an hour off (Greptile, 2026-12-16).
	estimateAgreement = time.Minute
)

// Syncer keeps the inverter's clock to the site's time (owner,
// 2026-11-19): drift and a missed daylight-saving change are corrected
// with the site zone's wall time from this machine's clock; anything
// else is left for the owner (the setup check offers to set it).
type Syncer struct {
	Zone     func() *time.Location                      // the site zone; nil = not chosen
	Reading  func() (rtc [6]int, at time.Time, ok bool) // the newest clock reading
	HostSync func() (bool, string)                      // this machine's clock is NTP-synchronised (else why not)
	Online   func() bool                                // an inverter session to write on
	// Set writes the clock (gateway KindClock) and returns once the
	// inverter echoed it.
	Set   func(ctx context.Context, wall [6]int) error
	Audit func(Event) // one row per write, and per held state
	// Logger is the journal's (nil: slog.Default()): each write and
	// each change of held state, once.
	Logger *slog.Logger
	Clock  func() time.Time
	// Tolerance is the smallest difference corrected (the installer's
	// site.clock_tolerance_s); nil or ≤ 0: DefaultTolerance. A difference
	// from it up to DriftMax is drift.
	Tolerance func() time.Duration
	// Estimate is the sub-second estimate from the readings since the
	// last write (Tracker.Estimate; nil: judged on the whole-second
	// reading alone). With it a correction needs the clock certainly
	// past the tolerance, and the write is aimed with its round trip.
	Estimate func() (ClockEstimate, bool)
	// LoadLead / SaveLead keep the run of corrections the same way
	// across restarts (nil: in memory only).
	LoadLead func() (Lead, bool)
	SaveLead func(Lead) error
	// LoadLast / SaveLast keep the last write across restarts: when it
	// was, what it did, and where it landed. LoadLast returns an error
	// when the kept state could not be read (nil: in memory only).
	LoadLast func() (LastWrite, bool, error)
	SaveLast func(LastWrite) error
	// Sleep waits before an aimed write (nil: a timer).
	Sleep func(ctx context.Context, d time.Duration) bool

	lastWrite   time.Time // when the last write reached the wire: the hourly gap anchor
	lastUnsaved bool      // SaveLast failed: tried again every tick
	clockLoaded bool
	leadLoaded  bool

	mu        sync.Mutex
	status    Status
	heldCause string   // what the held state is about (its text moves with the offset)
	aimed     *Landing // the last write's aim, until its landing is measured
}

// EventKind is what the syncer did.
type EventKind string

// The syncer's events.
const (
	EventCorrected EventKind = "corrected" // the inverter echoed the new time
	EventFailed    EventKind = "failed"    // a write was tried and did not land
	EventHeld      EventKind = "held"      // corrections stopped, and why
)

// Event is one thing the syncer did (Audit; Status.Last).
type Event struct {
	At      time.Time `json:"at"`
	Kind    EventKind `json:"kind"`
	Summary string    `json:"summary"`       // English, for the audit row and the journal
	Err     string    `json:"err,omitempty"` // EventFailed: why
}

// Status is the syncer's state for the readiness check.
type Status struct {
	// Held is why corrections are held now ("" = they are not).
	Held string
	// HostUnsynced: held because this machine's clock is not known to
	// be synchronised.
	HostUnsynced bool
	// StoreUnread: held because the kept last write cannot be read.
	StoreUnread bool
	// Last is the latest write tried, or the one kept from before a
	// restart (nil: none).
	Last *Event
	// Since is when the syncer first judged the clock.
	Since time.Time
	// Lead is the run of drift corrections the same way (LeadFor).
	Lead Lead
	// Landing is where the last write landed, once measured; a newer
	// write clears it, so it never pairs with an older Last (nil: none
	// yet).
	Landing *Landing
}

// Status is a copy of the syncer's state. Safe for concurrent use.
func (s *Syncer) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	if st.Last != nil {
		last := *st.Last
		st.Last = &last
	}
	if st.Landing != nil {
		l := *st.Landing
		st.Landing = &l
	}
	return st
}

// Run ticks every SyncEvery until ctx is done.
func (s *Syncer) Run(ctx context.Context) {
	t := time.NewTicker(SyncEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
		}
	}
}

// Tick judges the newest reading once and corrects when it may.
func (s *Syncer) Tick(ctx context.Context) {
	zone := s.Zone()
	rtc, at, ok := s.Reading()
	now := s.Clock()
	if !s.begin(now) {
		return // the kept state could not be read: retry next tick
	}
	est, precise := s.estimate(now)
	v, precise := judgeReading(zone, ok, rtc, at, now, est, precise)
	if precise {
		s.measureLanding(est)
	}
	if !s.readable(zone, ok, rtc, at, now) {
		return
	}
	off := describe(v.Off, zone)
	switch v.Kind {
	case InStep:
		if precise {
			off = refineStep(&v, est, zone)
		}
		v.Kind = Drift // under a minute, but past the tolerance: judged below
		fallthrough
	case Drift, ZoneShift:
		if s.insideTolerance(v, est, precise) {
			s.release()
			return
		}
	case Unexplained, Invalid:
		s.hold(fmt.Sprintf("the inverter's clock is %s: not corrected automatically (set it from Setup if %s is right)", off, zone), "unexplained", false)
		return
	}
	if ok, why := s.HostSync(); !ok {
		s.hold("the inverter's clock is "+off+": not corrected while this machine's clock is not known to be synchronised ("+why+")", "host: "+why, true)
		return
	}
	s.release()
	if !s.Online() || now.Sub(s.lastWrite) < minGap {
		return
	}
	var oneWay time.Duration
	if precise {
		oneWay = half(est.RoundTrip)
	}
	s.write(ctx, zone, v, off, oneWay)
}

// readable reports whether the reading may be judged: a zone is
// chosen, the reading is fresh, and it is not one from before the
// last write.
func (s *Syncer) readable(zone *time.Location, ok bool, rtc [6]int, at, now time.Time) bool {
	if zone == nil || !ok || !at.After(s.lastWrite) {
		return false
	}
	_, fresh := InverterNow(rtc, at, now)
	return fresh
}

// pastTolerance: a correction waits until the clock is certainly past
// the tolerance (a lead near the tolerance reads as past it half the
// time on whole seconds): by the estimate's bounds when there is one,
// else on the whole-second reading, which is within a second of the
// truth. It gates every verdict — including a drift reading at the
// whole-minute bound, which a tolerance of up to 60 s can hold inside.
func (s *Syncer) pastTolerance(off time.Duration, e ClockEstimate, precise bool) bool {
	tol := s.tolerance()
	if precise {
		return e.Lo >= tol || e.Hi <= -tol
	}
	return off.Abs() >= tol+time.Second
}

// insideTolerance reports whether a drift verdict is still held inside
// the tolerance: a correction waits until the clock is certainly past
// it (D-036) — a lead near the tolerance reads past on whole seconds
// about half the time, and the whole-minute drift bound can sit inside
// a tolerance of up to 60 s. A missed daylight-saving change is never
// inside any tolerance.
func (s *Syncer) insideTolerance(v Verdict, e ClockEstimate, precise bool) bool {
	return v.Kind == Drift && !s.pastTolerance(v.Off, e, precise)
}

// begin marks when the syncer first judged the clock and loads
// the kept state, once; false when the kept state could not be
// read, so the tick waits and the load is retried next tick.
func (s *Syncer) begin(now time.Time) bool {
	s.mu.Lock()
	if s.status.Since.IsZero() {
		s.status.Since = now
	}
	s.mu.Unlock()
	if s.lastUnsaved {
		s.keepLast()
	}
	return s.loadClockState()
}

// write sets the clock to the site's wall time, led against the drift
// (LeadFor), aimed to land on a whole second; then logs, audits and
// keeps the outcome. A drift correction extends the run of corrections
// the same way, or starts a new one; a missed daylight-saving change
// keeps it.
func (s *Syncer) write(ctx context.Context, zone *time.Location, v Verdict, off string, oneWay time.Duration) {
	s.mu.Lock()
	lead := s.status.Lead
	s.mu.Unlock()
	why := "drift"
	if v.Kind == ZoneShift {
		why = "a missed daylight-saving change"
	} else {
		lead = lead.next(v.Off)
	}
	target := -time.Duration(lead.Dir) * LeadFor(lead.Streak, s.tolerance())
	var err error
	var wall [6]int
	var land time.Time
	for attempt := 0; ; attempt++ {
		send, l, w := aim(zone, s.Clock(), target, oneWay)
		if !s.sleep(ctx, send.Sub(s.Clock())) {
			return
		}
		err = s.Set(ctx, w)
		wall, land = w, l
		// The gateway holds one slot: a write refused because a poll
		// read holds it (ErrSlotBusy, through the wiring) is stale by
		// now — sending it would land it late, outside the tolerance
		// it was aimed within. Re-aim from a fresh now and retry.
		if !errors.Is(err, ErrSlotBusy) || attempt >= busyRetries {
			break
		}
		if !s.sleep(ctx, busyRetryDelay) {
			return // the context ended: no event, as for the aim sleep
		}
	}
	if errors.Is(err, ErrSlotBusy) {
		// Every attempt met a busy poll: nothing reached the wire, so
		// the hourly gap is not consumed — a settings round can outlast
		// the retries, and the next tick tries again with a fresh aim.
		s.logger().Info("clock: the gateway was busy; the correction waits for the next tick")
		return
	}
	now := s.Clock()
	s.lastWrite = now
	set := wallText(wall)
	if target != 0 {
		set += fmt.Sprintf(", %s s %s, leading the drift (%s)", seconds(target.Abs()), aheadBehind(target), ordinal(lead))
	}
	e := Event{At: now, Kind: EventCorrected, Summary: fmt.Sprintf("the inverter's clock was %s (%s); set to %s", off, why, set)}
	if err != nil {
		e.Kind, e.Err = EventFailed, err.Error()
		e.Summary = fmt.Sprintf("the inverter's clock is %s (%s); setting it to %s failed: %v", off, why, set, err)
		s.logger().Warn("clock: correction failed", "summary", e.Summary)
		// The write may have reached the inverter even though its echo
		// did not come back: the readings since would then describe the
		// new setting, and the old aim would measure them as a landing
		// error. Nothing is paired until a write lands. Every failure
		// clears - the syncer cannot tell which refusals reached the
		// wire, a lost measurement self-heals at the next write, and a
		// stale aim reports a false landing. The busy return above is
		// kept: there nothing was sent.
		s.mu.Lock()
		s.aimed, s.status.Landing = nil, nil
		s.mu.Unlock()
	} else {
		s.logger().Info("clock: corrected", "summary", e.Summary)
		s.keepLead(lead)
		s.mu.Lock()
		s.aimed = &Landing{At: land, Aimed: target}
		// The new write invalidates the last measurement: Status pairs a
		// landing with its own write, or with none.
		s.status.Landing = nil
		s.mu.Unlock()
	}
	s.recordWrite(e)
}

// recordWrite stores the write's outcome and audits it.
func (s *Syncer) recordWrite(e Event) {
	s.mu.Lock()
	s.status.Last = &e
	s.mu.Unlock()
	s.keepLast()
	s.Audit(e)
}

// keepLead records the run after a write that landed.
func (s *Syncer) keepLead(l Lead) {
	s.mu.Lock()
	changed := s.status.Lead != l
	s.status.Lead = l
	s.mu.Unlock()
	if !changed || s.SaveLead == nil {
		return
	}
	if err := s.SaveLead(l); err != nil {
		s.logger().Warn("clock: the run of corrections was not kept", "err", err)
	}
}

// seconds renders a lead to a tenth of a second: "2.5", "29".
func seconds(d time.Duration) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", d.Seconds()), ".0")
}

// The directions an offset is said in.
const (
	wayAhead  = "ahead"
	wayBehind = "behind"
)

// aheadBehind names an offset's direction.
func aheadBehind(d time.Duration) string {
	if d < 0 {
		return wayBehind
	}
	return wayAhead
}

// ordinal says the run: "3rd correction ahead in a row".
func ordinal(l Lead) string {
	way := wayAhead
	if l.Dir < 0 {
		way = wayBehind
	}
	suffix := "th"
	if n := l.Streak % 100; n < 11 || n > 13 {
		switch l.Streak % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s correction %s in a row", l.Streak, suffix, way)
}

func (s *Syncer) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// tolerance is the smallest difference corrected now.
func (s *Syncer) tolerance() time.Duration {
	if s.Tolerance != nil {
		if d := s.Tolerance(); d > 0 {
			return d
		}
	}
	return DefaultTolerance
}

// hold audits and logs a held state once per cause (not every tick,
// nor each time the offset in its text moves); Status keeps the text
// current.
func (s *Syncer) hold(why, cause string, host bool) {
	s.mu.Lock()
	same := cause == s.heldCause
	s.heldCause = cause
	s.status.Held, s.status.HostUnsynced = why, host
	s.mu.Unlock()
	if same {
		return
	}
	s.logger().Warn("clock: corrections held", "why", why)
	s.Audit(Event{At: s.Clock(), Kind: EventHeld, Summary: why})
}

// release ends a held state (logged once).
func (s *Syncer) release() {
	s.mu.Lock()
	was := s.status.Held
	s.status.Held, s.status.HostUnsynced, s.status.StoreUnread, s.heldCause = "", false, false, ""
	s.mu.Unlock()
	if was != "" {
		s.logger().Info("clock: corrections resume", "was", was)
	}
}

// judgeReading judges the newest reading and decides whether the
// sub-second estimate may be trusted against it. Across a repeated
// daylight-saving hour the estimate's bounds can resolve the
// ambiguous wall time to the wrong occurrence, an hour off: an
// estimate disagreeing with the reading by a minute or more is
// rejected, and the reading is judged alone - at the landing, the
// tolerance gate and the refinement alike. Without a zone or a
// reading there is nothing to judge: the zero verdict comes back and
// the guards in Tick act.
func judgeReading(zone *time.Location, ok bool, rtc [6]int, at, now time.Time, est ClockEstimate, precise bool) (Verdict, bool) {
	if zone == nil || !ok {
		return Verdict{}, precise
	}
	v := Judge(zone, rtc, at, now)
	if precise && (est.Offset-v.Off).Abs() >= estimateAgreement {
		precise = false
	}
	return v, precise
}

// refineStep refines an in-step difference with the sub-second
// estimate. judgeReading has already checked that the estimate agrees
// with the reading: across a repeated daylight-saving hour the bounds
// can resolve the wall time to the wrong occurrence, an hour off, and
// such an estimate never reaches here - the reading is judged alone.
func refineStep(v *Verdict, est ClockEstimate, zone *time.Location) string {
	v.Off = est.Offset
	return describe(v.Off, zone)
}

// describe renders an offset against the site zone: "3 min ahead of
// Australia/Melbourne time".
func describe(off time.Duration, zone *time.Location) string {
	way := "ahead of"
	if off < 0 {
		way = "behind"
	}
	return fmt.Sprintf("%s %s %s time", Duration(off.Abs()), way, zone)
}

// Duration renders a clock difference: "11 h", "5 h 30 min", "3 min",
// "3 min 10 s", "45 s".
func Duration(d time.Duration) string {
	d = d.Round(time.Second)
	h, m, sec := int(d/time.Hour), int(d%time.Hour/time.Minute), int(d%time.Minute/time.Second)
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%d h", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%d min", m))
	}
	if sec > 0 && h == 0 {
		parts = append(parts, fmt.Sprintf("%d s", sec))
	}
	if len(parts) == 0 {
		return "0 s"
	}
	return strings.Join(parts, " ")
}

func wallText(w [6]int) string {
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", w[0], w[1], w[2], w[3], w[4], w[5])
}
