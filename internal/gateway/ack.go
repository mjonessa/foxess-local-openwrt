package gateway

import (
	"fmt"
	"time"

	"foxesslocal/internal/frame"
)

// exceptionBit marks a Modbus exception response (fn | 0x80, then the
// exception code).
const exceptionBit = 0x80

// rtCommand is the runtime state of one submitted command.
type rtCommand struct {
	id           string
	cmd          Command
	enqAt        time.Time
	startedAt    time.Time // its first frame was injected
	lastActivity time.Time // last device response (the inFlightTTL base)
	status       Status
	detail       string
	reads        []readReq // pending read-phase requests (FIFO)
	// readSentAt / readAnsweredAt: the last read request's injection and
	// its answer (Result.SentAt / AnsweredAt)
	readSentAt, readAnsweredAt time.Time
	// writes: injected, awaiting their ACK — at most one in flight
	// (the write phase paces on the device's echoes).
	writes []writeReq
	// pendingWrites: built but not yet injected (FIFO; the head is next).
	pendingWrites []writePhase
	current       []RegisterValue
	// unchanged: acked without a write (the inverter already held the
	// values — WithSkipUnchanged)
	unchanged bool
	// written: write frames the inverter acknowledged; refused: the
	// write it answered with a Modbus exception (Result.Refused)
	written int
	refused *Refusal
	// conflict: the table read is not the expected one; revision: the
	// table's once the command is acked (Result)
	conflict bool
	revision string
	// unreadable: registers only the expected revision needs, which the
	// inverter refused to read (Result.Unreadable)
	unreadable []int
	// counted: the write phase is on the budget (once per command, not
	// per paced frame)
	counted bool
	// done closes exactly once when the command reaches a terminal state
	// (Wait wakes on it; the status is re-read under the lock after wake).
	done chan struct{}
}

// Ack correlates one inverter-originated echo frame with the in-flight
// command (one call per echo frame — a coalesced chunk feeds several,
// in stream order). Shapes (profile §5):
//   - read response 01 03 <bc> <data>: the fn03 response carries no address,
//     so responses are matched to the oldest pending read (the inverter
//     answers sequentially; every capture shows in-order responses).
//     Responses accumulate into the command's current state; when the read
//     phase completes the write phase is built from the accumulated current
//     and injected.
//   - write ACK 01 06 <addr> <val> / 01 10 <addr> <cnt> (6 B, the standard
//     trailing 00 is omitted on KH10): marks its (addr[, cnt/value]) write
//     done.
//
// All writes done (and the read phase, for schedule) → the command is
// acked. A mismatched echo fails the command (reported, not stuck).
func (g *Gateway) Ack(cmdID string, echo frame.Frame) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	rt := g.rt
	if rt == nil || rt.id != cmdID {
		return fmt.Errorf("%w: %s", ErrUnknownCommand, cmdID)
	}
	if err := g.ackEchoLocked(rt, echo); err != nil {
		g.failCommandLocked(rt, err.Error())
		g.flushLocked()
		return err
	}
	if rt.status == StatusAcked {
		g.rt = nil
		g.acked = append(g.acked, rt)
		if len(g.acked) > ackRingCap {
			g.acked = g.acked[len(g.acked)-ackRingCap:]
		}
	}
	if terminal(rt.status) { // acked, or a conflict: the slot is free
		g.flushLocked()
	}
	return nil
}

func (g *Gateway) ackEchoLocked(rt *rtCommand, echo frame.Frame) error {
	// inverter-originated frames carry the request device lead | 0x80 (0x91)
	if echo.Device[0]&0x80 == 0 {
		return fmt.Errorf("%w: device lead %#02x is not inverter-originated", ErrEchoMismatch, echo.Device[0])
	}
	p := echo.Payload
	if len(p) < 2 || p[0] != fnUnit {
		return fmt.Errorf("%w: payload %x does not start with unit 0x01", ErrEchoMismatch, p)
	}
	if p[1]&exceptionBit != 0 && len(p) >= 3 {
		code := int(p[2])
		if len(rt.writes) == 0 && rt.skipUnreadable(code) {
			return g.readAnsweredLocked(rt)
		}
		if len(rt.writes) == 0 {
			// the read phase: the probe's "register not supported"
			return fmt.Errorf("%w %d (%s; fn %#02x)", ErrModbusException, code, exceptionName(code), p[1]&^exceptionBit)
		}
		// the write phase paces: the write in flight is the one refused
		w := rt.writes[0]
		rt.refused = &Refusal{Addr: w.addr, Count: max(w.cnt, 1), Code: code, Applied: rt.written}
		return fmt.Errorf("%w %d (%s): the inverter refused the write to %d ×%d; %s",
			ErrModbusException, code, exceptionName(code), w.addr, rt.refused.Count, earlierWrites(rt.written))
	}
	switch p[1] {
	case fnRead, fnInputRead:
		return g.ackReadLocked(rt, p)
	case fnWriteOne, fnWriteMulti:
		return g.ackWriteAckLocked(rt, p)
	default:
		return fmt.Errorf("%w: fn %#04x is not a Modbus response", ErrEchoMismatch, p[1])
	}
}

// ackWriteAckLocked consumes one write ACK: fn06 matches addr+value, fn10
// matches addr+count.
func (g *Gateway) ackWriteAckLocked(rt *rtCommand, p []byte) error {
	if len(p) != 6 {
		return fmt.Errorf("%w: fn%#04x ack length %d, want 6", ErrEchoMismatch, p[1], len(p))
	}
	fn, addr, field := p[1], int(p[2])<<byteShift|int(p[3]), int(p[4])<<byteShift|int(p[5])
	match := func(w writeReq) bool {
		if w.fn != fn || w.addr != addr {
			return false
		}
		if fn == fnWriteMulti {
			return w.cnt == field
		}
		return w.val == field
	}
	if !removeWrite(rt, match) {
		return fmt.Errorf("%w: fn%#04x ack @%d field %#04x matches no pending write",
			ErrEchoMismatch, fn, addr, field)
	}
	rt.written++
	rt.lastActivity = g.clock()
	// the write phase paces on the device's echoes: the next write goes
	// out only once this one is confirmed
	if err := g.injectNextWriteLocked(rt); err != nil {
		return err
	}
	g.finishWritesLocked(rt)
	return nil
}

// ackReadLocked consumes one read response for the oldest pending read.
func (g *Gateway) ackReadLocked(rt *rtCommand, p []byte) error {
	if len(rt.reads) == 0 {
		return fmt.Errorf("%w: read response but the read phase is complete", ErrEchoMismatch)
	}
	req := rt.reads[0]
	wantFn := byte(fnRead)
	if rt.cmd.Kind == KindRead {
		//nolint:gosec // G115: fn validated to 3 or 4.
		wantFn = byte(rt.cmd.Params[ParamFn])
	}
	if p[1] != wantFn {
		return fmt.Errorf("%w: fn%#02x response to a fn%#02x read", ErrEchoMismatch, p[1], wantFn)
	}
	if len(p) < 3 {
		return fmt.Errorf("%w: short read response %x", ErrEchoMismatch, p)
	}
	bc := int(p[2])
	if len(p) != 3+bc || bc%2 != 0 || bc != 2*req.cnt {
		return fmt.Errorf("%w: read response bc=%d does not match pending read @%d x%d",
			ErrEchoMismatch, bc, req.addr, req.cnt)
	}
	for i := range req.cnt {
		v := int(p[3+2*i])<<byteShift | int(p[4+2*i])
		//nolint:gosec // G115: register address within the schedule block set.
		rt.current = append(rt.current, RegisterValue{Addr: uint16(req.addr + i), Value: uint16(v)})
	}
	return g.readAnsweredLocked(rt)
}

// readAnsweredLocked goes on after the oldest pending read was answered:
// the next read, or the end of the read phase.
func (g *Gateway) readAnsweredLocked(rt *rtCommand) error {
	rt.lastActivity = g.clock()
	rt.readAnsweredAt = rt.lastActivity
	rt.reads = rt.reads[1:]
	if len(rt.reads) > 0 {
		return g.injectReadLocked(rt) // the next read, now this one is answered
	}
	if rt.cmd.Kind == KindRead {
		g.finishWritesLocked(rt) // no write phase
		return nil
	}
	return g.startWritePhaseLocked(rt)
}

// injectReadLocked feeds the oldest pending read (rt.reads[0]) to the
// session. The read phase paces on the device's answers like the write
// phase — one read in flight at a time: a fn03 answer carries no
// address, so it is matched to the oldest pending read, and the KH10
// drops a burst's overflow (2026-12-01: rc.10's 14-read schedule push
// lost one and every push timed out; 13 had worked).
func (g *Gateway) injectReadLocked(rt *rtCommand) error {
	r := rt.reads[0]
	fn := byte(fnRead)
	if rt.cmd.Kind == KindRead {
		//nolint:gosec // G115: fn validated to 3 or 4.
		fn = byte(rt.cmd.Params[ParamFn])
	}
	fr := modbusFrame(g.envFn, readPDU(fn, r.addr, r.cnt))
	rt.readSentAt = g.clock()
	if err := g.inj.InjectS2C(g.flow, fr.Raw); err != nil {
		return fmt.Errorf("gateway: inject read: %w", err)
	}
	return nil
}

// startWritePhaseLocked builds and injects the write phase once the read
// phase is complete (skipped when the inverter already holds the values
// — WithSkipUnchanged; refused when its schedule is not the expected one
// — Command.Expect).
func (g *Gateway) startWritePhaseLocked(rt *rtCommand) error {
	frs, wrs, err := writeFrames(rt.cmd, rt.current, g.envFn)
	if err == nil && rt.cmd.Expect != "" {
		rt.revision = ScheduleRevision(readerOf(afterWrites(rt.current, frs)))
	}
	if err == nil && g.skipUnchanged {
		frs, wrs = changedWrites(rt.cmd.Kind, frs, wrs, rt.current)
		if len(frs) == 0 {
			// the inverter already holds it: no write. Before the
			// expected revision: a retry of a write that had landed
			// undoes nothing.
			rt.unchanged = true
			g.finishWritesLocked(rt)
			return nil
		}
	}
	// before err: a change that also rules the write out is the reason
	if rt.cmd.Expect != "" && rt.cmd.revisionIn(curMap(rt.current)) != rt.cmd.Expect {
		rt.conflict = true
		g.failCommandLocked(rt, conflictDetail)
		return nil
	}
	if err != nil {
		return fmt.Errorf("gateway: build write phase: %w", err)
	}
	rt.pendingWrites = zipWrites(frs, wrs)
	return g.injectNextWriteLocked(rt)
}

// zipWrites pairs each write frame with its writeReq (index-aligned, as
// writeFrames builds them).
func zipWrites(frs []frame.Frame, wrs []writeReq) []writePhase {
	out := make([]writePhase, 0, len(frs))
	for i := range frs {
		out = append(out, writePhase{fr: frs[i], wr: wrs[i]})
	}
	return out
}

// writePhase is one write frame paired with the ACK that must match it.
type writePhase struct {
	fr frame.Frame
	wr writeReq
}

// injectNextWriteLocked feeds the next built write frame to the session
// and records it as awaiting its ACK. The write phase paces on the
// device's echoes — one write in flight at a time: the KH10's serial
// write pipeline silently drops burst overflow (profile §5; the
// 2026-11-23 schedule push lost its last two blocks).
func (g *Gateway) injectNextWriteLocked(rt *rtCommand) error {
	if len(rt.pendingWrites) == 0 {
		return nil
	}
	ph := rt.pendingWrites[0]
	if err := g.inj.InjectS2C(g.flow, ph.fr.Raw); err != nil {
		return fmt.Errorf("gateway: inject write phase: %w", err)
	}
	rt.pendingWrites = rt.pendingWrites[1:]
	rt.writes = append(rt.writes, ph.wr)
	if !rt.counted {
		rt.counted = true
		g.noteWriteLocked(rt.cmd.Kind) // counted once a frame reached the session
	}
	return nil
}

// removeWrite drops the first pending write matching match; reports whether
// one was removed.
func removeWrite(rt *rtCommand, match func(writeReq) bool) bool {
	for i := range rt.writes {
		if match(rt.writes[i]) {
			rt.writes = append(rt.writes[:i], rt.writes[i+1:]...)
			return true
		}
	}
	return false
}

// finishWritesLocked marks the command acked when nothing is pending.
func (g *Gateway) finishWritesLocked(rt *rtCommand) {
	if len(rt.writes) == 0 && len(rt.reads) == 0 {
		rt.status = StatusAcked
		close(rt.done)
		g.fireLocked(rt)
	}
}

// Refusal is a write the inverter answered with a Modbus exception: the
// block (its start register and count), the exception code, and how many
// of the command's earlier write frames it had acknowledged — a paced
// write phase (a schedule push: 48000, then 48010, …) may have partly
// landed.
type Refusal struct {
	Addr, Count int
	Code        int
	Applied     int
}

// exceptionName names a Modbus exception code (Modbus application
// protocol v1.1b3, §7).
func exceptionName(code int) string {
	switch code {
	case 1:
		return "illegal function"
	case 2:
		return "illegal data address"
	case 3:
		return "illegal data value"
	case 4:
		return "server device failure"
	case 5:
		return "acknowledge"
	case 6:
		return "server device busy"
	default:
		return "unknown exception"
	}
}

// earlierWrites says how many of the command's writes landed before the
// refused one.
func earlierWrites(n int) string {
	switch n {
	case 0:
		return "nothing was written"
	case 1:
		return "1 earlier write of this command was applied"
	default:
		return fmt.Sprintf("%d earlier writes of this command were applied", n)
	}
}
