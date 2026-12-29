package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
)

// A schedule write replaces the whole table, so one made from an older
// table undoes what somebody else changed since: another client, the
// cloud, the inverter's panel. A command may therefore name the
// revision of the table it was made from (Command.Expect). The gateway
// compares it with the table it reads just before writing, whatever the
// app last polled (D-039).

// ErrRevision refuses an Expect that is not a ScheduleRevision, or on a
// command that writes no schedule.
var ErrRevision = errors.New("gateway: not a schedule revision")

// conflictDetail is a conflicting command's Result.Detail.
const conflictDetail = "the schedule has changed since it was read; nothing was written"

// revisionHashLen is how many bytes of the SHA-256 a revision keeps.
const revisionHashLen = 8

// The registers a revision covers, by their place in a group's row of
// the 48010 table and in its parameter block: those a client sees. Not
// the reserved word, the undocumented +9, or the mirror blocks.
var (
	revisionSlotWords  = []int{slotEn, slotStart, slotEnd, slotWorkMode, slotPackedSoc, slotFdSoc, slotFdPwr, slotUndoc8}
	revisionParamWords = []int{groupImportHi, groupImportLo, groupExportHi, groupExportLo, groupPVWord}
)

// ScheduleRevision names the content of the schedule held in the
// registers: the same table has the same revision, wherever it is read.
// "" while the table is not fully known. A group's parameter block is
// covered where it is known: the inverter may refuse some of them, so
// the revision says which it covers (its first byte, a bit per group).
func ScheduleRevision(reg func(addr int) (uint16, bool)) string {
	var blocks byte
	for k := range slotCount {
		known := true
		for _, w := range revisionParamWords {
			_, ok := reg(groupParamAddr(k) + w)
			known = known && ok
		}
		if known {
			blocks |= 1 << k
		}
	}
	return revisionOver(reg, blocks)
}

// revisionOver is the revision covering the given parameter blocks (""
// when a register is not known).
func revisionOver(reg func(addr int) (uint16, bool), blocks byte) string {
	var content []byte
	known := true
	add := func(addr int) {
		v, ok := reg(addr)
		known = known && ok
		content = binary.BigEndian.AppendUint16(content, v)
	}
	add(regModeEn)
	for k := range slotCount {
		for _, w := range revisionSlotWords {
			add(regSlotTable + slotRegs*k + w)
		}
		if blocks&(1<<k) != 0 {
			for _, w := range revisionParamWords {
				add(groupParamAddr(k) + w)
			}
		}
	}
	if !known {
		return ""
	}
	sum := sha256.Sum256(content)
	return base64.RawURLEncoding.EncodeToString(append([]byte{blocks}, sum[:revisionHashLen]...))
}

// ValidRevision reports whether rev has a revision's form.
func ValidRevision(rev string) bool {
	_, ok := revisionBlocks(rev)
	return ok
}

// revisionBlocks is which groups' parameter blocks rev covers.
func revisionBlocks(rev string) (byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(rev)
	if err != nil || len(b) != 1+revisionHashLen {
		return 0, false
	}
	return b[0], true
}

// validateExpect checks a command's Expect.
func validateExpect(c Command) error {
	if c.Expect == "" || c.Kind == KindSchedule && ValidRevision(c.Expect) {
		return nil
	}
	return ErrRevision
}

// expects reports whether c's Expect covers group k+1's parameter block.
func (c Command) expects(k int) bool {
	blocks, _ := revisionBlocks(c.Expect)
	return blocks&(1<<k) != 0
}

// revisionIn is the revision of the table in cur, covering what c's
// Expect covers.
func (c Command) revisionIn(cur map[uint16]uint16) string {
	blocks, _ := revisionBlocks(c.Expect)
	return revisionOver(readerOf(cur), blocks)
}

// readerOf looks registers up in cur.
func readerOf(cur map[uint16]uint16) func(addr int) (uint16, bool) {
	return func(addr int) (uint16, bool) {
		v, ok := cur[regAddr(addr)]
		return v, ok
	}
}

// notServed is the highest Modbus exception code that says the inverter
// does not have the registers (1 illegal function, 2 address, 3 value);
// the others are of the moment (4 failure, 6 busy).
const notServed = 3

// skipUnreadable notes the pending read's registers as unreadable when
// the inverter does not serve a parameter block the expected revision
// covers. The revision cannot match without it: the command ends as a
// conflict, and a revision made without that block can.
func (rt *rtCommand) skipUnreadable(code int) bool {
	if len(rt.reads) == 0 || rt.cmd.Kind != KindSchedule || code > notServed {
		return false
	}
	r := rt.reads[0]
	if r.addr < groupParamBase || !rt.cmd.expects((r.addr-groupParamBase)/groupParamStride) {
		return false
	}
	for i := range r.cnt {
		rt.unreadable = append(rt.unreadable, r.addr+i)
	}
	return true
}

// scheduleRegisters are the schedule's registers among a command's
// reads, without the mirror blocks.
func scheduleRegisters(read []RegisterValue) []RegisterValue {
	var out []RegisterValue
	for _, rv := range read {
		if a := int(rv.Addr); a < regMirrorBase || a >= groupParamBase {
			out = append(out, rv)
		}
	}
	return out
}
