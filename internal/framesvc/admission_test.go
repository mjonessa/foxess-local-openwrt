package framesvc

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nicois/prox/pkg/hooks"
	"github.com/stretchr/testify/require"

	"foxesslocal/internal/store"
)

// TestRefusedConnectionNeverBecomesTheSession: a peer the host does not
// admit (one that connected to the listener directly instead of coming
// through the gate) speaks perfectly good frames, yet it never becomes a
// flow: no event, no command, no byte to the cloud.
func TestRefusedConnectionNeverBecomesTheSession(t *testing.T) {
	r := newRigBase(t, offPosture())
	var events atomic.Int64
	r.newService(WithServePolicy(offServePolicy{}),
		WithObserver(func(Event) { events.Add(1) }),
		WithAdmission(func(*hooks.Conn) string { return "not through the gate" }))
	synctest.Test(t, func(t *testing.T) {
		upRelayEnd, upCloudEnd := chanpipePair(t)
		fl := r.startFlow(t, cloudPort, upRelayEnd, upCloudEnd)
		go func() { _, _ = fl.client.Write(keepaliveFrame(t)) }()
		<-fl.finished
		if err := <-fl.done; err != nil { // how a refused relay ends is prox's business
			t.Log(err)
		}
		fl.ended = true
		_ = upCloudEnd.Close()
		<-fl.upDrained
		r.st.WaitStreams()
		require.Zero(t, atomic.LoadInt64(&fl.upN))
	})
	require.Empty(t, r.svc.active)
	require.Empty(t, r.svc.flows)
	require.Zero(t, events.Load(), "a refused peer raises no session event")
	r.st.Flush()
	require.Len(t, refusedRows(t, r), 1)
}

// refusedRows are the audited refusals, oldest first.
func refusedRows(t *testing.T, r *rig) []store.AuditEvent {
	t.Helper()
	evs, err := r.st.QueryAudit(time.Time{}, auditRefused)
	require.NoError(t, err)
	return evs
}

// TestRefusalsAuditedOncePerInterval: a peer that keeps trying costs one
// audit row a minute, which counts the refusals between.
func TestRefusalsAuditedOncePerInterval(t *testing.T) {
	r := newRigBase(t, offPosture())
	now := time.Unix(1_800_000_000, 0)
	r.clock = func() time.Time { return now }
	r.newService(WithAdmission(func(*hooks.Conn) string { return "not through the gate" }))
	for range 500 {
		require.True(t, r.svc.OnOpen(&hooks.Conn{ID: "x", Src: "192.0.2.9"}, nil).Close)
	}
	now = now.Add(refusedEvery)
	require.True(t, r.svc.OnOpen(&hooks.Conn{ID: "y", Src: "192.0.2.9"}, nil).Close)
	r.st.Flush()
	evs := refusedRows(t, r)
	require.Len(t, evs, 2)
	require.Contains(t, evs[1].Detail, "499 more")
}
