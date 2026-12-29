package main

// This file: the settings the UI can change, wired to what they change.

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"foxesslocal/deploy"
	"foxesslocal/internal/api"
	"foxesslocal/internal/config"
	"foxesslocal/internal/diskspace"
	"foxesslocal/internal/forward"
	"foxesslocal/internal/gateway"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/settings"
	"foxesslocal/internal/store"
	"foxesslocal/internal/update"
)

// updateHTTPTimeout bounds each release request (the binary is ~15 MB).
const updateHTTPTimeout = 2 * time.Minute

// buildUpdate assembles the self-upgrade service (D-023): the release
// key embedded in this binary, the repository, and this binary's path.
func buildUpdate(cfg *config.Config) *update.Service {
	exe, err := os.Executable()
	if err == nil {
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			exe = r
		}
	}
	var key *update.PublicKey
	if k := strings.TrimSpace(string(deploy.ReleaseKey)); k != "" {
		if pk, err := update.ParsePublicKey(k); err == nil {
			key = &pk
		} else {
			slog.Warn("update: the embedded release key does not parse; self-upgrade disabled", "err", err)
		}
	}
	repo := cfg.Update.Repo
	if repo == "" {
		repo = releaseRepo
	}
	return &update.Service{
		U: &update.Updater{
			// FOXESS_UPDATE_API points the release check at a mirror (or a
			// test server); the signature check is unaffected
			Repo: repo, API: os.Getenv("FOXESS_UPDATE_API"), Client: &http.Client{Timeout: updateHTTPTimeout}, Key: key,
			Current: version, Arch: runtime.GOARCH, Exe: exe,
			FreeSpace: diskspace.Free, MinFree: minFreeBytes(cfg),
			// the config file's choice; the service reads the live
			// setting instead (useUpdateSettings)
			Prerelease: func() bool { return cfg.Update.Prerelease },
		},
		Interval:  func() time.Duration { return time.Duration(cfg.Update.IntervalHours()) * time.Hour },
		Container: os.Getenv("FOXESS_CONTAINER") != "",
	}
}

// updateAttemptedKey is the last version auto-apply tried (a store
// setting: a restart or a rollback must not retry it).
const updateAttemptedKey = "update.auto_attempted"

// useUpdateSettings makes the update service follow the installer's
// settings live (channel, interval, auto-apply).
func (h *handle) useUpdateSettings() {
	if h.set == nil {
		return
	}
	h.upd.U.Prerelease = func() bool { return h.set.Get().UpdatePrerelease }
	h.upd.Interval = func() time.Duration { return h.set.Get().UpdateInterval }
	h.upd.AutoApply = func() bool { return h.set.Get().UpdateAutoApply }
	h.upd.Attempted = func() string {
		v, _, err := h.st.Setting(updateAttemptedKey)
		if err != nil {
			return ""
		}
		return v
	}
	h.upd.SetAttempted = func(tag string) {
		if err := h.st.SetSetting(updateAttemptedKey, tag); err != nil {
			slog.Warn("update: the auto-apply attempt was not recorded", "err", err)
		}
	}
}

// issueURL is where testers file a problem report: the release
// repository's new-issue page ("" when no repository is known — a source
// build without [update] repo).
func issueURL(cfg *config.Config) string {
	repo := cfg.Update.Repo
	if repo == "" {
		repo = releaseRepo
	}
	if repo == "" {
		return ""
	}
	return "https://github.com/" + repo + "/issues/new"
}

// buildSettings loads the UI-settable settings over the config and the
// forward-mode machine on the effective mode; a mode set in the UI is
// persisted, so it survives restarts (F12).
func buildSettings(st *store.Store, cfg *config.Config, clk func() time.Time) (*settings.Settings, *forward.State, error) {
	set, err := settings.New(st, cfg, clk)
	if err != nil {
		return nil, nil, err
	}
	fwd := forward.New(st, clk, set.Get().ForwardMode)
	fwd.OnChange(func(m policy.ForwardMode, _ string) error { return set.Persist(settings.KeyForwardMode, string(m)) })
	// the write delay applies at once (owner, 2026-11-18: fragile storage)
	st.SetWriteDelay(set.Get().WriteDelay)
	set.OnChange(func(v settings.Values) { st.SetWriteDelay(v.WriteDelay) })
	return set, fwd, nil
}

// capacityWh is the configured usable pack energy (0 when the handle was
// built without a config — the API falls back to the default).
func (h *handle) capacityWh() int {
	switch {
	case h.set != nil:
		return h.set.Get().CapacityWh
	case h.cfg != nil:
		return h.cfg.Battery.CapacityWh
	}
	return 0
}

// followBudgetSettings applies the write budget's burst and recharge
// from the settings, now and on each change (an expert may tune them in
// the UI; a change applies at once and is published like a write).
func (h *handle) followBudgetSettings() {
	if h.set == nil || h.gw == nil {
		return
	}
	h.gw.SetBudgetRate(gateway.HourlyRate(h.set.Get().WriteBurst, h.set.Get().WriteRechargePerHour))
	h.set.OnChange(func(v settings.Values) {
		if h.gw.SetBudgetRate(gateway.HourlyRate(v.WriteBurst, v.WriteRechargePerHour)) {
			h.publishConfig([]string{api.SectionWriteBudget})
		}
	})
}

// writeBudget is the gateway's budget for /state and config events.
func (h *handle) writeBudget() map[string]api.WriteBudget {
	if h.gw == nil {
		return map[string]api.WriteBudget{}
	}
	return api.BudgetView(h.gw.Budget())
}
