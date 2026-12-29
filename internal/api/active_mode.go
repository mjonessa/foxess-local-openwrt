package api

import (
	"time"

	"foxesslocal/internal/schedule"
)

// ActiveMode is the work mode the inverter runs now, and why.
type ActiveMode = schedule.Active

// activeModeNow is the running mode on the inverter's wall time; nil
// while that time is unknown (no fresh clock reading, no site zone).
func (s *Server) activeModeNow(sched Schedule, base string) *ActiveMode {
	now, ok := s.wallNow()
	if !ok {
		return nil
	}
	am := schedule.Running(sched, base, now)
	return &am
}

// ForceDischargeNow reports the force discharge the inverter is running
// now, for the battery forecast (owner, 2026-11-20): the time left in its
// window and its cut-off SoC. ok is false outside one, or while the
// inverter's wall time or the schedule is unknown.
func (s *Server) ForceDischargeNow() (left time.Duration, cutoffPct int, ok bool) {
	st, err := s.st.QueryState()
	if err != nil {
		return 0, 0, false
	}
	now, known := s.wallNow()
	if !known {
		return 0, 0, false
	}
	cfg := s.scanConfigRegs(st.SchedTS)
	return schedule.ForceDischargeAt(scheduleOf(st.Schedule, cfg.schedOn), now)
}

// ForceChargeWithin reports whether a force charge runs within d from
// now (the inverter's wall time), for the battery forecast (owner,
// 2026-11-22): no forecast-low alert while one comes before the
// expected breach. False while the wall time or the schedule is unknown.
func (s *Server) ForceChargeWithin(d time.Duration) bool {
	st, err := s.st.QueryState()
	if err != nil {
		return false
	}
	now, known := s.wallNow()
	if !known {
		return false
	}
	cfg := s.scanConfigRegs(st.SchedTS)
	return schedule.ForceChargeWithin(scheduleOf(st.Schedule, cfg.schedOn), now, d)
}
