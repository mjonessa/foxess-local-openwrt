package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"
)

// The systemd watchdog restarts a process that is up but stuck. The app
// asks for it at run time (WATCHDOG_USEC over the notify socket) rather
// than the unit setting WatchdogSec: an upgrade rolled back to a binary
// from before this one never pings, and systemd would keep killing it.
const (
	watchdogTimeout = 3 * time.Minute
	watchdogEvery   = watchdogTimeout / 6
)

// runWatchdog arms the watchdog and pings it for as long as alive
// returns; one that blocks (a deadlock) stops the pings. It returns at
// once when there is no notify socket (not under systemd, or a unit from
// before NotifyAccess was set).
func runWatchdog(ctx context.Context, send func(string) error, alive func()) {
	if err := send(fmt.Sprintf("WATCHDOG_USEC=%d\nWATCHDOG=1", watchdogTimeout.Microseconds())); err != nil {
		slog.Warn("watchdog: not armed", "err", err)
		return
	}
	t := time.NewTicker(watchdogEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			alive()
			if err := send("WATCHDOG=1"); err != nil {
				slog.Warn("watchdog: ping failed", "err", err)
			}
		}
	}
}

// startWatchdog runs the watchdog for the life of the process, through
// the shutdown too: a stop that hangs is ended by the unit's stop
// timeout, not by the watchdog.
func (h *handle) startWatchdog() {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return
	}
	go runWatchdog(context.Background(), func(msg string) error { return sdNotify(addr, msg) }, h.alive)
}

// alive passes through the locks every frame and command needs.
func (h *handle) alive() {
	h.gw.InFlight()
	h.svc.ActiveConn()
}

// sdNotify sends one message to systemd's notify socket ("@…" is an
// abstract one, which the net package handles).
func sdNotify(addr, msg string) error {
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	_, err = c.Write([]byte(msg))
	return err
}
