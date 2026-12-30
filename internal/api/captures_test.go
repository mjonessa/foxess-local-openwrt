package api

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"foxesslocal/internal/forward"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/wincap"
)

const pathCaptures = "/api/v1/captures"

// TestMaintenanceCapture (owner, 2026-11-18): a window opened with
// "capture" records its traffic; the captures are listed, downloaded
// (.tar.gz) and deleted by an installer; an unknown id is 404.
func TestMaintenanceCapture(t *testing.T) {
	h := newHarness(t)
	clk := time.Date(2026, 11, 18, 2, 0, 0, 0, time.UTC)
	c := wincap.New(t.TempDir(), 1<<20, func() time.Time { return clk }, "test")
	h.srv.captures = c

	rec := h.do(t, httpPost, pathMaintenance, RoleInstaller, map[string]any{durationField: windowDuration, captureField: true})
	if rec.Code != http.StatusOK || !c.Active() {
		t.Fatalf("open with capture: %d %s, active %v", rec.Code, rec.Body.String(), c.Active())
	}
	var view struct {
		Capturing bool `json:"capturing"`
	}
	decode(t, h.do(t, httpGet, pathMaintenance, RoleReadOnly, nil), &view)
	if !view.Capturing {
		t.Fatal("the window view does not say it is capturing")
	}
	c.Chunk("c1", true, []byte{0xa5})
	c.Stop()

	var list struct {
		Items []wincap.Info `json:"items"`
	}
	decode(t, h.do(t, httpGet, pathCaptures, RoleInstaller, nil), &list)
	if len(list.Items) != 1 || list.Items[0].Bytes != 1 {
		t.Fatalf("list %+v", list)
	}
	id := list.Items[0].ID
	rec = h.do(t, httpGet, pathCaptures+"/"+id, RoleInstaller, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != contentTypeGzip || rec.Body.Len() == 0 {
		t.Fatalf("download: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := h.do(t, httpGet, pathCaptures, RoleExpert, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expert list: %d", rec.Code)
	}
	if rec := h.do(t, httpGet, pathCaptures+"/..%2Fetc", RoleInstaller, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("bad id: %d", rec.Code)
	}
	if rec := h.do(t, httpDelete, pathCaptures+"/"+id, RoleInstaller, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	decode(t, h.do(t, httpGet, pathCaptures, RoleInstaller, nil), &list)
	if len(list.Items) != 0 {
		t.Fatalf("after delete: %+v", list)
	}
}

// openCaptureWindow opens a window asking for recording; both window
// endpoints accept {"duration", "capture"}.
func openCaptureWindow(t *testing.T, h *harness, path, duration string) {
	t.Helper()
	rr := h.do(t, httpPost, path, RoleInstaller,
		map[string]any{durationField: duration, captureField: true})
	if rr.Code != http.StatusOK {
		t.Fatalf("open %s: %d %s", path, rr.Code, rr.Body.String())
	}
}

// startCaptureSweep runs the tick sweep for the duration of t.
func startCaptureSweep(t *testing.T, h *harness) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go h.srv.RunCaptureSweep(ctx)
}

// TestCaptureSweepTickStopsExpiredWindow: a window's recording ends at
// its deadline even with no endpoint read (the tick sweep).
func TestCaptureSweepTickStopsExpiredWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarnessCap(t)
		startCaptureSweep(t, h)
		openCaptureWindow(t, h, "/api/v1/synthetic-ack", "1s")
		if !h.cap.Active() {
			t.Fatal("the window did not start recording")
		}
		// The window expires and nothing reads either endpoint: the
		// tick sweep must end the recording anyway.
		h.clk.advance(2 * time.Second)
		time.Sleep(captureSweepPeriod)
		synctest.Wait()
		if h.cap.Active() {
			t.Fatal("an expired window kept recording with no reader")
		}
	})
}

// TestCaptureSweepTickRespectsOtherClaim: a window that still wants the
// recording keeps the shared capturer running past another's deadline,
// and closing the last claiming window ends it.
func TestCaptureSweepTickRespectsOtherClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarnessCap(t)
		startCaptureSweep(t, h)
		openCaptureWindow(t, h, pathMaintenance, windowDuration)
		openCaptureWindow(t, h, "/api/v1/synthetic-ack", "1s")
		h.clk.advance(2 * time.Second)
		time.Sleep(captureSweepPeriod)
		synctest.Wait()
		if !h.cap.Active() {
			t.Fatal("the sweep cut the maintenance recording while it still wants it")
		}
		if rr := h.do(t, httpDelete, pathMaintenance, RoleInstaller, nil); rr.Code != http.StatusOK {
			t.Fatalf("close maint: %d %s", rr.Code, rr.Body.String())
		}
		if h.cap.Active() {
			t.Fatal("closing the last claiming window left the capture running")
		}
	})
}

// TestReopenAfterExpiryDropsStaleClaim: an expired window's recording
// claim must not survive into a reopened window: capture:false on the
// reopen records nothing, while a still-active window's claim survives.
func TestReopenAfterExpiryDropsStaleClaim(t *testing.T) {
	h := newHarnessCap(t)
	openCaptureWindow(t, h, "/api/v1/synthetic-ack", "1s")
	if !h.cap.Active() {
		t.Fatal("the window did not start recording")
	}
	h.clk.advance(2 * time.Second) // expired; no read yet
	rr := h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller,
		map[string]any{durationField: "1s"})
	if rr.Code != http.StatusOK {
		t.Fatalf("reopen: %d %s", rr.Code, rr.Body.String())
	}
	var view struct {
		Capturing bool `json:"capturing"`
	}
	decode(t, h.do(t, httpGet, "/api/v1/synthetic-ack", RoleReadOnly, nil), &view)
	if view.Capturing {
		t.Fatal("the reopened window reports capturing without a request")
	}
	if h.cap.Active() {
		t.Fatal("an expired window's claim survived the reopen")
	}
	// A still-active window's claim survives a reopen without capture.
	openCaptureWindow(t, h, pathMaintenance, windowDuration)
	rr = h.do(t, httpPost, pathMaintenance, RoleInstaller,
		map[string]any{durationField: windowDuration})
	if rr.Code != http.StatusOK {
		t.Fatalf("re-arm: %d %s", rr.Code, rr.Body.String())
	}
	if !h.cap.Active() {
		t.Fatal("re-arming without capture cut a live recording")
	}
}

// newRealMaintHarness swaps a real forward.Maintenance onto the harness's
// virtual clock: the fake never expires, and the reap-lag repro needs the
// machine's own state-based Active().
func newRealMaintHarness(t *testing.T) (*harness, *forward.Maintenance) {
	t.Helper()
	h := newHarnessCap(t)
	m := forward.NewMaintenance(h.st, h.clk.get,
		func() policy.ForwardMode { return policy.ModeOff },
		func(string, string) {})
	h.srv.maint = m
	return h, m
}

// startMaintRun runs the machine's expiry loop for the rest of the
// synctest bubble. Run checks for expiry once before its first tick;
// waiting for that check here keeps a late-scheduled goroutine from
// making it after the test has advanced the clock, which would reap the
// window with no tick.
func startMaintRun(ctx context.Context, m *forward.Maintenance) {
	go m.Run(ctx)
	synctest.Wait()
}

// advanceIntoReapLag moves the clock past a 1 s window's deadline while
// the machine, which has not ticked, still reports it active.
func advanceIntoReapLag(t *testing.T, h *harness, m *forward.Maintenance) {
	t.Helper()
	h.clk.advance(1500 * time.Millisecond)
	if !m.Active() {
		t.Fatal("the machine reaped before the reopen; the gap is not exercised")
	}
}

// TestMaintReopenInExpiryGapDropsClaim: the maintenance machine flips
// Active() only on its expiry tick, so a capture-less reopen landing
// inside the reap lag must still drop the stale claim (the residual half
// of the "recording survives reopening" P2).
func TestMaintReopenInExpiryGapDropsClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, m := newRealMaintHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		startMaintRun(ctx, m)
		openCaptureWindow(t, h, pathMaintenance, "1s")
		if !h.cap.Active() {
			t.Fatal("the window did not start recording")
		}
		// Past the deadline, inside the reap lag: the machine's
		// state-based Active() still reports true until its tick runs.
		advanceIntoReapLag(t, h, m)
		rr := h.do(t, httpPost, pathMaintenance, RoleInstaller,
			map[string]any{durationField: windowDuration})
		if rr.Code != http.StatusOK {
			t.Fatalf("reopen: %d %s", rr.Code, rr.Body.String())
		}
		var view struct {
			Capturing bool `json:"capturing"`
		}
		decode(t, h.do(t, httpGet, pathMaintenance, RoleReadOnly, nil), &view)
		if view.Capturing || h.cap.Active() {
			t.Fatal("a capture-less reopen in the reap lag kept recording")
		}
	})
}

// TestMaintReopenCaptureTrueStartsFreshSession: a capture:true reopen
// after expiry starts a fresh recording session instead of silently
// continuing the pre-expiry one.
func TestMaintReopenCaptureTrueStartsFreshSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, m := newRealMaintHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		startMaintRun(ctx, m)
		openCaptureWindow(t, h, pathMaintenance, "1s")
		advanceIntoReapLag(t, h, m)
		openCaptureWindow(t, h, pathMaintenance, windowDuration)
		list, err := h.cap.List()
		if err != nil {
			t.Fatal(err)
		}
		live := 0
		for _, info := range list {
			if info.Stopped == nil {
				live++
			}
		}
		if len(list) != 2 || live != 1 {
			t.Fatalf("sessions: %+v, want the old stopped and one live", list)
		}
	})
}
