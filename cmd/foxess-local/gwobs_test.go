package main

import (
	"testing"
	"time"

	"foxesslocal/internal/api"
	"foxesslocal/internal/gateway"
	"foxesslocal/internal/siteclock"
)

// TestGwObsReadsPublishNothing: reads change no configuration — an
// acked read (poll or installer probe) publishes no config event, and a
// failed poll raises no system alert (the poller retries next tick; an
// outage must not storm the event feed). A failed installer probe still
// alerts.
func TestGwObsReadsPublishNothing(t *testing.T) {
	h := &handle{bus: api.NewBus()}
	sub := h.bus.Subscribe()
	defer sub.Close()
	busLen := func(*api.Bus) int {
		n := 0
		for {
			select {
			case <-sub.Events():
				n++
			default:
				return n
			}
		}
	}
	h.gwObs(gateway.Result{ID: "p1", Kind: gateway.KindRead, Origin: gateway.OriginPoll, Status: gateway.StatusAcked})
	h.gwObs(gateway.Result{ID: "p2", Kind: gateway.KindRead, Origin: gateway.OriginPoll, Status: gateway.StatusFailed, Detail: "no response"})
	h.gwObs(gateway.Result{ID: "r1", Kind: gateway.KindRead, Origin: "api", Status: gateway.StatusAcked})
	if n := busLen(h.bus); n != 0 {
		t.Fatalf("reads published %d events, want 0", n)
	}
	h.gwObs(gateway.Result{ID: "r2", Kind: gateway.KindRead, Origin: "api", Status: gateway.StatusFailed, Detail: "modbus exception 2"})
	if n := busLen(h.bus); n != 1 {
		t.Fatalf("a failed probe published %d events, want 1 alert", n)
	}
	// nor does a schedule write refused because the schedule had changed
	// (D-039): its sender is told, and nothing is wrong
	h.gwObs(gateway.Result{ID: "s1", Kind: gateway.KindSchedule, Status: gateway.StatusFailed, Conflict: true, Detail: "changed"})
	if n := busLen(h.bus); n != 0 {
		t.Fatalf("a refused stale write published %d events, want 0", n)
	}
}

// TestGwObsClockWriteResetsEstimate (owner, 2026-12-04): a clock write
// — the syncer's or POST /clock/set, acked or not (a failed or expired
// one may have landed) — drops the clock readings taken before it: they
// describe the clock as it was. A refused-before-sending write never
// reaches the observer.
func TestGwObsClockWriteResetsEstimate(t *testing.T) {
	for _, st := range []gateway.Status{gateway.StatusAcked, gateway.StatusFailed, gateway.StatusExpired} {
		now := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
		h := &handle{bus: api.NewBus(), clk: func() time.Time { return now }, clockTrack: &siteclock.Tracker{}}
		h.clockTrack.Add(siteclock.Sample{Sent: now.Add(-time.Minute), Answered: now.Add(-time.Minute + 30*time.Millisecond)})
		h.gwObs(gateway.Result{ID: "r1", Kind: gateway.KindRead, Origin: gateway.OriginPoll, Status: gateway.StatusAcked})
		if n := len(h.clockTrack.Samples()); n != 1 {
			t.Fatalf("a read dropped the readings (%d left)", n)
		}
		if st == gateway.StatusAcked {
			h.gwObs(gateway.Result{ID: "c1", Kind: gateway.KindClock, Status: st})
		} else {
			h.clockWriteDone(gateway.Result{ID: "c1", Kind: gateway.KindClock, Status: st}) // gwObs's first step
		}
		if n := len(h.clockTrack.Samples()); n != 0 {
			t.Fatalf("%s clock write: %d readings kept", st, n)
		}
	}
}
