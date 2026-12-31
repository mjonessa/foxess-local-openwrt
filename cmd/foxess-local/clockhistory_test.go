package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"foxesslocal/internal/config"
	"foxesslocal/internal/settings"
	"foxesslocal/internal/siteclock"
	"foxesslocal/internal/store"
)

// clockProcess is one run of the app as far as the clock keeping goes:
// the store at path, opened anew, and a syncer whose writes land.
func clockProcess(t *testing.T, path string, now *time.Time) (*handle, *siteclock.Syncer) {
	t.Helper()
	clk := func() time.Time { return *now }
	st, err := store.Open(path, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	set, err := settings.New(st, &config.Config{}, clk)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.Set(settings.KeySiteTimeZone, "Australia/Melbourne", "installer"); err != nil {
		t.Fatal(err)
	}
	h := &handle{st: st, set: set, clk: clk, clockTrack: &siteclock.Tracker{}}
	s := h.clockSyncer()
	s.HostSync = func() (bool, string) { return true, "" }
	s.Online = func() bool { return true }
	s.Set = func(context.Context, [6]int) error { return nil }
	s.Sleep = func(context.Context, time.Duration) bool { return true }
	return h, s
}

// readClock records a reading of an inverter clock 8 s ahead of the
// site's time: past the default tolerance.
func readClock(h *handle, now time.Time) {
	w := siteclock.Wall(h.siteZone(), now.Add(8*time.Second))
	vals := make([]uint16, len(w))
	for i, v := range w {
		vals[i] = uint16(v) //nolint:gosec // G115: calendar fields fit uint16
	}
	h.st.RecordRegisters(now, siteclock.RegClock, vals)
	h.st.Flush()
}

// TestClockRunSurvivesAnUpdate (owner, 2026-12-30): the run of
// corrections the same way goes on after the process is replaced, so
// the next correction leads the drift.
func TestClockRunSurvivesAnUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)

	h, s := clockProcess(t, path, &now)
	readClock(h, now)
	s.Tick(t.Context())
	if got := s.Status().Lead; got != (siteclock.Lead{Dir: 1, Streak: 1}) {
		t.Fatalf("run after the first correction: %+v", got)
	}
	if err := h.st.Close(); err != nil {
		t.Fatal(err)
	}

	now = now.Add(25 * time.Hour)
	h, s = clockProcess(t, path, &now)
	readClock(h, now)
	s.Tick(t.Context())
	st := s.Status()
	if st.Lead != (siteclock.Lead{Dir: 1, Streak: 2}) || st.Last == nil || !strings.Contains(st.Last.Summary, "2nd correction ahead in a row") {
		t.Fatalf("after the update: run %+v, last %+v", st.Lead, st.Last)
	}
}

// TestClockReadingsSurviveAnUpdate (owner, 2026-12-30): the readings
// behind the sub-second estimate are kept, so the estimate and the
// drift do not restart from nothing after an update.
func TestClockReadingsSurviveAnUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)

	h, _ := clockProcess(t, path, &now)
	zone := h.siteZone()
	t0 := now.Add(-2 * time.Hour)
	for i := range 24 {
		sent := t0.Add(time.Duration(i)*siteclock.ReadPeriod + 100*time.Millisecond)
		off := 2400*time.Millisecond + time.Duration(1.8*float64(time.Second)*float64(sent.Sub(t0).Hours())/24)
		h.clockTrack.Add(siteclock.Sample{RTC: siteclock.Wall(zone, sent.Add(off).Truncate(time.Second)), Sent: sent, Answered: sent.Add(31 * time.Millisecond)})
	}
	h.saveClockReadings()
	if err := h.st.Close(); err != nil {
		t.Fatal(err)
	}

	now = now.Add(10 * time.Minute)
	h, _ = clockProcess(t, path, &now)
	h.restoreClockState()
	if got := len(h.clockTrack.Keep()); got != 24 {
		t.Fatalf("restored %d readings, want 24", got)
	}
}

// TestClockHourSurvivesAnUpdate: the last write comes back from the
// store, so a new process does not write again within the hour.
func TestClockHourSurvivesAnUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)

	h, s := clockProcess(t, path, &now)
	readClock(h, now)
	s.Tick(t.Context())
	first := s.Status().Last
	if first == nil {
		t.Fatal("no first correction")
	}
	if err := h.st.Close(); err != nil {
		t.Fatal(err)
	}

	now = now.Add(30 * time.Minute)
	h, s = clockProcess(t, path, &now)
	readClock(h, now)
	s.Tick(t.Context())
	if st := s.Status(); st.Last == nil || !st.Last.At.Equal(first.At) || st.Last.Summary != first.Summary || st.Lead.Streak != 1 {
		t.Fatalf("within the hour of %+v: last %+v, run %+v", first, st.Last, st.Lead)
	}
}

// TestClockReadingsKeptByShutdown: the app itself saves the readings as
// it stops and restores them as it starts. The kept set is used once:
// after a crash it would be from before any write made since.
func TestClockReadingsKeptByShutdown(t *testing.T) {
	stubListener(t, func(ctx context.Context) error { <-ctx.Done(); return nil })
	cfgPath, _ := runCmdTestConfig(t)
	start := func() *handle {
		cfg, err := config.Load(cfgPath)
		require.NoError(t, err)
		h, err := run(cfg, withGateLib(t.TempDir()))
		require.NoError(t, err)
		h.Start(t.Context())
		h.ServeHTTP()
		return h
	}
	h := start()
	sent := h.clk().Add(-time.Minute)
	h.clockTrack.Add(siteclock.Sample{RTC: siteclock.Wall(time.UTC, sent), Sent: sent, Answered: sent.Add(30 * time.Millisecond)})
	require.NoError(t, h.Shutdown(context.WithoutCancel(t.Context())))

	h = start()
	t.Cleanup(func() { _ = h.Shutdown(context.WithoutCancel(t.Context())) })
	require.Len(t, h.clockTrack.Keep(), 1, "the readings did not survive the restart")
	_, ok, err := h.st.Setting(clockReadingsKey)
	require.NoError(t, err)
	require.False(t, ok, "the kept readings are still there for a start after a crash")
}

// TestClockDamagedLastWrite: the kept last write cannot be decoded. When
// it was is not known, so the hourly limit counts from now; the next
// correction then replaces the damaged value.
func TestClockDamagedLastWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	h, s := clockProcess(t, path, &now)
	require.NoError(t, h.st.SetSetting(clockLastKey, `{"at":"2026-`))
	tick := func() {
		now = now.Add(time.Minute)
		readClock(h, now)
		s.Tick(t.Context())
	}
	tick()
	tick()
	require.Nil(t, s.Status().Last, "corrected within the hour of a write it cannot date")
	now = now.Add(time.Hour)
	tick()
	require.NotNil(t, s.Status().Last, "never corrects again")
	_, ok, err := h.loadClockLast()
	require.NoError(t, err)
	require.True(t, ok)
	v, _, err := h.st.Setting(clockLastKey)
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(v)), "still damaged: %s", v)
}
