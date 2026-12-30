package api

import (
	"strings"
	"testing"
	"time"

	"foxesslocal/internal/siteclock"
)

// TestClockKeepingCheck (owner, 2026-12-04): held corrections, or a
// last correction that failed, warn on /readyz and Setup (they went
// unnoticed for weeks); otherwise the last correction is shown.
func TestClockKeepingCheck(t *testing.T) {
	at := time.Date(2026, 12, 4, 2, 51, 0, 0, time.UTC)
	setTo := "set to 13:51:00"
	for _, c := range []struct {
		name         string
		st           siteclock.Status
		status, want string
		fix          bool
	}{
		{"nothing yet", siteclock.Status{Since: at.Add(-time.Hour)}, checkOK, "no correction needed since 2026-12-04 01:51Z", false},
		{"host held", siteclock.Status{Held: "52 s ahead: not corrected (no NTP)", HostUnsynced: true}, checkWarn, "52 s ahead", true},
		{"other held", siteclock.Status{Held: "11 h ahead: not corrected automatically"}, checkWarn, "11 h ahead", true},
		{"corrected", siteclock.Status{Last: &siteclock.Event{At: at, Kind: siteclock.EventCorrected, Summary: setTo}}, checkOK, "2026-12-04 02:51Z: set to 13:51:00", false},
		{"landed", siteclock.Status{
			Last:    &siteclock.Event{At: at, Kind: siteclock.EventCorrected, Summary: setTo},
			Landing: &siteclock.Landing{At: at, Aimed: -2500 * time.Millisecond, Landed: -2530 * time.Millisecond},
		}, checkOK, "set to 13:51:00; it landed 30 ms behind its aim", false},
		{"store held", siteclock.Status{Held: "the last clock write could not be read", StoreUnread: true}, checkWarn, "could not be read", true},
		{"run kept", siteclock.Status{Since: at.Add(-time.Hour), Lead: siteclock.Lead{Dir: 1, Streak: 3}}, checkOK, "the clock has run ahead for 3 corrections in a row", false},
		{"run of one", siteclock.Status{Since: at.Add(-time.Hour), Lead: siteclock.Lead{Dir: -1, Streak: 1}}, checkOK, "the last correction was for a clock running behind", false},
		// The planned landing precedes the echo that stamps Last.At: the
		// normal round trip, which used to hide the measurement (Greptile,
		// 2026-12-16).
		{"landed after the echo", siteclock.Status{
			Last:    &siteclock.Event{At: at, Kind: siteclock.EventCorrected, Summary: setTo},
			Landing: &siteclock.Landing{At: at.Add(-10 * time.Millisecond), Aimed: -2500 * time.Millisecond, Landed: -2530 * time.Millisecond},
		}, checkOK, "set to 13:51:00; it landed 30 ms behind its aim", false},
		{"failed", siteclock.Status{Last: &siteclock.Event{At: at, Kind: siteclock.EventFailed, Summary: "failed: budget"}}, checkWarn, "failed: budget", true},
	} {
		got := clockKeepingCheck(c.st)
		if got.ID != "clock_keeping" || got.Status != c.status || !strings.Contains(got.Detail, c.want) || (got.Fix != "") != c.fix {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// TestClockKeepingListed: with the syncer wired, /readyz and Setup list
// the check (no syncer, no check).
func TestClockKeepingListed(t *testing.T) {
	h := newHarness(t)
	has := func(cs []Check) bool {
		for _, c := range cs {
			if c.ID == "clock_keeping" {
				return true
			}
		}
		return false
	}
	if cs, err := h.srv.readiness(); err != nil || has(cs) {
		t.Fatalf("listed without a syncer: %v", err)
	}
	h.srv.clockKeeping = func() siteclock.Status { return siteclock.Status{Held: "held", HostUnsynced: true} }
	cs, err := h.srv.readiness()
	if err != nil || !has(cs) {
		t.Fatalf("readiness: %+v %v", cs, err)
	}
	if !has(h.srv.setupChecks(State{})) {
		t.Fatal("not in the setup checks")
	}
}
