package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"foxesslocal/internal/api"
	"foxesslocal/internal/gateway"
	"foxesslocal/internal/siteclock"
)

// clockOrigin tags the automatic clock writes at the gateway.
const clockOrigin = "clock-sync"

// clockWait bounds one clock write's wait for the inverter's echo.
const clockWait = 15 * time.Second

// siteZone is the site's time zone (settings), nil until chosen.
func (h *handle) siteZone() *time.Location {
	if h.set == nil {
		return nil
	}
	return h.set.Get().SiteZone
}

// clockReading is the newest reading of the inverter's clock.
func (h *handle) clockReading() ([6]int, time.Time, bool) {
	return siteclock.ReadingFrom(h.st.RegisterRead)
}

// wallNow is the inverter's wall time now (the forward windows' clock).
func (h *handle) wallNow() (time.Time, bool) {
	rtc, at, ok := h.clockReading()
	return siteclock.WallNow(h.siteZone(), rtc, at, ok, h.clk())
}

// clockSyncer keeps the inverter's clock to the site's time (owner,
// 2026-11-19, option b): every write through the gateway (C-003, C-008).
func (h *handle) clockSyncer() *siteclock.Syncer {
	return &siteclock.Syncer{
		Zone:      h.siteZone,
		Reading:   h.clockReading,
		HostSync:  siteclock.HostSync,
		Online:    h.gw.HasFlow,
		Set:       h.setClock,
		Audit:     func(e siteclock.Event) { h.st.RecordAudit(e.At, api.AuditKindClock, api.ClockAuditDetail(e)) },
		Clock:     h.clk,
		Tolerance: h.clockTolerance,
		Estimate:  h.clockEstimate,
		LoadLead:  h.loadClockLead,
		SaveLead:  h.saveClockLead,
	}
}

// clockLeadKey is the store key holding the clock syncer's run of
// corrections the same way (siteclock.Lead, JSON).
const clockLeadKey = "siteclock.lead"

// clockEstimate is the sub-second estimate from the readings since the
// last clock write.
func (h *handle) clockEstimate() (siteclock.ClockEstimate, bool) {
	if h.clockTrack == nil {
		return siteclock.ClockEstimate{}, false
	}
	return h.clockTrack.Estimate(h.siteZone())
}

// loadClockLead is the kept run (false: none, or unreadable).
func (h *handle) loadClockLead() (siteclock.Lead, bool) {
	var l siteclock.Lead
	v, ok, err := h.st.Setting(clockLeadKey)
	if err != nil || !ok {
		return l, false
	}
	if err := json.Unmarshal([]byte(v), &l); err != nil {
		slog.Warn("clock: ignoring the kept run of corrections", "err", err)
		return siteclock.Lead{}, false
	}
	return l, true
}

// saveClockLead keeps the run.
func (h *handle) saveClockLead(l siteclock.Lead) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return h.st.SetSetting(clockLeadKey, string(b))
}

// clockTolerance is the installer's clock tolerance (settings; the
// syncer's default without them).
func (h *handle) clockTolerance() time.Duration {
	if h.set == nil {
		return 0
	}
	return h.set.Get().ClockTolerance
}

// setClock writes one wall time and waits for the inverter's echo.
func (h *handle) setClock(ctx context.Context, wall [6]int) error {
	params := map[gateway.Param]int{}
	for i, k := range []gateway.Param{
		gateway.ParamYear, gateway.ParamMonth, gateway.ParamDay,
		gateway.ParamHour, gateway.ParamMinute, gateway.ParamSecond,
	} {
		params[k] = wall[i]
	}
	id, err := h.gw.Submit(ctx, gateway.Command{Kind: gateway.KindClock, Origin: clockOrigin, Params: params})
	if err != nil {
		if errors.Is(err, gateway.ErrInFlight) {
			// the slot is held (a poll read in flight): the wall time
			// is stale by now — let the syncer re-aim and retry.
			return fmt.Errorf("%w: %w", siteclock.ErrSlotBusy, err)
		}
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, clockWait)
	defer cancel()
	res, err := h.gw.Wait(wctx, id)
	switch {
	case err != nil:
		return fmt.Errorf("no echo: %w", err)
	case res.Status != gateway.StatusAcked:
		return errors.New(string(res.Status) + " " + res.Detail)
	}
	return nil
}
