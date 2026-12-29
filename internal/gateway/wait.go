package gateway

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// ackRingCap bounds how many acked commands remain Wait-able after they
// leave the in-flight slot (Pending drops them; Wait consumes them once).
const ackRingCap = 256

// staleCap bounds how many failed and expired commands stay visible.
const staleCap = 256

// Result is the terminal outcome of one command.
type Result struct {
	ID     string
	Kind   CommandKind
	Origin string // the submitter (OriginPoll for the live-value poller)
	Status Status // StatusAcked, StatusFailed, or StatusExpired
	Detail string // set when failed
	// Registers holds a read's values (KindRead, acked), in address
	// order; on a Conflict, the schedule registers as just read.
	Registers []RegisterValue
	// Conflict: failed because the inverter's table is no longer the one
	// the command expected (Command.Expect); nothing was written.
	Conflict bool
	// Unreadable: on a Conflict, the registers the expected revision
	// covers that the inverter refused to read.
	Unreadable []int
	// Revision is the table's revision after an acked command that had
	// an Expect: the next edit's.
	Revision string
	// Unchanged: acked without writing — the inverter already held the
	// values (WithSkipUnchanged).
	Unchanged bool
	// SentAt / AnsweredAt: when the last read request went to the session
	// and when its answer came back (KindRead, acked) — the inverter
	// sampled the registers between them (the clock estimate's bounds).
	// On a Conflict: when its reads began and ended.
	SentAt, AnsweredAt time.Time
	// Refused: the write the inverter refused with a Modbus exception
	// (failed commands only; nil for every other failure).
	Refused *Refusal
}

// Wait blocks until the command with the given id reaches a terminal
// state (acked, failed, or expired), or ctx is done. The caller sets the
// read-back timeout through ctx (context.WithTimeout). It returns the
// outcome, or an error wrapping ErrUnknownCommand when the id was never
// submitted (or was already consumed by an earlier Wait).
func (g *Gateway) Wait(ctx context.Context, id string) (Result, error) {
	for {
		g.mu.Lock()
		g.expireInFlightLocked()
		g.expireLocked()
		rt, fromRing := g.findCommand(id)
		if rt == nil {
			g.mu.Unlock()
			return Result{}, fmt.Errorf("%w: %s", ErrUnknownCommand, id)
		}
		if terminal(rt.status) {
			res := rt.result()
			switch {
			case fromRing:
				g.acked = without(g.acked, rt)
			case rt.cmd.Origin == OriginPoll:
				// the poller retries on its next tick: nothing to show
				g.stale = without(g.stale, rt)
			}
			g.mu.Unlock()
			return res, nil
		}
		g.mu.Unlock()
		select {
		case <-rt.done:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
}

// findCommand locates the command in every lifecycle set: in flight,
// queued, terminal-visible (stale), or the acked ring.
func (g *Gateway) findCommand(id string) (*rtCommand, bool) {
	if g.rt != nil && g.rt.id == id {
		return g.rt, false
	}
	for _, rt := range g.queued {
		if rt.id == id {
			return rt, false
		}
	}
	for _, rt := range g.stale {
		if rt.id == id {
			return rt, false
		}
	}
	for _, rt := range g.acked {
		if rt.id == id {
			return rt, true
		}
	}
	return nil, false
}

// without removes a consumed command from a terminal set.
func without(set []*rtCommand, rt *rtCommand) []*rtCommand {
	if i := slices.Index(set, rt); i >= 0 {
		return slices.Delete(set, i, i+1)
	}
	return set
}

// addStaleLocked keeps a failed or expired command visible, the newest
// staleCap of them.
func (g *Gateway) addStaleLocked(rt *rtCommand) {
	g.stale = append(g.stale, rt)
	if n := len(g.stale) - staleCap; n > 0 {
		g.stale = slices.Delete(g.stale, 0, n)
	}
}

// InFlight returns the ID of the command awaiting the inverter's answer
// ("" when there is none).
func (g *Gateway) InFlight() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.expireInFlightLocked()
	if g.rt == nil {
		return ""
	}
	return g.rt.id
}

// terminal reports the command's terminal lifecycle states.
func terminal(s Status) bool {
	return s == StatusAcked || s == StatusFailed || s == StatusExpired
}

// result lifts the terminal outcome for Wait.
func (rt *rtCommand) result() Result {
	res := Result{ID: rt.id, Kind: rt.cmd.Kind, Origin: rt.cmd.Origin, Status: rt.status, Detail: rt.detail, Unchanged: rt.unchanged, Refused: rt.refused, Conflict: rt.conflict}
	if rt.conflict {
		res.Registers, res.Unreadable = scheduleRegisters(rt.current), rt.unreadable
		res.SentAt, res.AnsweredAt = rt.startedAt, rt.readAnsweredAt
	}
	if rt.status == StatusAcked {
		res.Revision = rt.revision
	}
	if rt.cmd.Kind == KindRead && rt.status == StatusAcked {
		res.Registers = append([]RegisterValue(nil), rt.current...)
		res.SentAt, res.AnsweredAt = rt.readSentAt, rt.readAnsweredAt
	}
	return res
}
