package gateway

import (
	"errors"
	"testing"

	"foxesslocal/internal/frame"
)

// A window's export limit (owner, 2026-11-29): each schedule group's
// parameter block (57000 + 50·(k−1), profile §5) carries an export
// limit at r3:r4 (U32 W, high word first), separate from the inverter's
// own (41023). VPPs such as Amber set it on a self-use window to stop
// exports while feed-in prices are negative. A schedule command may set
// it per group; the gateway reads the block and writes it back with
// only r3:r4 changed.

// paramBlock is group k's parameter block as the inverter holds it: the
// cloud's no-limit shape (r0 2, import and export 100000, PV 20000) and
// an inverter-kept r49.
func paramBlock(k int) []RegisterValue {
	b := make([]uint16, groupParamRegs)
	b[0], b[1], b[2], b[3], b[4], b[6], b[49] = 2, 1, 34464, 1, 34464, 20000, 55810
	base := groupParamBase + groupParamStride*(k-1)
	out := make([]RegisterValue, len(b))
	for i, v := range b {
		out[i] = RegisterValue{Addr: regAddr(base + i), Value: v}
	}
	return out
}

func TestValidateScheduleLimits(t *testing.T) {
	for _, f := range []struct {
		name string
		slot SlotField
	}{{"export", SlotExportLimit}, {"import", SlotImportLimit}} {
		for _, tc := range []struct {
			v  int
			ok bool
		}{{0, true}, {5000, true}, {groupLimitMax, true}, {-1, false}, {groupLimitMax + 1, false}} {
			c := baseSchedule()
			setSlot(&c, 3, f.slot, tc.v)
			err := validate(c)
			if tc.ok && err != nil {
				t.Errorf("%s %d: want ok, got %v", f.name, tc.v, err)
			}
			if !tc.ok && !errors.Is(err, ErrOutOfRange) {
				t.Errorf("%s %d: want ErrOutOfRange, got %v", f.name, tc.v, err)
			}
		}
	}
}

func TestScheduleReadsGroupParams(t *testing.T) {
	if n := len(scheduleReads(baseSchedule())); n != 13 {
		t.Fatalf("no export limit: %d reads, want 13", n)
	}
	for _, f := range []SlotField{SlotExportLimit, SlotImportLimit} {
		c := baseSchedule()
		setSlot(&c, 3, f, 0)
		reads := scheduleReads(c)
		if len(reads) != 14 || reads[13] != (readReq{57100, 50}) {
			t.Fatalf("group 3 %v limit: reads %v, want the 13 then 57100 x50", f, reads)
		}
	}
}

// writeAt finds the fn10 write of addr among frs.
func writeAt(t *testing.T, frs []frame.Frame, addr int) (frame.Modbus, bool) {
	t.Helper()
	for _, fr := range frs {
		mb, err := frame.ParseModbus(fr.Payload)
		if err == nil && mb.Fn == fnWriteMulti && mb.Addr == addr {
			return mb, true
		}
	}
	return frame.Modbus{}, false
}

func TestScheduleWritesExportLimit(t *testing.T) {
	c := baseSchedule()
	setSlot(&c, 3, SlotExportLimit, 0)
	cur := append(currentSet(), paramBlock(3)...)
	frs, _, err := scheduleWriteFrames(c, cur, 0x10)
	if err != nil {
		t.Fatal(err)
	}
	mb, ok := writeAt(t, frs, 57100)
	if !ok {
		t.Fatal("no 57100 write")
	}
	if mb.Count != groupParamRegs {
		t.Fatalf("57100 write x%d, want x50", mb.Count)
	}
	reg := func(i int) int { return int(mb.Data[2*i])<<8 | int(mb.Data[2*i+1]) }
	want := map[int]int{0: 2, 1: 1, 2: 34464, 3: 0, 4: 0, 6: 20000, 49: 55810}
	for i, v := range want {
		if reg(i) != v {
			t.Errorf("57100 r%d = %d, want %d", i, reg(i), v)
		}
	}
	// a limit above 65535 spans both words
	setSlot(&c, 3, SlotExportLimit, groupLimitMax)
	cur = currentSet()
	blk := paramBlock(3)
	blk[3].Value, blk[4].Value = 0, 0
	frs, _, err = scheduleWriteFrames(c, append(cur, blk...), 0x10)
	if err != nil {
		t.Fatal(err)
	}
	if mb, ok = writeAt(t, frs, 57100); !ok || reg(3) != 1 || reg(4) != 34464 {
		t.Fatalf("57100 no-limit write: %v r3:r4 %d:%d, want 1:34464", ok, reg(3), reg(4))
	}
}

func TestScheduleExportLimitHeldOrMissing(t *testing.T) {
	c := baseSchedule()
	setSlot(&c, 3, SlotExportLimit, groupLimitMax) // the block already holds it
	frs, _, err := scheduleWriteFrames(c, append(currentSet(), paramBlock(3)...), 0x10)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := writeAt(t, frs, 57100); ok {
		t.Fatal("57100 written although it holds the limit")
	}
	if _, _, err := scheduleWriteFrames(c, currentSet(), 0x10); !isMissingCur(err) {
		t.Fatalf("57100 not read: %v, want ErrMissingCurrent", err)
	}
}
