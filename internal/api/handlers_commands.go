package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"foxesslocal/internal/gateway"
	"foxesslocal/internal/schedule"
)

// commandResponse is one terminal outcome of a synchronous write:
// status 0 = the client went away (nothing to write), 200 = the body,
// else a problem.
type commandResponse struct {
	status     int
	body       any
	retryAfter time.Duration // > 0: a Retry-After header (write_budget)
	err        error         // the gateway refusal, if Submit failed
	conflict   bool          // refused: the schedule had changed (schedule_changed)
}

// commandAuditDetail is the /audit row for one operator command (the
// spec's command source identity: the token name + role).
type commandAuditDetail struct {
	Source     string `json:"source"`
	SourceRole string `json:"source_role"`
	Action     string `json:"action"`
	Summary    string `json:"summary"`
	Confirmed  string `json:"confirmed"`
}

// handleWorkMode is PUT /work-mode (spec setWorkMode).
func (s *Server) handleWorkMode(w http.ResponseWriter, r *http.Request, tk Token) {
	var body struct {
		WorkMode string `json:"work_mode"`
	}
	if err := readBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, badField("body", err.Error()))
		return
	}
	val, err := parseWorkMode(body.WorkMode)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, badField("work_mode", err.Error()))
		return
	}
	resp := s.runCommand(r, tk, gateway.Command{
		Kind:   gateway.KindWorkMode,
		Params: map[gateway.Param]int{gateway.ParamMode: val},
	}, fmt.Sprintf("work-mode %s (41000=%d)", body.WorkMode, val),
		map[string]string{"work_mode": body.WorkMode})
	s.writeCommand(w, resp)
}

// handleMeterCompensation is PUT /meter-compensation (spec
// setMeterCompensation).
func (s *Server) handleMeterCompensation(w http.ResponseWriter, r *http.Request, tk Token) {
	var body struct {
		W *int `json:"w"`
	}
	if err := readBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, badField("body", err.Error()))
		return
	}
	if body.W == nil {
		writeProblem(w, http.StatusBadRequest, badField("w", "required"))
		return
	}
	if *body.W < meterCompMin || *body.W > meterCompMax {
		writeProblem(w, http.StatusBadRequest, badField("w", "must be in -500..500"))
		return
	}
	resp := s.runCommand(r, tk, gateway.Command{
		Kind:   gateway.KindMeterCompensation,
		Params: map[gateway.Param]int{gateway.ParamValue: *body.W},
	}, fmt.Sprintf("meter-compensation %dW (41029=%d)", *body.W, *body.W),
		map[string]int{"w": *body.W})
	s.writeCommand(w, resp)
}

// handleLimits is PUT /limits (spec setLimits): at least one of
// import_w / export_w, each 0..30000.
func (s *Server) handleLimits(w http.ResponseWriter, r *http.Request, tk Token) {
	var body limitsRequest
	if err := readBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, badField("body", err.Error()))
		return
	}
	if body.ImportW == nil && body.ExportW == nil {
		p := badField("import_w", "at least one of import_w / export_w is required")
		p.Errors = append(p.Errors, fieldError{Field: "export_w", Message: "at least one of import_w / export_w is required"})
		writeProblem(w, http.StatusBadRequest, p)
		return
	}
	for _, f := range []struct {
		name string
		v    *int
	}{{"import_w", body.ImportW}, {"export_w", body.ExportW}} {
		if f.v != nil && (*f.v < limitMin || *f.v > limitMax) {
			writeProblem(w, http.StatusBadRequest, badField(f.name, "must be in 0..30000"))
			return
		}
	}
	params := map[gateway.Param]int{}
	if body.ImportW != nil {
		params[gateway.ParamImport] = *body.ImportW
	}
	if body.ExportW != nil {
		params[gateway.ParamExport] = *body.ExportW
	}
	resp := s.runCommand(r, tk, gateway.Command{
		Kind:   gateway.KindLimits,
		Params: params,
	}, limitsSummary(body), Limits{
		ImportW: derefLimit(body.ImportW),
		ExportW: derefLimit(body.ExportW),
	})
	s.writeCommand(w, resp)
}

// handleSchedule is PUT /schedule (spec setSchedule): the 8-group
// table, validated at the API level (window + containment overlap)
// before the gateway push. With a revision, the gateway writes only over
// that table (D-039).
func (s *Server) handleSchedule(w http.ResponseWriter, r *http.Request, tk Token) {
	var req scheduleRequest
	if err := readBody(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, badField("body", err.Error()))
		return
	}
	held, _, err := s.storedSchedule()
	if err != nil {
		s.internal(w, err)
		return
	}
	// the table alone omits the window limits and PV use: without the
	// parameter blocks every held limit would read "none"
	s.groupParams(held.Groups)
	dropHeldPV(req.Groups, held.Groups)
	power, err := s.schedulePower()
	if err != nil {
		s.internal(w, err)
		return
	}
	if power != nil {
		if p := overSchedulePower(req.Groups, held.Groups, power.MaxW); p != nil {
			if req.staleAgainst(held) {
				// the group may be as the client read it: it must read again
				writeProblem(w, http.StatusConflict, scheduleChanged("the schedule has changed since it was read; nothing was written"))
				return
			}
			writeProblem(w, http.StatusBadRequest, *p)
			return
		}
	}
	params, readBack, p := validateSchedule(req)
	if p == nil {
		p = checkRevision(req)
	}
	if p == nil {
		p = s.checkHeldModes(req)
	}
	if p != nil {
		writeProblem(w, http.StatusBadRequest, *p)
		return
	}
	// the audit row names what the save changed, not just the registers
	// it wrote: diff against the table the store knew before the write
	summary := "schedule push (48000 enabled, 48010 x80)"
	if len(held.Groups) > 0 {
		if d := scheduleChangeSummary(held, readBack, req.Groups); d != "" {
			summary = "schedule push: " + d
		}
	}
	resp := s.runCommand(r, tk, gateway.Command{
		Kind:   gateway.KindSchedule,
		Params: params,
		Expect: req.expect(),
	}, summary, withRevision(readBack))
	s.writeCommand(w, resp)
}

// withRevision is a schedule's read-back with the revision it was
// written as (none for a write that expected none).
func withRevision(sched Schedule) func(gateway.Result) any {
	return func(res gateway.Result) any {
		sched.Revision = res.Revision
		return sched
	}
}

// runCommand executes one synchronous write (C-003: the gateway is the
// sole upstream path): Submit off the request goroutine (the injection
// can block on the inverter's TCP window), the read-back Wait with the
// spec timeout, and the command audit row. It returns status 0 when
// the client went away (the worker still completes the audit).
func (s *Server) runCommand(r *http.Request, tk Token, cmd gateway.Command, summary string, readBack any) commandResponse {
	done := make(chan workerOut, 1)
	ctx := r.Context()
	s.workers.Go(func() { s.commandWorker(ctx, tk, cmd, summary, done) })
	select {
	case out := <-done:
		return s.commandOutcome(out, tk, summary, readBack)
	case <-r.Context().Done():
		return commandResponse{}
	}
}

// commandOutcome maps one worker outcome to the response (readBack is
// the 200 body, or a func(gateway.Result) any building it).
func (s *Server) commandOutcome(out workerOut, tk Token, summary string, readBack any) commandResponse {
	switch {
	case out.submitErr != nil:
		if errors.Is(out.submitErr, gateway.ErrWriteBudget) {
			// the caller is often an automation: tell the owner too (F2)
			s.bus.PublishSystem(SystemEvent{
				Type:   SystemAlert,
				Detail: fmt.Sprintf("write refused for %s by %s: %v", summary, tk.Name, out.submitErr),
			})
		}
		resp := s.submitResponse(out.submitErr)
		resp.err = out.submitErr
		return resp
	case out.queued:
		return commandResponse{status: http.StatusServiceUnavailable, body: offlineProblem("no active inverter flow; the command stays queued")}
	case out.waitErr == nil && out.res.Status == gateway.StatusAcked:
		if fromResult, ok := readBack.(func(gateway.Result) any); ok {
			return commandResponse{status: http.StatusOK, body: fromResult(out.res)}
		}
		return commandResponse{status: http.StatusOK, body: readBack}
	case out.waitErr == nil && (out.res.Status == gateway.StatusFailed || out.res.Status == gateway.StatusExpired):
		return failedResponse(out.res)
	default:
		return commandResponse{status: http.StatusGatewayTimeout, body: problem{
			Title:   "Command failed",
			Code:    "command_failed",
			Applied: confirmedUnknown,
			Detail:  "no device read-back within the timeout",
		}}
	}
}

// failedResponse is the answer for a command that ended without being
// applied: its schedule had changed (Command.Expect), the device read
// back a contradiction (failed) or the gateway's TTL elapsed (expired).
// It reports the real detail, not a timeout.
func failedResponse(res gateway.Result) commandResponse {
	if res.Conflict {
		return commandResponse{status: http.StatusConflict, conflict: true, body: scheduleChanged(res.Detail)}
	}
	detail := res.Detail
	if detail == "" {
		detail = "the command expired before the device read back"
	}
	p := problem{
		Title:   "Command failed",
		Code:    "command_failed",
		Applied: confirmedNo,
		Detail:  detail,
	}
	if rf := res.Refused; rf != nil {
		// the inverter refused a write: its exception code; a paced
		// write phase may have landed earlier frames
		p.InverterException = &rf.Code
		if rf.Applied > 0 {
			p.Applied = confirmedPartial
		}
	}
	return commandResponse{status: http.StatusBadGateway, body: p}
}

// workerOut is one terminal outcome of the command worker.
type workerOut struct {
	submitErr error
	queued    bool
	res       gateway.Result
	waitErr   error
}

// WaitCommands waits for the commands still running: a worker outlives
// its request, and its last act is the audit row. The host calls it
// after the HTTP server has stopped, before it closes the store.
func (s *Server) WaitCommands() { s.workers.Wait() }

// commandWorker runs the submit → read-back → audit sequence for one
// command. The context is detached from the request (the client going
// away must not abandon an in-flight device write — the audit row must
// record what the device actually did).
func (s *Server) commandWorker(ctx context.Context, tk Token, cmd gateway.Command, summary string, done chan<- workerOut) {
	var out workerOut
	id, err := s.gw.Submit(context.WithoutCancel(ctx), cmd)
	if err != nil {
		out.submitErr = err
		done <- out
		return
	}
	// Queued with no flow = the inverter is offline (the command waits
	// for the next session). Queued with a flow = behind a poll read
	// (~tens of ms): wait for it like any in-flight command.
	if !s.gw.HasFlow() {
		for _, p := range s.gw.Pending() {
			if p.ID == id && p.Status == gateway.StatusQueued {
				out.queued = true
				break
			}
		}
	}
	if out.queued {
		s.auditCommand(tk, summary, confirmedNotApplicable)
		done <- out
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandTimeout)
	defer cancel()
	out.res, out.waitErr = s.gw.Wait(wctx, id)
	confirmed := confirmedUnknown
	if out.waitErr == nil {
		confirmed = confirmedOf(out.res)
	}
	s.recordConflict(out.res)
	s.auditCommand(tk, auditSummary(summary, out.res), confirmed)
	done <- out
}

// recordConflict keeps the table that caused a conflict in the store, as
// a settings poll would: the next GET /state has it instead of the one
// last polled. A register recorded since the reads began (a cloud write)
// is newer and stays. A register the inverter no longer serves is
// forgotten, whatever the command's outcome. Nothing else is kept: an
// installer's read may be of input registers, another address space.
func (s *Server) recordConflict(res gateway.Result) {
	if len(res.Unreadable) > 0 {
		s.st.ForgetRegisters(res.Unreadable)
		s.publishState(SectionSchedule) // the revision leaves them out now
	}
	if !res.Conflict {
		return
	}
	for regs := res.Registers; len(regs) > 0; {
		vals := []uint16{regs[0].Value}
		for len(vals) < len(regs) && int(regs[len(vals)].Addr) == int(regs[0].Addr)+len(vals) {
			vals = append(vals, regs[len(vals)].Value)
		}
		s.st.RecordRegistersAsOf(res.SentAt, int(regs[0].Addr), vals)
		regs = regs[len(vals):]
	}
}

// simToken is the simulator's client in the audit log: it holds the
// simulator's API key, not a token.
var simToken = Token{ID: "sim", Name: "simulator", Role: RoleStandard}

// AuditSim records a simulator write like an API command.
func (s *Server) AuditSim(summary string, res gateway.Result, waitErr error) {
	confirmed := confirmedUnknown
	if waitErr == nil {
		confirmed = confirmedOf(res)
	}
	s.auditCommand(simToken, auditSummary(summary, res), confirmed)
}

// confirmedOf is the audit row's confirmation of a Wait result.
func confirmedOf(res gateway.Result) string {
	switch res.Status {
	case gateway.StatusAcked:
		return confirmedYes
	case gateway.StatusFailed, gateway.StatusExpired:
		if rf := res.Refused; rf != nil && rf.Applied > 0 {
			return confirmedPartial // refused after earlier writes landed
		}
		return confirmedNo
	case gateway.StatusQueued, gateway.StatusInFlight:
		// Queued/InFlight are not Wait results (Wait blocks until the
		// terminal state).
	}
	return confirmedUnknown
}

// auditSummary marks a command the inverter already held: acknowledged
// without a write (the gateway's read-before-write found the values) —
// and carries a failed command's detail into the audit row (the failure
// reason otherwise lives only in the HTTP response).
func auditSummary(summary string, res gateway.Result) string {
	if res.Status == gateway.StatusAcked && res.Unchanged {
		return summary + " — unchanged, not written"
	}
	if (res.Status == gateway.StatusFailed || res.Status == gateway.StatusExpired) && res.Detail != "" {
		return summary + " — " + res.Detail
	}
	return summary
}

// writeCommand sends the command response (status 0 = the client went
// away).
func (s *Server) writeCommand(w http.ResponseWriter, resp commandResponse) {
	if resp.status == 0 {
		return
	}
	if resp.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(resp.retryAfter.Seconds()))))
	}
	if p, ok := resp.body.(problem); ok && resp.status != http.StatusOK {
		writeProblem(w, resp.status, p)
		return
	}
	writeJSON(w, resp.status, resp.body)
}

// submitResponse maps one gateway Submit error to the spec's codes.
func (s *Server) submitResponse(err error) commandResponse {
	if be, ok := errors.AsType[*gateway.BudgetError](err); ok {
		zero := 0
		next := be.NextFree
		return commandResponse{status: http.StatusTooManyRequests, body: problem{
			Title: "Too many writes", Code: "write_budget", Detail: err.Error(),
			Setting: kindFeature[be.Kind], Remaining: &zero, NextFreeAt: &next,
		}, retryAfter: max(time.Second, next.Sub(s.clock()))}
	}
	return submitResponse(err)
}

// submitResponse maps one gateway Submit error to the spec's codes.
func submitResponse(err error) commandResponse {
	if resp, ok := writeGateResponse(err); ok {
		return resp
	}
	switch {
	case errors.Is(err, gateway.ErrWriteBudget):
		return commandResponse{status: http.StatusTooManyRequests, body: problem{
			Title:  "Too many writes",
			Code:   "write_budget",
			Detail: err.Error(),
		}}
	case errors.Is(err, gateway.ErrNoFlow): // a clock value is never queued
		return commandResponse{status: http.StatusServiceUnavailable, body: offlineProblem("no active inverter flow")}
	case errors.Is(err, gateway.ErrInFlight):
		return commandResponse{status: http.StatusConflict, body: problem{
			Title:  "Command in flight",
			Code:   "command_in_flight",
			Detail: err.Error(),
		}}
	case errors.Is(err, gateway.ErrScheduleOverlap):
		return commandResponse{status: http.StatusBadRequest, body: problem{
			Title:  "Schedule overlap",
			Code:   "schedule_overlap",
			Detail: err.Error(),
		}}
	default:
		return commandResponse{status: http.StatusBadRequest, body: problem{
			Title:  "Invalid value",
			Code:   "invalid_value",
			Detail: err.Error(),
		}}
	}
}

// auditCommand writes the operator-command audit row (the /audit
// source identity for local writes: the token name).
func (s *Server) auditCommand(tk Token, summary, confirmed string) {
	d := commandAuditDetail{
		Source:     tk.Name,
		SourceRole: string(tk.Role),
		Action:     auditActionAllow,
		Summary:    summary,
		Confirmed:  confirmed,
	}
	b, err := json.Marshal(d)
	if err != nil { // strings and a bool: cannot fail, but never lose the row
		b = []byte(summary)
	}
	s.st.RecordAudit(s.clock(), auditKindCommand, string(b))
	// The store batch-writer only auto-flushes at 128 records / the 250 ms
	// tick; flush now so the row is visible to a subsequent GET /audit.
	s.st.Flush()
}

// confirmed values (the spec's audit Confirmed enum).
const (
	confirmedYes           = "yes"
	confirmedNo            = "no"
	confirmedPartial       = "partial"
	confirmedUnknown       = "unknown"
	confirmedNotApplicable = "not-applicable"
)

// Command value bounds (the spec's schema bounds; the gateway
// re-validates — the API answers with the spec's field-level 400s).
const (
	meterCompMin = -500
	meterCompMax = 500
	limitMin     = 0
	limitMax     = 30000
)

// parseWorkMode maps the spec's work-mode names to the wire values.
func parseWorkMode(v string) (int, error) {
	switch v {
	case workModeSelfUse:
		return 0, nil
	case workModeFeedIn:
		return 1, nil
	}
	return 0, fmt.Errorf("must be self-use or feed-in")
}

// derefLimit unwraps one limits field (absent = 0, the spec's
// "unchanged" read-back for the field that was not set).
func derefLimit(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// limitsRequest is the PUT /limits body (each field optional; at
// least one required).
type limitsRequest struct {
	ImportW *int `json:"import_w"`
	ExportW *int `json:"export_w"`
}

// limitsSummary is the audit text for one limits command.
func limitsSummary(body limitsRequest) string {
	imp := "unset"
	if body.ImportW != nil {
		imp = strconv.Itoa(*body.ImportW) + "W"
	}
	exp := "unset"
	if body.ExportW != nil {
		exp = strconv.Itoa(*body.ExportW) + "W"
	}
	return fmt.Sprintf("limits import=%s export=%s (41021/41023)", imp, exp)
}

// scheduleRequest is the spec's Schedule (the PUT /schedule body).
type scheduleRequest struct {
	Enabled bool               `json:"enabled"`
	Groups  []scheduleGroupReq `json:"groups"`
	// Revision is the table's this one was made from (GET /state's
	// schedule.revision). Absent: replace whatever the inverter holds.
	Revision *string `json:"revision"`
}

// expect is the request's revision for the gateway ("": none).
func (r scheduleRequest) expect() string {
	if r.Revision == nil {
		return ""
	}
	return *r.Revision
}

// staleAgainst reports whether the request names another table than the
// stored one.
func (r scheduleRequest) staleAgainst(held Schedule) bool {
	rev := r.expect()
	return gateway.ValidRevision(rev) && held.Revision != "" && rev != held.Revision
}

// scheduleChanged is the 409 for a write made from another table.
func scheduleChanged(detail string) problem {
	return problem{Title: "Schedule changed", Code: "schedule_changed", Applied: confirmedNo, Detail: detail}
}

// checkRevision refuses a revision that is not one: a client that sends
// one means its write to be guarded.
func checkRevision(req scheduleRequest) *problem {
	if req.Revision == nil || gateway.ValidRevision(*req.Revision) {
		return nil
	}
	return badFieldPtr("revision", "not a revision: send schedule.revision from GET /state, or leave it out to replace whatever the inverter holds")
}

// scheduleGroupReq is one spec ScheduleGroup (the request form).
type scheduleGroupReq struct {
	Index           int    `json:"index"`
	Enabled         bool   `json:"enabled"`
	Start           string `json:"start"`
	End             string `json:"end"`
	WorkMode        string `json:"work_mode"`
	MaxSocPct       int    `json:"max_soc_pct"`
	MinSocOnGridPct int    `json:"min_soc_on_grid_pct"`
	FdSocPct        int    `json:"fd_soc_pct"`
	FdPwrW          int    `json:"fd_pwr_w"`
	// ExportLimitW is the window's own export limit (its parameter
	// block's r3:r4; 100000 = none). Absent keeps what the inverter holds.
	ExportLimitW *int `json:"export_limit_w,omitempty"`
	// ImportLimitW is the window's own import limit (its parameter
	// block's r1:r2). Absent keeps what the inverter holds.
	ImportLimitW *int `json:"import_limit_w,omitempty"`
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
	// Default is read-only: taken, and ignored, so that a schedule can be
	// sent back as GET /state shows it.
	Default *bool `json:"default,omitempty"`
}

// dropHeldPV leaves out the from-PV flag of a window that takes none when
// it only repeats what the inverter holds: a schedule sent back as it was
// read changes nothing there. A changed one is still refused.
func dropHeldPV(groups []scheduleGroupReq, held []ScheduleGroup) {
	for i := range groups {
		g := &groups[i]
		if g.PV == nil || isForceMode(g.WorkMode) || i >= len(held) || held[i].PV == nil {
			continue
		}
		if *g.PV == *held[i].PV {
			g.PV = nil
		}
	}
}

// overSchedulePower refuses an enabled group above the inverter's maximum
// power, unless it stands as the inverter holds it: a client sends the
// whole table, and an owner's group must not block every other edit.
func overSchedulePower(groups []scheduleGroupReq, held []ScheduleGroup, maxW int) *problem {
	for i, g := range groups {
		if !g.Enabled || g.FdPwrW <= maxW || i < len(held) && g.sameAs(held[i]) {
			continue
		}
		return badFieldPtr(fmt.Sprintf("groups[%d].fd_pwr_w", i), overPowerText(maxW))
	}
	return nil
}

func overPowerText(maxW int) string {
	return fmt.Sprintf("must be in 0..%d (the most this inverter accepts)", maxW)
}

// sameAs reports whether g asks for the group as it is held (an absent
// field keeps what is held).
func (g scheduleGroupReq) sameAs(held ScheduleGroup) bool {
	return g.Enabled == held.Enabled && g.Start == held.Start && g.End == held.End && g.WorkMode == held.WorkMode &&
		g.MaxSocPct == held.MaxSocPct && g.MinSocOnGridPct == held.MinSocOnGridPct &&
		g.FdSocPct == held.FdSocPct && g.FdPwrW == held.FdPwrW &&
		keeps(g.ImportLimitW, held.ImportLimitW) && keeps(g.ExportLimitW, held.ExportLimitW) &&
		keeps(g.AfterCutoff, held.AfterCutoff) && keeps(g.PV, held.PV)
}

// keeps reports whether an optional field leaves the held value alone.
func keeps[T comparable](sent, held *T) bool {
	return sent == nil || held != nil && *sent == *held
}

// isForceMode: the modes with an after-cutoff action and a from-PV flag.
func isForceMode(mode string) bool {
	return mode == workModeForceCharge || mode == workModeForceDischarge || mode == workModeVPPDischarge
}

// exportLimitNone is a window's "no export limit" (the cloud's value).
const exportLimitNone = 100000

// checkHeldModes refuses a vpp-discharge group the stored table does
// not hold on that group: foxess-local keeps Amber's mode 9 through an
// edit, but has only Amber's writes as evidence of what it does, so it
// never creates one (the gateway re-checks against its read).
func (s *Server) checkHeldModes(req scheduleRequest) *problem {
	var held Schedule
	for i, g := range req.Groups {
		if !g.Enabled || g.WorkMode != workModeVPPDischarge {
			continue
		}
		if held.Groups == nil {
			// an unreadable table holds nothing: refused (fail closed)
			held, _, _ = s.storedSchedule()
		}
		if i >= len(held.Groups) || held.Groups[i].WorkMode != workModeVPPDischarge {
			return badFieldPtr(fmt.Sprintf("groups[%d].work_mode", i), "vpp-discharge is kept on a group the inverter holds it on; it cannot be set")
		}
	}
	return nil
}

// hhmmRe is the spec's HH:MM pattern (00:00..23:59).
var hhmmRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// parseHHMM maps one HH:MM string to minutes (a bad value errors).
func parseHHMM(v string) (int, error) {
	if !hhmmRe.MatchString(v) {
		return 0, fmt.Errorf("must be HH:MM (00:00..23:59)")
	}
	h, _ := strconv.Atoi(v[0:2])
	m, _ := strconv.Atoi(v[3:5])
	return h*60 + m, nil
}

// scheduleWindow is one enabled window (minutes) for the overlap
// check.
type scheduleWindow struct {
	lo, hi int
	idx    int
}

// scheduleGroups is the 48010 group count (the spec's Schedule.groups
// fixed size).
const scheduleGroups = schedule.Groups

// hhmmZero is the normalized zero time for unused groups.
const hhmmZero = "00:00"

// Enabled-group bounds: the installer schema's segmented-time ranges
// (k121__segmented_time_mode, dump 2026-11-16; the gateway re-checks).
const (
	slotSocMinPct = 10
	socMaxPct     = 100
	slotFdPwrMaxW = 10500
)

// pvChargeOnW is the from-PV power word's on value (the group
// parameter block's r6: 0 = off).
const pvChargeOnW = 20000

// scheduleChangeSummary describes what a schedule save changes, for the
// audit row: the master switch and each group's changed fields, old →
// new. A group that stays off contributes nothing — an off group's
// stored fields are placeholders — and an on/off flip is reported as
// such. sent carries what the request explicitly set per group: the
// window limits' values and the presence of the optional after-cutoff
// / from-PV fields — the read-back omits them, and an absent field
// keeps what the inverter holds. An empty old schedule means no
// baseline is known (not "off"): no diff.
func scheduleChangeSummary(old, next Schedule, sent []scheduleGroupReq) string {
	var parts []string
	// old.Enabled is "off" only against a known table: an empty old
	// schedule means the store had never read one (unknown, not off)
	if len(old.Groups) > 0 && old.Enabled != next.Enabled {
		parts = append(parts, "scheduler "+boolFlip(old.Enabled))
	}
	oldByIndex := make(map[int]ScheduleGroup, len(old.Groups))
	for _, g := range old.Groups {
		oldByIndex[g.Index] = g
	}
	sentExport := make(map[int]int, len(sent)) // index → limit; only explicit ones
	sentImport := make(map[int]int, len(sent))
	sentAfter := make(map[int]bool, len(sent)) // index → after_cutoff explicitly sent
	sentPV := make(map[int]bool, len(sent))    // index → pv explicitly sent
	for i := range sent {
		if sent[i].ExportLimitW != nil {
			sentExport[sent[i].Index] = *sent[i].ExportLimitW
		}
		if sent[i].ImportLimitW != nil {
			sentImport[sent[i].Index] = *sent[i].ImportLimitW
		}
		if sent[i].AfterCutoff != nil {
			sentAfter[sent[i].Index] = true
		}
		if sent[i].PV != nil {
			sentPV[sent[i].Index] = true
		}
	}
	for _, g := range next.Groups {
		o, ok := oldByIndex[g.Index]
		if !ok {
			continue
		}
		parts = append(parts, scheduleGroupDiff(o, g, sentExport, sentImport, sentAfter, sentPV)...)
	}
	return strings.Join(parts, "; ")
}

// scheduleGroupDiff names one group's changes, old → new. An on/off
// flip is its only part (an off group's other fields are placeholders);
// two off groups contribute nothing.
func scheduleGroupDiff(o, g ScheduleGroup, sentExport, sentImport map[int]int, sentAfter, sentPV map[int]bool) []string {
	if o.Enabled != g.Enabled {
		return []string{fmt.Sprintf("G%d %s", g.Index, boolFlip(o.Enabled))}
	}
	if !g.Enabled {
		return nil
	}
	var parts []string
	if o.Start != g.Start || o.End != g.End {
		parts = append(parts, fmt.Sprintf("G%d window %s–%s → %s–%s", g.Index, o.Start, o.End, g.Start, g.End))
	}
	if o.WorkMode != g.WorkMode {
		parts = append(parts, fmt.Sprintf("G%d mode %s → %s", g.Index, o.WorkMode, g.WorkMode))
	}
	if o.MaxSocPct != g.MaxSocPct {
		parts = append(parts, fmt.Sprintf("G%d max SoC %d%% → %d%%", g.Index, o.MaxSocPct, g.MaxSocPct))
	}
	if o.MinSocOnGridPct != g.MinSocOnGridPct {
		parts = append(parts, fmt.Sprintf("G%d min SoC %d%% → %d%%", g.Index, o.MinSocOnGridPct, g.MinSocOnGridPct))
	}
	if o.FdSocPct != g.FdSocPct {
		parts = append(parts, fmt.Sprintf("G%d target SoC %d%% → %d%%", g.Index, o.FdSocPct, g.FdSocPct))
	}
	if o.FdPwrW != g.FdPwrW {
		parts = append(parts, fmt.Sprintf("G%d power %d W → %d W", g.Index, o.FdPwrW, g.FdPwrW))
	}
	parts = append(parts, schedulePointerFieldDiff(o, g, sentAfter, sentPV)...)
	if v, ok := sentExport[g.Index]; ok && limitLabel(v) != limitLabelPtr(o.ExportLimitW) {
		parts = append(parts, fmt.Sprintf("G%d export limit %s → %s", g.Index, limitLabelPtr(o.ExportLimitW), limitLabel(v)))
	}
	if v, ok := sentImport[g.Index]; ok && limitLabel(v) != limitLabelPtr(o.ImportLimitW) {
		parts = append(parts, fmt.Sprintf("G%d import limit %s → %s", g.Index, limitLabelPtr(o.ImportLimitW), limitLabel(v)))
	}
	return parts
}

// schedulePointerFieldDiff names a group's pointer-field changes (the
// after-cutoff action and the from-PV flag), gated on the request
// having sent them: an omitted field keeps what the inverter holds and
// summarizes nothing, like the window limits. An end the request or
// the stored read does not know reads "unknown".
func schedulePointerFieldDiff(o, g ScheduleGroup, sentAfter, sentPV map[int]bool) []string {
	var parts []string
	if sentAfter[g.Index] &&
		((o.AfterCutoff == nil) != (g.AfterCutoff == nil) ||
			(o.AfterCutoff != nil && g.AfterCutoff != nil && *o.AfterCutoff != *g.AfterCutoff)) {
		parts = append(parts, fmt.Sprintf("G%d after cutoff %s → %s", g.Index,
			afterCutoffLabel(o.AfterCutoff), afterCutoffLabel(g.AfterCutoff)))
	}
	if sentPV[g.Index] &&
		((o.PV == nil) != (g.PV == nil) || (o.PV != nil && g.PV != nil && *o.PV != *g.PV)) {
		parts = append(parts, fmt.Sprintf("G%d from-PV %s", g.Index, boolFlipPtr(o.PV, g.PV)))
	}
	return parts
}

// boolFlip names an on/off change.
func boolFlip(was bool) string {
	if was {
		return "on → off"
	}
	return "off → on"
}

// Summary label ends for optional pointer fields: an end the request
// or the stored read does not know reads "unknown".
const (
	summaryUnknown = "unknown"
	summaryOn      = "on"
	summaryOff     = "off"
)

func afterCutoffLabel(v *string) string {
	if v == nil {
		return summaryUnknown
	}
	return *v
}

// boolFlipPtr names a pointer-flag flip old → new: each end reads from
// its own value, so the direction follows the new value — turning an
// unknown flag on reads "unknown → on", and an omitted flag against a
// held false never claims a turn-on.
func boolFlipPtr(was, now *bool) string {
	return summaryEnd(was) + " → " + summaryEnd(now)
}

func summaryEnd(v *bool) string {
	if v == nil {
		return summaryUnknown
	}
	if *v {
		return summaryOn
	}
	return summaryOff
}

// limitLabel names a window power limit (export or import);
// exportLimitNone reads "none".
func limitLabel(w int) string {
	if w >= exportLimitNone {
		return "none"
	}
	return fmt.Sprintf("%d W", w)
}

func limitLabelPtr(p *int) string {
	if p == nil {
		return "none"
	}
	return limitLabel(*p)
}

// validateSchedule checks the request (group count, and per group the
// HH:MM, work-mode, range, and window rules, then the containment-only
// overlap rule) and returns the gateway params plus the normalized
// read-back (unused groups disabled and zeroed).
func validateSchedule(req scheduleRequest) (map[gateway.Param]int, Schedule, *problem) {
	if len(req.Groups) != scheduleGroups {
		return nil, Schedule{}, badFieldPtr("groups", fmt.Sprintf("exactly %d groups are required", scheduleGroups))
	}
	params := map[gateway.Param]int{gateway.ParamEnabled: 0}
	if req.Enabled {
		params[gateway.ParamEnabled] = 1
	}
	resp := Schedule{Enabled: req.Enabled, Groups: make([]ScheduleGroup, scheduleGroups)}
	var wins []scheduleWindow
	for i := range req.Groups {
		gp, out, start, end, perr := validateScheduleGroup(i+1, req.Groups[i])
		if perr != nil {
			return nil, Schedule{}, perr
		}
		maps.Copy(params, gp)
		if out.Enabled {
			// half-open: a group runs through its end minute
			wins = append(wins, scheduleWindow{lo: start, hi: end + 1, idx: i})
		}
		resp.Groups[i] = out
	}
	if err := checkScheduleOverlap(wins); err != nil {
		return nil, Schedule{}, err
	}
	return params, resp, nil
}

// validateScheduleGroup validates one group's fields (HH:MM, the
// work-mode name; for an enabled group the 10..100 max and fd SoC, the
// 0..100 min SoC on grid, the
// 0..10500 power field, end > start) and returns its wire params (keys "<group>_<field>"), the
// normalized read-back group, and — for an enabled group — the window
// bounds in minutes (the group index is 1-based, the spec's).
func validateScheduleGroup(k int, g scheduleGroupReq) (map[gateway.Param]int, ScheduleGroup, int, int, *problem) {
	prefix := fmt.Sprintf("groups[%d]", k-1)
	start, err := parseHHMM(g.Start)
	if err != nil {
		return nil, ScheduleGroup{}, 0, 0, badFieldPtr(prefix+".start", err.Error())
	}
	end, err := parseHHMM(g.End)
	if err != nil {
		return nil, ScheduleGroup{}, 0, 0, badFieldPtr(prefix+".end", err.Error())
	}
	wm, err := parseScheduleWorkMode(g.WorkMode)
	if err != nil {
		return nil, ScheduleGroup{}, 0, 0, badFieldPtr(prefix+".work_mode", err.Error())
	}
	params := map[gateway.Param]int{}
	out := ScheduleGroup{Index: k, Start: g.Start, End: g.End}
	if p := exportParam(prefix, k, g.ExportLimitW, params, &out); p != nil {
		return nil, ScheduleGroup{}, 0, 0, p
	}
	if p := importParam(prefix, k, g.ImportLimitW, params, &out); p != nil {
		return nil, ScheduleGroup{}, 0, 0, p
	}
	if !g.Enabled {
		// An unused group is normalized: the wire carries a cleared
		// slot, which the gateway writes in the cloud's unused-group
		// shape — the read-back shows that shape (as /state will).
		for _, f := range gateway.SlotFields {
			params[gateway.SlotParam(k, f)] = 0
		}
		out.WorkMode = workModeSelfUse
		out.Start, out.End = hhmmZero, hhmmZero
		out.MaxSocPct, out.MinSocOnGridPct, out.FdSocPct = socMaxPct, slotSocMinPct, slotSocMinPct
		return params, out, 0, 0, nil
	}
	if p := groupSocBounds(prefix, g); p != nil {
		return nil, ScheduleGroup{}, 0, 0, p
	}
	if g.FdPwrW < 0 || g.FdPwrW > slotFdPwrMaxW {
		return nil, ScheduleGroup{}, 0, 0, badFieldPtr(prefix+".fd_pwr_w", "must be in 0..10500")
	}
	if p := afterCutoffPVParam(prefix, k, g, params); p != nil {
		return nil, ScheduleGroup{}, 0, 0, p
	}
	if end <= start {
		return nil, ScheduleGroup{}, 0, 0, badFieldPtr(prefix+".end", "end must be after start")
	}
	for f, v := range map[gateway.SlotField]int{
		gateway.SlotEnabled:  1,
		gateway.SlotStart:    packedHHMM(start),
		gateway.SlotEnd:      packedHHMM(end),
		gateway.SlotWorkMode: wm,
		gateway.SlotMaxSoc:   g.MaxSocPct,
		gateway.SlotMinSoc:   g.MinSocOnGridPct,
		gateway.SlotFdSoc:    g.FdSocPct,
		gateway.SlotFdPwr:    g.FdPwrW,
	} {
		params[gateway.SlotParam(k, f)] = v
	}
	fillEnabledGroup(g, &out)
	return params, out, start, end, nil
}

// groupSocBounds checks an enabled group's SoC fields: max and fd SoC
// 10..100 (the installer's range); min SoC on grid 0..100 — the inverter
// judges a value below the schema's 10, and its refusal is reported
// (owner, 2026-12-16).
func groupSocBounds(prefix string, g scheduleGroupReq) *problem {
	for _, f := range []struct {
		field  string
		v, min int
	}{
		{prefix + ".max_soc_pct", g.MaxSocPct, slotSocMinPct},
		{prefix + ".min_soc_on_grid_pct", g.MinSocOnGridPct, 0},
		{prefix + ".fd_soc_pct", g.FdSocPct, slotSocMinPct},
	} {
		if f.v < f.min || f.v > socMaxPct {
			return badFieldPtr(f.field, fmt.Sprintf("must be in %d..%d", f.min, socMaxPct))
		}
	}
	return nil
}

// exportParam validates a group's export limit (nil: none asked) into
// its gateway param and the read-back.
func exportParam(prefix string, k int, exp *int, params map[gateway.Param]int, out *ScheduleGroup) *problem {
	if exp == nil {
		return nil
	}
	v := *exp
	if v < 0 || v > exportLimitNone {
		return badFieldPtr(prefix+".export_limit_w", "must be in 0..100000 (100000: no limit)")
	}
	params[gateway.SlotParam(k, gateway.SlotExportLimit)] = v
	out.ExportLimitW = &v
	return nil
}

// importParam validates one window's import limit and records it; the
// scale and the sentinel match the export limit.
func importParam(prefix string, k int, imp *int, params map[gateway.Param]int, out *ScheduleGroup) *problem {
	if imp == nil {
		return nil
	}
	v := *imp
	if v < 0 || v > exportLimitNone {
		return badFieldPtr(prefix+".import_limit_w", "must be in 0..100000")
	}
	params[gateway.SlotParam(k, gateway.SlotImportLimit)] = v
	out.ImportLimitW = &v
	return nil
}

// afterCutoffPVParam validates a group's after-cutoff action and
// from-PV flag into their gateway params; absent keeps what the
// inverter holds. Only the two distinguished after-cutoff codes are
// accepted — the cloud's Back Up and Feed in Priority options collapse
// to self-use on the wire (profile §5). Both fields belong to a
// force window (force charge, force discharge or VPP discharge — the
// modes whose rows render the controls): any other work mode refuses
// them, so a partial client cannot make an unrelated save rewrite the
// held words — a VPP window can hold a from-PV word outside 0 / 20000
// (greptile P1, 2026-12-20).
func afterCutoffPVParam(prefix string, k int, g scheduleGroupReq, params map[gateway.Param]int) *problem {
	force := isForceMode(g.WorkMode)
	if g.AfterCutoff != nil && !force {
		return badFieldPtr(prefix+".after_cutoff", "only force-charge, force-discharge and VPP discharge windows accept it")
	}
	if g.PV != nil && !force {
		return badFieldPtr(prefix+".pv", "only force-charge, force-discharge and VPP discharge windows accept it")
	}
	if g.AfterCutoff != nil {
		code, ok := afterCutoffCodesReverse[*g.AfterCutoff]
		if !ok {
			return badFieldPtr(prefix+".after_cutoff", "must be \"standby\" or \"self-use\"")
		}
		params[gateway.SlotParam(k, gateway.SlotAfterAction)] = code
	}
	if g.PV != nil {
		v := 0
		if *g.PV {
			v = pvChargeOnW
		}
		params[gateway.SlotParam(k, gateway.SlotPVCharge)] = v
	}
	return nil
}

// fillEnabledGroup copies the validated request fields into the
// normalized read-back group for an enabled group: it echoes what was
// sent, and an absent after-cutoff / from-PV field leaves the read-back
// unset (the inverter keeps what it holds).
func fillEnabledGroup(g scheduleGroupReq, out *ScheduleGroup) {
	out.Enabled = true
	out.WorkMode = g.WorkMode
	out.MaxSocPct = g.MaxSocPct
	out.MinSocOnGridPct = g.MinSocOnGridPct
	out.FdSocPct = g.FdSocPct
	out.FdPwrW = g.FdPwrW
	if g.AfterCutoff != nil {
		name := *g.AfterCutoff
		out.AfterCutoff = &name
	}
	if g.PV != nil {
		v := *g.PV
		out.PV = &v
	}
}

// badFieldPtr is badField with a pointer (the validate helpers
// return *problem, nil for the ok path).
func badFieldPtr(field, msg string) *problem {
	p := badField(field, msg)
	return &p
}

// packedHHMM packs minutes into the wire register (h<<8|m).
func packedHHMM(minutes int) int {
	return (minutes/60)<<8 | minutes%60
}

// parseScheduleWorkMode maps the spec's schedule work-mode names to
// the wire enum (1..7, and 9 for vpp-discharge).
func parseScheduleWorkMode(v string) (int, error) {
	for wire := range scheduleWorkModes {
		if scheduleWorkModes[wire] == v {
			return wire, nil
		}
	}
	return 0, fmt.Errorf("must be one of self-use, feed-in, backup, peak-shaving, power-station, force-charge, force-discharge (or vpp-discharge, kept where the inverter holds it)")
}

// checkScheduleOverlap enforces the containment-only rule (partial
// overlap of two enabled windows is 400 schedule_overlap; full
// containment and adjacency are legal).
func checkScheduleOverlap(wins []scheduleWindow) *problem {
	sort.Slice(wins, func(i, j int) bool { return wins[i].lo < wins[j].lo })
	for i := range wins {
		for j := i + 1; j < len(wins); j++ {
			a, b := wins[i], wins[j]
			if b.lo >= a.hi {
				break
			}
			aIn := a.lo <= b.lo && b.hi <= a.hi
			bIn := b.lo <= a.lo && a.hi <= b.hi
			if !aIn && !bIn {
				return &problem{
					Title:  "Schedule overlap",
					Code:   "schedule_overlap",
					Detail: fmt.Sprintf("groups %d and %d overlap", a.idx+1, b.idx+1),
				}
			}
		}
	}
	return nil
}
