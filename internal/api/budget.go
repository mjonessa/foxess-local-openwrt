package api

import (
	"log/slog"
	"net/http"
	"time"

	"foxesslocal/internal/gateway"
)

// WriteBudget is one setting's write budget now (foxess-control local
// backend, 2026-11-19; a token bucket since 2026-12-01): up to Limit
// real writes back to back, one more allowed every RechargeS; WindowS
// is an empty budget's time to full (Limit × RechargeS). What counts:
// one confirmed or sent write per request — a PUT /schedule is one
// schedule write however many groups changed; a write the inverter
// already holds (not sent) and a write refused before sending count
// zero; a write sent whose read-back timed out (504, applied unknown)
// counts one.
type WriteBudget struct {
	Limit     int `json:"limit"`
	Remaining int `json:"remaining"`
	WindowS   int `json:"window_s"`
	RechargeS int `json:"recharge_s"`
	// NextFreeAt is when Remaining next goes up by one; null while
	// Remaining == Limit.
	NextFreeAt *time.Time `json:"next_free_at"`
}

// writeBudgetRoutes registers the budget reset (expert).
func (s *Server) writeBudgetRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/write-budget/reset", s.protect(RoleExpert, s.handleWriteBudgetReset))
}

// handleWriteBudgetReset is POST /write-budget/reset: every setting's
// write budget full again (in the change log, as an operator action; a
// config event carries it). Nothing reaches the inverter.
func (s *Server) handleWriteBudgetReset(w http.ResponseWriter, _ *http.Request, tk Token) {
	if s.gw == nil {
		writeProblem(w, http.StatusServiceUnavailable, problem{
			Title: "No gateway", Code: "gateway_unavailable",
			Detail: "this server runs without the inverter's command gateway",
		})
		return
	}
	s.gw.ResetWriteBudget()
	s.auditCommand(tk, "write budget reset (every setting's)", confirmedNotApplicable)
	s.publishState(SectionWriteBudget)
	writeJSON(w, http.StatusOK, struct {
		WriteBudget map[string]WriteBudget `json:"write_budget"`
	}{s.writeBudget()})
}

// publishState publishes the state with one section changed.
func (s *Server) publishState(section string) {
	if s.bus == nil {
		return
	}
	st, err := s.st.QueryState()
	if err != nil {
		slog.Warn("config event: state unreadable", "section", section, "err", err)
		return
	}
	body, err := s.buildState(st)
	if err != nil {
		slog.Warn("config event: state unreadable", "section", section, "err", err)
		return
	}
	s.bus.PublishConfig(ConfigEvent{Changed: []string{section}, State: body})
}

// kindFeature names each budgeted command by its identity.writes feature.
var kindFeature = map[gateway.CommandKind]string{
	gateway.KindWorkMode:          "work_mode",
	gateway.KindLimits:            "power_limits",
	gateway.KindMeterCompensation: "meter_compensation",
	gateway.KindSchedule:          "schedule",
	gateway.KindCurrentLimits:     "current_limits",
	gateway.KindBatteryCurrents:   "battery_currents",
	gateway.KindPowerLimit:        "power_limit",
	gateway.KindPortLimits:        "port_limits",
	gateway.KindEPSMode:           "eps_mode",
	gateway.KindClock:             "clock",
}

// KindFeature is a command kind's feature name (the config's
// [writes.per_setting] keys and the API's).
func KindFeature(k gateway.CommandKind) string { return kindFeature[k] }

// FeatureKind is the command kind for a feature name.
func FeatureKind(feature string) (gateway.CommandKind, bool) {
	for k, f := range kindFeature {
		if f == feature {
			return k, true
		}
	}
	return "", false
}

// BudgetView maps the gateway's budget to the API's (budgeted settings
// only).
func BudgetView(b map[gateway.CommandKind]gateway.BudgetState) map[string]WriteBudget {
	out := map[string]WriteBudget{}
	for k, s := range b {
		name, ok := kindFeature[k]
		if !ok {
			continue
		}
		out[name] = WriteBudget{
			Limit: s.Limit, Remaining: s.Remaining, NextFreeAt: s.NextFree,
			WindowS: int(s.Window / time.Second), RechargeS: int(s.Recharge / time.Second),
		}
	}
	return out
}

// writeBudget is the budget for /state: the host's provider, else this
// server's gateway, else none.
func (s *Server) writeBudget() map[string]WriteBudget {
	switch {
	case s.info.WriteBudget != nil:
		return s.info.WriteBudget()
	case s.gw != nil:
		return BudgetView(s.gw.Budget())
	}
	return map[string]WriteBudget{}
}
