package main

// This file: starting and stopping the built stack.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"
)

// livenessTick is how often silence is re-checked (offline within a tick
// of api.OnlineWindow).
const livenessTick = time.Second

// httpShutdownTimeout bounds the graceful HTTP shutdown.
const httpShutdownTimeout = 10 * time.Second

// ServeHTTP starts the REST server. It is split from Start so the
// socket server can come up (or be driven in-process by tests) without
// starting the clocked background loops, which stay in Start.
func (h *handle) ServeHTTP() {
	if a := h.cfg.Debug.PprofListen; a != "" && h.pprof == nil {
		// a diagnostic: a bind failure is logged, never fatal
		if srv, _, err := startPprof(a); err != nil {
			slog.Warn("pprof: not started", "err", err)
		} else {
			h.pprof = srv
		}
	}
	go func() {
		if err := h.srv.Serve(h.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.fail(fmt.Errorf("http: %w", err))
		}
	}()
}

// fail ends the process for err (runCmd waits on it; the first one
// counts).
func (h *handle) fail(err error) {
	select {
	case h.fatal <- err:
	default:
	}
}

// loop runs f as a background loop: Shutdown ends its context and waits
// for it before the store closes.
func (h *handle) loop(f func()) { h.loops.Go(f) }

// Start runs the clocked background loops under ctx (the prox listener
// — production only; the smoke drives the ladder directly — the
// maintenance window's expiry loop, the scheduler, the sim websocket
// push). Callers that need the HTTP server
// call ServeHTTP separately. The loops run on a context of their own,
// so that Shutdown can end them: on the fatal path ctx is still live.
func (h *handle) Start(ctx context.Context) {
	if h.fatal == nil {
		h.fatal = make(chan error, 1)
	}
	ctx, h.stopLoops = context.WithCancel(ctx)
	if h.proxOwned {
		run := runListener(h) // resolved now, not in the goroutine (the race detector: tests swap it)
		h.loop(func() {
			if err := superviseListener(ctx, run, func(detail string) {
				h.st.RecordAudit(h.clk(), "bind", detail)
			}); err != nil {
				h.fail(err)
			}
		})
	}
	if h.proxOwned && h.svc != nil {
		h.startPoller(ctx, h.svc.RunPoller)
	}
	if h.sched != nil {
		h.loop(func() { h.sched.Run(ctx) })
	}
	h.loop(func() { h.clockSync.Run(ctx) })
	h.loop(func() { h.maint.Run(ctx) })
	h.loop(func() { h.live.Run(ctx, livenessTick) })
	guard := h.diskGuard()
	h.loop(func() { guard.Run(ctx) })
	if h.apiSrv != nil {
		h.loop(func() { h.apiSrv.RunOverrides(ctx) })    // clears an ended schedule override (D-029)
		h.loop(func() { h.apiSrv.RunActiveMode(ctx) })   // "Running now" follows a window's start / end
		h.loop(func() { h.apiSrv.RunCaptureSweep(ctx) }) // an expired window ends its recording without reads
	}
	h.startNotify(ctx)
	h.startFirmware(ctx)
	h.seedEnergy()
	if h.upd != nil {
		h.loop(func() { h.upd.Run(ctx) })
	}
	if h.sim != nil {
		h.loop(func() { h.sim.Start(ctx) })
	}
}

// startPoller runs the live-value poller on its own cancellable context
// (Shutdown stops it explicitly: on the fatal path the root ctx is
// still live when Shutdown runs).
func (h *handle) startPoller(ctx context.Context, run func(context.Context)) {
	pctx, cancel := context.WithCancel(ctx)
	h.pollStop = cancel
	h.pollDone = make(chan struct{})
	go func() {
		defer close(h.pollDone)
		run(pctx)
	}()
}

// stopPoller cancels the poller and waits for it to exit (no-op when
// it never started; idempotent).
func (h *handle) stopPoller() {
	if h.pollStop == nil {
		return
	}
	h.pollStop()
	<-h.pollDone
}

// Shutdown drains in the order that protects the data path: the prox
// first (no more cloud-channel flows once its listener is down), then
// the HTTP server (in-flight requests), then the store (the last
// writer). The store's host contract is quiesce-before-Close: every
// finished stream's persistStream goroutine must have recorded its
// rows before Close — Record* after Close panics (DEF-007, live 2026-
// 11-15 10:54:32, systemctl stop with a live inverter session). The
// prox's settle phase guarantees that once its Shutdown returns nil;
// its error names the connections still in flight, on which the wait
// would hang on live streams, so it is skipped then.
// The background loops and the API's command workers write to the store
// too: they are ended first and awaited before it closes.
func (h *handle) Shutdown(ctx context.Context) error {
	if h.stopLoops != nil {
		h.stopLoops()
	}
	h.stopPoller() // a store writer: drained before anything closes
	quiesced := h.stopProx(ctx)
	sctx, cancel := context.WithTimeout(ctx, httpShutdownTimeout)
	defer cancel()
	if err := h.srv.Shutdown(sctx); err != nil {
		fmt.Fprintln(os.Stderr, "http shutdown:", err)
	}
	if h.pprof != nil {
		_ = h.pprof.Shutdown(sctx)
	}
	awaitWriters(ctx, "background loops", h.loops.Wait)
	if h.apiSrv != nil {
		awaitWriters(ctx, "commands", h.apiSrv.WaitCommands)
	}
	if quiesced {
		h.waitStreams()
	}
	if h.scanner != nil {
		h.scanner.Close()
	}
	if h.svc != nil {
		h.svc.Quiesce() // the bootstrap emitters: no store write after Close (DEF-008)
	}
	if h.tok != nil {
		if err := h.tok.FlushUsage(); err != nil {
			fmt.Fprintln(os.Stderr, "tokens: saving last-used times:", err)
		}
	}
	h.soc.saves.Wait()  // the energy per percent: saved before the store closes
	h.full.saves.Wait() // and a full charge that just ended
	// the clock keeping readings: the next start picks the estimate
	// up where this one left off (the last write is kept as it happens)
	h.saveClockReadings()
	// the clean-stop marker: the next start knows this was no power cut
	h.st.Flush()
	if err := h.st.SetSetting(cleanStopKey, h.clk().UTC().Format(time.RFC3339)); err != nil {
		fmt.Fprintln(os.Stderr, "clean-stop marker:", err)
	}
	if h.storeClosingHook != nil {
		h.storeClosingHook()
	}
	return h.st.Close()
}

// stopProx ends the prox the app owns and reports whether every stream
// has finished (a test's own prox is the test's to stop).
func (h *handle) stopProx(ctx context.Context) bool {
	if !h.proxOwned {
		return true
	}
	if err := h.prox.Shutdown(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "prox shutdown:", err)
		return false
	}
	return true
}

// waitStreams waits for the finished streams' last rows.
func (h *handle) waitStreams() {
	if h.waitStreamsHook != nil {
		h.waitStreamsHook()
	}
	h.st.WaitStreams()
}

// awaitWriters waits for the store's writers, but never past the
// shutdown's deadline: one that hangs must not keep the process up (what
// it still writes is lost).
func awaitWriters(ctx context.Context, what string, wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		slog.Warn("shutdown: gave up waiting", "for", what)
	}
}

// startFirmware runs the firmware files' downloads (D-035).
func (h *handle) startFirmware(ctx context.Context) {
	if h.fw != nil {
		h.loop(func() { h.fw.Run(ctx) })
	}
}
