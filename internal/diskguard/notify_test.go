package diskguard

import (
	"testing"
	"time"
)

// TestNotifyDiskPressureThrottled: immediate checks run at most once
// a minute; the injected clock advances past the throttle.
func TestNotifyDiskPressureThrottled(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	f := &fakeStore{oldest: now.Add(-30 * 24 * time.Hour), free: 500 * mb, bytesPerHour: mb}
	var alerts []string
	g := newGuard(f, now, &alerts)
	g.NotifyDiskPressure()
	g.NotifyDiskPressure() // same instant: throttled
	if len(f.cutoffs) != 0 {
		t.Fatalf("cutoffs: got %d, want 0 (free space plentiful)", len(f.cutoffs))
	}
	// Prove the throttle: make the disk critical, notify twice at the
	// same instant — only one discard pass may run.
	f.free = 10 * mb
	now2 := now
	g.Now = func() time.Time { return now2 }
	g.NotifyDiskPressure()
	n := len(f.cutoffs)
	g.NotifyDiskPressure()
	if len(f.cutoffs) != n {
		t.Fatalf("second NotifyDiskPressure discarded again: %d -> %d (throttle broken)", n, len(f.cutoffs))
	}
	now2 = now.Add(61 * time.Second)
	g.NotifyDiskPressure() // past the minute: runs again
	if len(f.cutoffs) == n {
		t.Fatal("NotifyDiskPressure after a minute did not run")
	}
}
