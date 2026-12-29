package proxconformance

import (
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/nicois/prox/pkg/capture"
	"github.com/nicois/prox/pkg/chanpipe"
	"github.com/nicois/prox/pkg/hooks"

	"github.com/stretchr/testify/require"
)

// serveDecider decides per flow at runtime: the first flow mirrors to
// the real upstream, every later flow is served locally on a
// consumer-provided leg. It records the local legs it hands out.
type serveDecider struct {
	mu         sync.Mutex
	calls      int
	legs       []net.Conn // the test's ends of the handed-out local legs
	handed     chan struct{}
	handedOnce sync.Once
}

func (d *serveDecider) Name() string        { return "serve-decider" }
func (d *serveDecider) Filter() hooks.Match { return hooks.Match{} }
func (d *serveDecider) OnOpen(*hooks.Conn, *hooks.HookConn) hooks.Result {
	return hooks.Result{}
}

func (d *serveDecider) OnData(_ *hooks.Conn, _ hooks.Dir, _ []byte) hooks.Result {
	return hooks.Result{}
}
func (d *serveDecider) OnClose(*hooks.Conn, string) {}

func (d *serveDecider) Serve(_ *hooks.Conn) (hooks.ServeDecision, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if d.calls == 1 {
		return hooks.ServeDecision{Mode: hooks.ServeMirror}, nil
	}
	relayEnd, testEnd := chanpipe.New()
	d.legs = append(d.legs, testEnd)
	if d.handed != nil {
		d.handedOnce.Do(func() { close(d.handed) })
	}
	return hooks.ServeDecision{Mode: hooks.ServeLocal, Local: relayEnd}, nil
}

func (d *serveDecider) localLeg(t *testing.T) net.Conn {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	require.NotEmpty(t, d.legs, "no local leg was handed out")
	return d.legs[len(d.legs)-1]
}

// TestR3_ServeMode: per-flow serve mode decided at runtime. One flow
// mirrors to the upstream; another is served locally with no upstream
// connection at all, its c2s delivered to the consumer leg and its
// answers injected by the consumer, staying healthy over virtual time.
func TestR3_ServeMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dec := &serveDecider{handed: make(chan struct{})}
		rec := newRecorder()
		l := newLadder(t, capture.NewRegistry(), dec, rec)
		var dials int
		upClientEnd, upServerEnd := chanpipe.New()
		l.Dial = func(net.Addr) (net.Conn, error) {
			dials++
			return upClientEnd, nil
		}

		// Flow 1: mirror — bytes go to the scripted upstream and back.
		f1 := startFlowOn(t, l, upServerEnd)
		go func() {
			buf := make([]byte, len("mirror-req"))
			_, _ = io.ReadFull(f1.upstream, buf)
			_, _ = f1.upstream.Write([]byte("mirror-resp"))
		}()
		_, err := f1.client.Write([]byte("mirror-req"))
		require.NoError(t, err)
		buf := make([]byte, len("mirror-resp"))
		_, err = io.ReadFull(f1.client, buf)
		require.NoError(t, err)
		require.Equal(t, "mirror-resp", string(buf))
		require.Equal(t, 1, dials, "mirror flow must dial the upstream")
		_ = f1.client.Close()
		_ = f1.upstream.Close()
		require.NoError(t, <-f1.done)

		// Flow 2: local — no upstream dial; the consumer leg carries it.
		f2 := startFlowOn(t, l, upServerEnd)
		_, _ = f2.client.Write([]byte("t")) // a byte wakes the serve decision
		<-dec.handed
		leg := dec.localLeg(t)
		trigger := make([]byte, 1)
		_, _ = io.ReadFull(leg, trigger) // consume the wake byte
		const rounds = 20
		for i := range rounds {
			req := []byte{byte('a' + i)}
			_, err := f2.client.Write(req)
			require.NoError(t, err, "local flow died at round %d", i)
			got := make([]byte, 1)
			_, err = io.ReadFull(leg, got)
			require.NoError(t, err)
			require.Equal(t, req[0], got[0], "c2s must reach the consumer leg")
			_, err = leg.Write([]byte{req[0] + 1})
			require.NoError(t, err)
			answered := make([]byte, 1)
			_, err = io.ReadFull(f2.client, answered)
			require.NoError(t, err)
			require.Equal(t, req[0]+1, answered[0], "injected answer must reach the client")
		}
		require.Equal(t, 1, dials, "local flow must not dial the upstream")
		require.Equal(t, 2, dec.calls, "Serve must decide each flow")

		// The local flow stays healthy after the rounds: one more exchange.
		_, err = f2.client.Write([]byte("z"))
		require.NoError(t, err)
		got := make([]byte, 1)
		_, err = io.ReadFull(leg, got)
		require.NoError(t, err)
		_, _ = leg.Write([]byte("!"))
		answered := make([]byte, 1)
		_, err = io.ReadFull(f2.client, answered)
		require.NoError(t, err)
		require.Equal(t, "!", string(answered))

		_ = leg.Close()
		_ = f2.client.Close()
		_ = f2.upstream.Close()
		if err := <-f2.done; err != nil {
			t.Logf("local flow ended: %v", err)
		}
	})
}
