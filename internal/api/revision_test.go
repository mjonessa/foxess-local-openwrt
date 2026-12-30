package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"foxesslocal/internal/gateway"
)

// D-039: a schedule write may carry the revision of the table it was
// made from; when somebody else changed the table since, it is refused
// and nothing is written.

const pathSchedule = "/api/v1/schedule"

// liveHarness holds the owner's table (with every group's limits) in a
// fake inverter that keeps what is written to it; the store follows this
// app's writes, as in production.
func liveHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	seedOwner(h, testBase)
	for k := range 8 {
		h.seedRegs(testBase, groupParamBase+groupParamStride*k, []uint16{2, 1, 34464, 1, 34464, 0, 10000}) // 10000: a from-PV word no client sees as a flag
	}
	h.inv.follow(func(addr int, vals []uint16) { h.st.RecordRegisters(h.clk.get(), addr, vals) })
	return h
}

// readSchedule is /state's schedule.
func readSchedule(t *testing.T, h *harness) scheduleBody {
	t.Helper()
	var st stateBody
	decodeJSON(t, h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil), &st)
	if st.Schedule.Revision == "" {
		t.Fatal("/state's schedule has no revision")
	}
	return st.Schedule
}

// edited is a table with group 2's end changed, as a client sends it.
func edited(s scheduleBody, end string) scheduleBody {
	s.Groups = append([]scheduleGroup(nil), s.Groups...)
	s.Groups[1].End = end
	return s
}

// TestScheduleRevisionTwoClients: both read the table, both edit it; the
// first save wins, the second is refused and can redo its edit on the
// table it then reads.
func TestScheduleRevisionTwoClients(t *testing.T) {
	h := liveHarness(t)
	read := readSchedule(t, h)

	rr := h.do(t, httpPut, pathSchedule, RoleStandard, edited(read, tm1300))
	if rr.Code != http.StatusOK {
		t.Fatalf("first save: %d %s", rr.Code, rr.Body.String())
	}
	var saved scheduleBody
	decodeJSON(t, rr, &saved)

	second := read
	second.Groups = append([]scheduleGroup(nil), read.Groups...)
	second.Groups[3].FdSocPct = 60
	sent := len(h.inv.injected())
	p := checkProblem(t, h.do(t, httpPut, pathSchedule, RoleExpert, second), http.StatusConflict, "schedule_changed")
	if p.Applied != confirmedNo {
		t.Errorf("applied %q, want no", p.Applied)
	}
	for _, fr := range h.inv.injected()[sent:] {
		if mb := checkMb(t, fr); mb.Fn != 0x03 {
			t.Fatalf("the refused save wrote %d", mb.Addr)
		}
	}

	now := readSchedule(t, h)
	if now.Groups[1].End != tm1300 || now.Revision != saved.Revision {
		t.Fatalf("after the conflict: end %s, revision %q; want the first save's 13:00, %q", now.Groups[1].End, now.Revision, saved.Revision)
	}
	now.Groups[3].FdSocPct = 60
	if rr := h.do(t, httpPut, pathSchedule, RoleExpert, now); rr.Code != http.StatusOK {
		t.Fatalf("redone on the current table: %d %s", rr.Code, rr.Body.String())
	}
	if end := readSchedule(t, h); end.Groups[1].End != tm1300 || end.Groups[3].FdSocPct != 60 {
		t.Fatalf("both edits: %+v / %+v", end.Groups[1], end.Groups[3])
	}
}

// TestScheduleRevisionChains: a save answers with the new revision, so
// the next edit needs no read in between.
func TestScheduleRevisionChains(t *testing.T) {
	h := liveHarness(t)
	s := readSchedule(t, h)
	for _, end := range []string{tm1300, "13:10", "13:10", "13:20"} {
		rr := h.do(t, httpPut, pathSchedule, RoleStandard, edited(s, end))
		if rr.Code != http.StatusOK {
			t.Fatalf("until %s: %d %s", end, rr.Code, rr.Body.String())
		}
		s = scheduleBody{}
		decodeJSON(t, rr, &s)
	}
}

// TestScheduleRevisionSeesTheInverter: the table changed on the inverter
// itself (its panel, the cloud) after the last settings poll. The app
// did not know, but the save is refused all the same, and /state then
// shows the change without waiting for the next poll.
func TestScheduleRevisionSeesTheInverter(t *testing.T) {
	h := liveHarness(t)
	read := readSchedule(t, h)
	h.inv.setReg(regSlotTableAddr+10+2, 12<<8) // group 2 ends at 12:00
	h.inv.setReg(groupParamBase+groupParamStride+gpExportHi+1, 5)
	h.clk.advance(time.Minute)

	checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, edited(read, tm1300)), http.StatusConflict, "schedule_changed")
	now := readSchedule(t, h)
	if g := now.Groups[1]; g.End != tm1200 || g.ExportLimitW == nil || *g.ExportLimitW != 1<<16|5 {
		t.Fatalf("/state after the conflict: %+v", g)
	}
	if rr := h.do(t, httpPut, pathSchedule, RoleStandard, edited(now, tm1300)); rr.Code != http.StatusOK {
		t.Fatalf("on the table just read: %d %s", rr.Code, rr.Body.String())
	}
}

// TestScheduleWithoutRevision: a client that sends none replaces the
// table whatever it holds, as before; one that is not a revision is
// refused, never ignored.
func TestScheduleWithoutRevision(t *testing.T) {
	h := liveHarness(t)
	read := readSchedule(t, h)
	h.inv.setReg(regSlotTableAddr+10+2, 12<<8)
	read.Revision = ""
	rr := h.do(t, httpPut, pathSchedule, RoleStandard, edited(read, tm1300))
	if rr.Code != http.StatusOK {
		t.Fatalf("no revision: %d %s", rr.Code, rr.Body.String())
	}
	for _, bad := range []string{"", "latest"} {
		body := scheduleRequest{Groups: make([]scheduleGroupReq, scheduleGroups), Revision: &bad}
		for i := range body.Groups {
			body.Groups[i] = clearedGroup(i + 1)
		}
		p := checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, body), http.StatusBadRequest, "invalid_value")
		if len(p.Errors) != 1 || p.Errors[0].Field != "revision" {
			t.Errorf("revision %q: %+v", bad, p.Errors)
		}
	}
}

// TestScheduleSaveAfterOverrideEnds: a table read while an override ran
// still has its window, which would run again every day. Saving it after
// the override ended is refused instead of bringing the window back.
func TestScheduleSaveAfterOverrideEnds(t *testing.T) {
	h := liveHarness(t)
	if rr := h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(testBase.Add(30*time.Minute), 30)); rr.Code != http.StatusOK {
		t.Fatalf("PUT override: %d %s", rr.Code, rr.Body.String())
	}
	during := readSchedule(t, h)
	if !during.Groups[0].Enabled {
		t.Fatal("the override is not in the table")
	}
	h.clk.advance(10 * time.Minute)
	if rr := h.do(t, httpDelete, pathOverride, RoleStandard, nil); rr.Code != http.StatusOK {
		t.Fatalf("DELETE override: %d %s", rr.Code, rr.Body.String())
	}
	checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, edited(during, tm1300)), http.StatusConflict, "schedule_changed")
	if readSchedule(t, h).Groups[0].Enabled {
		t.Fatal("the override's window is back")
	}
}

// TestOverrideKeepsConcurrentChange: starting and ending an override
// writes the whole table. A change made on the inverter since the last
// poll is kept: the override is planned again on the table as it is.
func TestOverrideKeepsConcurrentChange(t *testing.T) {
	h := liveHarness(t)
	h.inv.setReg(regSlotTableAddr+10+2, 12<<8) // group 2 ends at 12:00
	h.clk.advance(time.Second)
	if rr := h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(testBase.Add(30*time.Minute), 30)); rr.Code != http.StatusOK {
		t.Fatalf("PUT override: %d %s", rr.Code, rr.Body.String())
	}
	if end := h.inv.reg(regSlotTableAddr + 10 + 2); end != 12<<8 {
		t.Fatalf("the start put group 2's end back to %#04x", end)
	}
	if h.inv.reg(regSlotTableAddr) != 1 {
		t.Fatal("the override is not on the inverter")
	}

	h.inv.setReg(regSlotTableAddr+30+5, 77) // group 4's cut-off
	h.clk.advance(time.Minute)
	if rr := h.do(t, httpDelete, pathOverride, RoleStandard, nil); rr.Code != http.StatusOK {
		t.Fatalf("DELETE override: %d %s", rr.Code, rr.Body.String())
	}
	if soc := h.inv.reg(regSlotTableAddr + 30 + 5); soc != 77 {
		t.Fatalf("the end put group 4's cut-off back to %d", soc)
	}
	if h.inv.reg(regSlotTableAddr) != 0 {
		t.Fatal("the override is still on the inverter")
	}
}

// TestOverrideEndLeavesATakenGroup: the owner reused the override's
// group on the inverter's panel. The app has not polled it yet, but
// ending the override leaves the owner's window alone.
func TestOverrideEndLeavesATakenGroup(t *testing.T) {
	h := liveHarness(t)
	h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(testBase.Add(30*time.Minute), 30))
	h.clk.advance(time.Minute)
	for i, v := range []int{1, 16 << 8, 17 << 8, 2} { // feed-in 16:00–17:00
		h.inv.setReg(regSlotTableAddr+i, v)
	}
	if rr := h.do(t, httpDelete, pathOverride, RoleStandard, nil); rr.Code != http.StatusOK {
		t.Fatalf("DELETE override: %d %s", rr.Code, rr.Body.String())
	}
	if h.inv.reg(regSlotTableAddr) != 1 || h.inv.reg(regSlotTableAddr+3) != 2 {
		t.Fatal("the owner's window was cleared")
	}
	if o, _ := h.srv.loadOverride(); o != nil {
		t.Fatalf("still stored: %+v", o)
	}
}

// TestScheduleVerbatimRoundTrip: the schedule as /state shows it can be
// sent back as it is: its read-only "default" is accepted, and so is the
// from-PV flag of a self-use window while it stays as held.
func TestScheduleVerbatimRoundTrip(t *testing.T) {
	h := liveHarness(t)
	const pv = groupParamBase + groupParamStride*5 + gpPV // the default group's
	h.seedRegs(testBase, pv, []uint16{pvChargeOnW})
	var st struct {
		Schedule map[string]any `json:"schedule"`
	}
	rr := h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	groups, _ := st.Schedule["groups"].([]any)
	def, _ := groups[5].(map[string]any)
	if def["default"] != true || def["pv"] != true {
		t.Fatalf("group 6: %v, want the default group with its PV flag", def)
	}
	if rr := h.do(t, httpPut, pathSchedule, RoleStandard, st.Schedule); rr.Code != http.StatusOK {
		t.Fatalf("sent back as read: %d %s", rr.Code, rr.Body.String())
	}
	if h.inv.reg(pv) != pvChargeOnW {
		t.Fatal("the PV flag changed")
	}
	def["pv"] = false
	checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, st.Schedule), http.StatusBadRequest, "invalid_value")
}

// TestUnreadableBlockIsAnnounced: a save that repeats every limit meets a
// block the inverter no longer serves. It is refused once, the change is
// announced, and the save works on the schedule as announced.
func TestUnreadableBlockIsAnnounced(t *testing.T) {
	h := liveHarness(t)
	read := readSchedule(t, h)
	sub := h.bus.Subscribe()
	defer sub.Close()
	h.inv.refuseRead(groupParamBase + groupParamStride*5)

	rr := h.do(t, httpPut, pathSchedule, RoleStandard, read) // what it already holds
	checkProblem(t, rr, http.StatusConflict, "schedule_changed")
	if len(sub.Events()) == 0 {
		t.Fatal("no config event: the revision changed")
	}
	ev, ok := (<-sub.Events()).Data.(ConfigEvent)
	if !ok || ev.State.Schedule.Revision == read.Revision || ev.State.Schedule.Groups[5].ExportLimitW != nil {
		t.Fatalf("announced %+v", ev.State.Schedule)
	}
	now := readSchedule(t, h)
	if now.Revision != ev.State.Schedule.Revision {
		t.Fatalf("/state has %q, announced %q", now.Revision, ev.State.Schedule.Revision)
	}
	rr = h.do(t, httpPut, pathSchedule, RoleStandard, edited(now, tm1300))
	if rr.Code != http.StatusOK {
		t.Fatalf("on the announced schedule: %d %s", rr.Code, rr.Body.String())
	}
}

// TestOverrideEndsWithoutAnUnreadableBlock: a parameter block the store
// knows is no longer served by the inverter. An override must still end:
// its window would run again every day.
func TestOverrideEndsWithoutAnUnreadableBlock(t *testing.T) {
	h := liveHarness(t)
	h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(testBase.Add(30*time.Minute), 30))
	h.clk.advance(time.Minute)
	h.inv.refuseRead(groupParamBase + groupParamStride*5)
	if rr := h.do(t, httpDelete, pathOverride, RoleStandard, nil); rr.Code != http.StatusOK {
		t.Fatalf("DELETE override: %d %s", rr.Code, rr.Body.String())
	}
	if h.inv.reg(regSlotTableAddr) != 0 {
		t.Fatal("the override is still on the inverter")
	}
	if g := readSchedule(t, h).Groups[5]; g.ExportLimitW != nil {
		t.Fatalf("the unreadable block is still shown: %+v", g)
	}
}

// TestScheduleRevisionNotQueued: with the inverter offline, a save with a
// revision is refused and never lands later, unseen by its sender.
func TestScheduleRevisionNotQueued(t *testing.T) {
	h := liveHarness(t)
	read := readSchedule(t, h)
	h.gw.SetFlow("")
	checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, edited(read, tm1300)), http.StatusServiceUnavailable, "inverter_offline")
	if p := h.gw.Pending(); len(p) != 0 {
		t.Fatalf("queued: %+v", p)
	}
}

// TestConflictKeepsNewerRegisters: a register recorded while the gateway
// was reading (a cloud write) is newer than what it read.
func TestConflictKeepsNewerRegisters(t *testing.T) {
	h := newHarness(t)
	h.st.RecordRegisters(testBase.Add(time.Second), 48011, []uint16{7})
	h.srv.recordConflict(gateway.Result{Conflict: true, SentAt: testBase, Registers: []gateway.RegisterValue{{Addr: 48010, Value: 1}, {Addr: 48011, Value: 2}, {Addr: 48012, Value: 3}}})
	for addr, want := range map[int]int{48010: 1, 48011: 7, 48012: 3} {
		if v, _, _, _ := h.st.RegisterRead(addr); v != want {
			t.Errorf("%d: %d, want %d", addr, v, want)
		}
	}
}

// TestOverrideRefusedAfterConflict: the table read after a conflict has
// no place for the override. The last event must not show it running.
func TestOverrideRefusedAfterConflict(t *testing.T) {
	h := liveHarness(t)
	h.st.OnRegisterReadChange(func([]int) { h.srv.publishState(SectionSchedule) }) // as the service does
	for k := range 8 {
		h.inv.setReg(regSlotTableAddr+10*k, 1) // every group in use
		if k != 1 && k != 3 && k != 5 {
			for i, v := range []int{1, 2 << 8, 3 << 8, 1, 100<<8 | 10, 10, 0} {
				h.inv.setReg(regSlotTableAddr+10*k+i, v)
			}
		}
	}
	sub := h.bus.Subscribe()
	defer sub.Close()
	h.clk.advance(time.Second)
	checkProblem(t, h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(testBase.Add(30*time.Minute), 30)), http.StatusConflict, "override_no_group")
	var last *State
	for len(sub.Events()) > 0 {
		if ev, ok := (<-sub.Events()).Data.(ConfigEvent); ok {
			last = &ev.State
		}
	}
	if last == nil || last.ScheduleOverride != nil {
		t.Fatalf("the last config event: %+v, want one without an override", last)
	}
}
