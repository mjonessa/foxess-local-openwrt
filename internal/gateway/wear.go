package gateway

import (
	"errors"
	"fmt"
	"time"

	"foxesslocal/internal/frame"
)

// Inverter-wear protections (2026-11-17). Reads never wear the inverter;
// writes land in its non-volatile memory, whose endurance is finite and
// unknown for this hardware. Two options bound them:
//
//   - WithSkipUnchanged: every write reads its registers first and is
//     skipped when the inverter already holds the value (the command is
//     acknowledged as Unchanged). An automation re-sending the current
//     state, or a retried write that had landed, costs one read.
//   - WithBudgetRate: real writes per setting are a token bucket
//     (2026-12-01): up to Burst back to back, and one more allowed every
//     Recharge. Over it a write is refused up front (ErrWriteBudget).
//     SetBudgetRate changes it live; ResetWriteBudget refills every
//     setting's bucket.

// ErrWriteBudget refuses a write over the per-setting budget (the error is
// a *BudgetError; errors.Is matches this).
var ErrWriteBudget = errors.New("gateway: write budget exhausted for this setting")

// BudgetError is a refusal over the budget: the setting, its burst and
// when its next write is allowed.
type BudgetError struct {
	Kind     CommandKind
	Limit    int
	Recharge time.Duration
	NextFree time.Time
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("%v: all %d writes used, one more every %s (next allowed at %s)", ErrWriteBudget,
		e.Limit, e.Recharge, e.NextFree.Format(time.RFC3339))
}

// Is makes errors.Is(err, ErrWriteBudget) hold.
func (e *BudgetError) Is(target error) bool { return target == ErrWriteBudget }

// BudgetRate is a setting's token bucket: up to Burst writes back to
// back, one more allowed every Recharge. Burst 0 (or Recharge 0) leaves
// the setting unbudgeted.
type BudgetRate struct {
	Burst    int
	Recharge time.Duration
}

// HourlyRate is a burst recharging perHour writes an hour (a burst or
// rate of 0: unbudgeted).
func HourlyRate(burst, perHour int) BudgetRate {
	if burst <= 0 || perHour <= 0 {
		return BudgetRate{}
	}
	return BudgetRate{Burst: burst, Recharge: time.Hour / time.Duration(perHour)}
}

func (r BudgetRate) on() bool { return r.Burst > 0 && r.Recharge > 0 }

// capacity is the full bucket in recharge time.
func (r BudgetRate) capacity() time.Duration { return time.Duration(r.Burst) * r.Recharge }

// BudgetState is one setting's budget now.
type BudgetState struct {
	Limit     int           // the burst
	Remaining int           // writes allowed now
	Recharge  time.Duration // one more write allowed every Recharge
	Window    time.Duration // an empty bucket's time to full (Limit × Recharge)
	NextFree  *time.Time    // when Remaining next goes up; nil while it is Limit
}

// bucketDebt is a setting's spent writes in recharge time (each write
// adds one Recharge; it drains 1:1 with the clock) as of at.
type bucketDebt struct {
	d  time.Duration
	at time.Time
}

// writeKinds are the budgeted settings (every write; reads are free).
var writeKinds = []CommandKind{
	KindWorkMode, KindLimits, KindMeterCompensation, KindSchedule,
	KindCurrentLimits, KindBatteryCurrents, KindPowerLimit, KindPortLimits, KindEPSMode, KindClock,
}

// limitBlock is the 41021..41024 read covering both power limits.
const limitBlock = 2 * limitRegs

// WithSkipUnchanged reads before every write and skips writes the
// inverter already holds (a schedule push only when the whole table is
// unchanged: a changed push keeps the complete cloud-verified sequence).
func WithSkipUnchanged() Option {
	return func(g *Gateway) { g.skipUnchanged = true }
}

// WithBudgetRate budgets real writes per setting (command kind).
func WithBudgetRate(r BudgetRate) Option {
	return func(g *Gateway) { g.budget = r }
}

// WithWriteBudget is n writes per window: a burst of n, recharging one
// every window / n.
func WithWriteBudget(n int, window time.Duration) Option {
	r := BudgetRate{Burst: n}
	if n > 0 {
		r.Recharge = window / time.Duration(n)
	}
	return WithBudgetRate(r)
}

// WithBudgetRateFor overrides the rate for some settings (the rest
// follow WithBudgetRate / SetBudgetRate; burst 0 leaves a setting
// unbudgeted).
func WithBudgetRateFor(r map[CommandKind]BudgetRate) Option {
	return func(g *Gateway) { g.budgetFor = r }
}

// SetBudgetRate changes the rate of every setting without an override,
// live, and reports whether it changed. Spent writes stay spent: a
// bigger burst adds free room at once, a new recharge applies to what
// is still owed.
func (g *Gateway) SetBudgetRate(r BudgetRate) bool {
	g.budgetMu.Lock()
	defer g.budgetMu.Unlock()
	old := g.budget
	if r == old {
		return false
	}
	for _, k := range writeKinds {
		if _, over := g.budgetFor[k]; over {
			continue
		}
		g.drainLocked(k, old)
		b := g.debt[k]
		if !r.on() || !old.on() {
			b.d = 0
		} else {
			// the same number of writes owed, at the new rate
			b.d = time.Duration(float64(b.d) * float64(r.Recharge) / float64(old.Recharge))
		}
		g.setDebtLocked(k, b)
	}
	g.budget = r
	return true
}

// ResetWriteBudget refills every setting's bucket (an expert's reset).
func (g *Gateway) ResetWriteBudget() {
	g.budgetMu.Lock()
	defer g.budgetMu.Unlock()
	g.debt = nil
}

// rateFor is a setting's rate.
func (g *Gateway) rateFor(k CommandKind) BudgetRate {
	if r, ok := g.budgetFor[k]; ok {
		return r
	}
	return g.budget
}

// Budget is every budgeted setting's state now (unbudgeted settings are
// absent).
func (g *Gateway) Budget() map[CommandKind]BudgetState {
	g.budgetMu.Lock()
	defer g.budgetMu.Unlock()
	out := map[CommandKind]BudgetState{}
	for _, k := range writeKinds {
		r := g.rateFor(k)
		if !r.on() {
			continue
		}
		out[k] = g.stateLocked(k, r)
	}
	return out
}

// stateLocked is setting k's budget now (budgetMu held).
func (g *Gateway) stateLocked(k CommandKind, r BudgetRate) BudgetState {
	debt := g.drainLocked(k, r)
	owed := int((debt + r.Recharge - 1) / r.Recharge) // writes still recharging
	st := BudgetState{Limit: r.Burst, Remaining: max(0, r.Burst-owed), Recharge: r.Recharge, Window: r.capacity()}
	if debt > 0 {
		// the next write back: the debt falls to the next lower whole
		// write (it never exceeds the burst: drainLocked)
		t := g.clock().Add(debt - time.Duration(owed-1)*r.Recharge)
		st.NextFree = &t
	}
	return st
}

// drainLocked brings setting k's debt to now and returns it (budgetMu
// held).
func (g *Gateway) drainLocked(k CommandKind, r BudgetRate) time.Duration {
	now := g.clock()
	b := g.debt[k]
	if el := now.Sub(b.at); el > 0 {
		b.d = max(0, b.d-el)
	}
	if r.on() && b.d > r.capacity() {
		b.d = r.capacity()
	}
	b.at = now
	g.setDebtLocked(k, b)
	return b.d
}

func (g *Gateway) setDebtLocked(k CommandKind, b bucketDebt) {
	if g.debt == nil {
		g.debt = map[CommandKind]bucketDebt{}
	}
	g.debt[k] = b
}

// directReads is the read before a direct write (work mode, meter
// compensation, limits).
func directReads(c Command) []readReq {
	switch c.Kind {
	case KindWorkMode:
		return []readReq{{regWorkMode, 1}}
	case KindMeterCompensation:
		return []readReq{{regMeterComp, 1}}
	case KindLimits:
		return []readReq{{regImportLim, limitBlock}}
	case KindCurrentLimits, KindBatteryCurrents, KindPowerLimit, KindPortLimits, KindEPSMode:
		return settingReads(c)
	case KindSchedule, KindRead, KindClock:
	}
	return nil
}

// budgetCheckLocked refuses a write over the budget.
func (g *Gateway) budgetCheckLocked(k CommandKind) error {
	r := g.rateFor(k)
	if !r.on() {
		return nil
	}
	g.budgetMu.Lock()
	defer g.budgetMu.Unlock()
	if st := g.stateLocked(k, r); st.Remaining < 1 {
		return &BudgetError{Kind: k, Limit: r.Burst, Recharge: r.Recharge, NextFree: *st.NextFree}
	}
	return nil
}

// noteWriteLocked counts one write phase that reaches the inverter.
func (g *Gateway) noteWriteLocked(k CommandKind) {
	r := g.rateFor(k)
	if !r.on() {
		return
	}
	g.budgetMu.Lock()
	defer g.budgetMu.Unlock()
	d := g.drainLocked(k, r) + r.Recharge
	g.setDebtLocked(k, bucketDebt{d: min(d, r.capacity()), at: g.clock()})
}

// changedWrites drops the writes whose registers already hold the
// written values (frs and wrs are index-aligned). A schedule push is
// all-or-nothing.
func changedWrites(k CommandKind, frs []frame.Frame, wrs []writeReq, current []RegisterValue) ([]frame.Frame, []writeReq) {
	cur := curMap(current)
	var (
		outF []frame.Frame
		outW []writeReq
	)
	for i := range frs {
		if !holdsWrite(frs[i].Payload, cur) {
			outF = append(outF, frs[i])
			outW = append(outW, wrs[i])
		}
	}
	if k == KindSchedule && len(outF) > 0 {
		return frs, wrs
	}
	return outF, outW
}

// afterWrites is the registers read, as the writes leave them.
func afterWrites(current []RegisterValue, frs []frame.Frame) map[uint16]uint16 {
	cur := curMap(current)
	for i := range frs {
		mb, err := frame.ParseModbus(frs[i].Payload)
		if err != nil || mb.Fn != fnWriteMulti {
			continue // a schedule push is fn10 writes only
		}
		for r := range mb.Count {
			cur[regAddr(mb.Addr+r)] = uint16(mb.Data[bytesPerReg*r])<<byteShift | uint16(mb.Data[bytesPerReg*r+1])
		}
	}
	return cur
}

// holdsWrite reports whether every register a write PDU sets already
// holds its value (an unparsable PDU never counts as held).
func holdsWrite(p []byte, cur map[uint16]uint16) bool {
	mb, err := frame.ParseModbus(p)
	if err != nil {
		return false
	}
	switch mb.Fn {
	case fnWriteOne:
		v, ok := cur[regAddr(mb.Addr)]
		return ok && int(v) == mb.Value
	case fnWriteMulti:
		for i := range mb.Count {
			v, ok := cur[regAddr(mb.Addr+i)]
			if !ok || int(v) != int(mb.Data[bytesPerReg*i])<<byteShift|int(mb.Data[bytesPerReg*i+1]) {
				return false
			}
		}
		return true
	}
	return false
}
