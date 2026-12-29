package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestWatchdogStopsWithADeadlock: pings come well within the timeout
// while the app is alive, and stop once the liveness probe blocks.
func TestWatchdogStopsWithADeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		sent := make(chan string, 1000)
		stuck := make(chan struct{})
		probes := 0
		go runWatchdog(ctx, func(m string) error { sent <- m; return nil }, func() {
			if probes++; probes > 4 {
				<-stuck
			}
		})
		synctest.Wait()
		require.Equal(t, "WATCHDOG_USEC=180000000\nWATCHDOG=1", <-sent)
		time.Sleep(time.Hour)
		synctest.Wait()
		require.Len(t, sent, 4, "four pings, then nothing")
		close(stuck)
		cancel()
		synctest.Wait()
	})
}

// TestWatchdogWithoutSystemd: no socket to talk to ends it quietly.
func TestWatchdogWithoutSystemd(t *testing.T) {
	runWatchdog(t.Context(), func(string) error { return errors.New("no socket") },
		func() { t.Fatal("probed without a watchdog") })
}

// TestSdNotify: the message arrives on the notify socket as one datagram.
func TestSdNotify(t *testing.T) {
	addr := filepath.Join(t.TempDir(), "notify")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: addr, Net: "unixgram"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	require.NoError(t, sdNotify(addr, "WATCHDOG=1"))
	b := make([]byte, 64)
	n, err := l.Read(b)
	require.NoError(t, err)
	require.Equal(t, "WATCHDOG=1", string(b[:n]))
}
