package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// D-041: schedule profiles, named copies of the schedule applied by id.

const (
	pathProfiles = "/api/v1/schedule/profiles"
	pathApply    = pathProfiles + "/normal/apply"
	idNormal     = "normal"
	codeInvalid  = "invalid_value"
)

type profileBody struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Groups      []scheduleGroup `json:"groups"`
}

// profileHarness is the owner's table with every group's limits and solar
// flag known, on an inverter that keeps what is written to it.
func profileHarness(t *testing.T) *harness {
	t.Helper()
	h := liveHarness(t)
	for k := range 8 {
		h.seedRegs(testBase, groupParamBase+groupParamStride*k+gpPV, []uint16{pvChargeOnW})
	}
	return h
}

// saveProfile stores the groups as a new profile.
func saveProfile(t *testing.T, h *harness, name string, groups []scheduleGroup) profileBody {
	t.Helper()
	rr := h.do(t, "POST", pathProfiles, RoleStandard, profileBody{Name: name, Groups: groups})
	wantStatus(t, rr, http.StatusCreated)
	var p profileBody
	decodeJSON(t, rr, &p)
	return p
}

// running is the id of /state's schedule_profile ("": none).
func running(t *testing.T, h *harness) string {
	t.Helper()
	var st struct {
		Profile *ProfileRef `json:"schedule_profile"`
	}
	decodeJSON(t, h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil), &st)
	if st.Profile == nil {
		return ""
	}
	return st.Profile.ID
}

func apply(t *testing.T, h *harness, id string) int {
	t.Helper()
	return h.do(t, "POST", pathProfiles+"/"+id+"/apply", RoleStandard, nil).Code
}

// twoProfiles are the owner's table as "Normal", and "Holiday": no charge
// window, and a discharge to 20 % with 3 kW of export and no solar.
func twoProfiles(t *testing.T, h *harness) {
	t.Helper()
	groups := readSchedule(t, h).Groups
	saveProfile(t, h, "Normal", groups)
	limit, off := 3000, false
	groups[1].Enabled = false
	groups[3].FdSocPct, groups[3].ExportLimitW, groups[3].PV = 20, &limit, &off
	saveProfile(t, h, "Holiday", groups)
}

// TestProfileSwitch: two profiles, applied in turn: the inverter holds
// the one asked for, its limits and solar flag included (nothing of the
// other is left), and /state names it.
func TestProfileSwitch(t *testing.T) {
	h := profileHarness(t)
	twoProfiles(t, h)
	if len(h.inv.injected()) != 0 || running(t, h) != idNormal {
		t.Fatalf("defining a profile touched the inverter, or running %q", running(t, h))
	}
	for _, c := range []struct {
		id         string
		charge     bool
		soc, limit int
		pv         bool
	}{{"holiday", false, 20, 3000, false}, {idNormal, true, 50, 100000, true}} {
		if code := apply(t, h, c.id); code != http.StatusOK || running(t, h) != c.id {
			t.Fatalf("%s: %d, running %q", c.id, code, running(t, h))
		}
		now := readSchedule(t, h)
		if g := now.Groups[3]; now.Groups[1].Enabled != c.charge || g.FdSocPct != c.soc || *g.ExportLimitW != c.limit || *g.PV != c.pv {
			t.Fatalf("%s: %+v / %+v", c.id, now.Groups[1], g)
		}
	}
}

// TestProfileTurnsTheSchedulerOn: applying one runs it.
func TestProfileTurnsTheSchedulerOn(t *testing.T) {
	h := profileHarness(t)
	saveProfile(t, h, "Normal", readSchedule(t, h).Groups)
	h.seedRegs(testBase, regModeEnAddr, []uint16{0})
	if got := running(t, h); got != "" {
		t.Fatalf("scheduler off, running %q", got)
	}
	if code := apply(t, h, idNormal); code != http.StatusOK || !readSchedule(t, h).Enabled || running(t, h) != idNormal {
		t.Fatalf("apply: %d", code)
	}
}

// TestProfileWithoutTheOverride: a profile made from /state while an
// override runs leaves its window out, and /state still names the profile
// behind the override; none is applied until the override has ended.
func TestProfileWithoutTheOverride(t *testing.T) {
	h := profileHarness(t)
	until := testBase.Add(30 * time.Minute)
	wantStatus(t, h.do(t, httpPut, pathOverride, RoleStandard, overrideBody(until, 30)), http.StatusOK)
	groups := readSchedule(t, h).Groups
	if !groups[0].Enabled {
		t.Fatal("no override window in /state")
	}
	p := saveProfile(t, h, "Normal", groups)
	if p.Groups[0].Enabled || !p.Groups[1].Enabled || running(t, h) != idNormal {
		t.Fatalf("group 1 %+v, running %q", p.Groups[0], running(t, h))
	}

	sent := len(h.inv.injected())
	rr := h.do(t, "POST", pathApply, RoleInstaller, nil)
	checkProblem(t, rr, http.StatusConflict, "override_active")
	var at struct {
		Until time.Time `json:"until"`
	}
	decodeJSON(t, rr, &at)
	if !at.Until.Equal(until) || len(h.inv.injected()) != sent {
		t.Fatalf("until %v, want %v; nothing sent", at.Until, until)
	}
	wantStatus(t, h.do(t, "DELETE", pathOverride, RoleStandard, nil), http.StatusOK)
	if code := apply(t, h, idNormal); code != http.StatusOK {
		t.Fatalf("after the override: %d", code)
	}
}

// TestProfileNeverQueued: with no session, or a table not read yet, an
// apply is refused and nothing is left waiting.
func TestProfileNeverQueued(t *testing.T) {
	h := profileHarness(t)
	saveProfile(t, h, "Normal", readSchedule(t, h).Groups)
	h.gw.SetFlow("")
	checkProblem(t, h.do(t, "POST", pathApply, RoleStandard, nil), http.StatusServiceUnavailable, "inverter_offline")
	if n := len(h.gw.Pending()); n != 0 {
		t.Fatalf("%d commands waiting", n)
	}
	h.gw.SetFlow(testConnID)
	h.st.ForgetRegisters([]int{regSlotTableAddr + 5})
	checkProblem(t, h.do(t, "POST", pathApply, RoleStandard, nil), http.StatusServiceUnavailable, "schedule_unknown")
	if n := len(h.gw.Pending()); n != 0 {
		t.Fatalf("%d commands waiting", n)
	}
}

// TestProfileOverAChangedTable: the table changed on the inverter since
// the last poll; the apply reads it and goes through.
func TestProfileOverAChangedTable(t *testing.T) {
	h := profileHarness(t)
	saveProfile(t, h, "Normal", readSchedule(t, h).Groups)
	h.inv.setReg(regSlotTableAddr+10+2, 12<<8) // group 2 ends at 12:00
	h.clk.advance(time.Minute)
	if code := apply(t, h, idNormal); code != http.StatusOK || running(t, h) != idNormal {
		t.Fatalf("apply: %d, running %q", code, running(t, h))
	}
	if got := h.inv.reg(regSlotTableAddr + 10 + 2); got != 0x0D3A {
		t.Fatalf("group 2 ends at %#x", got)
	}
}

// TestProfileSaysEverything: a window in use with a setting left out is
// refused, naming it. Groups 6–8's block may be one the inverter does not
// serve: then it may be left out.
func TestProfileSaysEverything(t *testing.T) {
	h := profileHarness(t)
	full := readSchedule(t, h).Groups
	for field, drop := range map[string]func(g *scheduleGroup){
		"groups[3].import_limit_w": func(g *scheduleGroup) { g.ImportLimitW = nil },
		"groups[3].export_limit_w": func(g *scheduleGroup) { g.ExportLimitW = nil },
		"groups[3].after_cutoff":   func(g *scheduleGroup) { g.AfterCutoff = nil },
		"groups[3].pv":             func(g *scheduleGroup) { g.PV = nil },
	} {
		groups := slices.Clone(full)
		drop(&groups[3])
		p := checkProblem(t, h.do(t, "POST", pathProfiles, RoleStandard, profileBody{Name: "x", Groups: groups}), http.StatusBadRequest, codeInvalid)
		if len(p.Errors) != 1 || p.Errors[0].Field != field {
			t.Errorf("%s: %+v", field, p.Errors)
		}
	}
	groups := slices.Clone(full)
	groups[5].ImportLimitW, groups[5].ExportLimitW = nil, nil
	body := profileBody{Name: "Sixth", Groups: groups}
	checkProblem(t, h.do(t, "POST", pathProfiles, RoleStandard, body), http.StatusBadRequest, codeInvalid)
	h.st.ForgetRegisters([]int{groupParamBase + groupParamStride*5 + gpImportHi})
	wantStatus(t, h.do(t, "POST", pathProfiles, RoleStandard, body), http.StatusCreated)
}

// TestProfileDescription: the owner's notes are kept with the profile,
// trimmed, line breaks and all. They are no part of the schedule: the
// profile still runs. A replacement without them clears them.
func TestProfileDescription(t *testing.T) {
	const note = "Away: down to 20 %.\nBack to Normal on return."
	h := profileHarness(t)
	body := profileBody{Name: "Normal", Description: "  " + note + "\n", Groups: readSchedule(t, h).Groups}
	wantStatus(t, h.do(t, "POST", pathProfiles, RoleStandard, body), http.StatusCreated)
	stored := func() string {
		t.Helper()
		var list struct {
			Items []profileBody `json:"items"`
		}
		decodeJSON(t, h.do(t, httpGet, pathProfiles, RoleReadOnly, nil), &list)
		if len(list.Items) != 1 {
			t.Fatalf("%d profiles", len(list.Items))
		}
		return list.Items[0].Description
	}
	if got := stored(); got != note || running(t, h) != idNormal {
		t.Fatalf("description %q, running %q", got, running(t, h))
	}
	for _, bad := range []string{strings.Repeat("é", 501), "a\x00b"} {
		body.Description = bad
		p := checkProblem(t, h.do(t, httpPut, pathProfiles+"/"+idNormal, RoleStandard, body), http.StatusBadRequest, codeInvalid)
		if len(p.Errors) != 1 || p.Errors[0].Field != "description" || stored() != note {
			t.Fatalf("%.5q: %+v, stored %q", bad, p.Errors, stored())
		}
	}
	for _, good := range []string{strings.Repeat("é", 500), ""} {
		body.Description = good
		wantStatus(t, h.do(t, httpPut, pathProfiles+"/"+idNormal, RoleStandard, body), http.StatusOK)
		if got := stored(); got != good {
			t.Fatalf("stored %.5q, want %.5q", got, good)
		}
	}
}

// TestProfileRefusals: what PUT /schedule refuses, and Amber's mode, which
// it only keeps.
func TestProfileRefusals(t *testing.T) {
	h := profileHarness(t)
	full := readSchedule(t, h).Groups
	for name, c := range map[string]struct {
		change func(g []scheduleGroup) []scheduleGroup
		code   string
	}{
		"seven groups": {func(g []scheduleGroup) []scheduleGroup { return g[:7] }, codeInvalid},
		"vpp":          {func(g []scheduleGroup) []scheduleGroup { g[3].WorkMode = workModeVPPDischarge; return g }, codeInvalid},
		"crossing":     {func(g []scheduleGroup) []scheduleGroup { g[3].Start = tm1300; return g }, "schedule_overlap"},
		"power":        {func(g []scheduleGroup) []scheduleGroup { g[3].FdPwrW = 10501; return g }, codeInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			checkProblem(t, h.do(t, "POST", pathProfiles, RoleStandard, profileBody{Name: "x", Groups: c.change(slices.Clone(full))}), http.StatusBadRequest, c.code)
		})
	}
	checkProblem(t, h.do(t, "POST", pathProfiles, RoleReadOnly, profileBody{Name: "x", Groups: full}), http.StatusForbidden, "insufficient_role")
	checkProblem(t, h.do(t, "POST", pathProfiles+"/none/apply", RoleStandard, nil), http.StatusNotFound, "not_found")
	checkProblem(t, h.do(t, httpPut, pathProfiles+"/none", RoleStandard, profileBody{Name: "x", Groups: full}), http.StatusNotFound, "not_found")
	checkProblem(t, h.do(t, "DELETE", pathProfiles+"/none", RoleStandard, nil), http.StatusNotFound, "not_found")
}

// TestProfileNames: the id comes from the name and outlives a rename;
// names are unique whatever their case; there is a most of them; a
// restart keeps them.
func TestProfileNames(t *testing.T) {
	h := profileHarness(t)
	full := readSchedule(t, h).Groups
	if p := saveProfile(t, h, " Away: 2 weeks ", full); p.ID != "away-2-weeks" || p.Name != "Away: 2 weeks" {
		t.Fatalf("%q %q", p.ID, p.Name)
	}
	if p := saveProfile(t, h, "假日", full); p.ID != "profile" {
		t.Fatalf("id %q", p.ID)
	}
	if p := saveProfile(t, h, "节日", full); p.ID != "profile-2" {
		t.Fatalf("id %q", p.ID)
	}
	for _, name := range []string{"AWAY: 2 WEEKS", "", "a\nb", strings.Repeat("x", 41)} {
		checkProblem(t, h.do(t, "POST", pathProfiles, RoleStandard, profileBody{Name: name, Groups: full}), http.StatusBadRequest, codeInvalid)
	}
	wantStatus(t, h.do(t, httpPut, pathProfiles+"/away-2-weeks", RoleStandard, profileBody{Name: "Cautious", Groups: full}), http.StatusOK)
	wantStatus(t, h.do(t, "DELETE", pathProfiles+"/profile", RoleStandard, nil), http.StatusNoContent)
	for i := range 18 {
		saveProfile(t, h, fmt.Sprint("p", i), full)
	}
	checkProblem(t, h.do(t, "POST", pathProfiles, RoleStandard, profileBody{Name: "one more", Groups: full}), http.StatusBadRequest, codeInvalid)

	h.h = New(h.st, h.gw, h.mnt, h.tok, h.fwd, h.bus, h.clk.get)
	var list struct {
		Items []profileBody `json:"items"`
	}
	decodeJSON(t, h.do(t, httpGet, pathProfiles, RoleReadOnly, nil), &list)
	if len(list.Items) != 20 || list.Items[0].ID != "away-2-weeks" || list.Items[0].Name != "Cautious" || list.Items[1].ID != "profile-2" {
		t.Fatalf("after a restart: %d, first %+v", len(list.Items), list.Items[0].Name)
	}
}
