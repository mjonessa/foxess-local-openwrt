# Schedule after-cutoff + PV write fields — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make a force window's after-cutoff action and its from-PV flag writable from foxess-local's schedule editor, with the same treatment as every other schedule field (no gating, no dialogs), and relabel the force-charge power control to what it actually is on the wire.

**Architecture:** Two new optional schedule params in the gateway (`SlotAfterAction` = 48010 row +8 word, `SlotPVCharge` = group parameter block r6), validated at Submit (C-003) and encoded in the existing read-modify-write push; the API maps friendly names onto wire codes and extends the change summary; the UI gains an after-cutoff select and a PV checkbox on force rows and relabels the force-charge power input. Grid charging needs **no new field**: on a force-charge row the existing fd_pwr word (row +6) *is* the grid-charge power (free W, 0 = off; profile §5 "48010 +6 on a force-charge group"), so only the label changes.

**Tech Stack:** Go 1.27 (single binary, pure-Go deps), vanilla JS UI with `tr()` i18n across five catalogues, synctest for time-driven logic (not needed here), RFC 7807 problems.

**Spec:** `docs/recon/schedule-field-expansion.md` (ops 3, 6, 8, 11) and `docs/recon/protocol-profile.md` §5 (rows "48010 +8", "48010 +6 on a force-charge group", "57000/…/r6 = from-PV power", "15200 ×50").

## Global Constraints

- C-003: every operator command passes one validated, range-clamping gateway; unknown/out-of-range params error at `Submit`, never on the wire.
- C-004: red-first TDD; time-driven logic under `synctest` (this plan has none).
- C-005: REST API is self-owned; request/response names are ours (`after_cutoff`, `pv`).
- C-008 untouched: no new driver feature, no grant routing — these fields join the existing `schedule` feature like every other schedule field.
- Wire facts to honour exactly: after-cutoff codes are 1 = standby and 3 = self-use; the cloud's Back Up and Feed in Priority options collapse to 3 and their distinction rides a follow-up 15200 r3 request we do **not** replicate (carrier role open, profile §5 "15200 ×50"). From-PV power is 20000 (on) / 0 (off). Force-charge row +6 is free W 0..10500 with 0 = grid charge off.
- Mirror blocks and 15200 are preserved from the read, never written for these fields (mirror +8 encoding open, profile §5).
- UI text: every user-visible string in `internal/web/static/js/*.js` goes through `tr("English text", {vars})` with a double-quoted literal key; every new string needs entries in all five catalogues `internal/web/static/i18n/{de,fr,it,es,zh-Hans}.json` with identical `{placeholders}` (`TestCatalogues` fails otherwise; `go run ./tools/i18n` lists gaps).
- Privacy: repo is public; placeholder serials/addresses only in any new fixture or doc example.
- Changelog: every notable change adds an entry under `## [Unreleased]` in `CHANGELOG.md` (`tools/changelog check` enforces format).
- Commits: use the eval `commit` namespace (`d = await commit.draft()`, `await d.commit(subject, [body])`), never bare `git commit`.

---

### Task 1: Gateway — optional after-action (+8) and PV (r6) params

**Files:**
- Modify: `internal/gateway/params.go` (new `SlotField` vars after `SlotImportLimit`)
- Modify: `internal/gateway/gateway.go:421-445` (`slot` struct, `parseSlots`), `internal/gateway/gateway.go:535-560` (`scheduleParamKeys`, range validation)
- Modify: `internal/gateway/frames.go` (`unusedSlot`/`unusedShape` ~:408-418, `scheduleReads` ~:211-226, `slotLimitPatches` ~:360-372, `limitPatch` ~:374-378, `groupLimitBlock` ~:380-405, `slotTableBlock` ~:451-478)
- Test: `internal/gateway/frames_test.go` (append new tests)

**Interfaces:**
- Consumes: existing `SlotParam(k, f)`, `Command.Params`, `scheduleWriteFrames`, `validate`.
- Produces: `gateway.SlotAfterAction`, `gateway.SlotPVCharge` (both `SlotField`), param values: after-action ∈ {1,3}, PV ∈ {0,20000}; `limitPatch.word` single-word field.

- [ ] **Step 1: Write the failing tests**

Append to `internal/gateway/frames_test.go` (the file's existing idioms: `newTestGW`, `baseSchedule`, `currentSet`, `seedGroupParam`, `writeBlocks`, `rawsOf`, `blockVals`, `defaultEnvFn`, `fixedNow`):

```go
// TestScheduleAfterActionAndPVWords: the +8 word follows the command
// when the param is present and is preserved from the read when absent;
// the group parameter block's r6 carries the from-PV power the same way.
func TestScheduleAfterActionAndPVWords(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, _ := newTestGW(t, clk)
	cur := seedGroupParam(currentSet(), 35000) // group-1 r6 stays at the captured 20000

	c := baseSchedule()
	c.Params[SlotParam(1, SlotAfterAction)] = 3
	frs, err := gw.BuildFrames(c, cur, defaultEnvFn)
	if err != nil {
		t.Fatalf("BuildFrames: %v", err)
	}
	writes := writeBlocks(t, rawsOf(t, frs[len(scheduleReads(c)):]))
	table, ok := writes[regSlotTable]
	if !ok {
		t.Fatal("no write block at 48010")
	}
	if table[slotUndoc8] != 3 {
		t.Errorf("slot-1 +8 = %d, want 3", table[slotUndoc8])
	}
	held := blockVals(cur, regSlotTable, blockSlotCnt)
	for k := 1; k < slotCount; k++ {
		if got, want := table[slotRegs*k+slotUndoc8], held[slotRegs*k+slotUndoc8]; got != want {
			t.Errorf("slot %d +8 = %d, want the preserved %d", k+1, got, want)
		}
	}

	c2 := baseSchedule()
	c2.Params[SlotParam(1, SlotPVCharge)] = 0
	frs2, err := gw.BuildFrames(c2, cur, defaultEnvFn)
	if err != nil {
		t.Fatalf("BuildFrames: %v", err)
	}
	found := false
	for _, r := range scheduleReads(c2) {
		if r.addr == groupParamBase && r.cnt == groupParamRegs {
			found = true
		}
	}
	if !found {
		t.Error("scheduleReads misses the group parameter block for a PV param")
	}
	writes2 := writeBlocks(t, rawsOf(t, frs2[len(scheduleReads(c2)):]))
	b, ok := writes2[groupParamBase]
	if !ok {
		t.Fatal("no write block at 57000")
	}
	if b[groupPVWord] != 0 {
		t.Errorf("r6 = %d, want 0", b[groupPVWord])
	}
	if b[groupImportHi] != 0 || b[groupImportLo] != 35000 {
		t.Errorf("block not preserved from the read: %+v", b)
	}

	for _, bad := range []struct {
		f SlotField
		v int
	}{{SlotAfterAction, 2}, {SlotPVCharge, 1}} {
		c := baseSchedule()
		c.Params[SlotParam(1, bad.f)] = bad.v
		if _, err := gw.BuildFrames(c, cur, defaultEnvFn); err == nil {
			t.Errorf("%s = %d accepted", bad.f, bad.v)
		}
	}
}
```

The test reuses only helpers that already exist in the package's tests; no new fixtures.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/gateway/ -run TestScheduleAfterActionAndPV -v`
Expected: FAIL — `undefined: SlotAfterAction` (compile error is the failure signal here).

- [ ] **Step 3: Add the params**

In `internal/gateway/params.go`, after the `SlotImportLimit` block:

```go
// SlotAfterAction is a force window's action once it reaches its cut-off
// SoC (the 48010 row's +8 word): wire code 1 = standby, 3 = self-use.
// The cloud's Back Up and Feed in Priority options collapse to 3 and
// their distinction rides a follow-up 15200 r3 request whose device
// role is open (profile §5), so foxess-local offers only the two codes
// the wire distinguishes. Optional: absent preserves the read value.
var SlotAfterAction = SlotField{"afteraction"}

// SlotPVCharge is a group's from-PV power (r6 of its parameter block,
// 57000 + 50·(k−1)): 20000 = on, 0 = off (profile §5). Optional:
// absent keeps what the inverter holds.
var SlotPVCharge = SlotField{"pv"}
```

- [ ] **Step 4: Plumb the +8 word through the slot table**

In `internal/gateway/gateway.go`:

```go
type slot struct {
	en, start, end, wm, maxsoc, minsoc, fdsoc, fdpwr int
	afteraction                                       int // -1 = absent: preserve the read
}
```

In `parseSlots`, inside the per-slot closure after `s.fdpwr = g(SlotFdPwr)`:

```go
		s.afteraction = -1
		if v, ok := c.Params[SlotParam(k+1, SlotAfterAction)]; ok {
			s.afteraction = v
		}
```

In `internal/gateway/frames.go`, `unusedSlot` gains `afteraction: -1` and `unusedShape` compares ignoring the sentinel:

```go
var unusedSlot = slot{wm: 1, maxsoc: socMax, minsoc: slotSocMin, fdsoc: slotSocMin, afteraction: -1}

func unusedShape(s slot) slot {
	base := s
	base.afteraction = 0
	if base == (slot{}) {
		return unusedSlot
	}
	return s
}
```

And in `slotTableBlock`, replace the preserve loop:

```go
		table[off+slotReserved] = 0
		if s.afteraction >= 0 {
			//nolint:gosec // G115: validated 1 or 3.
			table[off+slotUndoc8] = uint16(s.afteraction)
		} else {
			table[off+slotUndoc8] = cur[regAddr(regSlotTable+off+slotUndoc8)] // presence checked
		}
		table[off+slotUndoc9] = cur[regAddr(regSlotTable+off+slotUndoc9)] // presence checked
```

(Mirror blocks keep preserving +8 untouched — `mirrorBlock` does not mention `slotUndoc8` except the r28 latch, which stays as is.)

- [ ] **Step 5: Plumb the PV word through the parameter blocks**

In `frames.go`, add a single-word form to the patch type and honour it in `groupLimitBlock`:

```go
type limitPatch struct {
	v    int
	hi   int // word index of the U32 high word
	lo   int // word index of the U32 low word
	word int // >= 0: single-word write at this index instead of a pair
}
```

```go
	for _, p := range patches {
		if p.word >= 0 {
			//nolint:gosec // G115: v validated 0 or 20000.
			w := uint16(p.v)
			if block[p.word] == w {
				continue
			}
			block[p.word] = w
			changed = true
			continue
		}
		//nolint:gosec // G115: v validated 0..100000, fits a U32.
		hi, lo := uint16(p.v>>wordShift), uint16(p.v)
		if block[p.hi] == hi && block[p.lo] == lo {
			continue
		}
		block[p.hi], block[p.lo] = hi, lo
		changed = true
	}
```

Add the offset constant next to the group-parameter constants (~:31-34): `groupPVWord = 6 // r6: from-PV power, 20000 on / 0 off`. Extend `slotLimitPatches`:

```go
	if v, ok := c.Params[SlotParam(k+1, SlotPVCharge)]; ok {
		patches = append(patches, limitPatch{v: v, word: groupPVWord})
	}
```

Extend `scheduleReads` so a PV param also triggers the group block read:

```go
		_, hasPV := c.Params[SlotParam(k+1, SlotPVCharge)]
		if hasExport || hasImport || hasPV {
			out = append(out, readReq{groupParamAddr(k), groupParamRegs})
		}
```

- [ ] **Step 6: Validate the new params at Submit (C-003)**

In `gateway.go`, extend `scheduleParamKeys`:

```go
		keys[SlotParam(k+1, SlotExportLimit)] = true
		keys[SlotParam(k+1, SlotImportLimit)] = true
		keys[SlotParam(k+1, SlotAfterAction)] = true
		keys[SlotParam(k+1, SlotPVCharge)] = true
```

and extend the schedule range validation (the function `validateLimitParams` belongs to — add alongside it):

```go
// validateScheduleExtras checks the optional after-action and from-PV
// words (C-003): the wire distinguishes only 1 and 3 after cut-off,
// and only 0 / 20000 for from-PV power.
func validateScheduleExtras(c Command) error {
	for k := range slotCount {
		if v, ok := c.Params[SlotParam(k+1, SlotAfterAction)]; ok && v != 1 && v != 3 {
			return fmt.Errorf("%w: %d_afteraction = %d, want 1 or 3", ErrOutOfRange, k+1, v)
		}
		if v, ok := c.Params[SlotParam(k+1, SlotPVCharge)]; ok && v != 0 && v != 20000 {
			return fmt.Errorf("%w: %d_pv = %d, want 0 or 20000", ErrOutOfRange, k+1, v)
		}
	}
	return nil
}
```

Call it from the schedule branch of `validate` (wherever `validateLimitParams` is invoked for `KindSchedule`; add `validateScheduleExtras(c)` next to that call).

- [ ] **Step 7: Run the tests to verify they pass**

Run: `go test ./internal/gateway/ -v`
Expected: PASS, including the pre-existing schedule frame tests (the +8 preserve path must not regress).

- [ ] **Step 8: Commit**

Use the commit namespace: subject `feat(gateway): writable after-action and from-PV schedule words`.

---

### Task 2: API — request fields, validation, read-back, change summary

**Files:**
- Modify: `internal/api/handlers_commands.go` (`scheduleGroupReq` :461-478, `validateScheduleGroup` :675-740, `scheduleGroupDiff` :580-613)
- Test: `internal/api/handlers_commands_test.go` (or the file holding the existing `PUT /schedule` tests — match its harness)

**Interfaces:**
- Consumes: `gateway.SlotAfterAction`, `gateway.SlotPVCharge` (Task 1).
- Produces: request JSON `after_cutoff` ("standby" | "self-use", optional) and `pv` (bool, optional) on each group of `PUT /schedule`; read-back `ScheduleGroup.AfterCutoff` / `.PV` already exist (`internal/api/handlers_state.go:214,220`); summary parts "G%d after cutoff …" and "G%d from-PV …".

- [ ] **Step 1: Write the failing tests**

```go
// TestScheduleAfterCutoffAndPVWire: friendly names map onto the wire
// codes; names the wire cannot distinguish are refused; the change
// summary names both fields. Ensure the test file imports
// foxesslocal/internal/gateway.
func TestScheduleAfterCutoffAndPVWire(t *testing.T) {
	sp := func(s string) *string { return &s }
	bp := func(b bool) *bool { return &b }
	groups := func() []scheduleGroupReq {
		gs := make([]scheduleGroupReq, 8)
		for i := range gs {
			gs[i] = scheduleGroupReq{Index: i + 1, Enabled: i == 0, Start: "11:02", End: "11:59",
				WorkMode: "force-charge", MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 9000}
		}
		return gs
	}

	req := scheduleRequest{Enabled: true, Groups: groups()}
	req.Groups[0].AfterCutoff = sp("standby")
	req.Groups[0].PV = bp(true)
	params, out, p := validateSchedule(req)
	if p != nil {
		t.Fatalf("valid request refused: %v", p)
	}
	if got := params[gateway.SlotParam(1, gateway.SlotAfterAction)]; got != 1 {
		t.Errorf("after_cutoff standby = %d, want 1", got)
	}
	if got := params[gateway.SlotParam(1, gateway.SlotPVCharge)]; got != 20000 {
		t.Errorf("pv true = %d, want 20000", got)
	}
	if out.Groups[0].AfterCutoff == nil || *out.Groups[0].AfterCutoff != "standby" {
		t.Errorf("read-back after_cutoff = %v", out.Groups[0].AfterCutoff)
	}
	if out.Groups[0].PV == nil || !*out.Groups[0].PV {
		t.Errorf("read-back pv = %v", out.Groups[0].PV)
	}

	req.Groups[0].AfterCutoff = sp("back-up")
	if _, _, p := validateSchedule(req); p == nil {
		t.Error("back-up must be refused: the wire collapses it into self-use")
	}

	req.Groups[0].AfterCutoff = sp("self-use")
	req.Groups[0].PV = bp(false)
	params, _, p = validateSchedule(req)
	if p != nil {
		t.Fatalf("valid request refused: %v", p)
	}
	if got := params[gateway.SlotParam(1, gateway.SlotAfterAction)]; got != 3 {
		t.Errorf("after_cutoff self-use = %d, want 3", got)
	}
	if got := params[gateway.SlotParam(1, gateway.SlotPVCharge)]; got != 0 {
		t.Errorf("pv false = %d, want 0", got)
	}

	req.Groups[0].Enabled = false
	_, out, p = validateSchedule(req)
	if p != nil {
		t.Fatalf("disabled group refused: %v", p)
	}
	if out.Groups[0].AfterCutoff != nil || out.Groups[0].PV != nil {
		t.Error("disabled group must not carry after_cutoff/pv")
	}

	old := ScheduleGroup{Index: 1, Enabled: true, Start: "11:02", End: "11:59", WorkMode: "force-charge",
		MaxSocPct: 100, MinSocOnGridPct: 10, FdSocPct: 50, FdPwrW: 9000,
		AfterCutoff: sp("standby"), PV: bp(true)}
	next := old
	next.AfterCutoff = sp("self-use")
	next.PV = bp(false)
	d := strings.Join(scheduleGroupDiff(old, next, nil, nil), "; ")
	if !strings.Contains(d, "after cutoff") || !strings.Contains(d, "from-PV") {
		t.Errorf("summary missing new fields: %q", d)
	}
}
```


- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/api/ -run TestScheduleAfterCutoffAndPVWire -v`
Expected: FAIL — `req.Groups[0].AfterCutoff undefined`.

- [ ] **Step 3: Request fields and validation**

In `scheduleGroupReq`, after `ImportLimitW`:

```go
	// AfterCutoff is a force window's action once it reaches its cut-off
	// SoC: "standby" (wire 1) or "self-use" (wire 3). The cloud's Back Up
	// and Feed in Priority options collapse to 3 on the wire and their
	// distinction rides a follow-up 15200 r3 request we do not replicate
	// (profile §5), so only the two distinguished codes are offered.
	// Absent keeps what the inverter holds.
	AfterCutoff *string `json:"after_cutoff,omitempty"`
	// PV is the window's from-PV power flag (57000+50·(k−1) r6:
	// true = 20000, false = 0). Absent keeps what the inverter holds.
	PV *bool `json:"pv,omitempty"`
```

In `validateScheduleGroup`, after the import/export param calls and **before** the `if !g.Enabled` branch, nothing; inside the enabled path after the `fd_pwr_w` range check add:

```go
	if g.AfterCutoff != nil {
		code, ok := afterCutoffCodesReverse[*g.AfterCutoff]
		if !ok {
			return nil, ScheduleGroup{}, 0, 0, badFieldPtr(prefix+".after_cutoff", "must be \"standby\" or \"self-use\"")
		}
		params[gateway.SlotParam(k, gateway.SlotAfterAction)] = code
	}
	if g.PV != nil {
		v := 0
		if *g.PV {
			v = 20000
		}
		params[gateway.SlotParam(k, gateway.SlotPVCharge)] = v
	}
```

with, next to `afterCutoffs` in `handlers_state.go`:

```go
// afterCutoffCodesReverse is afterCutoffs inverted (1 -> "standby",
// 3 -> "self-use"); the map literal order makes this deterministic.
var afterCutoffCodesReverse = map[string]int{"standby": 1, "self-use": 3}
```

In the disabled branch, clear both: `out.AfterCutoff, out.PV = nil, nil` (they are zero-valued already — the branch returns early, so nothing to add; the test asserts it). In the enabled path set the read-back: after `out.FdPwrW = g.FdPwrW` add:

```go
	if g.AfterCutoff != nil {
		name := *g.AfterCutoff
		out.AfterCutoff = &name
	}
	if g.PV != nil {
		v := *g.PV
		out.PV = &v
	}
```

- [ ] **Step 4: Change summary**

In `scheduleGroupDiff`, after the `FdPwrW` part:

```go
	if (o.AfterCutoff == nil) != (g.AfterCutoff == nil) ||
		(o.AfterCutoff != nil && g.AfterCutoff != nil && *o.AfterCutoff != *g.AfterCutoff) {
		parts = append(parts, fmt.Sprintf("G%d after cutoff %s → %s", g.Index,
			afterCutoffLabel(o.AfterCutoff), afterCutoffLabel(g.AfterCutoff)))
	}
	if (o.PV == nil) != (g.PV == nil) || (o.PV != nil && g.PV != nil && *o.PV != *g.PV) {
		parts = append(parts, fmt.Sprintf("G%d from-PV %s", g.Index, boolFlipPtr(o.PV)))
	}
```

with helpers next to `boolFlip`:

```go
func afterCutoffLabel(v *string) string {
	if v == nil {
		return "unknown"
	}
	return *v
}

func boolFlipPtr(was *bool) string {
	if was != nil && *was {
		return "on → off"
	}
	if was == nil {
		return "unknown → off"
	}
	return "off → on"
}
```

- [ ] **Step 5: Run to verify pass**

Run: `go test ./internal/api/ -v`
Expected: PASS.

- [ ] **Step 6: Commit**

Subject: `feat(api): after-cutoff and from-PV on PUT /schedule`.

---

### Task 3: UI — editor controls, relabel, i18n

**Files:**
- Modify: `internal/web/static/js/app.js` (force-row form ~:2525-2560, `schedDetail` ~:2473-2484, collect ~:4195-4220)
- Modify: `internal/web/static/i18n/{de,fr,it,es,zh-Hans}.json`
- Test: `go run ./tools/i18n` + `go test ./internal/web/...` (TestCatalogues)

**Interfaces:**
- Consumes: `PUT /schedule` body fields `after_cutoff`, `pv` (Task 2); state `ScheduleGroup.after_cutoff` / `.pv` (already emitted).
- Produces: editor controls named `g${i}-after` (select) and `g${i}-pv` (checkbox) on force rows; payload keys `after_cutoff`, `pv`.

- [ ] **Step 1: Editor controls**

In the force-row `<div class="fields two force">` block, after the Power label, add (inside the same div, as a second row of two labels is not needed — place the select and checkbox in a new `<div class="fields two force">`):

```js
      <div class="fields two force"${force ? "" : " hidden"}>
        <label>${esc(tr("After cutoff"))}<select name="g${i}-after" data-held="${esc(g.after_cutoff ?? "")}" data-init="${esc(afterInit)}"${dis}>
          <option value="standby"${afterInit === "standby" ? " selected" : ""}>${esc(tr("Standby"))}</option>
          <option value="self-use"${afterInit === "self-use" ? " selected" : ""}>${esc(tr("Self-use"))}</option>
        </select></label>
        <label><input type="checkbox" name="g${i}-pv" data-held="${g.pv == null ? "" : (g.pv ? "1" : "0")}" data-init="${g.pv == null ? "0" : (g.pv ? "1" : "0")}"${dis}${g.pv ? " checked" : ""}> ${esc(chg ? tr("Charge from solar") : tr("Discharge with solar"))}</label>
      </div>
```

where `chg` is the existing `const chg = g.work_mode === "force-charge";` — hoist it into the row-render function scope if it is local to `schedDetail` (move the declaration above both functions). Also compute next to it:

```js
  const afterInit = g.after_cutoff ?? "self-use";
```

and use it for both the `selected` attributes and `data-init`: without a `selected` attribute the browser renders the first option ("standby"), so a held "self-use" (or null) row would render "standby" while `data-init` claimed "self-use" — and collect sends whenever the rendered value differs from init, silently rewriting the held action to standby on every save. With init == rendered value, an untouched select sends nothing, including the edge where a row rendered non-force is switched to force-charge and saved.

Relabel the Power input in the same force block:

```js
        <label>${esc(chg ? tr("Charge from grid") : tr("Power"))}<span class="unit-in"><input type="number" inputmode="numeric" min="0" max="10500" step="1" name="g${i}-fdpwr" value="${g.fd_pwr_w}"${dis}><span>W</span></span></label>
```

In `schedDetail`, drop the now-false trailing sentence (`Set in the FoxESS app; saving here keeps them.`) and instead render, when the group is a force window:

```js
  if (chg) items.push(tr("The FoxESS app's Back up and Feed in priority options collapse to Self-use on the wire; foxess-local does not replicate their follow-up request."));
```

- [ ] **Step 2: Collect the fields on save**

In the collect function, inside the per-group loop next to the export/import handling:

```js
    const afterSel = q("after");
    const pvBox = q("pv");
    let afterCutoff, pv;
    if (enabled && forceRow && afterSel) {
      const held = afterSel.dataset.held;
      if (held !== "" || afterSel.value !== afterSel.dataset.init) afterCutoff = afterSel.value;
    }
    if (enabled && forceRow && pvBox) {
      const held = pvBox.dataset.held;
      if (held !== "" || (pvBox.checked ? "1" : "0") !== pvBox.dataset.init) pv = pvBox.checked;
    }
```

where `forceRow` is the row's force-mode flag already computed for the `hidden` attribute (reuse it; compute as `FORCE_MODES.includes(workModeValue)` where `workModeValue` is the mode select's current value at collect time — the mode select may have changed since render, so re-read `q("mode").value`). Extend the pushed object:

```js
      ...(afterCutoff != null ? { after_cutoff: afterCutoff } : {}),
      ...(pv != null ? { pv } : {}),
```

Rule encoded above: send when the inverter's held value is known (matches the cloud's full-push-always semantics), otherwise only when the user moved the control away from its rendered initial state (never turn an unknown flag off by accident).

- [ ] **Step 3: Catalogues**

New keys (English source): `After cutoff`, `Standby`, `Charge from grid`, `Charge from solar`, `Discharge with solar`, `The FoxESS app's Back up and Feed in priority options collapse to Self-use on the wire; foxess-local does not replicate their follow-up request.` Reuse the existing self-use label key if one already exists for work modes (check `SCHED_TEXT`); otherwise add `Self-use` too. Add translations for all five catalogues with identical placeholders (none here). Run:

Run: `go run ./tools/i18n`
Expected: no missing entries.

- [ ] **Step 4: Verify**

Run: `go test ./internal/web/... -run TestCatalogues -v` and `go run ./tools/devui` briefly to eyeball the editor (a force row shows the select + checkbox; the force-charge row's power label reads "Charge from grid"). Then verify the no-touch invariant end to end: on a force row whose held after-cutoff is self-use (or set it once via the select, reload, and leave the select alone), save without touching the control, then read the audit (`GET /api/v1/audit` or the devui activity log): there must be no "after cutoff" entry — collect sent nothing. Same for the PV checkbox when its held value matches the rendered state. devui needs no inverter; note both results in the commit body.

- [ ] **Step 5: Commit**

Subject: `feat(web): after-cutoff and from-PV controls in the schedule editor`.

---

### Task 4: Docs, changelog, full verification

**Files:**
- Modify: `docs/recon/protocol-profile.md` (§5: the "48010 +8" row gains "foxess-local writes +8 from intent when the operator sets it; mirror blocks still preserve it; the 15200 r3 follow-up is not replicated"; the "48010 +6 on a force-charge group" row gains "foxess-local exposes this as the force-charge row's Charge from grid control")
- Modify: `docs/recon/schedule-field-expansion.md` (ops 6 and 3 status notes: op 6 closed — grid charge is the row +6 free-W word, 0 = off, 9310 rode as itself; after-action writable subset {standby, self-use} with the collapse documented)
- Modify: `CHANGELOG.md` (one `## [Unreleased]` entry)
- Test: whole-repo checks below

- [ ] **Step 1: Doc edits** (exact sentences above; keep table/paragraph style of each file)
- [ ] **Step 2: Changelog entry** — e.g. `- Schedule windows: the after-cutoff action (standby / self-use) and the from-PV flag are editable in the window editor; the force-charge row's power control is labelled Charge from grid, matching the wire.`
- [ ] **Step 3: Verification**

Run: `go build ./... && go test ./... && go run ./tools/i18n && prek run --all-files`
Expected: all green. (`tools/changelog check` runs inside prek.)

- [ ] **Step 4: Commit**

Subject: `docs: after-cutoff and from-PV wire facts; changelog`.

---

## Out of scope (recorded, not implemented)

- Writing the 15200 r3 follow-up or mirror +8 words: carrier encodings open (profile §5); preserved from the read.
- Per-field grant routing / confirm dialog: declined by the owner 2026-12-19 — these fields get the same treatment as every other schedule field.
- Charge-from-grid as a separate field: unnecessary — it is the existing fd_pwr word on force-charge rows (relabelling only).
- min-SoC floor behaviour (op 8): behavioural probe, still open.