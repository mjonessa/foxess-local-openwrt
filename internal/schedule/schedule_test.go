package schedule

import (
	"testing"
	"time"
)

// Window times, as the tests use them.
const (
	feedIn     = "feed-in" // a mode the rules treat like any other
	hhmmZero   = "00:00"
	hhmmDayEnd = "23:59"
	tm1102     = "11:02"
	tm1200     = "12:00"
	tm1230     = "12:30"
	tm1358     = "13:58"
	tm1530     = "15:30"
	tm1500     = "15:00"
	tm1750     = "17:50"
	tm2000     = "20:00"
)

// ownerSchedule is the owner's table (2026-11-20).
func ownerSchedule() Schedule {
	g := func(i int) Group {
		return Group{Index: i, Start: hhmmZero, End: hhmmZero, WorkMode: SelfUse, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10}
	}
	s := Schedule{Enabled: true, Groups: []Group{g(1), g(2), g(3), g(4), g(5), g(6), g(7), g(8)}}
	s.Groups[1] = Group{Index: 2, Enabled: true, Start: tm1102, End: tm1358, WorkMode: ForceCharge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 81, FdPwrW: 10500}
	s.Groups[3] = Group{Index: 4, Enabled: true, Start: tm1750, End: tm2000, WorkMode: ForceDischarge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 10076}
	s.Groups[5] = Group{Index: 6, Enabled: true, Start: hhmmZero, End: hhmmDayEnd, WorkMode: SelfUse, MaxSocPct: 100, MinSocOnGridPct: 11, FdSocPct: 10}
	return s
}

// TestActive: with the scheduler on, the first enabled group (by
// index) whose window holds the time decides the mode — the KH's
// "default work mode" is itself an all-day group (profile §5), and the
// 2026-11-17 force charge (group 1) ran inside the all-day group 3; with
// the scheduler off, or no group covering the time, the base work mode
// (41000) applies. A group's end minute is its last: on 2026-12-04 the
// force charges 11:02–11:59 and 12:00–12:29 ran through 11:59 and 12:29
// with no self-use minute between them, and the all-day group is
// 00:00–23:59.
func TestActive(t *testing.T) {
	groups := []Group{
		{Index: 1, Enabled: true, Start: "11:02", End: "13:58", WorkMode: ForceCharge},
		{Index: 2, Enabled: true, Start: "17:50", End: "20:30", WorkMode: ForceDischarge},
		{Index: 3, Enabled: true, Start: "00:00", End: "23:59", WorkMode: SelfUse},
		{Index: 4, Enabled: false, Start: "00:00", End: "23:59", WorkMode: feedIn},
	}
	at := func(hm string) time.Time {
		tm, _ := time.Parse("15:04", hm)
		return time.Date(2026, 11, 17, tm.Hour(), tm.Minute(), 30, 0, time.Local)
	}
	cases := []struct {
		name   string
		sched  Schedule
		now    time.Time
		mode   string
		source string
		group  int
	}{
		{"all-day group", Schedule{Enabled: true, Groups: groups}, at("09:00"), SelfUse, FromSchedule, 3},
		{"force charge wins", Schedule{Enabled: true, Groups: groups}, at("12:00"), ForceCharge, FromSchedule, 1},
		{"the end minute runs", Schedule{Enabled: true, Groups: groups}, at("13:58"), ForceCharge, FromSchedule, 1},
		{"after the end", Schedule{Enabled: true, Groups: groups}, at("13:59"), SelfUse, FromSchedule, 3},
		{"the last minute", Schedule{Enabled: true, Groups: groups}, at("23:59"), SelfUse, FromSchedule, 3},
		{"scheduler off", Schedule{Enabled: false, Groups: groups}, at("12:00"), feedIn, FromBase, 0},
	}
	for _, c := range cases {
		got := Running(c.sched, feedIn, c.now)
		if got.Mode != c.mode || got.Source != c.source || got.Group != c.group {
			t.Errorf("%s: %+v, want %s/%s/%d", c.name, got, c.mode, c.source, c.group)
		}
	}
}

// TestForceDischargeAt (owner, 2026-11-20): the battery forecast needs
// the force discharge running now — the time left in its window and its
// cut-off SoC — and nothing outside one.
func TestForceDischargeAt(t *testing.T) {
	sched := Schedule{Enabled: true, Groups: []Group{
		{Index: 1, Enabled: true, Start: "11:02", End: "13:58", WorkMode: ForceCharge, FdSocPct: 80},
		{Index: 2, Enabled: true, Start: "17:50", End: "19:45", WorkMode: ForceDischarge, FdSocPct: 50},
		{Index: 3, Enabled: true, Start: hhmmZero, End: hhmmDayEnd, WorkMode: SelfUse},
	}}
	at := func(h, m, s int) time.Time { return time.Date(2026, 11, 20, h, m, s, 0, time.UTC) }
	left, cut, ok := ForceDischargeAt(sched, at(18, 30, 30))
	if !ok || left != time.Hour+15*time.Minute+30*time.Second || cut != 50 {
		t.Fatalf("18:30:30: left %v cut-off %d ok %v, want 1h15m30s 50 true", left, cut, ok)
	}
	// the end minute is the window's last: it ends at 19:46:00
	if left, _, ok := ForceDischargeAt(sched, at(19, 45, 20)); !ok || left != 40*time.Second {
		t.Fatalf("19:45:20: left %v ok %v, want 40s true", left, ok)
	}
	for _, tm := range []time.Time{at(19, 46, 0), at(12, 0, 0), at(9, 0, 0)} {
		if _, _, ok := ForceDischargeAt(sched, tm); ok {
			t.Errorf("%s: a force discharge reported", tm.Format("15:04"))
		}
	}
	sched.Enabled = false
	if _, _, ok := ForceDischargeAt(sched, at(18, 30, 0)); ok {
		t.Error("scheduler off: a force discharge reported")
	}
}

// TestForceChargeWithin (owner, 2026-11-22): the battery forecast stays
// quiet when a force charge will run before the forecast breach — an
// enabled force-charge window, the one running at that minute (the
// first enabled group by index), within [now, now + d]; across midnight
// too.
func TestForceChargeWithin(t *testing.T) {
	sched := Schedule{Enabled: true, Groups: []Group{
		{Index: 1, Enabled: true, Start: tm1102, End: tm1358, WorkMode: ForceCharge},
		{Index: 2, Enabled: true, Start: "01:00", End: "02:00", WorkMode: ForceCharge},
		{Index: 3, Enabled: false, Start: "16:30", End: "17:30", WorkMode: ForceCharge},
		{Index: 4, Enabled: true, Start: hhmmZero, End: hhmmDayEnd, WorkMode: SelfUse},
	}}
	at := func(h, m int) time.Time { return time.Date(2026, 11, 22, h, m, 30, 0, time.UTC) }
	cases := []struct {
		name string
		now  time.Time
		d    time.Duration
		want bool
	}{
		{"reaches the start", at(9, 0), 2*time.Hour + 2*time.Minute, true},
		{"ends before it", at(9, 0), 2 * time.Hour, false},
		{"inside one", at(12, 0), 0, true},
		{"its end minute", at(13, 58), 0, true},
		{"after its end", at(13, 59), 3 * time.Hour, false},
		{"disabled group", at(16, 0), 3 * time.Hour, false},
		{"across midnight", at(23, 0), 2 * time.Hour, true},
	}
	for _, c := range cases {
		if got := ForceChargeWithin(sched, c.now, c.d); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	sched.Enabled = false
	if ForceChargeWithin(sched, at(9, 0), 6*time.Hour) {
		t.Error("scheduler off: a force charge reported")
	}
}

// TestPlanOverride (D-029): the window lies inside or beside every
// group it meets (cut short where one begins inside it, or ends first
// around its start), in the lowest free group below each group it lies
// inside; the owner's groups never move.
func TestPlanOverride(t *testing.T) {
	m := MinuteOf
	busy1 := ownerSchedule()
	busy1.Groups[0] = Group{Index: 1, Enabled: true, Start: "06:00", End: "07:00", WorkMode: feedIn, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10}
	renewing := ownerSchedule()
	renewing.Groups[0] = Group{Index: 1, Enabled: true, Start: tm1500, End: tm1530, WorkMode: ForceDischarge, MaxSocPct: 100, MinSocOnGridPct: 11, FdSocPct: 30, FdPwrW: 5000}
	off := ownerSchedule()
	off.Enabled = false
	cases := []struct {
		name     string
		sched    Schedule
		lo, hi   string
		own      int
		group    int
		end      string
		base     int
		wantCode string
	}{
		{"inside the default", ownerSchedule(), tm1500, tm1530, 0, 1, tm1530, 6, ""},
		{"cut where a window begins", ownerSchedule(), "17:40", "18:10", 0, 1, tm1750, 6, ""},
		{"inside a force window", ownerSchedule(), tm1200, tm1230, 0, 1, tm1230, 2, ""},
		{"cut where the window around it ends", ownerSchedule(), "13:50", "14:20", 0, 1, "13:59", 2, ""}, // 13:58 is its last minute
		{"no free group before the window around it", busy1, tm1200, tm1230, 0, 0, "", 0, "override_no_group"},
		{"a renewal keeps its group", renewing, tm1500, "16:00", 1, 1, "16:00", 6, ""},
		{"below the default when group 1 is taken", busy1, tm1500, tm1530, 0, 3, tm1530, 6, ""},
		{"scheduler off", off, tm1500, tm1530, 0, 0, "", 0, "override_unavailable"},
	}
	for _, c := range cases {
		plan, p := PlanOverride(c.sched, m(c.lo), m(c.hi), c.own)
		if c.wantCode != "" {
			if p == nil || p.NoGroup != (c.wantCode == "override_no_group") {
				t.Errorf("%s: refusal %+v, want %s", c.name, p, c.wantCode)
			}
			continue
		}
		if p != nil {
			t.Errorf("%s: refusal %+v", c.name, p)
			continue
		}
		if plan.Group != c.group || plan.End != m(c.end) || plan.Base.Index != c.base {
			t.Errorf("%s: group %d end %d base %d, want %d %s %d", c.name, plan.Group, plan.End, plan.Base.Index, c.group, c.end, c.base)
		}
	}
}
