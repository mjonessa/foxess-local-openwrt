package api

import (
	"fmt"
	"time"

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
		if l := st.Landing; l != nil {
			c.Detail += "; it landed " + landingText(l.Landed-l.Aimed) + " its aim"
		}
	default:
		c.Detail = "no correction needed since " + st.Since.UTC().Format(clockKeepingStamp)
	}
	return c
}

// landingText says how far a clock write landed from its aim: "30 ms
// behind", "1.2 s ahead of", "on".
func landingText(e time.Duration) string {
	way := "ahead of"
	if e < 0 {
		way = "behind"
	}
	switch a := e.Abs(); {
	case a < time.Millisecond:
		return "on"
	case a < time.Second:
		return fmt.Sprintf("%d ms %s", a.Milliseconds(), way)
	default:
		return fmt.Sprintf("%.1f s %s", a.Seconds(), way)
	}
}
