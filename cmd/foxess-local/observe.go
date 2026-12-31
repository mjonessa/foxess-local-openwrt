package main

// This file: what the parts report, onto the event bus and into the store.

import (
	"fmt"
	"strings"

	"foxesslocal/internal/api"
	"foxesslocal/internal/forward"
	"foxesslocal/internal/frame"
	"foxesslocal/internal/framesvc"
	"foxesslocal/internal/gateway"
	"foxesslocal/internal/liveness"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/settings"
	"foxesslocal/internal/socest"
)

// maintEmit is the maintenance machine's event sink: the transition
// events (opened/extended/expired/closed) go to the bus as system
// events, and a transition that changes the serve decision ends the
// live session so it applies at once (windowReconnect). It runs under
// the machine's lock: Reconnect only marks the session (it closes at
// its next chunk), so the next Decide's Active() does not deadlock.
func (h *handle) maintEmit(event, detail string) {
	h.bus.PublishSystem(api.SystemEvent{Type: event, Detail: detail})
	if h.svc == nil || h.fwd == nil {
		return
	}
	mode, _, err := h.fwd.Get()
	if err != nil {
		return
	}
	if reason, ok := windowReconnect(event, mode); ok {
		h.svc.Reconnect(reason)
	}
}

// windowReconnect: whether a maintenance-window transition must end the
// live session, and why. The serve decision is per connection and only
// off mode serves locally (no cloud leg) — so in off, opening a window
// must reconnect for the cloud to get its leg, and closing or expiry
// must reconnect to take it away. telemetry_only / full sessions are
// mirrored either way (the window acts per frame); a re-arm changes
// nothing.
func windowReconnect(event string, mode policy.ForwardMode) (string, bool) {
	if mode != policy.ModeOff {
		return "", false
	}
	switch event {
	case forward.EventMaintenanceOpened:
		return "maintenance window opened in off mode: reconnecting with a cloud leg", true
	case forward.EventMaintenanceClosed, forward.EventMaintenanceExpired:
		return "maintenance window " + strings.TrimPrefix(event, "maintenance-") + " in off mode: reconnecting without the cloud", true
	}
	return "", false
}

// svcObs maps framesvc events onto the bus. It runs on the hook
// goroutine: bus.Publish is the whole body — no gateway, no service, no
// store queries that can stall the relay.
func (h *handle) svcObs(ev framesvc.Event) {
	switch ev.Kind {
	// online/offline: the liveness tracker publishes the transitions (a
	// session up and fresh telemetry — the same answer /state gives); a
	// failed TLS needs nothing here: its session-down follows.
	case framesvc.EventSessionUp:
		h.live.SessionUp(ev.ConnID)
	case framesvc.EventSessionDown:
		h.live.SessionDown(ev.ConnID)
	case framesvc.EventTelemetry:
		h.live.Telemetry() // online (if it was not) before the sample
		if gev, ok := h.grid.observe(ev.Tele.InvState, h.clk()); ok {
			h.bus.PublishSystem(gev)
		}
		ts := ev.TS
		if ts.IsZero() {
			ts = h.clk()
		}
		est := h.socSample(ev.ConnID, ts, *ev.Tele)
		h.bus.PublishSnapshot(api.SnapshotEvent{
			TS: h.clk(),
			Power: api.Power{
				PVW: int(ev.Tele.Sol), GridW: int(ev.Tele.Grid),
				LoadW: int(ev.Tele.Haus), AcPortW: int(ev.Tele.Acport),
				BatteryW: int(ev.Tele.Batt), EpsW: int(ev.Tele.Eps),
				Meter2W:       nullW(ev.Tele.Meter2),
				LoadRegisterW: nullW(ev.Tele.HausReg),
			},
			SocPct:         int(ev.Tele.Soc),
			SocEstimatePct: est,
			BatteryState:   teleBatteryState(ev.Tele),
			Energy:         h.snapshotEnergy(),
		})
	case framesvc.EventEnergy:
		for _, f := range h.energy.observe(*ev.Energy, h.clk()) {
			h.bus.PublishSystem(api.SystemEvent{Type: api.SystemCounterReset, Detail: f})
		}
	case framesvc.EventWrite:
		h.publishConfig(api.SectionsOf(writtenAddrs(ev.PDU)))
	case framesvc.EventFirmwareTask:
		h.bus.PublishSystem(firmwareTaskEvent(ev))
		h.saveFirmware(*ev.FwTask)
	case framesvc.EventBMSSoc:
		h.anchorSoc(ev.TS, socest.Snap{
			DeciPct: ev.BMSSocDeciPct, In: ev.BMSChargeIn, Out: ev.BMSChargeOut, HasCounters: ev.BMSHasIn,
		})
		h.fullChargeSnap(ev)
	}
}

// saveFirmware queues a firmware task's file for the store (D-035;
// the store's Run downloads it in the background). Whatever the task's
// decision, nothing reaches the inverter from here.
func (h *handle) saveFirmware(t frame.FwTask) {
	if h.fw == nil {
		return
	}
	h.fw.Enqueue(t)
}

// clockWriteDone drops the clock readings taken before a clock write
// (the syncer's or POST /clock/set) once it ends — acked, or failed or
// expired, as those may have landed: they describe the clock as it was.
// The gateway runs one command at a time, so no clock read straddles it.
func (h *handle) clockWriteDone(res gateway.Result) {
	if res.Kind == gateway.KindClock && h.clockTrack != nil {
		h.clockTrack.Written(h.clk())
	}
}

// gwObs maps a command's terminal state onto the bus (acked → the
// config event "confirmed register change — ours"; failed/expired → the
// alert).
func (h *handle) gwObs(res gateway.Result) {
	h.clockWriteDone(res)
	// Reads change no configuration (no config event); a failed poll is
	// retried next tick (no alert — an outage must not storm the feed).
	if res.Kind == gateway.KindRead &&
		(res.Status == gateway.StatusAcked || res.Origin == gateway.OriginPoll) {
		return
	}
	switch res.Status {
	case gateway.StatusAcked:
		if sec := commandSection(res.Kind); sec != "" {
			h.publishConfig([]string{sec})
		}
	case gateway.StatusFailed, gateway.StatusExpired:
		if res.Conflict {
			return // a stale edit, refused before any write: its sender is told
		}
		if res.Kind != gateway.KindRead {
			// the write may have been sent (it counts): push the budget
			h.publishConfig([]string{api.SectionWriteBudget})
		}
		detail := res.Detail
		if detail == "" {
			detail = string(res.Status)
		}
		h.bus.PublishSystem(api.SystemEvent{
			Type:   api.SystemAlert,
			Detail: fmt.Sprintf("command %s %s: %s", res.ID, res.Status, detail),
		})
	case gateway.StatusQueued, gateway.StatusInFlight:
		// non-terminal: the observer fires exactly once, at terminal
	}
}

// state builds the config event's full State snapshot ("" when the
// build fails — the Changed list still names the register).
func (h *handle) state() api.State {
	info := api.ServerInfo{
		BatteryCapacityWh: h.capacityWh(), Online: h.onlineFunc(), Energy: h.energy.energy, WriteBudget: h.writeBudget,
	}
	if h.set != nil { // the site zone: active_mode without a fresh clock reading
		info.Settings = h.set
	}
	st, err := api.StateFor(h.st, h.fwd, h.clk, info)
	if err != nil {
		return api.State{TS: h.clk()}
	}
	return st
}

// watchLiveness builds the liveness tracker (its transitions are the
// SSE connection events) and pushes settings the poll found changed
// outside this app (the inverter's panel) as config events.
func (h *handle) watchLiveness() {
	h.live = liveness.New(api.OnlineWindow, h.clk, func(online bool) {
		state := "offline"
		if online {
			state = "online"
		}
		h.bus.PublishConnection(api.ConnectionEvent{State: state})
	})
	h.st.OnRegisterReadChange(func(addrs []int) { h.publishConfig(api.SectionsOf(addrs)) })
}

// onlineFunc is the tracker's answer for /state (nil without a tracker:
// a handle built without run, in tests).
func (h *handle) onlineFunc() func() bool {
	if h.live == nil {
		return nil
	}
	return h.live.Online
}

// publishConfig sends the config event for the changed sections (none:
// nothing the UI shows changed) with the full new state.
func (h *handle) publishConfig(sections []string) {
	if len(sections) == 0 {
		return
	}
	h.bus.PublishConfig(api.ConfigEvent{Changed: sections, State: h.state()})
}

// writtenAddrs lists the registers a Modbus write PDU sets.
func writtenAddrs(pdu []byte) []int {
	m, err := frame.ParseModbus(pdu)
	if err != nil {
		return nil
	}
	n := max(m.Count, 1) // fn06: one register
	out := make([]int, n)
	for i := range out {
		out[i] = m.Addr + i
	}
	return out
}

// commandSection names the state section a command kind confirms (the
// spec's ConfigEvent.changed vocabulary).
func commandSection(k gateway.CommandKind) string {
	switch k {
	case gateway.KindWorkMode:
		return api.SectionWorkMode
	case gateway.KindLimits, gateway.KindCurrentLimits, gateway.KindBatteryCurrents,
		gateway.KindPowerLimit, gateway.KindPortLimits, gateway.KindEPSMode:
		return api.SectionLimits
	case gateway.KindMeterCompensation:
		return api.SectionMeterCompensation
	case gateway.KindSchedule:
		return api.SectionSchedule
	case gateway.KindRead, gateway.KindClock:
		return "" // a read changes nothing; the clock is no state section
	default:
		return ""
	}
}

// teleBatteryState maps the tele battery fields to the spec's state
// vocabulary (the charge-state byte wins; the power sign is the
// fallback, mirroring the store-side batteryState).
func teleBatteryState(t *frame.Tele) string {
	switch t.ChargeState {
	case 0x04:
		return "charging"
	case 0x02:
		return "idle"
	}
	switch {
	case t.Batt > 0:
		return "charging"
	case t.Batt < 0:
		return "discharging"
	default:
		return "idle"
	}
}

// reconnectOnModeChange makes a forward-mode change apply at once: the
// change is persisted, then the live session is ended so the inverter
// reconnects under the new mode (the serve decision is per connection).
func (h *handle) reconnectOnModeChange() {
	if h.svc == nil || h.set == nil {
		return
	}
	h.fwd.OnChange(func(m policy.ForwardMode, _ string) error {
		err := h.set.Persist(settings.KeyForwardMode, string(m))
		h.svc.Reconnect("forward mode changed to " + string(m) + ": reconnecting under it")
		return err
	})
}

// nullW is a telemetry sample's optional reading as the API's value
// (nil when the sample has none).
func nullW(m *int32) *int {
	if m == nil {
		return nil
	}
	v := int(*m)
	return &v
}
