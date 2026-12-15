package api

import (
	"foxesslocal/internal/platform"
	"foxesslocal/internal/siteclock"
)

// WithClockKeeping gives the server the clock syncer's state, for the
// "Clock keeping" check on /readyz and Setup (owner, 2026-12-04).
func WithClockKeeping(f func() siteclock.Status) ServerOption {
	return func(s *Server) { s.clockKeeping = f }
}

// checkClockKeepingList is the check in a list (none without a syncer).
func (s *Server) checkClockKeepingList() []Check {
	if s.clockKeeping == nil {
		return nil
	}
	return []Check{clockKeepingCheck(s.clockKeeping())}
}

// clockKeepingStamp is how the check writes a time (UTC, like the
// journal).
const clockKeepingStamp = "2006-01-02 15:04Z"

// clockKeepingCheck judges the automatic clock keeping: corrections
// held, or the last one failed, warn; otherwise the last correction.
func clockKeepingCheck(st siteclock.Status) Check {
	c := Check{ID: "clock_keeping", Title: "Clock keeping", Status: checkOK}
	switch {
	case st.Held != "" && st.HostUnsynced:
		c.Status, c.Detail = checkWarn, "corrections are held: "+st.Held
		c.Fix = "Check this machine's time synchronisation (" + platform.Get().ClockSync + "). foxess-local reads systemd-timesyncd's mark of a synchronised clock, else the kernel's NTP state; the log (" + platform.Get().AppLogs + ") says which it could not read."
	case st.Held != "":
		c.Status, c.Detail = checkWarn, "corrections are held: "+st.Held
		c.Fix = "See \"Clocks agree\": set the inverter's clock, or choose the right time zone."
	case st.Last != nil && st.Last.Kind == siteclock.EventFailed:
		c.Status, c.Detail = checkWarn, "the last correction, at "+st.Last.At.UTC().Format(clockKeepingStamp)+", failed: "+st.Last.Summary
		c.Fix = "It is tried again within the hour. If it keeps failing, see Activity (source clock-sync) and the log (" + platform.Get().AppLogs + ")."
	case st.Last != nil:
		c.Detail = "last corrected at " + st.Last.At.UTC().Format(clockKeepingStamp) + ": " + st.Last.Summary
	default:
		c.Detail = "no correction needed since " + st.Since.UTC().Format(clockKeepingStamp)
	}
	return c
}
