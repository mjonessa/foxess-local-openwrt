package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"foxesslocal/internal/api"
)

func writeStatus(t *testing.T, path string, ts time.Time, result, detail string) {
	t.Helper()
	body := "ts=" + strconv.FormatInt(ts.Unix(), 10) + "\nresult=" + result + "\ndetail=" + detail + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestGateStatusCheck (F2): the readiness line from the gate check's
// status file — ok when the last check passed recently; a failure when
// it found rule loss; a warning when the check has stopped running;
// pending when there is no result yet (or the app cannot see the
// host's /run, in a container).
func TestGateStatusCheck(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	path := filepath.Join(t.TempDir(), "status")
	if c := gateStatusCheck(path, now); c.Status != api.CheckPending || c.ID != "gate" {
		t.Fatalf("no file: %+v", c)
	}
	writeStatus(t, path, now.Add(-4*time.Minute), "ok", "")
	if c := gateStatusCheck(path, now); c.Status != api.CheckOK {
		t.Fatalf("ok: %+v", c)
	}
	writeStatus(t, path, now.Add(-time.Minute), "rule-loss", "table ip foxess_gate missing")
	if c := gateStatusCheck(path, now); c.Status != api.CheckFail || c.Fix == "" {
		t.Fatalf("rule loss: %+v", c)
	}
	writeStatus(t, path, now.Add(-time.Hour), "ok", "")
	if c := gateStatusCheck(path, now); c.Status != api.CheckWarn {
		t.Fatalf("stale: %+v", c)
	}
	// DEF-012: the boot-time drop alone blocks the inverter — a warning
	// that says so, never "unfiltered"
	writeStatus(t, path, now.Add(-time.Minute), "not-applied", "the gate was not applied: the boot-time drop is still in place")
	if c := gateStatusCheck(path, now); c.Status != api.CheckWarn || !strings.Contains(c.Detail, "blocked") || strings.Contains(c.Detail, "unfiltered") || c.Fix == "" {
		t.Fatalf("not applied: %+v", c)
	}
}

// TestGateStatusCheckFailedRepair: a failed repair is a failure, and
// never claims the gate is back (Greptile, v0.10.0..9dc5486).
func TestGateStatusCheckFailedRepair(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	path := filepath.Join(t.TempDir(), "status")
	writeStatusRepairFailed(t, path, now.Add(-time.Minute), "not-applied", "the gate was not applied")
	if c := gateStatusCheck(path, now); c.Status != api.CheckFail || strings.Contains(c.Detail, "and applied it") || !strings.Contains(c.Detail, "failed") {
		t.Fatalf("not applied, apply failed: %+v", c)
	}
	writeStatusRepairFailed(t, path, now.Add(-time.Minute), "rule-loss", "table ip foxess_gate missing")
	if c := gateStatusCheck(path, now); c.Status != api.CheckFail || strings.Contains(c.Detail, "and re-applied") || !strings.Contains(c.Detail, "failed") {
		t.Fatalf("rule loss, re-apply failed: %+v", c)
	}
}

// writeStatusRepairFailed writes a check result whose repair failed.
func writeStatusRepairFailed(t *testing.T, path string, ts time.Time, result, detail string) {
	t.Helper()
	body := "ts=" + strconv.FormatInt(ts.Unix(), 10) + "\nresult=" + result + "\ndetail=" + detail + "\nreapply=failed\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestWatchGateFailedRepair: the notice says when the check could not
// put the gate back (Greptile, v0.10.0..9dc5486).
func TestWatchGateFailedRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "status")
		var mu sync.Mutex
		var got []api.SystemEvent
		publish := func(e api.SystemEvent) { mu.Lock(); got = append(got, e); mu.Unlock() }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { watchGateStatus(ctx, path, publish); close(done) }()
		synctest.Wait()
		writeStatusRepairFailed(t, path, time.Now(), "not-applied", "the gate was not applied")
		time.Sleep(gatePollEvery)
		synctest.Wait()
		writeStatusRepairFailed(t, path, time.Now().Add(time.Second), "rule-loss", "table ip foxess_gate missing")
		time.Sleep(gatePollEvery)
		synctest.Wait()
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 2 ||
			got[0].Detail != "the gate was not applied (applying it failed: the inverter is still blocked)" ||
			got[1].Detail != "table ip foxess_gate missing (re-applying the gate failed)" {
			t.Fatalf("published %+v", got)
		}
	})
}

// TestWatchGateNotApplied (DEF-012): a not-applied result is published
// as gate-not-applied, not as rule loss.
func TestWatchGateNotApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "status")
		var mu sync.Mutex
		var got []api.SystemEvent
		publish := func(e api.SystemEvent) { mu.Lock(); got = append(got, e); mu.Unlock() }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { watchGateStatus(ctx, path, publish); close(done) }()
		synctest.Wait()
		writeStatus(t, path, time.Now(), "not-applied", "the gate was not applied")
		time.Sleep(gatePollEvery)
		synctest.Wait()
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1 || got[0].Type != api.SystemGateNotApplied || got[0].Detail != "the gate was not applied (it has been applied now)" {
			t.Fatalf("published %+v", got)
		}
	})
}

// TestWatchGateStatus: each new rule-loss result is published once, as
// a gate-rule-loss system event; a passing check publishes nothing, and
// a result older than gateStaleAfter at start is not news.
func TestWatchGateStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "status")
		writeStatus(t, path, time.Now().Add(-time.Hour), "rule-loss", "old news")
		var mu sync.Mutex
		var got []api.SystemEvent
		publish := func(e api.SystemEvent) { mu.Lock(); got = append(got, e); mu.Unlock() }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { watchGateStatus(ctx, path, publish); close(done) }()
		synctest.Wait()
		time.Sleep(gatePollEvery)
		writeStatus(t, path, time.Now(), "rule-loss", "fwmark routing rule missing")
		time.Sleep(gatePollEvery)
		synctest.Wait()
		time.Sleep(gatePollEvery) // the same result again: not news
		writeStatus(t, path, time.Now(), "ok", "")
		time.Sleep(gatePollEvery)
		synctest.Wait()
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1 || got[0].Type != api.SystemGateRuleLoss || got[0].Detail != "fwmark routing rule missing (the gate was re-applied)" {
			t.Fatalf("published %+v", got)
		}
	})
}

// TestNoInverter (D-031): gate.env with an empty INVERTER_IP is an
// install without an inverter (--no-inverter); a missing file (a
// container, --app-only) or an address is not.
func TestNoInverter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gate.env")
	if noInverter(path) {
		t.Fatal("missing gate.env counted as no inverter")
	}
	for body, want := range map[string]bool{
		"# comment\nINVERTER_IP=\nINVERTER_MAC=\nTPROXY_PORT=14431\n": true,
		"INVERTER_IP=192.0.2.10\nINVERTER_MAC=\n":                     false,
		"INVERTER_IP=\nINVERTER_IP=192.0.2.10\n":                      false, // the last one wins, as in the scripts
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := noInverter(path); got != want {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
	if c := gateIdleCheck(); c.ID != "gate" || c.Status != api.CheckPending || c.Detail == "" {
		t.Fatalf("idle gate: %+v", c)
	}
}
