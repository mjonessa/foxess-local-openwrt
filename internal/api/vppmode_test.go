package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"foxesslocal/internal/schedule"
)

// Work mode 9 (issue 1, 2026-11-29 bundle): Amber's force discharge
// through the FoxESS cloud writes group 1 as enabled, 15:05–15:35,
// work mode 9, cut-off SoC 10 %, 10000 W, after the cut-off standby.
// The inverter discharged while it held it.

const wmAmber = 9

// amberTable is the 48010 table with Amber's group 1 (the rest the
// cloud's unused-group shape).
var amberTable = func() []uint16 {
	t := make([]uint16, 80)
	copy(t[0:10], []uint16{1, 0x0F05, 0x0F23, wmAmber, 0x640A, 10, 10000, 0, 1, 2})
	for k := 1; k < 8; k++ {
		copy(t[10*k:10*k+10], []uint16{0, 0, 0, 1, 0x640A, 100, 10500, 0, 0, 2})
	}
	return t
}()

// TestScheduleViewModeNine: /state names work mode 9 "vpp-discharge"
// (not self-use) and shows its action after the cut-off.
func TestScheduleViewModeNine(t *testing.T) {
	h := newHarness(t)
	h.st.RecordRegisters(testBase, 48000, []uint16{1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	h.st.RecordRegisters(testBase, 48010, amberTable)
	rec := h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil)
	var st struct {
		Schedule struct {
			Groups []struct {
				WorkMode    string  `json:"work_mode"`
				AfterCutoff *string `json:"after_cutoff"`
			} `json:"groups"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	g := st.Schedule.Groups[0]
	if g.WorkMode != workModeVPPDischarge {
		t.Fatalf("group 1 work_mode %q, want %q", g.WorkMode, workModeVPPDischarge)
	}
	if g.AfterCutoff == nil || *g.AfterCutoff != "standby" {
		t.Fatalf("group 1 after_cutoff %v, want standby", g.AfterCutoff)
	}
}

// TestForceDischargeAtModeNine: the battery forecast counts a mode-9
// window as a force discharge.
func TestForceDischargeAtModeNine(t *testing.T) {
	sched := Schedule{Enabled: true, Groups: []ScheduleGroup{
		{Index: 1, Enabled: true, Start: "15:05", End: "15:35", WorkMode: workModeVPPDischarge, FdSocPct: 10},
	}}
	left, cut, ok := schedule.ForceDischargeAt(sched, time.Date(2026, 11, 29, 15, 10, 0, 0, time.UTC))
	if !ok || left != 26*time.Minute || cut != 10 { // through 15:35
		t.Fatalf("15:10: left %v cut-off %d ok %v, want 26m 10 true", left, cut, ok)
	}
}

// amberGroup is Amber's group 1 as /state shows it.
var amberGroup = scheduleGroup{Index: 1, Enabled: true, Start: "15:05", End: "15:35", WorkMode: workModeVPPDischarge, MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 10, FdPwrW: 10000}

// holdAmber gives the store and the fake inverter Amber's table.
func holdAmber(h *harness) {
	h.st.RecordRegisters(testBase, 48000, []uint16{1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	h.st.RecordRegisters(testBase, 48010, amberTable)
	for i, v := range amberTable {
		h.inv.cur[regSlotTableAddr+i] = int(v)
	}
}

// TestPutScheduleKeepsModeNine: saving the schedule while Amber's group
// runs writes it back as mode 9 (not self-use, which would end Amber's
// discharge).
func TestPutScheduleKeepsModeNine(t *testing.T) {
	h := newHarness(t)
	holdAmber(h)
	body := scheduleWith(amberGroup,
		scheduleGroup{Index: 2, Enabled: true, Start: "19:05", End: "20:35", WorkMode: workModeForceDischarge, MaxSocPct: 50, MinSocOnGridPct: 10, FdSocPct: 30, FdPwrW: 8000})
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /schedule: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var table []byte
	for _, fr := range h.inv.injected() {
		if mb := checkMb(t, fr); mb.Fn == 0x10 && mb.Addr == regSlotTableAddr {
			table = mb.Data
		}
	}
	if len(table) < 8 || int(table[6])<<8|int(table[7]) != wmAmber {
		t.Fatalf("48010 group 1 work mode not written as 9 (data %x)", table)
	}
}

// TestPutScheduleCannotCreateModeNine: foxess-local keeps a mode-9
// group but does not put one on another group (it has only Amber's
// writes as evidence of what mode 9 does).
func TestPutScheduleCannotCreateModeNine(t *testing.T) {
	h := newHarness(t)
	holdAmber(h)
	moved := amberGroup
	moved.Index = 2
	moved.Start, moved.End = "16:10", "16:40"
	body := scheduleWith(amberGroup, moved)
	rr := h.do(t, httpPut, "/api/v1/schedule", RoleStandard, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("PUT /schedule: got %d, want 400 (body: %s)", rr.Code, rr.Body.String())
	}
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("injected %d frames, want none", n)
	}
}
