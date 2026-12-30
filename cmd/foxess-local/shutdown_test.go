package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"foxesslocal/internal/config"
)

// startedHandle is the built stack with its loops running under ctx.
func startedHandle(ctx context.Context, t *testing.T) *handle {
	t.Helper()
	cfgPath, _ := runCmdTestConfig(t)
	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)
	h, err := run(cfg, withGateLib(t.TempDir())) //nolint:contextcheck // run takes none: the store's upkeep ends with Close
	require.NoError(t, err)
	h.Start(ctx)
	return h
}

// TestShutdownEndsTheLoopsItself: on the fatal path (a dead listener)
// the root context is still live when Shutdown runs. Shutdown must end
// every background loop and wait for it before the store closes: a loop
// that writes on its way out would otherwise write to a closed store.
func TestShutdownEndsTheLoopsItself(t *testing.T) {
	var wrote atomic.Bool
	release := make(chan struct{})
	var h *handle
	stubListener(t, func(ctx context.Context) error {
		<-ctx.Done()
		<-release // still busy when Shutdown starts
		h.st.RecordAudit(h.clk(), "test-late", "written on the way out")
		wrote.Store(true)
		return nil
	})
	h = startedHandle(context.WithoutCancel(t.Context()), t)
	h.ServeHTTP()
	done := make(chan error, 1)
	go func() { done <- h.Shutdown(t.Context()) }()
	close(release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("Shutdown hangs")
	}
	require.True(t, wrote.Load(), "Shutdown returned before the loop had ended")
}

// TestServeFailureIsFatal: a REST server that stops serving ends the
// process (systemd restarts it) instead of leaving it up without an API.
func TestServeFailureIsFatal(t *testing.T) {
	stubListener(t, func(ctx context.Context) error { <-ctx.Done(); return nil })
	h := startedHandle(t.Context(), t)
	t.Cleanup(func() { _ = h.Shutdown(context.WithoutCancel(t.Context())) })
	require.NoError(t, h.ln.Close())
	h.ServeHTTP()
	select {
	case err := <-h.fatal:
		require.ErrorContains(t, err, "http")
		require.NotErrorIs(t, err, http.ErrServerClosed)
	case <-time.After(30 * time.Second):
		t.Fatal("a dead HTTP server went unnoticed")
	}
}

// TestShutdownWaitsForStreamsWithItsOwnProx: in production the app owns
// the prox. Once that has shut down cleanly every stream has finished,
// and Shutdown must wait for their last rows (DEF-007: the wait was
// skipped, and a stop lost what a live session had just recorded).
func TestShutdownWaitsForStreamsWithItsOwnProx(t *testing.T) {
	stubListener(t, func(ctx context.Context) error { <-ctx.Done(); return nil })
	h := startedHandle(t.Context(), t)
	h.ServeHTTP()
	require.True(t, h.proxOwned)
	waited := false
	h.waitStreamsHook = func() { waited = true }
	require.NoError(t, h.Shutdown(context.WithoutCancel(t.Context())))
	require.True(t, waited, "the streams' last rows were not awaited")
}
