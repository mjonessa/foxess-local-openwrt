// Package schedule is the inverter's work-mode schedule: its table, which
// group runs at a given time, and where a temporary override fits in. It
// is pure: no store, no clock, no HTTP.
package schedule

import (
	"fmt"
	"time"
)

// The work modes the rules depend on (the API's WorkMode names).
const (
	SelfUse        = "self-use"
	ForceCharge    = "force-charge"
	ForceDischarge = "force-discharge"
	// VPPDischarge is wire mode 9: the force discharge Amber writes
	// through the FoxESS cloud (issue 1; profile §5).
	VPPDischarge = "vpp-discharge"
)

// Groups is the number of groups in the table.
const Groups = 8

// Group is one group of the table (the spec's ScheduleGroup; one of the 8 groups).
type Group struct {
	Index           int    `json:"index"`
	Enabled         bool   `json:"enabled"`
	Start           string `json:"start"`
	End             string `json:"end"`
	WorkMode        string `json:"work_mode"`
	MaxSocPct       int    `json:"max_soc_pct"`
	MinSocOnGridPct int    `json:"min_soc_on_grid_pct"`
	FdSocPct        int    `json:"fd_soc_pct"`
	FdPwrW          int    `json:"fd_pwr_w"`

	// Read-only detail (GET /state; absent from PUT /schedule's
	// read-back). Default: the enabled 00:00–23:59 group — the cloud's
	// "remaining time" mode, what runs outside every other window.
	Default bool `json:"default,omitempty"`
	// AfterCutoff: a force window's action once it reaches its cut-off
	// SoC ("standby" | "self-use"; absent when not a force window or the
	// value is not one we know).
	AfterCutoff *string `json:"after_cutoff,omitempty"`
	// From the group's parameter block (57000 + 50·(k−1), read with the
	// settings): the window's grid import / export limit (W) and whether
	// it uses PV. Absent until read.
	ImportLimitW *int  `json:"import_limit_w,omitempty"`
	ExportLimitW *int  `json:"export_limit_w,omitempty"`
	PV           *bool `json:"pv,omitempty"`
}

// Schedule is the spec's Schedule (the 48000/48010 table).
type Schedule struct {
	Enabled bool    `json:"enabled"`
	Groups  []Group `json:"groups"`
	// Revision names this content of the table (gateway.ScheduleRevision;
	// absent until all of it was read). A write that carries it is
	// refused once the inverter's table is another one (D-039).
	Revision string `json:"revision,omitempty"`
}

// Discharges reports whether a schedule work mode is a force
// discharge (the spec's 7, or Amber's 9).
func Discharges(m string) bool {
	return m == ForceDischarge || m == VPPDischarge
}

// HHMM formats one register HH:MM pair.
func HHMM(h, m int) string {
	return fmt.Sprintf("%02d:%02d", h, m)
}

// minutesPerHour converts minutes of the day to HH:MM.
const minutesPerHour = 60

// MinuteOfDay is t's minute of its day.
func MinuteOfDay(t time.Time) int { return t.Hour()*minutesPerHour + t.Minute() }

// Clock is minutes of the day as HH:MM.
func Clock(m int) string { return HHMM(m/minutesPerHour, m%minutesPerHour) }

// Active is the work mode the inverter runs now and why: the first
// enabled schedule group (by index) whose window holds the time when the
// scheduler is on — the KH's "default work mode" is itself an all-day
// group (profile §5), and a narrower group inside it (the 2026-11-17
// force charge, group 1 inside group 3) wins — else the base work mode
// (41000). A group's end minute is its last: the window is
// [start, end + 1 min) (2026-12-04: the force charges 11:02–11:59 and
// 12:00–12:29 ran through 11:59 and 12:29; the all-day group is
// 00:00–23:59). The precedence and the end minute are inferred from the
// inverter's behaviour, not documented.
type Active struct {
	Mode   string `json:"mode"`
	Source string `json:"source"`          // "schedule" | "base"
	Group  int    `json:"group,omitempty"` // the deciding group (source schedule)
	Start  string `json:"start,omitempty"`
	End    string `json:"end,omitempty"`
}

// Active-mode sources.
const (
	FromSchedule = "schedule"
	FromBase     = "base"
)

// Running resolves the running mode at now (inverter-local time).
func Running(s Schedule, base string, now time.Time) Active {
	if s.Enabled {
		m := now.Hour()*60 + now.Minute()
		for _, g := range s.Groups {
			if g.Enabled && MinuteOf(g.Start) <= m && m < EndMinuteOf(g.End) {
				return Active{Mode: g.WorkMode, Source: FromSchedule, Group: g.Index, Start: g.Start, End: g.End}
			}
		}
	}
	return Active{Mode: base, Source: FromBase}
}

// MinuteOf is minutes since midnight of "HH:MM" (malformed = -1: never
// matches).
func MinuteOf(s string) int {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

// EndMinuteOf is the first minute after a group's window ending at the
// "HH:MM" end (its end minute is its last; malformed = -1: never
// matches). Windows are compared half-open in these minutes.
func EndMinuteOf(s string) int {
	m := MinuteOf(s)
	if m < 0 {
		return m
	}
	return m + 1
}

// ForceDischargeAt is the force discharge running at now (inverter-local
// time), the time left in its window and its cut-off SoC:
// the running group must be a force discharge; it runs through its end
// minute.
func ForceDischargeAt(sched Schedule, now time.Time) (time.Duration, int, bool) {
	am := Running(sched, "", now)
	if !Discharges(am.Mode) || am.Group < 1 || am.Group > len(sched.Groups) {
		return 0, 0, false
	}
	g := sched.Groups[am.Group-1]
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	end := day.Add(time.Duration(EndMinuteOf(g.End)) * time.Minute)
	return end.Sub(now), g.FdSocPct, true
}

// day24 is the schedule's period: its windows repeat daily.
const day24 = 24 * time.Hour

// ForceChargeWithin reports whether a force charge runs within d of now
// (inverter-local time):
// some minute in [now, now + d] runs a force charge (the group deciding
// that minute, as Running resolves it). The schedule repeats daily,
// so a day's minutes cover any longer d.
func ForceChargeWithin(sched Schedule, now time.Time, d time.Duration) bool {
	if !sched.Enabled {
		return false
	}
	end := now.Add(min(d, day24))
	for t := now.Truncate(time.Minute); !t.After(end); t = t.Add(time.Minute) {
		if Running(sched, "", t).Mode == ForceCharge {
			return true
		}
	}
	return false
}
