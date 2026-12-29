package main

// This file: opening the store and keeping it within its limits.

import (
	"log/slog"
	"path/filepath"
	"time"

	"foxesslocal/internal/api"
	"foxesslocal/internal/config"
	"foxesslocal/internal/diskguard"
	"foxesslocal/internal/diskspace"
	"foxesslocal/internal/store"
)

// maintenanceInterval is the store's retention maintenance cadence.
const maintenanceInterval = 60 * time.Second

// minFreeBytes is the configured critical free-space level in bytes.
func minFreeBytes(cfg *config.Config) uint64 {
	return uint64(cfg.Retention.MinFreeMB) * diskspace.MiB //nolint:gosec // G115: validated >= 0
}

// storeDir is the directory holding the database (its filesystem is the
// one the disk guard watches).
func (h *handle) storeDir() string { return filepath.Dir(h.cfg.Store.Path) }

// diskGuard discards the oldest raw data when the store's filesystem is
// critically low (hourly, and when a write fails on it), alerting the UI.
func (h *handle) diskGuard() *diskguard.Guard {
	dir := h.storeDir()
	wake := make(chan struct{}, 1)
	h.st.OnDiskFull(func() {
		select {
		case wake <- struct{}{}:
		default: // a check is already due
		}
	})
	return &diskguard.Guard{
		St:      h.st,
		Space:   func() (uint64, uint64, error) { return diskspace.Free(dir) },
		MinFree: minFreeBytes(h.cfg),
		Now:     h.clk,
		Wake:    wake,
		Alert: func(msg string) {
			h.bus.PublishSystem(api.SystemEvent{Type: api.SystemAlert, Detail: msg})
		},
	}
}

// startStoreUpkeep starts the retention pass, converts an old database
// to incremental vacuum (see enableVacuum), and installs the liveness
// tracker and the settings-change hook (watchLiveness).
func (h *handle) startStoreUpkeep() {
	h.watchLiveness()
	h.st.StartMaintenance(maintenanceInterval, store.MaintainConfig{
		RawHours:        h.cfg.Retention.RawHours,
		BucketDays:      h.cfg.Retention.BucketDays,
		ChunkBytesHours: h.cfg.Retention.ChunkBytesHours,
		AuditDays:       *h.cfg.Retention.AuditDays,
	})
	h.enableVacuum()
}

// enableVacuum converts a database created before incremental
// auto-vacuum, once, when the disk has room for the rewrite (so the disk
// guard's discards give space back to the filesystem).
func (h *handle) enableVacuum() {
	free, _, err := diskspace.Free(h.storeDir())
	if err != nil {
		return
	}
	t0 := time.Now()
	if ok, err := h.st.EnableIncrementalVacuum(free); err != nil {
		slog.Warn("store: enabling incremental vacuum failed", "err", err)
	} else if ok {
		slog.Info("store: enabled incremental vacuum (one-time rewrite)", "took", time.Since(t0).Round(time.Millisecond))
	}
}

func openStore(path string, o *runOpts) (*store.Store, error) {
	open := o.storeOpen
	if open == nil {
		open = store.Open
	}
	return open(path, appVersion())
}
