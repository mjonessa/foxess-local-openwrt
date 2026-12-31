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

// TestScheduleExpectNeverQueues: a write that expects a table is only
// made while its sender can be told how it ended. With no session it is
// refused; one waiting behind a poll read fails with the session.
func TestScheduleExpectNeverQueues(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, inj := newWearGW(t, clk, WithSkipUnchanged())
	c := baseSchedule()
	c.Expect = deviceOf(1).revision()

	if _, err := gw.Submit(context.Background(), pollRead()); err != nil {
		t.Fatal(err)
	}
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	gw.SetFlow("")
	if res := waitRes(t, gw, id); res.Status != StatusFailed || res.Conflict {
		t.Fatalf("waiting when the session ended: %+v, want failed", res)
	}
	if _, err := gw.Submit(context.Background(), c); !errors.Is(err, ErrNoFlow) {
		t.Fatalf("with no session: %v, want ErrNoFlow", err)
	}
	sent := len(inj.injected())
	gw.SetFlow("c2")
	if n := len(inj.injected()); n != sent {
		t.Fatalf("the next session got %d frames of a refused write", n-sent)
	}
}

// TestScheduleExpectStaleFlushes: a command waiting behind a stale write
// starts once that one is refused.
func TestScheduleExpectStaleFlushes(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, inj := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf(1)
	poll, err := gw.Submit(context.Background(), pollRead())
	if err != nil {
		t.Fatal(err)
	}
	c := baseSchedule()
	c.Expect = d.revision()
	setSlot(&c, 1, SlotEnd, 0x0C00)
	stale, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	next, err := gw.Submit(context.Background(), baseSchedule())
	if err != nil {
		t.Fatal(err)
	}
	d[regSlotTable+slotRegs+slotEnd]++
	if err := ack(gw, poll, readRespPDU(pollRead().Params[ParamCount], nil)); err != nil {
		t.Fatal(err)
	}
	reads := len(scheduleReads(c))
	for i, r := range scheduleReads(c) {
		if err := ack(gw, stale, readRespPDU(r.cnt, d.block(r))); err != nil {
			t.Fatalf("answer %d: %v", i, err)
		}
	}
	if res := waitRes(t, gw, stale); !res.Conflict {
		t.Fatalf("%+v, want a conflict", res)
	}
	if st, ok := pendingStatus(gw, next); !ok || st != StatusInFlight {
		t.Fatalf("the waiting command: %v %v, want in flight", st, ok)
	}
	if n := len(inj.injected()); n != 1+reads+1 {
		t.Fatalf("%d frames, want the poll, %d reads and the next command's first", n, reads)
	}
}

// block is the inverter's answer to one read.
func (d device) block(r readReq) map[int]uint16 {
	vals := map[int]uint16{}
	for i := range r.cnt {
		vals[i] = d[r.addr+i]
	}
	return vals
}

// TestScheduleExpectUnreadableUnchanged: the inverter holds what is asked
// for, but no longer serves a block of the revision: acknowledged, with
// a revision of what could be read, so that the next edit is guarded.
func TestScheduleExpectUnreadableUnchanged(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, _ := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf(1, 6)
	c := baseSchedule()
	c.Expect = d.revision()
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	res := d.refusing(t, gw, id, c, groupParamAddr(5))
	if want := deviceOf(1).revision(); !res.Unchanged || res.Revision != want || len(res.Unreadable) == 0 {
		t.Fatalf("%+v, want unchanged at %q", res, want)
	}
}

// TestScheduleExpectBusy: "device busy" says nothing about the block: the
// command fails like any other read, and nothing is forgotten.
func TestScheduleExpectBusy(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, _ := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf(1)
	c := baseSchedule()
	c.Expect = d.revision()
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range scheduleReads(c) {
		answer := readRespPDU(r.cnt, d.block(r))
		if r.addr == groupParamAddr(0) {
			answer = []byte{fnUnit, fnRead | exceptionBit, 6}
		}
		if ack(gw, id, answer) != nil {
			break
		}
	}
	if res := waitRes(t, gw, id); res.Status != StatusFailed || res.Conflict || len(res.Unreadable) != 0 {
		t.Fatalf("%+v, want a plain failure", res)
	}
}

// refusing answers c's reads, the one at addr with exception 2, until the
// command ends.
func (d device) refusing(t *testing.T, gw *Gateway, id string, c Command, addr int) Result {
	t.Helper()
	for _, r := range scheduleReads(c) {
		answer := readRespPDU(r.cnt, d.block(r))
		if r.addr == addr {
			answer = []byte{fnUnit, fnRead | exceptionBit, 2}
		}
		if ack(gw, id, answer) != nil {
			break // the refusal ended it
		}
	}
	return waitRes(t, gw, id)
}

// TestScheduleExpectUnreadableBlock: the inverter no longer serves a
// parameter block the revision covers. The table cannot be the expected
// one, so it is a conflict that names the block's registers, not a
// failure every retry would meet again.
func TestScheduleExpectUnreadableBlock(t *testing.T) {
	clk := &vclock{now: fixedNow()}
	gw, _ := newWearGW(t, clk, WithSkipUnchanged())
	d := deviceOf(1, 6)
	c := baseSchedule()
	c.Expect = d.revision()
	setSlot(&c, 1, SlotEnd, 0x0C00)
	id, err := gw.Submit(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	res := d.refusing(t, gw, id, c, groupParamAddr(5))
	if !res.Conflict || len(res.Unreadable) != groupParamRegs || res.Unreadable[0] != groupParamAddr(5) {
		t.Fatalf("%+v, want a conflict naming group 6's block", res)
	}

	setSlot(&c, 6, SlotExportLimit, 0) // the client sends the limit back, too
	if id, err = gw.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if res := d.refusing(t, gw, id, c, groupParamAddr(5)); !res.Conflict || len(res.Unreadable) == 0 {
		t.Fatalf("%+v, want a conflict with its limit in the write", res)
	}

	c.Expect = "" // without a revision, the limit cannot be written: a failure
	if id, err = gw.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if res := d.refusing(t, gw, id, c, groupParamAddr(5)); res.Status != StatusFailed || res.Conflict {
		t.Fatalf("%+v, want the inverter's refusal", res)
	}
}
