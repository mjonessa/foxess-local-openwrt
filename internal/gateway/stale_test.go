package gateway

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// failOne ends a command of the given origin as failed.
func failOne(g *Gateway, id, origin string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failCommandLocked(&rtCommand{id: id, cmd: Command{Origin: origin}, done: make(chan struct{})}, "refused")
}

// TestFailedCommandsBounded: failed commands stay visible, but only the
// newest staleCap of them.
func TestFailedCommandsBounded(t *testing.T) {
	g := New(nil, time.Now)
	for i := range staleCap + 50 {
		failOne(g, fmt.Sprintf("c%d", i), "operator")
	}
	p := g.Pending()
	require.Len(t, p, staleCap)
	require.Equal(t, "c50", p[0].ID, "the oldest go first")
}

// TestFailedPollLeavesNoTrace: the poller retries on its next tick, so
// its failed read is gone once its waiter has the result; an operator's
// failed command stays visible.
func TestFailedPollLeavesNoTrace(t *testing.T) {
	g := New(nil, time.Now)
	for _, origin := range []string{OriginPoll, "operator"} {
		failOne(g, origin, origin)
		res, err := g.Wait(t.Context(), origin)
		require.NoError(t, err)
		require.Equal(t, StatusFailed, res.Status)
	}
	p := g.Pending()
	require.Len(t, p, 1)
	require.Equal(t, "operator", p[0].ID)
}
