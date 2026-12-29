package gateway

import (
	"context"
	"errors"
	"testing"

	"foxesslocal/internal/frame"
)

// A schedule write may name the revision of the table it was made from
// (D-039): the gateway compares it with the table it reads just before
// writing, and writes nothing when somebody else changed it meanwhile.

// device is an inverter's registers, answering the gateway's frames.
type device map[int]uint16

// deviceOf holds the captured table, the mirrors and the parameter
// blocks of the given groups.
func deviceOf(groups ...int) device {
	d := device{}
	for _, rv := range currentSet() {
		d[int(rv.Addr)] = rv.Value
	}
	for _, k := range groups {
		for _, rv := range paramBlock(k) {
			d[int(rv.Addr)] = rv.Value
		}
	}
	return d
}

func (d device) reg(addr int) (uint16, bool) { v, ok := d[addr]; return v, ok }

func (d device) revision() string { return ScheduleRevision(d.reg) }

// serve answers every frame of the command in flight, applying its
// writes, until the command ends; it returns its result and how many
// frames were writes.
func (d device) serve(t *testing.T, gw *Gateway, inj *spyInjector, id string, from int) (Result, int) {
	t.Helper()
	writes := 0
	for i := from; i < len(inj.injected()); i++ {
		mb, err := frame.ParseModbus(pdu(t, inj.injected()[i].raw))
		if err != nil {
			t.Fatal(err)
		}
		var answer []byte
		if mb.Fn == fnRead {
			vals := map[int]uint16{}
			for r := range mb.Count {
				vals[r] = d[mb.Addr+r]
			}
			answer = readRespPDU(mb.Count, vals)
		} else {
			writes++
			for r := range mb.Count {
				d[mb.Addr+r] = uint16(mb.Data[2*r])<<8 | uint16(mb.Data[2*r+1])
			}
			answer = make([]byte, 6)
			answer[0], answer[pduFnOff] = fnUnit, fnWriteMulti
			u16BE(answer, pduAddrOff, mb.Addr)
			u16BE(answer, pduField2Off, mb.Count)
		}
		if err := ack(gw, id, answer); err != nil {
			t.Fatalf("answer to frame %d: %v", i, err)
		}
	}
	return waitRes(t, gw, id), writes
}

// TestScheduleRevision: the revision follows every register a client
// sees in the schedule, and nothing else.
func TestScheduleRevision(t *testing.T) {
	base := deviceOf(1, 2, 3, 4, 5).revision()
	if !ValidRevision(base) || deviceOf(1, 2, 3, 4, 5).revision() != base {
		t.Fatalf("revision %q: want a valid one, the same for the same table", base)
	}
	for _, addr := range seenRegisters() {
		d := deviceOf(1, 2, 3, 4, 5)
		d[addr] ^= 1
		if d.revision() == base {
			t.Errorf("a change of %d keeps the revision", addr)
		}
	}
	for _, addr := range []int{regModeEn + 1, regSlotTable + slotReserved, regSlotTable + slotUndoc9, latchBlockA + slotUndoc8, groupParamAddr(0) + 49} {
		d := deviceOf(1, 2, 3, 4, 5)
		d[addr] ^= 1
		if d.revision() != base {
			t.Errorf("a change of %d, which no client sees, changes the revision", addr)
		}
	}
}

// seenRegisters are the registers a client sees in the schedule, with
// the parameter blocks of groups 1 to 5.
func seenRegisters() []int {
	seen := []int{regModeEn}
	for k := range slotCount {
		for w := range slotReserved {
			seen = append(seen, regSlotTable+slotRegs*k+w)
		}
		seen = append(seen, regSlotTable+slotRegs*k+slotUndoc8)
	}
	for k := range 5 {
		for _, w := range []int{groupImportHi, groupImportLo, groupExportHi, groupExportLo, groupPVWord} {
			seen = append(seen, groupParamAddr(k)+w)
		}
	}
	return seen
}

// TestScheduleRevisionForm: a table not fully read has no revision, and
// only a revision's form is taken for one.
func TestScheduleRevisionForm(t *testing.T) {
	base := deviceOf(1).revision()
	d := deviceOf(1)
	delete(d, regSlotTable+slotRegs*7)
	if rev := d.revision(); rev != "" {
		t.Errorf("a table not fully read has the revision %q, want none", rev)
	}
	for _, bad := range []string{"", "x", base[1:], base + "00", "!!" + base[2:]} {
		if ValidRevision(bad) {
			t.Errorf("%q is taken for a revision", bad)
		}
	}
}

// TestScheduleExpectHolds: the table is still the one the writer saw, so
// it is written, and the result has the revision of what it wrote. Only
// the parameter blocks the revision covers are read: the inverter may
// refuse the others.
func TestScheduleExpectHolds(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, inj := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf(1, 3)
	c := baseSchedule()
	c.Expect = d.revision()
	setSlot(&c, 1, SlotEnd, 0x0C00)
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	res, writes := d.serve(t, gw, inj, id, 0)
	if res.Status != StatusAcked || res.Conflict || writes == 0 {
		t.Fatalf("%+v after %d writes, want acked", res, writes)
	}
	if d[regSlotTable+slotEnd] != 0x0C00 || res.Revision != d.revision() || res.Revision == c.Expect {
		t.Fatalf("revision %q, want the written table's %q", res.Revision, d.revision())
	}
	var blocks []int
	for _, r := range scheduleReads(c)[13:] {
		blocks = append(blocks, r.addr)
	}
	if len(blocks) != 2 || blocks[0] != groupParamAddr(0) || blocks[1] != groupParamAddr(2) {
		t.Fatalf("parameter blocks read: %v, want groups 1 and 3", blocks)
	}
}

// TestScheduleExpectStale: somebody changed a group since: nothing is
// written or counted, the result carries the table as it is now, and
// the slot is free for the next command.
func TestScheduleExpectStale(t *testing.T) {
	for name, change := range map[string]int{
		"a window":        regSlotTable + slotRegs + slotEnd,
		"an export limit": groupParamAddr(2) + groupExportLo,
	} {
		t.Run(name, func(t *testing.T) { testStale(t, change) })
	}
}

// testStale changes one register after the command's table was read.
func testStale(t *testing.T, change int) {
	clk := &vclock{now: fixedNow()}
	gw, inj := newWearGW(t, clk, WithSkipUnchanged(), WithBudgetRate(HourlyRate(1, 1)))
	d := deviceOf(1, 2, 3)
	c := baseSchedule()
	c.Expect = d.revision()
	setSlot(&c, 1, SlotEnd, 0x0C00)
	d[change]++
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	res, writes := d.serve(t, gw, inj, id, 0)
	if res.Status != StatusFailed || !res.Conflict || writes != 0 {
		t.Fatalf("%+v after %d writes, want a conflict and none", res, writes)
	}
	if now := curMap(res.Registers)[regAddr(change)]; now != d[change] {
		t.Fatalf("register %d: %d in the result, the inverter has %d", change, now, d[change])
	}
	c.Expect = d.revision()
	sent := len(inj.injected())
	if id, err = gw.Submit(context.Background(), c); err != nil {
		t.Fatalf("the next write: %v", err)
	}
	if res, _ := d.serve(t, gw, inj, id, sent); res.Status != StatusAcked {
		t.Fatalf("on the current revision: %+v", res)
	}
}

// TestScheduleExpectAlreadyHeld: a retry of a write that had landed (its
// answer was lost) names the old revision, but the inverter holds what
// it asks for: nothing is lost, so it is acknowledged.
func TestScheduleExpectAlreadyHeld(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, inj := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf(1)
	c := baseSchedule()
	c.Expect = d.revision()
	setSlot(&c, 1, SlotEnd, 0x0C00)
	d[regSlotTable+slotEnd] = 0x0C00
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	res, writes := d.serve(t, gw, inj, id, 0)
	if res.Status != StatusAcked || !res.Unchanged || writes != 0 || res.Revision != d.revision() {
		t.Fatalf("%+v after %d writes, want unchanged at %q", res, writes, d.revision())
	}
}

// TestScheduleExpectStaleMode: a change that also makes the write
// impossible (Amber's mode 9 left the group) is reported as the change.
func TestScheduleExpectStaleMode(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, inj := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf()
	d[regSlotTable+slotRegs+slotWorkMode] = wmVPPDischarge
	c := baseSchedule()
	c.Expect = d.revision()
	setSlot(&c, 2, SlotWorkMode, wmVPPDischarge)
	d[regSlotTable+slotRegs+slotWorkMode] = 7
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res, writes := d.serve(t, gw, inj, id, 0); !res.Conflict || writes != 0 {
		t.Fatalf("%+v after %d writes, want a conflict", res, writes)
	}
}

// TestExpectValidated: a revision that is not one, or on a command
// without one, never reaches the wire (C-003).
func TestExpectValidated(t *testing.T) {
	c := baseSchedule()
	c.Expect = "latest"
	if err := validate(c); !errors.Is(err, ErrRevision) {
		t.Errorf("a malformed revision: %v", err)
	}
	c = Command{Kind: KindWorkMode, Params: map[Param]int{ParamMode: 1}, Expect: deviceOf().revision()}
	if err := validate(c); !errors.Is(err, ErrRevision) {
		t.Errorf("a revision on a work mode: %v", err)
	}
}
