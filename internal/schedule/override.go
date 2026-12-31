package schedule

import (
	"fmt"
	"time"
)

// dayEnd is the latest window end, half-open: a group's last end minute
// is 23:59.
const dayEnd = 24 * 60

// Refusal is why an override has no place in the table.
type Refusal struct {
	NoGroup bool // every group that would do is in use
	Detail  string
}

// Plan is where an override goes in the table.
type Plan struct {
	Group int   // 1..8
	End   int   // the window's end, minutes, half-open (may be before the asked end)
	Base  Group // the group it runs inside (zero: none)
}

// PlanOverride places a window from lo to hi (minutes of the inverter's
// day, hi exclusive; a group's window is [start, end + 1 min)) in sched. own is the group the override already
// holds (0: none); it is not a conflict. The first enabled group by
// index whose window holds the time runs (Running), and two enabled
// windows may nest but not cross (checkScheduleOverlap). So:
//   - the window is cut short where another group's window begins inside
//     it, or where a window it starts inside ends first; it then lies
//     inside (or beside) every group it meets;
//   - it takes the lowest free group below every group it lies inside, so
//     it runs before them.
//
// The owner's groups never move: each group's parameter block (57000 +
// 50·(k−1): import / export limit, PV) belongs to its slot.
func PlanOverride(sched Schedule, lo, hi, own int) (Plan, *Refusal) {
	if !sched.Enabled {
		return Plan{}, &Refusal{Detail: "the inverter's scheduler is off; an override would turn on every group with it"}
	}
	hi = trimWindow(sched, lo, hi, own)
	first, base := innermost(sched, lo, hi, own)
	if own > 0 && own < first {
		return Plan{Group: own, End: hi, Base: base}, nil
	}
	for _, g := range sched.Groups {
		if g.Index < first && !g.Enabled && g.Index != own {
			return Plan{Group: g.Index, End: hi, Base: base}, nil
		}
	}
	detail := "every schedule group is in use"
	if first <= Groups {
		detail = fmt.Sprintf("no free group runs before group %d (%s %s–%s), which holds this time; keep group 1 disabled so an override always has a place", first, base.WorkMode, base.Start, base.End)
	}
	return Plan{}, &Refusal{NoGroup: true, Detail: detail}
}

// trimWindow cuts the window's end until no other enabled group's window
// crosses it.
func trimWindow(sched Schedule, lo, hi, own int) int {
	for cut := true; cut; {
		cut = false
		for _, g := range sched.Groups {
			if !g.Enabled || g.Index == own {
				continue
			}
			glo, ghi := MinuteOf(g.Start), EndMinuteOf(g.End)
			switch {
			case ghi <= lo || glo >= hi: // apart
			case glo <= lo && hi <= ghi: // inside it
			case glo > lo: // it starts inside the window
				hi, cut = glo, true
			default: // the window starts inside it and outlasts it
				hi, cut = ghi, true
			}
		}
	}
	return hi
}

// innermost is the lowest-index enabled group the window lies inside
// (Groups+1 and a zero group: none).
func innermost(sched Schedule, lo, hi, own int) (int, Group) {
	first := Groups + 1
	var base Group
	for _, g := range sched.Groups {
		if g.Enabled && g.Index != own && MinuteOf(g.Start) <= lo && hi <= EndMinuteOf(g.End) && g.Index < first {
			first, base = g.Index, g
		}
	}
	return first, base
}

// AskedEnd is the asked end (ahead of now) on the inverter's clock, in
// minutes of its day rounded up; a window cannot pass midnight (the
// holder renews after it).
func AskedEnd(wall time.Time, ahead time.Duration) int {
	at := wall.Add(ahead)
	if at.Format(time.DateOnly) != wall.Format(time.DateOnly) {
		return dayEnd
	}
	hi := MinuteOfDay(at)
	if at.Second() > 0 || at.Nanosecond() > 0 {
		hi++
	}
	return min(hi, dayEnd)
}
