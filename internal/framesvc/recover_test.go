package framesvc

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nicois/prox/pkg/hooks"
	"github.com/stretchr/testify/require"

	"foxesslocal/internal/store"
)

// production turns the test-only second panic off.
func production(t *testing.T) {
	t.Helper()
	repanic = false
	t.Cleanup(func() { repanic = true })
}

// panicking is a service whose next chunk on c1 panics in hook.
func panicking(t *testing.T, hook func(s *Service)) *Service {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"), "dev")
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	s := &Service{
		st: st, clock: time.Now,
		flows: map[string]*flow{"c1": {c2s: newReasm(), s2c: newReasm()}},
	}
	s.capture = func(string, bool, []byte) { hook(s) }
	return s
}

func panicRows(t *testing.T, st *store.Store) int {
	t.Helper()
	st.Flush()
	evs, err := st.QueryAudit(time.Now().Add(-time.Hour))
	require.NoError(t, err)
	n := 0
	for _, e := range evs {
		if e.Kind == "panic" {
			n++
		}
	}
	return n
}

// TestOnDataPanicEndsTheSession: a frame that causes a panic ends its
// own session, audited, and is not delivered; the process stays up.
func TestOnDataPanicEndsTheSession(t *testing.T) {
	production(t)
	s := panicking(t, func(*Service) { panic("boom") })
	res := s.OnData(&hooks.Conn{ID: "c1"}, hooks.DirC2S, []byte{1, 2, 3})
	require.True(t, res.Close)
	require.NotNil(t, s.flow("c1").closeReason.Load())
	require.Equal(t, 1, panicRows(t, s.st))
}

// TestOnDataPanicUnderALockStaysFatal: with a session lock left held the
// app could never serve that session again, so the panic must end the
// process (systemd restarts it).
func TestOnDataPanicUnderALockStaysFatal(t *testing.T) {
	production(t)
	s := panicking(t, func(s *Service) { s.flows["c1"].mu.Lock(); panic("boom") })
	require.PanicsWithValue(t, "boom", func() {
		s.OnData(&hooks.Conn{ID: "c1"}, hooks.DirC2S, []byte{1, 2, 3})
	})
}

// TestPollerPanicKeepsPolling: a panic in one tick ends the session it
// polled, not the loop.
func TestPollerPanicKeepsPolling(t *testing.T) {
	production(t)
	var closed, audited string
	p := &poller{
		clock:     time.Now,
		audit:     func(_, detail string) { audited = detail },
		closeConn: func(connID, _ string) { closed = connID },
	}
	calls := 0
	p.target = func(time.Time) (string, bool) {
		if calls++; calls == 1 {
			panic("tick")
		}
		return "c1", true
	}
	p.safeTick(context.Background())
	require.Equal(t, "c1", closed)
	require.Contains(t, audited, "tick")
}
