package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"foxesslocal/internal/frame"
	"foxesslocal/internal/gateway"
)

// checkMb parses one injected frame as a Modbus PDU.
func checkMb(t *testing.T, fr frame.Frame) frame.Modbus {
	t.Helper()
	mb, err := frame.ParseModbus(fr.Payload)
	if err != nil {
		t.Fatalf("injected frame is not a Modbus PDU: %v (payload %x)", err, fr.Payload)
	}
	return mb
}

// TestPutWorkMode: valid → 200 with the read-back value; the fake
// inverter receives the fn06 @41000 frame.
func TestPutWorkMode(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: workModeFeedIn})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /work-mode: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body struct {
		WorkMode string `json:"work_mode"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.WorkMode != workModeFeedIn {
		t.Fatalf("read-back: got %q, want feed-in", body.WorkMode)
	}
	frs := h.inv.injected()
	if len(frs) != 1 {
		t.Fatalf("injected %d frames, want 1", len(frs))
	}
	mb := checkMb(t, frs[0])
	if mb.Fn != 0x06 || mb.Addr != regWorkModeAddr || mb.Value != 1 {
		t.Fatalf("frame: got fn=%#04x addr=%d val=%d, want fn06 @41000 val 1", mb.Fn, mb.Addr, mb.Value)
	}
}

// TestPutWorkModeInvalid: an unknown mode is 400 invalid_value with the
// field named.
func TestPutWorkModeInvalid(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: "boost"})
	p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 || p.Errors[0].Field != jsonFieldWorkMode {
		t.Fatalf("errors: got %+v, want field work_mode", p.Errors)
	}
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("invalid command injected %d frames, want 0", n)
	}
}

// scheduleWith builds the spec's 8-group table from the two given
// groups (1 and 2), groups 3..8 zeroed (self-use).
func scheduleWith(g1, g2 scheduleGroup) scheduleBody {
	z := func(i int) scheduleGroup {
		return scheduleGroup{Index: i, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}
	}
	return scheduleBody{Enabled: true, Groups: []scheduleGroup{g1, g2, z(3), z(4), z(5), z(6), z(7), z(8)}}
}

// TestPutSchedule: valid 2-group table → 200 with the normalized table;
// the fake inverter receives the 13-read + 13-write read-modify-write
// push with the command's slots.
func TestPutSchedule(t *testing.T) {
	h := newHarness(t)
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 80, MinSocOnGridPct: 20, FdSocPct: 90, FdPwrW: 9500},
		scheduleGroup{Index: 2, Enabled: true, Start: tm1800, End: tm2000, WorkMode: workModeForceDischarge, MaxSocPct: 50, MinSocOnGridPct: 10, FdSocPct: 30, FdPwrW: 8000})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var got scheduleBody
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("body: %v", err)
	}
	if !got.Enabled || len(got.Groups) != 8 {
		t.Fatalf("read-back: enabled=%v groups=%d", got.Enabled, len(got.Groups))
	}
	if got.Groups[0] != body.Groups[0] || got.Groups[1] != body.Groups[1] {
		t.Fatalf("read-back groups: got %+v / %+v", got.Groups[0], got.Groups[1])
	}
	// an unused group reads back as written (what /state then shows)
	wantUnused := scheduleGroup{Index: 3, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10}
	if got.Groups[2] != wantUnused {
		t.Fatalf("read-back unused group: got %+v, want %+v", got.Groups[2], wantUnused)
	}

	frs := h.inv.injected()
	if len(frs) != 26 {
		t.Fatalf("injected %d frames, want 26 (13 reads + 13 writes)", len(frs))
	}
	assertScheduleReads(t, frs[:13])
	assertScheduleWrites(t, frs[13:])
}

// assertScheduleReads checks the read phase: 48000, 48010, then the
// eleven mirror blocks (the push's block order).
func assertScheduleReads(t *testing.T, frs []frame.Frame) {
	t.Helper()
	wantReads := []struct {
		addr, cnt int
	}{
		{regModeEnAddr, 10}, {regSlotTableAddr, 80},
	}
	for base := 48090; base <= 48890; base += 80 {
		wantReads = append(wantReads, struct {
			addr, cnt int
		}{base, 80})
	}
	for i, want := range wantReads {
		mb := checkMb(t, frs[i])
		if mb.Fn != 0x03 || mb.Addr != want.addr || mb.Count != want.cnt {
			t.Fatalf("read %d: got fn=%#04x addr=%d x%d, want fn03 %d x%d",
				i, mb.Fn, mb.Addr, mb.Count, want.addr, want.cnt)
		}
	}
}

// assertScheduleWrites checks the write phase: 48000 r0 = enabled, the
// 48010 table with the command's slots, and the eleven mirror blocks
// replicating the table's +4/+5/+6 fields.
func assertScheduleWrites(t *testing.T, frs []frame.Frame) {
	t.Helper()
	// Same block order as the read phase.
	w0 := checkMb(t, frs[0])
	if w0.Fn != 0x10 || w0.Addr != regModeEnAddr || w0.Count != 10 || regAt(w0.Data, 0) != 1 {
		t.Fatalf("write 0: got addr=%d x%d r0=%d, want 48000 x10 r0=1", w0.Addr, w0.Count, regAt(w0.Data, 0))
	}
	w1 := checkMb(t, frs[1])
	if w1.Fn != 0x10 || w1.Addr != regSlotTableAddr || w1.Count != 80 {
		t.Fatalf("write 1: got addr=%d x%d, want 48010 x80", w1.Addr, w1.Count)
	}
	slot := func(k int) [7]int {
		b := 10 * k
		return [7]int{
			regAt(w1.Data, b), regAt(w1.Data, b+1), regAt(w1.Data, b+2),
			regAt(w1.Data, b+3), regAt(w1.Data, b+4), regAt(w1.Data, b+5),
			regAt(w1.Data, b+6),
		}
	}
	want1 := [7]int{1, 11<<8 | 1, 13<<8 | 59, 6, 80<<8 | 20, 90, 9500}
	want2 := [7]int{1, 18 << 8, 20 << 8, 7, 50<<8 | 10, 30, 8000}
	if got1, got2 := slot(0), slot(1); got1 != want1 || got2 != want2 {
		t.Fatalf("48010 slots: got %v / %v, want %v / %v", got1, got2, want1, want2)
	}
	// unused groups go out in the cloud's unused-group shape
	unused := [7]int{0, 0, 0, 1, 100<<8 | 10, 10, 0}
	for k := 2; k < 8; k++ {
		if g := slot(k); g != unused {
			t.Fatalf("48010 slot %d (unused): got %v, want %v", k, g, unused)
		}
	}
	// The mirror blocks replicate the table's +4/+5/+6 fields.
	for i := 2; i < len(frs); i++ {
		assertMirrorWrite(t, i-2, checkMb(t, frs[i]))
	}
}

// assertMirrorWrite checks one of the eleven mirror blocks: an fn10 x80
// write replicating the table's +4/+5/+6 fields.
func assertMirrorWrite(t *testing.T, i int, mb frame.Modbus) {
	t.Helper()
	if mb.Fn != 0x10 || mb.Count != 80 {
		t.Fatalf("mirror write %d: got fn=%#04x x%d, want fn10 x80", i, mb.Fn, mb.Count)
	}
	// Group 1 is slot 0: the mirrored +4/+5/+6 sit at registers 4/5/6.
	if regAt(mb.Data, 4) != 80<<8|20 || regAt(mb.Data, 5) != 90 || regAt(mb.Data, 6) != 9500 {
		t.Fatalf("mirror %d group 1: got %d/%d/%d, want the table's +4/+5/+6",
			i, regAt(mb.Data, 4), regAt(mb.Data, 5), regAt(mb.Data, 6))
	}
}

// regAt decodes register r of an fn10 data blob.
func regAt(data []byte, r int) int {
	return int(data[2*r])<<8 | int(data[2*r+1])
}

// TestPutScheduleDisabledMaster: master disabled (enabled:false) is a
// legal push — 48000 r0=0 must be written, not a 400 missing-param
// (regression: the enabled param was only set when true).
func TestPutScheduleDisabledMaster(t *testing.T) {
	h := newHarness(t)
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 80, MinSocOnGridPct: 20, FdSocPct: 90, FdPwrW: 9500},
		scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
	body.Enabled = false
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule (master disabled): got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var got scheduleBody
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("body: %v", err)
	}
	if got.Enabled {
		t.Fatalf("read-back enabled=%v, want false", got.Enabled)
	}
	frs := h.inv.injected()
	if len(frs) != 26 {
		t.Fatalf("injected %d frames, want 26 (13 reads + 13 writes)", len(frs))
	}
	w0 := checkMb(t, frs[13])
	if w0.Fn != 0x10 || w0.Addr != regModeEnAddr || regAt(w0.Data, 0) != 0 {
		t.Fatalf("write 0: got fn=%#04x addr=%d r0=%d, want fn10 48000 r0=0", w0.Fn, w0.Addr, regAt(w0.Data, 0))
	}
}

// TestPutScheduleOverlap: partially overlapping enabled windows → 400
// schedule_overlap.
func TestPutScheduleOverlap(t *testing.T) {
	h := newHarness(t)
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 80, MinSocOnGridPct: 20, FdSocPct: 90, FdPwrW: 9500},
		scheduleGroup{Index: 2, Enabled: true, Start: "13:00", End: "15:00", WorkMode: workModeForceDischarge, MaxSocPct: 50, MinSocOnGridPct: 10, FdSocPct: 30, FdPwrW: 8000})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	checkProblem(t, rr, http.StatusBadRequest, "schedule_overlap")
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("overlapping schedule injected %d frames, want 0", n)
	}
}

// TestPutScheduleSharedEndMinute: a group runs through its end minute,
// so a window ending 12:30 and one starting 12:30 share that minute and
// cross → 400 schedule_overlap; 12:29 then 12:30 is fine.
func TestPutScheduleSharedEndMinute(t *testing.T) {
	h := newHarness(t)
	g1 := scheduleGroup{Index: 1, Enabled: true, Start: "12:00", End: "12:30", WorkMode: workModeForceCharge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 80, FdPwrW: 10500}
	g2 := scheduleGroup{Index: 2, Enabled: true, Start: "12:30", End: "13:29", WorkMode: workModeForceCharge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 70, FdPwrW: 10500}
	checkProblem(t, h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g1, g2)), http.StatusBadRequest, "schedule_overlap")
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("overlapping schedule injected %d frames, want 0", n)
	}
	g1.End = "12:29"
	if rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g1, g2)); rr.Code == http.StatusBadRequest {
		t.Fatalf("adjacent windows refused: %s", rr.Body.String())
	}
}

// TestPutScheduleBadWindow: end <= start on an enabled group → 400
// invalid_value.
func TestPutScheduleBadWindow(t *testing.T) {
	h := newHarness(t)
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: "12:00", End: "11:00", WorkMode: workModeForceCharge, MaxSocPct: 80, MinSocOnGridPct: 20, FdSocPct: 90, FdPwrW: 9500},
		scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 {
		t.Fatalf("bad window: want errors[], got none")
	}
}

// TestPutScheduleBounds: an enabled group's max and fd SoC are 10..100,
// its min SoC on grid 0..100 (the inverter judges the rest — owner,
// 2026-12-16), and its fd power 0..10500 W (the installer schema's
// segmented-time ranges)
// → 400 invalid_value naming the field, nothing sent. A disabled group's
// values are not checked (it is written in the unused-group shape).
func TestPutScheduleBounds(t *testing.T) {
	ok := scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 10500}
	off := scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}
	for _, tc := range []struct {
		field string
		set   func(g *scheduleGroup)
	}{
		{"groups[0].max_soc_pct", func(g *scheduleGroup) { g.MaxSocPct = 9 }},
		{"groups[0].min_soc_on_grid_pct", func(g *scheduleGroup) { g.MinSocOnGridPct = -1 }},
		{"groups[0].min_soc_on_grid_pct", func(g *scheduleGroup) { g.MinSocOnGridPct = 101 }},
		{"groups[0].fd_soc_pct", func(g *scheduleGroup) { g.FdSocPct = 101 }},
		{"groups[0].fd_pwr_w", func(g *scheduleGroup) { g.FdPwrW = 10501 }},
	} {
		h := newHarness(t)
		g := ok
		tc.set(&g)
		rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g, off))
		p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
		if len(p.Errors) == 0 || p.Errors[0].Field != tc.field {
			t.Fatalf("%s: got errors %+v", tc.field, p.Errors)
		}
		if n := len(h.inv.injected()); n != 0 {
			t.Fatalf("%s: injected %d frames, want 0", tc.field, n)
		}
	}
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(ok, off))
	if rr.Code != http.StatusOK {
		t.Fatalf("bounds inclusive: got %d (%s)", rr.Code, rr.Body.String())
	}
}

// TestPutScheduleMinSocOnGridBelowTen (owner, 2026-12-16): a min SoC on
// grid below the installer schema's 10 goes to the inverter; one it takes
// is saved.
func TestPutScheduleMinSocOnGridBelowTen(t *testing.T) {
	h := newHarness(t)
	g := scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 0, FdSocPct: 10}
	off := scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g, off))
	if rr.Code != http.StatusOK {
		t.Fatalf("min SoC on grid 0: got %d (%s)", rr.Code, rr.Body.String())
	}
}

// TestPutScheduleRefused (owner, 2026-12-16): the inverter refusing the
// slot table with a Modbus exception → 502 command_failed carrying the
// exception code and its detail; the 48000 write before it had landed,
// so applied is partial.
func TestPutScheduleRefused(t *testing.T) {
	h := newHarness(t)
	h.inv.refuseWrite(regSlotTableAddr, 3)
	g := scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 5, FdSocPct: 10}
	off := scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g, off))
	p := checkProblem(t, rr, http.StatusBadGateway, "command_failed")
	if p.Applied != confirmedPartial {
		t.Errorf("applied: %q, want %q", p.Applied, confirmedPartial)
	}
	if p.InverterException == nil || *p.InverterException != 3 {
		t.Errorf("inverter_exception: %v, want 3", p.InverterException)
	}
	if !strings.Contains(p.Detail, "illegal data value") {
		t.Errorf("detail %q does not name the exception", p.Detail)
	}
}

// TestPutWorkModeRefused: a refused single write → applied no.
func TestPutWorkModeRefused(t *testing.T) {
	h := newHarness(t)
	h.inv.refuseWrite(regWorkModeAddr, 3)
	rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: workModeFeedIn})
	p := checkProblem(t, rr, http.StatusBadGateway, "command_failed")
	if p.Applied != confirmedNo {
		t.Errorf("applied: %q, want %q", p.Applied, confirmedNo)
	}
	if p.InverterException == nil || *p.InverterException != 3 {
		t.Errorf("inverter_exception: %v, want 3", p.InverterException)
	}
}

// TestPutScheduleGroupCount: not exactly 8 groups → 400 invalid_value.
func TestPutScheduleGroupCount(t *testing.T) {
	h := newHarness(t)
	body := scheduleBody{Enabled: false, Groups: []scheduleGroup{
		{Index: 1, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse},
		{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse},
	}}
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 || p.Errors[0].Field != "groups" {
		t.Fatalf("group count: got errors %+v, want field groups", p.Errors)
	}
}

// TestPutMeterCompensation: valid → 200 read-back; the frame carries the
// two's-complement value (−50 → 0xFFCE).
func TestPutMeterCompensation(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/meter-compensation", RoleExpert, map[string]int{"w": -50})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /meter-compensation: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body struct {
		W int `json:"w"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.W != -50 {
		t.Fatalf("read-back: got %d, want -50", body.W)
	}
	frs := h.inv.injected()
	if len(frs) != 1 {
		t.Fatalf("injected %d frames, want 1", len(frs))
	}
	mb := checkMb(t, frs[0])
	if mb.Fn != 0x06 || mb.Addr != regMeterCompAddr || mb.Value != 0xFFCE {
		t.Fatalf("frame: got fn=%#04x addr=%d val=%#04x, want fn06 @41029 0xFFCE", mb.Fn, mb.Addr, mb.Value)
	}
}

// TestPutMeterCompensationOutOfRange: outside −500..500 → 400.
func TestPutMeterCompensationOutOfRange(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/meter-compensation", RoleExpert, map[string]int{"w": 501})
	p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 || p.Errors[0].Field != "w" {
		t.Fatalf("out of range: got errors %+v, want field w", p.Errors)
	}
}

// assertLimitFrame checks one fn10 ×2 limits frame: val in both
// registers at addr (the device doubles the register pair).
func assertLimitFrame(t *testing.T, mb frame.Modbus, addr, val int) {
	t.Helper()
	if mb.Fn != 0x10 || mb.Addr != addr || mb.Count != 2 ||
		regAt(mb.Data, 0) != 0 || regAt(mb.Data, 1) != val {
		t.Fatalf("frame: got addr=%d x%d data=%x, want fn10 @%d x2 U32 hi 0 lo %d", mb.Addr, mb.Count, mb.Data, addr, val)
	}
}

// TestPutLimits: valid → 200 read-back; two fn10 ×2 frames (import
// first).
func TestPutLimits(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/limits", RoleInstaller, map[string]int{jsonFieldImportW: 4973, jsonFieldExportW: 2500})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /limits: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body limitsBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.ImportW != 4973 || body.ExportW != 2500 {
		t.Fatalf("read-back: got %+v, want {4973 2500}", body)
	}
	frs := h.inv.injected()
	if len(frs) != 2 {
		t.Fatalf("injected %d frames, want 2", len(frs))
	}
	assertLimitFrame(t, checkMb(t, frs[0]), regImportLimAddr, 4973)
	assertLimitFrame(t, checkMb(t, frs[1]), regExportLimAddr, 2500)
}

// TestPutLimitsPartial: one field only → 200; the absent field's
// read-back is 0 (no device re-read in task 7 — see the report).
func TestPutLimitsPartial(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/limits", RoleInstaller, map[string]int{jsonFieldExportW: 100})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /limits partial: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body limitsBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.ImportW != 0 || body.ExportW != 100 {
		t.Fatalf("read-back: got %+v, want {0 100}", body)
	}
	if n := len(h.inv.injected()); n != 1 {
		t.Fatalf("injected %d frames, want 1 (export only)", n)
	}
}

// TestPutLimitsMissing: no fields → 400 invalid_value.
func TestPutLimitsMissing(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/limits", RoleInstaller, map[string]int{})
	p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 {
		t.Fatalf("missing fields: want errors[], got none")
	}
}

// TestPutLimitsOutOfRange: above 30000 → 400 invalid_value.
func TestPutLimitsOutOfRange(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPut, "/api/v1/limits", RoleInstaller, map[string]int{jsonFieldImportW: 30001})
	p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 || p.Errors[0].Field != jsonFieldImportW {
		t.Fatalf("out of range: got errors %+v, want field import_w", p.Errors)
	}
}

// TestPutCommandInFlight: a second command while one is in flight → 409
// command_in_flight.
func TestPutCommandInFlight(t *testing.T) {
	h := newHarness(t)
	h.inv.setAutoAck(false)
	if _, err := h.gw.Submit(context.Background(), gateway.Command{
		Kind: gateway.KindWorkMode, Params: map[gateway.Param]int{gateway.ParamMode: 1},
	}); err != nil {
		t.Fatalf("seed Submit: %v", err)
	}
	rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: workModeSelfUse})
	checkProblem(t, rr, http.StatusConflict, "command_in_flight")
}

// TestPutCommandFailed: a device read-back that contradicts the write
// (fn06 echo with the wrong value) fails the command — the response is
// 502 command_failed with the gateway's mismatch detail and
// applied=no, not a 504 claiming a timeout.
func TestPutCommandFailed(t *testing.T) {
	h := newHarness(t)
	h.inv.corruptNextFn06()
	rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: workModeSelfUse})
	p := checkProblem(t, rr, http.StatusBadGateway, "command_failed")
	if p.Detail == "" || p.Detail == "no device read-back within the timeout" {
		t.Fatalf("detail: %q (want the gateway's mismatch text)", p.Detail)
	}
	if p.Applied != confirmedNo {
		t.Fatalf("applied: %q, want %q", p.Applied, confirmedNo)
	}
}

// TestPutInverterOffline: no active flow → 503 inverter_offline (the
// synchronous write cannot be confirmed without a session).
func TestPutInverterOffline(t *testing.T) {
	h := newHarness(t)
	h.gw.SetFlow("")
	rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: workModeFeedIn})
	checkProblem(t, rr, http.StatusServiceUnavailable, "inverter_offline")
}

// TestSubmitResponseWriteBudget: a write refused by the gateway's
// per-setting budget is a 429 the UI can explain.
func TestSubmitResponseWriteBudget(t *testing.T) {
	resp := submitResponse(fmt.Errorf("%w: 10 writes in the last 1h0m0s", gateway.ErrWriteBudget))
	p, ok := resp.body.(problem)
	if resp.status != http.StatusTooManyRequests || !ok || p.Code != "write_budget" {
		t.Fatalf("got %d %+v, want 429 write_budget", resp.status, resp.body)
	}
}

// TestAuditUnchanged: an acked command the inverter already held is
// audited as unchanged (nothing was written).
func TestAuditUnchanged(t *testing.T) {
	if got := auditSummary("work-mode feed-in (41000=1)", gateway.Result{Status: gateway.StatusAcked, Unchanged: true}); got != "work-mode feed-in (41000=1) — unchanged, not written" {
		t.Fatalf("summary %q", got)
	}
	if got := auditSummary("x", gateway.Result{Status: gateway.StatusAcked}); got != "x" {
		t.Fatalf("summary %q", got)
	}
	// a failed command's detail reaches the audit row (the failure reason
	// otherwise lives only in the HTTP response)
	want := "schedule push (48000 enabled, 48010 x80) — no response from the inverter within 10s"
	if got := auditSummary("schedule push (48000 enabled, 48010 x80)",
		gateway.Result{Status: gateway.StatusFailed, Detail: "no response from the inverter within 10s"}); got != want {
		t.Fatalf("summary %q, want %q", got, want)
	}
	if got := auditSummary("x", gateway.Result{Status: gateway.StatusFailed}); got != "x" {
		t.Fatalf("summary %q", got)
	}
}

// ---------- schedule save summaries ----------

// TestScheduleChangeSummary: the audit summary of a schedule save names
// what changed — the master switch and each group's fields, old → new —
// instead of the register-level generic. A group that stays off
// contributes nothing (its stored fields are placeholders); an on/off
// flip is reported as such.
func TestScheduleChangeSummary(t *testing.T) {
	g1 := ScheduleGroup{Index: 1, Enabled: true, Start: tm0800, End: tm1200, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 0}
	mk := func(on bool, gs ...ScheduleGroup) Schedule { return Schedule{Enabled: on, Groups: gs} }
	g2off := ScheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}

	cases := []struct {
		name      string
		old, next Schedule
		want      string
	}{
		{
			name: "min soc change", old: mk(true, g1), next: func() Schedule { g := g1; g.MinSocOnGridPct = 7; return mk(true, g) }(),
			want: "G1 min SoC 10% → 7%",
		},
		{
			name: "master switch", old: mk(false, g1), next: mk(true, g1),
			want: "scheduler off → on",
		},
		{
			name: "group turned off reports only the flip",
			old: mk(true, func() ScheduleGroup {
				g := g1
				g.Index = 2
				g.Start = tm1800
				g.End = tm2000
				g.WorkMode = workModeForceDischarge
				return g
			}()),
			next: mk(true, g2off),
			want: "G2 on → off",
		},
		{
			name: "groups that stay off contribute nothing",
			old:  mk(true, func() ScheduleGroup { g := g2off; g.Start = "05:00"; g.End = tm0600; return g }()),
			next: mk(true, g2off),
			want: "",
		},
		{
			name: "window and mode changes",
			old:  mk(true, func() ScheduleGroup { g := g1; g.Index = 3; g.Start = tm0600; g.End = tm0800; return g }()),
			next: mk(true, func() ScheduleGroup {
				g := g1
				g.Index = 3
				g.Start = tm0600
				g.End = "09:00"
				g.WorkMode = workModeForceCharge
				return g
			}()),
			want: "G3 window 06:00–08:00 → 06:00–09:00; G3 mode self-use → force-charge",
		},
		{
			name: "no baseline is no diff", old: Schedule{}, next: mk(true, g1),
			want: "",
		},
		{
			name: "several groups join",
			old:  mk(true, g1, g2off),
			next: mk(true, func() ScheduleGroup { g := g1; g.MinSocOnGridPct = 7; return g }(), func() ScheduleGroup { g := g2off; g.Enabled = true; g.Start = tm1800; g.End = tm2000; return g }()),
			want: "G1 min SoC 10% → 7%; G2 off → on",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := scheduleChangeSummary(c.old, c.next, nil); got != c.want {
				t.Fatalf("summary %q, want %q", got, c.want)
			}
		})
	}
}

// TestScheduleChangeSummaryExportLimits: the window export limit rides
// in the request (the read-back omits it); absent keeps what the
// inverter holds.
func TestScheduleChangeSummaryExportLimits(t *testing.T) {
	pi := func(v int) *int { return &v }
	g1 := ScheduleGroup{Index: 1, Enabled: true, Start: tm0800, End: tm1200, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 0}
	g4 := func() ScheduleGroup { g := g1; g.Index = 4; return g }
	g4held := func() ScheduleGroup { g := g4(); g.ExportLimitW = pi(5000); return g }
	mk := func(gs ...ScheduleGroup) Schedule { return Schedule{Enabled: true, Groups: gs} }

	cases := []struct {
		name      string
		old, next Schedule
		sent      []scheduleGroupReq
		want      string
	}{
		{
			name: "export limit set", old: mk(g4()), next: mk(g4()),
			sent: []scheduleGroupReq{{Index: 4, ExportLimitW: pi(5000)}},
			want: "G4 export limit none → 5000 W",
		},
		{
			name: "export limit cleared", old: mk(g4held()), next: mk(g4held()),
			sent: []scheduleGroupReq{{Index: 4, ExportLimitW: pi(exportLimitNone)}},
			want: "G4 export limit 5000 W → none",
		},
		{
			name: "absent export limit keeps the held one", old: mk(g4held()), next: mk(g4held()),
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := scheduleChangeSummary(c.old, c.next, c.sent); got != c.want {
				t.Fatalf("summary %q, want %q", got, c.want)
			}
		})
	}
}

// TestPutScheduleAuditDescribesChange: the audit row of a schedule save
// names what the save changed, not just the registers it wrote.
func TestPutScheduleAuditDescribesChange(t *testing.T) {
	h := newHarness(t)
	t0 := testBase.Add(-time.Hour)
	block := make([]uint16, 80)
	block[0], block[1], block[2], block[3] = 1, 0x0800, 0x0C00, 1 // G1 on, 08:00–12:00, self-use
	block[4], block[5], block[6] = 0x640A, 10, 0                  // max 100 : min 10, target 10 %, 0 W
	h.st.RecordRegisters(t0, regModeEnAddr, []uint16{1})
	h.st.RecordRegisters(t0, regSlotTableAddr, block)
	h.st.Flush()
	if st, _ := h.st.QueryState(); len(st.Schedule) != 8 {
		t.Fatal("baseline: the store holds no schedule table")
	}
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: tm0800, End: tm1200, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 7, FdSocPct: 10, FdPwrW: 0},
		scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpGet, "/api/v1/audit", RoleExpert, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /audit: got %d, want 200", rr.Code)
	}
	var ab struct {
		Items []auditEntryBody `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ab); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(ab.Items) == 0 {
		t.Fatal("audit: no entries")
	}
	if want := "schedule push: G1 min SoC 10% → 7%"; ab.Items[0].Summary != want {
		t.Fatalf("audit summary: got %q, want %q", ab.Items[0].Summary, want)
	}
}

// auditLimitDiff seeds a schedule baseline holding one window limit and
// saves a changed or cleared value, checking the audit summary names
// both ends — not a phantom "none".
func auditLimitDiff(t *testing.T, gpHi int, held uint16, sent int, apply func(*scheduleGroup, *int), want string) {
	t.Helper()
	pi := func(v int) *int { return &v }
	h := newHarness(t)
	t0 := testBase.Add(-time.Hour)
	block := make([]uint16, 80)
	block[0], block[1], block[2], block[3] = 1, 0x0800, 0x0C00, 1 // G1 on, 08:00–12:00, self-use
	block[4], block[5], block[6] = 0x640A, 10, 0                  // max 100 : min 10, target 10 %, 0 W
	h.st.RecordRegisters(t0, regModeEnAddr, []uint16{1})
	h.st.RecordRegisters(t0, regSlotTableAddr, block)
	h.st.RecordRegisters(t0, groupParamBase+gpHi, []uint16{0, held})
	h.st.Flush()
	g := scheduleGroup{Index: 1, Enabled: true, Start: tm0800, End: tm1200, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 0}
	apply(&g, pi(sent))
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g, scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpGet, "/api/v1/audit", RoleExpert, nil)
	var ab struct {
		Items []auditEntryBody `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ab); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(ab.Items) == 0 {
		t.Fatal("audit: no entries")
	}
	if ab.Items[0].Summary != want {
		t.Fatalf("audit summary: got %q, want %q", ab.Items[0].Summary, want)
	}
}

// TestPutScheduleAuditExportLimitDiff: the window export limit rides in
// the request (the read-back omits it); the audit names both ends.
func TestPutScheduleAuditExportLimitDiff(t *testing.T) {
	set := func(g *scheduleGroup, v *int) { g.ExportLimitW = v }
	t.Run("changed limit names both ends", func(t *testing.T) {
		auditLimitDiff(t, gpExportHi, 5000, 10000, set, "schedule push: G1 export limit 5000 W → 10000 W")
	})
	t.Run("cleared limit says none", func(t *testing.T) {
		auditLimitDiff(t, gpExportHi, 5000, exportLimitNone, set, "schedule push: G1 export limit 5000 W → none")
	})
}

// TestPutScheduleImportLimit: a window's import limit rides in the
// request like the export limit; the push adds one read and one write
// for the group parameter block (57000 for group 1).
func TestPutScheduleImportLimit(t *testing.T) {
	h := newHarness(t)
	ip := func(v int) *int { return &v }
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 80, MinSocOnGridPct: 20, FdSocPct: 90, FdPwrW: 9500, ImportLimitW: ip(25000)},
		scheduleGroup{Index: 2, Enabled: true, Start: tm1800, End: tm2000, WorkMode: workModeForceDischarge, MaxSocPct: 50, MinSocOnGridPct: 10, FdSocPct: 30, FdPwrW: 8000})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	frs := h.inv.injected()
	if len(frs) != 28 {
		t.Fatalf("injected %d frames, want 28 (14 reads + 14 writes)", len(frs))
	}
	mb := checkMb(t, frs[13])
	if mb.Fn != 0x03 || mb.Addr != groupParamBase || mb.Count != groupParamStride {
		t.Fatalf("read 13: got fn=%#04x addr=%d x%d, want fn03 %d x%d",
			mb.Fn, mb.Addr, mb.Count, groupParamBase, groupParamStride)
	}
	wmb := checkMb(t, frs[27])
	if wmb.Fn != 0x10 || wmb.Addr != groupParamBase || wmb.Count != groupParamStride {
		t.Fatalf("write 13: got fn=%#04x addr=%d x%d, want fn10 %d x%d",
			wmb.Fn, wmb.Addr, wmb.Count, groupParamBase, groupParamStride)
	}
}

// TestPutScheduleImportLimitRange: an out-of-range import limit is
// rejected before anything reaches the inverter.
func TestPutScheduleImportLimitRange(t *testing.T) {
	h := newHarness(t)
	ip := func(v int) *int { return &v }
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 80, MinSocOnGridPct: 20, FdSocPct: 90, FdPwrW: 9500, ImportLimitW: ip(100001)},
		scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
	p := checkProblem(t, h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body), http.StatusBadRequest, "invalid_value")
	if len(p.Errors) == 0 || p.Errors[0].Field != "groups[0].import_limit_w" {
		t.Fatalf("errors: got %+v, want field groups[0].import_limit_w", p.Errors)
	}
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("invalid command injected %d frames, want 0", n)
	}
}

// TestScheduleChangeSummaryImportLimits: the import limit speaks the
// export limit's vocabulary - set, changed, and absent keeps held.
func TestScheduleChangeSummaryImportLimits(t *testing.T) {
	pi := func(v int) *int { return &v }
	g1 := ScheduleGroup{Index: 1, Enabled: true, Start: tm0800, End: tm1200, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 0}
	g4 := func() ScheduleGroup { g := g1; g.Index = 4; return g }
	g4held := func() ScheduleGroup { g := g4(); g.ImportLimitW = pi(5000); return g }
	mk := func(gs ...ScheduleGroup) Schedule { return Schedule{Enabled: true, Groups: gs} }
	cases := []struct {
		name      string
		old, next Schedule
		sent      []scheduleGroupReq
		want      string
	}{
		{
			name: "import limit set", old: mk(g4()), next: mk(g4()),
			sent: []scheduleGroupReq{{Index: 4, ImportLimitW: pi(5000)}},
			want: "G4 import limit none \u2192 5000 W",
		},
		{
			name: "import limit changed", old: mk(g4held()), next: mk(g4held()),
			sent: []scheduleGroupReq{{Index: 4, ImportLimitW: pi(25000)}},
			want: "G4 import limit 5000 W \u2192 25000 W",
		},
		{
			name: "absent import limit keeps the held one", old: mk(g4held()), next: mk(g4held()),
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := scheduleChangeSummary(c.old, c.next, c.sent); got != c.want {
				t.Fatalf("summary %q, want %q", got, c.want)
			}
		})
	}
}

// TestPutScheduleAuditImportLimitDiff: the window import limit rides in
// the request (the read-back omits it); the audit names both ends.
func TestPutScheduleAuditImportLimitDiff(t *testing.T) {
	set := func(g *scheduleGroup, v *int) { g.ImportLimitW = v }
	t.Run("changed limit names both ends", func(t *testing.T) {
		auditLimitDiff(t, gpImportHi, 7000, 10000, set, "schedule push: G1 import limit 7000 W → 10000 W")
	})
	t.Run("cleared limit says none", func(t *testing.T) {
		auditLimitDiff(t, gpImportHi, 7000, exportLimitNone, set, "schedule push: G1 import limit 7000 W → none")
	})
}

// TestPutScheduleAuditNoBaseline: with no schedule table in the store
// there is nothing to diff against; the row keeps the register-level
// summary.
func TestPutScheduleAuditNoBaseline(t *testing.T) {
	h := newHarness(t)
	body := scheduleWith(
		scheduleGroup{Index: 1, Enabled: true, Start: tm0800, End: tm1200, WorkMode: workModeSelfUse, MaxSocPct: 100, MinSocOnGridPct: 7, FdSocPct: 10, FdPwrW: 0},
		scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpGet, "/api/v1/audit", RoleExpert, nil)
	var ab struct {
		Items []auditEntryBody `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ab); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(ab.Items) == 0 {
		t.Fatal("audit: no entries")
	}
	if want := "schedule push (48000 enabled, 48010 x80)"; ab.Items[0].Summary != want {
		t.Fatalf("audit summary: got %q, want %q", ab.Items[0].Summary, want)
	}
}

// scheduleForceGroups is the 8-group request the after-cutoff and
// from-PV tests share: group 1 on as a force window, groups 2-8 off.
func scheduleForceGroups() []scheduleGroupReq {
	gs := make([]scheduleGroupReq, scheduleGroups)
	for i := range gs {
		gs[i] = scheduleGroupReq{
			Index: i + 1, Enabled: i == 0, Start: tm1102, End: tm1159,
			WorkMode: workModeForceCharge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 9000,
		}
	}
	return gs
}

// checkSlotParam asserts one gateway param value for group 1 in a
// validated schedule request.
func checkSlotParam(t *testing.T, what string, params map[gateway.Param]int, f gateway.SlotField, want int) {
	t.Helper()
	if got := params[gateway.SlotParam(1, f)]; got != want {
		t.Errorf("%s = %d, want %d", what, got, want)
	}
}

// TestScheduleAfterCutoffAndPVWire: friendly names map onto the wire
// codes; names the wire cannot distinguish are refused; the change
// summary names both fields.
func TestScheduleAfterCutoffAndPVWire(t *testing.T) {
	req := scheduleRequest{Enabled: true, Groups: scheduleForceGroups()}
	req.Groups[0].AfterCutoff = new("standby")
	req.Groups[0].PV = new(true)
	params, out, p := validateSchedule(req)
	if p != nil {
		t.Fatalf("valid request refused: %v", p)
	}
	checkSlotParam(t, "after_cutoff standby", params, gateway.SlotAfterAction, afterActionStandby)
	checkSlotParam(t, "pv true", params, gateway.SlotPVCharge, pvChargeOnW)
	if out.Groups[0].AfterCutoff == nil || *out.Groups[0].AfterCutoff != "standby" {
		t.Errorf("read-back after_cutoff = %v", out.Groups[0].AfterCutoff)
	}
	if out.Groups[0].PV == nil || !*out.Groups[0].PV {
		t.Errorf("read-back pv = %v", out.Groups[0].PV)
	}

	req.Groups[0].AfterCutoff = new("back-up")
	if _, _, p := validateSchedule(req); p == nil {
		t.Error("back-up must be refused: the wire collapses it into self-use")
	}

	req.Groups[0].AfterCutoff = new("self-use")
	req.Groups[0].PV = new(false)
	params, _, p = validateSchedule(req)
	if p != nil {
		t.Fatalf("valid request refused: %v", p)
	}
	checkSlotParam(t, "after_cutoff self-use", params, gateway.SlotAfterAction, afterActionSelfUse)
	checkSlotParam(t, "pv false", params, gateway.SlotPVCharge, 0)

	req.Groups[0].Enabled = false
	_, out, p = validateSchedule(req)
	if p != nil {
		t.Fatalf("disabled group refused: %v", p)
	}
	if out.Groups[0].AfterCutoff != nil || out.Groups[0].PV != nil {
		t.Error("disabled group must not carry after_cutoff/pv")
	}

	old := ScheduleGroup{
		Index: 1, Enabled: true, Start: tm1102, End: tm1159, WorkMode: workModeForceCharge,
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 9000,
		AfterCutoff: new("standby"), PV: new(true),
	}
	next := old
	next.AfterCutoff = new("self-use")
	next.PV = new(false)
	sent := map[int]bool{1: true} // the request sent both fields for group 1
	d := strings.Join(scheduleGroupDiff(old, next, nil, nil, sent, sent), "; ")
	if !strings.Contains(d, "after cutoff") || !strings.Contains(d, "from-PV") {
		t.Errorf("summary missing new fields: %q", d)
	}
}

// TestSchedulePointerFieldsNeedForceMode: after_cutoff and pv belong to
// force-charge / force-discharge windows. Any other work mode refuses
// both (400 invalid_value naming the field), so a partial client cannot
// make an unrelated save rewrite the held words — a VPP window holding
// a from-PV word outside 0 / 20000 is the case that motivated it
// (greptile P1, 2026-12-20).
func TestSchedulePointerFieldsNeedForceMode(t *testing.T) {
	modes := []string{workModeSelfUse, workModeFeedIn, workModeBackup, workModePeakShaving, workModePowerStation}
	for _, mode := range modes {
		for _, tc := range []struct {
			field string
			set   func(g *scheduleGroupReq)
		}{
			{"groups[0].after_cutoff", func(g *scheduleGroupReq) { g.AfterCutoff = new("standby") }},
			{"groups[0].pv", func(g *scheduleGroupReq) { g.PV = new(true) }},
		} {
			req := scheduleRequest{Enabled: true, Groups: scheduleForceGroups()}
			req.Groups[0].WorkMode = mode
			tc.set(&req.Groups[0])
			_, _, p := validateSchedule(req)
			if p == nil {
				t.Errorf("%s with %s: accepted, want refused", mode, tc.field)
				continue
			}
			if len(p.Errors) == 0 || p.Errors[0].Field != tc.field {
				t.Errorf("%s with %s: got %+v, want field %s", mode, tc.field, p.Errors, tc.field)
			}
		}
	}
	// the two force modes still accept both fields
	for _, mode := range []string{workModeForceCharge, workModeForceDischarge, workModeVPPDischarge} {
		req := scheduleRequest{Enabled: true, Groups: scheduleForceGroups()}
		req.Groups[0].WorkMode = mode
		req.Groups[0].AfterCutoff = new("self-use")
		req.Groups[0].PV = new(false)
		if _, _, p := validateSchedule(req); p != nil {
			t.Errorf("%s refused: %v", mode, p)
		}
	}
}

// TestPutSchedulePointerFieldsNeedForceMode: the same refusal through
// PUT /schedule — 400 invalid_value naming the field, nothing sent to
// the inverter.
func TestPutSchedulePointerFieldsNeedForceMode(t *testing.T) {
	h := newHarness(t)
	ok := scheduleGroup{Index: 1, Enabled: true, Start: testTime1101, End: testTime1359, WorkMode: workModeForceCharge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 0}
	off := scheduleGroup{Index: 2, Enabled: false, Start: hhmmZero, End: hhmmZero, WorkMode: workModeSelfUse}
	for _, tc := range []struct {
		field string
		set   func(g *scheduleGroup)
	}{
		{"groups[0].pv", func(g *scheduleGroup) { g.PV = new(true) }},
		{"groups[0].after_cutoff", func(g *scheduleGroup) { g.AfterCutoff = new("standby") }},
	} {
		g := ok
		g.WorkMode = workModeSelfUse
		tc.set(&g)
		rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, scheduleWith(g, off))
		p := checkProblem(t, rr, http.StatusBadRequest, "invalid_value")
		if len(p.Errors) == 0 || p.Errors[0].Field != tc.field {
			t.Fatalf("%s: got errors %+v, want field %s", tc.field, p.Errors, tc.field)
		}
		if n := len(h.inv.injected()); n != 0 {
			t.Fatalf("%s: injected %d frames, want 0", tc.field, n)
		}
	}
}

// TestPointerFieldModesMatchUI pins the two surfaces together: the modes
// whose schedule rows render the after-cutoff / from-PV controls (the UI's
// FORCE_MODES in app.js) are exactly the modes PUT /schedule accepts them
// on, so a rendered control can never meet a guaranteed 400.
func TestPointerFieldModesMatchUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is not installed: CI must install it (see .github/workflows/ci.yml)")
		}
		t.Skip("node is not installed: FORCE_MODES is not checked against the API here")
	}
	// FORCE_MODES is exported from static/js/constants.js; import it
	// through node rather than scraping source text.
	//nolint:gosec // G204: node on this repository's own constants module
	out, err := exec.Command(node, "--input-type=module", "-e",
		`import { FORCE_MODES } from "../../internal/web/static/js/constants.js"; console.log(JSON.stringify(FORCE_MODES))`).CombinedOutput()
	if err != nil {
		t.Fatalf("importing FORCE_MODES: %v\n%s", err, out)
	}
	var modes []string
	if err := json.Unmarshal(bytes.TrimSpace(out), &modes); err != nil {
		t.Fatalf("FORCE_MODES output %q: %v", out, err)
	}
	if len(modes) == 0 {
		t.Fatal("FORCE_MODES is empty")
	}
	uiModes := map[string]bool{}
	for _, m := range modes {
		uiModes[m] = true
	}
	for _, mode := range []string{workModeSelfUse, workModeFeedIn, workModeBackup, workModePeakShaving, workModePowerStation, workModeForceCharge, workModeForceDischarge, workModeVPPDischarge} {
		req := scheduleRequest{Enabled: true, Groups: scheduleForceGroups()}
		req.Groups[0].WorkMode = mode
		req.Groups[0].AfterCutoff = new("self-use")
		req.Groups[0].PV = new(true)
		_, _, p := validateSchedule(req)
		if (p == nil) != uiModes[mode] {
			t.Errorf("%s: API accepted=%v, UI renders controls=%v", mode, p == nil, uiModes[mode])
		}
	}
}

// TestSchedulePVSummaryDirection: the from-PV summary part names the
// direction from both ends — turning an unknown flag on must not read
// "unknown → off", and an omitted flag against a held false must not
// read "off → on".
func TestSchedulePVSummaryDirection(t *testing.T) {
	base := ScheduleGroup{
		Index: 1, Enabled: true, Start: tm1102, End: tm1159, WorkMode: workModeForceCharge,
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 9000,
	}

	// held unknown, request turns PV on
	old := base
	next := base
	next.PV = new(true)
	d := strings.Join(scheduleGroupDiff(old, next, nil, nil, nil, map[int]bool{1: true}), "; ")
	if !strings.Contains(d, "from-PV unknown → on") {
		t.Errorf("turning an unknown flag on: %q", d)
	}

	// held off, request omits pv: nothing turned on
	old.PV = new(false)
	next.PV = nil
	d = strings.Join(scheduleGroupDiff(old, next, nil, nil, nil, nil), "; ")
	if strings.Contains(d, "off → on") {
		t.Errorf("omitted pv against held off must not claim a turn-on: %q", d)
	}
}

// TestSchedulePVSummaryOmittedFields: a request that omits after_cutoff
// and pv for a group whose held values are known must produce no
// summary part for them — the default group has no PV control by
// design, so an ungated diff logged a phantom "on → unknown" flip on
// every save (devui, 2026-12-19).
func TestSchedulePVSummaryOmittedFields(t *testing.T) {
	held := ScheduleGroup{
		Index: 1, Enabled: true, Start: tm1102, End: tm1159, WorkMode: workModeForceCharge,
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 9000,
		AfterCutoff: new("standby"), PV: new(true),
	}
	// the request omitted both fields: normalization leaves the
	// read-back nil for them while the held table keeps its values
	next := held
	next.AfterCutoff = nil
	next.PV = nil
	d := strings.Join(scheduleGroupDiff(held, next, nil, nil, nil, nil), "; ")
	if d != "" {
		t.Errorf("omitted fields must not summarize: %q", d)
	}
}

// TestWriteBudgetAlerts (F2): a write refused by the hourly budget is
// also a system alert (notified), naming the setting and the caller —
// an automation that flips a setting too often is otherwise only a 429
// in its own log.
func TestWriteBudgetAlerts(t *testing.T) {
	h := newHarness(t)
	gateway.WithWriteBudget(2, time.Hour)(h.gw) // as production wires it, smaller
	sub := h.bus.Subscribe()
	defer sub.Close()
	modes := []string{workModeFeedIn, workModeSelfUse}
	var last *httptest.ResponseRecorder
	for i := range 12 {
		last = h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: modes[i%2]})
		if last.Code == http.StatusTooManyRequests {
			break
		}
	}
	checkProblem(t, last, http.StatusTooManyRequests, "write_budget")
	for {
		select {
		case ev := <-sub.Events():
			se, ok := ev.Data.(SystemEvent)
			if !ok || se.Type != SystemAlert {
				continue
			}
			if !strings.Contains(se.Detail, "work-mode") || !strings.Contains(se.Detail, "tok-standard") {
				t.Fatalf("alert %q", se.Detail)
			}
			return
		default:
			t.Fatal("no alert for the refused write")
		}
	}
}

// TestWriteBudgetVisible (foxess-control local backend, 2026-11-19): the
// budget is in /state per setting (the identity.writes names), and a
// refusal says which setting, that none remain, when the next write is
// allowed, and Retry-After.
func TestWriteBudgetVisible(t *testing.T) {
	h := newHarness(t)
	gateway.WithWriteBudget(2, time.Hour)(h.gw)
	var st struct {
		WriteBudget map[string]struct {
			Limit      int        `json:"limit"`
			Remaining  int        `json:"remaining"`
			WindowS    int        `json:"window_s"`
			NextFreeAt *time.Time `json:"next_free_at"`
		} `json:"write_budget"`
	}
	decode(t, h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil), &st)
	if b := st.WriteBudget["work_mode"]; b.Limit != 2 || b.Remaining != 2 || b.WindowS != 3600 || b.NextFreeAt != nil {
		t.Fatalf("fresh: %+v", st.WriteBudget)
	}
	last := writeUntilRefused(t, h)
	p := checkProblem(t, last, http.StatusTooManyRequests, "write_budget")
	if p.Setting != "work_mode" || p.Remaining == nil || *p.Remaining != 0 || p.NextFreeAt == nil {
		t.Fatalf("429 body: %+v", p)
	}
	if ra, err := strconv.Atoi(last.Header().Get("Retry-After")); err != nil || ra <= 0 || ra > 3600 {
		t.Fatalf("Retry-After %q", last.Header().Get("Retry-After"))
	}
	decode(t, h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil), &st)
	if b := st.WriteBudget["work_mode"]; b.Remaining != 0 || b.NextFreeAt == nil {
		t.Fatalf("spent: %+v", b)
	}
}

// writeUntilRefused flips the work mode until the budget refuses a write.
func writeUntilRefused(t *testing.T, h *harness) *httptest.ResponseRecorder {
	t.Helper()
	modes := []string{workModeFeedIn, workModeSelfUse}
	var last *httptest.ResponseRecorder
	for i := range 12 {
		last = h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: modes[i%2]})
		if last.Code == http.StatusTooManyRequests {
			break
		}
	}
	return last
}
