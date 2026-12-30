package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// D-040: identity.schedule_power is the highest fd_pwr_w the connected
// inverter accepts in a schedule group; schedule writes keep to it.

const fieldFdPwr = "fd_pwr_w" //nolint:gosec // G101: a field name, not a credential.

// seedModel records the model string register read.
func (h *harness) seedModel(model string) {
	regs := make([]uint16, 15)
	for i := range regs {
		regs[i] = ' '
		if i < len(model) {
			regs[i] = uint16(model[i])
		}
	}
	h.st.RecordRegisters(testBase, 30000, regs)
}

// schedulePowerJSON is /state's identity.schedule_power as sent ("" when
// absent).
func (h *harness) schedulePowerJSON(t *testing.T) string {
	t.Helper()
	var st struct {
		Identity map[string]json.RawMessage `json:"identity"`
	}
	decodeJSON(t, h.do(t, httpGet, "/api/v1/state", "", nil), &st)
	return string(st.Identity["schedule_power"])
}

// TestSchedulePower: present for a model with a confirmed value, without
// a token too; absent before the inverter is identified and for any other
// model; the same whatever the power limit is set to.
func TestSchedulePower(t *testing.T) {
	h := newHarness(t)
	if got := h.schedulePowerJSON(t); got != "" {
		t.Errorf("not identified: %s, want it absent", got)
	}
	for _, model := range []string{"KH8", "KH10.5", "H1-5.0-E", "ZZ-UNKNOWN-9"} {
		h.seedModel(model)
		if got := h.schedulePowerJSON(t); got != "" {
			t.Errorf("%s: %s, want it absent", model, got)
		}
	}
	h.seedModel(refModel)
	const want = `{"max_w":10500,"source":"model"}`
	for _, pct := range []uint16{100, 40} {
		h.st.RecordRegisters(testBase, regPowerLimAddr, []uint16{pct})
		if got := h.schedulePowerJSON(t); got != want {
			t.Errorf("KH10 at %d %%: %s, want %s", pct, got, want)
		}
	}
}

// checkPowerRefused: 400 on field, naming the inverter's maximum, with
// nothing sent to it.
func checkPowerRefused(t *testing.T, h *harness, path, field string, body any) {
	t.Helper()
	sent := len(h.inv.injected())
	p := checkProblem(t, h.do(t, httpPut, path, RoleStandard, body), http.StatusBadRequest, "invalid_value")
	if len(p.Errors) != 1 || p.Errors[0].Field != field || !strings.Contains(p.Errors[0].Message, "this inverter") {
		t.Errorf("%s: %+v, want %s refused by the inverter's maximum", path, p.Errors, field)
	}
	if n := len(h.inv.injected()) - sent; n != 0 {
		t.Errorf("%s: %d frames sent for a refused power", path, n)
	}
}

// TestSchedulePowerEnforced: the maximum itself is written; one watt more
// is refused, for a schedule and for an override.
func TestSchedulePowerEnforced(t *testing.T) {
	h := liveHarness(t)
	h.seedModel(refModel)
	table := readSchedule(t, h)
	for _, c := range []struct {
		w  int
		ok bool
	}{{10500, true}, {10501, false}} {
		table.Groups[1].FdPwrW = c.w
		table.Revision = ""
		ov := overrideBody(testBase.Add(30*time.Minute), 30)
		ov[fieldFdPwr] = c.w
		if !c.ok {
			checkPowerRefused(t, h, pathSchedule, "groups[1]."+fieldFdPwr, table)
			checkPowerRefused(t, h, pathOverride, fieldFdPwr, ov)
			continue
		}
		for path, body := range map[string]any{pathSchedule: table, pathOverride: ov} {
			if rr := h.do(t, httpPut, path, RoleStandard, body); rr.Code != http.StatusOK {
				t.Fatalf("%s at %d W: %d %s", path, c.w, rr.Code, rr.Body.String())
			}
		}
	}
}

// TestSchedulePowerUnknown: without a known maximum the general bound
// stays, and does not claim to be the inverter's.
func TestSchedulePowerUnknown(t *testing.T) {
	h := liveHarness(t)
	h.seedModel("KH8")
	table := readSchedule(t, h)
	table.Revision = ""
	if rr := h.do(t, httpPut, pathSchedule, RoleStandard, table); rr.Code != http.StatusOK {
		t.Fatalf("10500 W: %d %s", rr.Code, rr.Body.String())
	}
	table.Groups[1].FdPwrW = 10501
	p := checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, table), http.StatusBadRequest, "invalid_value")
	if len(p.Errors) != 1 || strings.Contains(p.Errors[0].Message, "this inverter") {
		t.Errorf("%+v, want the general bound", p.Errors)
	}
}

// TestOverSchedulePower: a group above the maximum is refused, unless it
// is off or stands as the inverter holds it: clients send the whole
// table, and an owner's group must not block every other edit.
func TestOverSchedulePower(t *testing.T) {
	const limit = 5250
	five, six := 5, 6
	on, off := true, false
	standby, selfUse := afterCutoffs[afterActionStandby], workModeSelfUse
	held := ScheduleGroup{
		Index: 1, Enabled: true, Start: tm0600, End: tm0800, WorkMode: workModeForceCharge,
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 90, FdPwrW: 8000,
		ImportLimitW: &five, ExportLimitW: &five, AfterCutoff: &standby, PV: &on,
	}
	same := scheduleGroupReq{
		Index: 1, Enabled: true, Start: tm0600, End: tm0800, WorkMode: workModeForceCharge,
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 90, FdPwrW: 8000,
	}
	for name, c := range map[string]struct {
		edit    func(g *scheduleGroupReq)
		refused bool
	}{
		"as held":               {func(*scheduleGroupReq) {}, false},
		"as held, limits too":   {func(g *scheduleGroupReq) { g.ImportLimitW, g.ExportLimitW = &five, &five }, false},
		"switched off":          {func(g *scheduleGroupReq) { g.Enabled = false }, false},
		"lowered to the limit":  {func(g *scheduleGroupReq) { g.FdPwrW = limit }, false},
		"lowered, still over":   {func(g *scheduleGroupReq) { g.FdPwrW = limit + 1 }, true},
		"another start":         {func(g *scheduleGroupReq) { g.Start = "06:10" }, true},
		"another end":           {func(g *scheduleGroupReq) { g.End = "08:10" }, true},
		"another mode":          {func(g *scheduleGroupReq) { g.WorkMode = workModeForceDischarge }, true},
		"another max SoC":       {func(g *scheduleGroupReq) { g.MaxSocPct = 90 }, true},
		"another min SoC":       {func(g *scheduleGroupReq) { g.MinSocOnGridPct = 20 }, true},
		"another cut-off":       {func(g *scheduleGroupReq) { g.FdSocPct = 80 }, true},
		"another import limit":  {func(g *scheduleGroupReq) { g.ImportLimitW = &six }, true},
		"another export limit":  {func(g *scheduleGroupReq) { g.ExportLimitW = &six }, true},
		"another after-cutoff":  {func(g *scheduleGroupReq) { g.AfterCutoff = &selfUse }, true},
		"another from-PV power": {func(g *scheduleGroupReq) { g.PV = &off }, true},
	} {
		g := same
		c.edit(&g)
		p := overSchedulePower([]scheduleGroupReq{g}, []ScheduleGroup{held}, limit)
		if (p != nil) != c.refused {
			t.Errorf("%s: %+v, want refused %v", name, p, c.refused)
		}
	}
	if p := overSchedulePower([]scheduleGroupReq{same}, nil, limit); p == nil {
		t.Error("nothing held is known: want it refused")
	}
	wasOff := held
	wasOff.Enabled = false
	if p := overSchedulePower([]scheduleGroupReq{same}, []ScheduleGroup{wasOff}, limit); p == nil {
		t.Error("switched on: want it refused")
	}
}

// lowPowerHarness is liveHarness with an inverter that accepts 5000 W:
// the owner's force groups (2 and 4) are above that.
func lowPowerHarness(t *testing.T) *harness {
	t.Helper()
	h := liveHarness(t)
	h.srv.powerFor = func(string) *SchedulePower { return &SchedulePower{MaxW: 5000, Source: powerFromModel} }
	// the owner's groups use solar as the client sees it, the self-use one too
	for _, k := range []int{1, 3, 5} {
		h.seedRegs(testBase, groupParamBase+groupParamStride*k+gpPV, []uint16{pvChargeOnW})
	}
	return h
}

// TestOwnersGroupAboveTheMaximum: groups the inverter already holds above
// its maximum block neither an edit of another group nor an override, and
// stay as they are; changing one of them is refused.
func TestOwnersGroupAboveTheMaximum(t *testing.T) {
	h := lowPowerHarness(t)
	table := readSchedule(t, h)
	table.Groups[5].MinSocOnGridPct = 15
	if rr := h.do(t, httpPut, pathSchedule, RoleStandard, table); rr.Code != http.StatusOK {
		t.Fatalf("edit of group 6: %d %s", rr.Code, rr.Body.String())
	}
	ov := overrideBody(testBase.Add(30*time.Minute), 30)
	for _, step := range []struct {
		method string
		body   any
	}{{httpPut, ov}, {httpDelete, nil}} {
		if rr := h.do(t, step.method, pathOverride, RoleStandard, step.body); rr.Code != http.StatusOK {
			t.Fatalf("%s override: %d %s", step.method, rr.Code, rr.Body.String())
		}
	}
	if w := h.inv.reg(regSlotTableAddr + 10 + 6); w != 10500 {
		t.Fatalf("group 2's power is %d now, want the owner's 10500", w)
	}
	ov[fieldFdPwr] = 5001
	checkPowerRefused(t, h, pathOverride, fieldFdPwr, ov)
	checkPowerRefused(t, h, pathSchedule, "groups[1]."+fieldFdPwr, edited(readSchedule(t, h), tm1300))
}

// TestOverPowerOnAnOlderSchedule: the owner lowered a group's power after
// the client read it. Its edit of another group is a conflict, which it
// knows to solve, not a refusal of a group it never touched.
func TestOverPowerOnAnOlderSchedule(t *testing.T) {
	h := lowPowerHarness(t)
	read := readSchedule(t, h)
	h.seedRegs(testBase, regSlotTableAddr+10+6, []uint16{4000})
	read.Groups[5].MinSocOnGridPct = 15
	sent := len(h.inv.injected())
	checkProblem(t, h.do(t, httpPut, pathSchedule, RoleStandard, read), http.StatusConflict, "schedule_changed")
	if n := len(h.inv.injected()) - sent; n != 0 {
		t.Fatalf("%d frames sent", n)
	}
	now := readSchedule(t, h)
	now.Groups[5].MinSocOnGridPct = 15
	now.Groups[3].Enabled = false
	if rr := h.do(t, httpPut, pathSchedule, RoleStandard, now); rr.Code != http.StatusOK {
		t.Fatalf("redone: %d %s", rr.Code, rr.Body.String())
	}
}
