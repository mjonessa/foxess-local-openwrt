package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"foxesslocal/internal/frame"
)

// A window's export limit (owner, 2026-11-29): a schedule group, a
// self-use one included, may carry its own export limit (its parameter
// block's r3:r4, 57000 + 50·(k−1)), as VPPs such as Amber set it to stop
// exports while feed-in prices are negative, without changing the
// inverter's own limit (41023).

// holdParams gives the fake inverter group 1's parameter block with the
// export limit exp (r0 2, import 100000, PV on).
func holdParams(h *harness, exp uint32) {
	for i, v := range groupParams(100000, exp, 20000) {
		h.inv.cur[groupParamBase+i] = int(v)
	}
}

// lastParamWrite is the last write of group k's parameter block (ok
// false: none) and its export limit.
func lastParamWrite(t *testing.T, h *harness, k int) (int, bool) {
	t.Helper()
	addr := groupParamBase + groupParamStride*(k-1)
	for _, fr := range slices.Backward(h.inv.injected()) {
		mb, err := frame.ParseModbus(fr.Payload)
		if err == nil && mb.Fn == 0x10 && mb.Addr == addr {
			return regAt(mb.Data, 3)<<16 | regAt(mb.Data, 4), true
		}
	}
	return 0, false
}

//go:fix inline

// selfUseWindow is a self-use window 11:00–14:00 with an export limit.
func selfUseWindow(exp *int) scheduleGroup {
	return scheduleGroup{
		Index: 1, Enabled: true, Start: "11:00", End: "14:00", WorkMode: workModeSelfUse,
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, ExportLimitW: exp,
	}
}

func TestPutScheduleExportLimit(t *testing.T) {
	h := newHarness(t)
	holdParams(h, 100000)
	body := scheduleWith(selfUseWindow(new(0)), scheduleGroup{Index: 2, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: %d %s", rr.Code, rr.Body.String())
	}
	var got scheduleBody
	decodeJSON(t, rr, &got)
	if e := got.Groups[0].ExportLimitW; e == nil || *e != 0 {
		t.Fatalf("read-back export_limit_w %v, want 0", e)
	}
	if exp, ok := lastParamWrite(t, h, 1); !ok || exp != 0 {
		t.Fatalf("57000 write: %v export %d, want 0", ok, exp)
	}
	if _, ok := lastParamWrite(t, h, 2); ok {
		t.Fatal("57050 written without a limit asked")
	}
}

func TestPutScheduleExportLimitBounds(t *testing.T) {
	h := newHarness(t)
	for _, v := range []int{-1, 100001} {
		body := scheduleWith(selfUseWindow(new(v)), scheduleGroup{Index: 2, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
		checkProblem(t, h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body), http.StatusBadRequest, "invalid_value")
	}
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("injected %d frames", n)
	}
}

// selfUseOverride is a PUT /schedule/override body for a self-use
// window with an export limit (nil: none given).
func selfUseOverride(until time.Time, exp *int) map[string]any {
	b := map[string]any{jsonFieldMode: workModeSelfUse, "until": until.Format(time.RFC3339)}
	if exp != nil {
		b["export_limit_w"] = *exp
	}
	return b
}

// TestScheduleOverrideSelfUseExport: an automation opens a self-use
// window with export 0 W (no fd fields needed); its end puts the
// group's limit back to none.
func TestScheduleOverrideSelfUseExport(t *testing.T) {
	h := newHarness(t)
	seedOwner(h, testBase)
	holdParams(h, 100000)
	rr := h.do(t, httpPut, pathOverride, RoleStandard, selfUseOverride(testBase.Add(30*time.Minute), new(0)))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rr.Code, rr.Body.String())
	}
	var got ScheduleOverride
	decodeJSON(t, rr, &got)
	if got.Mode != workModeSelfUse || got.Group != 1 || got.ExportLimitW == nil || *got.ExportLimitW != 0 {
		t.Fatalf("override %+v", got)
	}
	mb, _ := lastTable(t, h)
	if g := slotRegs(mb, 1); g[0] != 1 || g[3] != 1 {
		t.Fatalf("group 1: %v, want an enabled self-use", g)
	}
	if exp, ok := lastParamWrite(t, h, 1); !ok || exp != 0 {
		t.Fatalf("57000 write: %v export %d, want 0", ok, exp)
	}
	holdParams(h, 0) // the inverter now holds it
	if rr := h.do(t, "DELETE", pathOverride, RoleStandard, nil); rr.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", rr.Code, rr.Body.String())
	}
	if exp, ok := lastParamWrite(t, h, 1); !ok || exp != 100000 {
		t.Fatalf("after the end: 57000 export %d (written %v), want 100000", exp, ok)
	}
}

// TestScheduleOverrideNoStaleLimit: a force discharge in a group whose
// block still holds a limit runs without one, unless it asks.
func TestScheduleOverrideNoStaleLimit(t *testing.T) {
	h := newHarness(t)
	seedOwner(h, testBase)
	holdParams(h, 0)
	if rr := h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(testBase.Add(30*time.Minute), 30)); rr.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rr.Code, rr.Body.String())
	}
	if exp, ok := lastParamWrite(t, h, 1); !ok || exp != 100000 {
		t.Fatalf("57000 export %d (written %v), want 100000", exp, ok)
	}
}

func TestScheduleOverrideSelfUseNeedsLimit(t *testing.T) {
	h := newHarness(t)
	seedOwner(h, testBase)
	checkProblem(t, h.do(t, httpPut, pathOverride, RoleStandard, selfUseOverride(testBase.Add(30*time.Minute), nil)),
		http.StatusBadRequest, "invalid_value")
	checkProblem(t, h.do(t, httpPut, pathOverride, RoleStandard, selfUseOverride(testBase.Add(30*time.Minute), new(100001))),
		http.StatusBadRequest, "invalid_value")
}
